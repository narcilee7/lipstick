// Package serve runs an agent as a daemon: one pipeline per conversation,
// driven by the gateway, reachable from IM.
//
// The composition is the same one `run` and `tui` use (the root compose package). The
// difference is direction: instead of a terminal reading events, the gateway
// routes inbound turns in and event notifications (answers, approvals) out.
//
// Boundaries kept here:
//
//   - the gateway owns routing, identity, pairing and approval deadlines;
//   - compose owns sessions, sandboxes, tools and memory;
//   - this package owns the lifecycle that joins them: lazily start a session
//     per conversation, forward its events to the gateway, close on shutdown.
package serve

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"time"

	"github.com/lipstick-dev/lipstick/channel"
	"github.com/lipstick-dev/lipstick/compose"
	"github.com/lipstick-dev/lipstick/gateway"
	"github.com/lipstick-dev/lipstick/gateway/edge"
	"github.com/lipstick-dev/lipstick/gateway/httpapi"
	"github.com/lipstick-dev/lipstick/memory"
	"github.com/lipstick-dev/lipstick/redact"
	"github.com/lipstick-dev/lipstick/state"
	"github.com/lipstick-dev/lipstick/storage"
)

// Defaults for a daemon.
const (
	DefaultOwnerPrincipal = "owner"
	DefaultSweepInterval  = 30 * time.Second
)

// Config assembles a daemon. Options and Channels are required.
type Config struct {
	// Options is the per-session pipeline template. StateDir determines where
	// the database lives; Registry/EventLog are replaced with one shared
	// connection owned by Run.
	Options compose.Options
	// Channels are the inbound/outbound surfaces. At least one is required.
	Channels []channel.Channel
	// OwnerPrincipal is the principal pairing binds to. Default "owner".
	OwnerPrincipal string
	// OwnerIdentity, when set, is pre-bound to the owner principal at startup.
	// Without it no one can approve the first pairing request: gateway
	// commands are only handled for an already-authenticated identity.
	OwnerIdentity channel.Identity
	// ApprovalTimeout bounds how long an approval may sit unanswered.
	ApprovalTimeout time.Duration
	// SweepInterval is how often expired approvals are auto-declined.
	SweepInterval time.Duration
	// Notify receives operator-facing progress (pairing codes, loss report).
	// Nil discards them.
	Notify io.Writer
	// DreamEvery schedules memory consolidation. Zero leaves it off. The
	// first pass runs one interval after startup, never during it.
	DreamEvery time.Duration
	// Dreamer replaces the default harness-backed consolidator. Tests use a
	// stub; production uses the agent's own harness.
	Dreamer memory.Dreamer
	// HTTPAddr enables the HTTP face (status, event replay/SSE, send,
	// approvals). Empty disables it. Loopback-only unless HTTPToken is set.
	HTTPAddr string
	// HTTPToken is the bearer token required when bound beyond loopback.
	HTTPToken string
	// Agents are additional definition directories hosted by this process.
	// The owner addresses one with "@name ..." or "handoff <name> <note>".
	Agents []string
}

// Run serves until ctx is canceled. Every session it started is closed (which
// captures memory) before returning.
func Run(ctx context.Context, cfg Config) error {
	if len(cfg.Channels) == 0 && cfg.HTTPAddr == "" {
		return errors.New("serve: at least one channel or an HTTP address is required")
	}
	notify := cfg.Notify
	if notify == nil {
		notify = io.Discard
	}
	owner := cfg.OwnerPrincipal
	if owner == "" {
		owner = DefaultOwnerPrincipal
	}

	db, err := state.Open(cfg.Options.StateDir)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()

	stateDir, err := state.Dir(cfg.Options.StateDir)
	if err != nil {
		return err
	}
	base := cfg.Options
	base.Registry = db.Store()
	base.EventLog = db.EventLog()
	// One redaction policy for the whole daemon: sessions register the secrets
	// they resolve, the gateway's audit trail applies the same list. Two
	// redactors would mean a token redacted in the conversation and printed in
	// the audit entry about it.
	if base.Redactor == nil {
		base.Redactor = redact.New()
	}

	// Prepare once for the definition name and the loss report; sessions
	// prepare again with their own ids.
	prep, err := compose.Prepare(base)
	if err != nil {
		return err
	}
	proj := prep.Projection()

	// One memory scope shared by sessions and dreaming: two Store instances on
	// the same files would lose concurrent read-modify-write cycles.
	memStore, err := memory.Open(filepath.Join(stateDir, "memory", state.Sanitize(proj.Definition.Name)))
	if err != nil {
		return err
	}
	base.Memory = memStore
	if !proj.Report.Empty() {
		fmt.Fprintln(notify, proj.Report.String())
	}

	if cfg.OwnerIdentity.User != "" {
		if bindErr := bindOwner(ctx, db.Store(), owner, cfg.OwnerIdentity); bindErr != nil {
			return bindErr
		}
		fmt.Fprintf(notify, "serve: owner %s bound to %s:%s\n", owner, cfg.OwnerIdentity.Channel, cfg.OwnerIdentity.User)
	}

	guard := edge.New(edge.Config{
		Registry:       db.Store(),
		OwnerPrincipal: owner,
		Notifier: edge.PairingNotifierFunc(func(_ context.Context, req edge.PairingRequest) error {
			// The operator relays this code to the owner, who approves it
			// with `/pair <code>` from their channel.
			fmt.Fprintf(notify, "serve: pairing requested by %s:%s, code %s\n", req.Channel, req.UserID, req.Code)
			return nil
		}),
	})

	runCtx, cancelRun := context.WithCancel(ctx)
	defer cancelRun()
	sessions := newManager(runCtx, base, db)
	running := map[string]*manager{proj.Definition.Name: sessions}
	for _, dir := range cfg.Agents {
		extra, _, name, startErr := startInstance(runCtx, base, db, stateDir, dir)
		if startErr != nil {
			return startErr
		}
		if _, taken := running[name]; taken {
			return fmt.Errorf("serve: two agents are named %q", name)
		}
		running[name] = extra
	}
	sink := gateway.Sink(sessions)
	approver := gateway.Approver(sessions)
	phase := sessions.Phase
	if len(running) > 1 {
		fleet := &fleet{primary: proj.Definition.Name, running: running}
		sink = fleet
		approver = fleet
		phase = fleet.phase
	}
	gw, err := gateway.New(gateway.Config{
		AgentInstanceID: proj.Definition.Name,
		Registry:        db.Store(),
		Events:          db.EventLog(),
		Sink:            sink,
		Approver:        approver,
		Guard:           guard,
		ApprovalTimeout: cfg.ApprovalTimeout,
		Memory:          ownerMemory{store: memStore},
		Redactor:        base.Redactor,
		Phase:           phase,
		Handoff:         inboxHandoff(stateDir, running),
	})
	if err != nil {
		return err
	}
	for _, m := range running {
		m.dispatch = gw.DispatchEvent
	}

	names := make([]string, 0, len(cfg.Channels))
	for _, ch := range cfg.Channels {
		if err := gw.Register(ch); err != nil {
			return err
		}
		names = append(names, ch.Info().Name)
	}
	if len(names) == 0 {
		fmt.Fprintf(notify, "serve: agent %q on http only\n", proj.Definition.Name)
	} else {
		fmt.Fprintf(notify, "serve: agent %q on %v\n", proj.Definition.Name, names)
	}
	if err := announceBack(ctx, db.Store(), gw, owner, proj.Definition.Name); err != nil {
		fmt.Fprintf(notify, "serve: announce: %v\n", err)
	}

	dreamCtx, stopDream := context.WithCancel(ctx)
	dreamDone := make(chan struct{})
	if cfg.DreamEvery > 0 {
		dreamer := cfg.Dreamer
		if dreamer == nil {
			dreamer = NewHarnessDreamer(base, notify)
		}
		go func() {
			defer close(dreamDone)
			dreamLoop(dreamCtx, memStore, dreamer, cfg.DreamEvery, notify, func(ctx context.Context, text string) error {
				return gw.NotifyPrincipal(ctx, owner, text)
			})
		}()
	} else {
		close(dreamDone)
	}

	sweepInterval := cfg.SweepInterval
	if sweepInterval <= 0 {
		sweepInterval = DefaultSweepInterval
	}
	sweepCtx, stopSweep := context.WithCancel(runCtx)
	sweepDone := make(chan struct{})
	go func() {
		defer close(sweepDone)
		ticker := time.NewTicker(sweepInterval)
		defer ticker.Stop()
		for {
			select {
			case <-sweepCtx.Done():
				return
			case <-ticker.C:
				if n := gw.SweepApprovals(sweepCtx); n > 0 {
					fmt.Fprintf(notify, "serve: auto-declined %d expired approval(s)\n", n)
				}
			}
		}
	}()

	httpDone := make(chan error, 1)
	if cfg.HTTPAddr != "" {
		api, aerr := httpapi.New(httpapi.Config{
			Store:     db.Store(),
			EventLog:  db.EventLog(),
			Sink:      sessions,
			Approver:  sessions,
			Subscribe: sessions.Subscribe,
			Token:     cfg.HTTPToken,
			Memory:    ownerMemory{store: memStore},
			Status:    gw.Activity,
			Agents:    namesOf(running),
		})
		if aerr != nil {
			stopSweep()
			<-sweepDone
			stopDream()
			<-dreamDone
			return aerr
		}
		ln, lerr := api.Listen(cfg.HTTPAddr)
		if lerr != nil {
			stopSweep()
			<-sweepDone
			stopDream()
			<-dreamDone
			return lerr
		}
		fmt.Fprintf(notify, "serve: http on %s\n", ln.Addr())
		go func() { httpDone <- api.ServeListener(runCtx, ln) }()
	} else {
		close(httpDone)
	}

	var serveErr error
	if len(cfg.Channels) == 0 {
		<-ctx.Done()
		serveErr = ctx.Err()
	} else {
		serveErr = gw.Serve(runCtx)
	}
	cancelRun()
	if httpErr := <-httpDone; httpErr != nil && serveErr == nil {
		serveErr = httpErr
	}
	stopSweep()
	<-sweepDone
	stopDream()
	<-dreamDone
	for _, m := range running {
		m.Close(context.Background())
	}

	if serveErr != nil && !errors.Is(serveErr, context.Canceled) {
		return serveErr
	}
	return nil
}

// announceBack tells the owner the process is up again. A previous run's
// sessions are named so a kill-and-restart is visible on the phone, not only
// in the operator log.
func announceBack(ctx context.Context, registry storage.Store, gw *gateway.Service, principal, agent string) error {
	recs, err := registry.Sessions().ListByInstance(ctx, agent)
	if err != nil {
		return err
	}
	msg := "Back."
	if n := len(recs); n > 0 {
		msg = fmt.Sprintf("Back. %d session(s) from before are still here.", n)
	}
	return gw.NotifyPrincipal(ctx, principal, msg)
}

// bindOwner makes the operator-declared owner reachable before any pairing can
// happen. Without this the pairing state machine has no one to approve it.
func bindOwner(ctx context.Context, registry storage.Store, principal string, id channel.Identity) error {
	now := time.Now()
	if err := registry.Identities().UpsertPrincipal(ctx, storage.PrincipalRecord{
		ID: principal, DisplayName: "owner", CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		return fmt.Errorf("serve: create owner principal: %w", err)
	}
	if err := registry.Identities().Bind(ctx, storage.IdentityBinding{
		PrincipalID: principal, Channel: id.Channel, UserID: id.User, CreatedAt: now,
	}); err != nil {
		return fmt.Errorf("serve: bind owner identity: %w", err)
	}
	return nil
}

// dreamLoop runs one consolidation pass per tick. Failures are reported and
// skipped: dreaming is off the critical path by definition.
//
// tell, when set, is how a pass that changed memory speaks first. The owner
// is not in a turn, so this is a push, not a reply. Skipped and unchanged
// passes stay quiet.
func dreamLoop(ctx context.Context, store *memory.Store, dreamer memory.Dreamer, every time.Duration, notify io.Writer, tell func(context.Context, string) error) {
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			res, err := store.Dream(ctx, dreamer, memory.DreamOptions{})
			if err != nil {
				if ctx.Err() == nil {
					fmt.Fprintf(notify, "dream: %v\n", err)
				}
				continue
			}
			switch {
			case res.Skipped:
				fmt.Fprintf(notify, "dream: skipped (%s)\n", res.Reason)
			case res.Changed:
				fmt.Fprintf(notify, "dream: consolidated (curated=%v facts=%d)\n", res.Curated, res.Facts)
				if tell == nil {
					continue
				}
				if err := tell(ctx, dreamNotice(res)); err != nil && ctx.Err() == nil {
					fmt.Fprintf(notify, "dream: notify owner: %v\n", err)
				}
			}
		}
	}
}

// dreamNotice is the one line the owner hears. A written summary is the
// dreamer's own words; otherwise the fact of consolidation is enough.
func dreamNotice(res memory.DreamResult) string {
	if text := strings.TrimSpace(res.Notice); text != "" {
		return "Memory: " + oneLine(text, 400)
	}
	return "Memory consolidated."
}

func oneLine(s string, max int) string {
	s = strings.Join(strings.Fields(s), " ")
	if max > 0 && len(s) > max {
		return s[:max] + "…"
	}
	return s
}
