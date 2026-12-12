// Package serve runs an agent as a daemon: one pipeline per conversation,
// driven by the gateway, reachable from IM.
//
// The composition is the same one `run` and `tui` use (internal/pipeline). The
// difference is direction: instead of a terminal reading events, the gateway
// routes inbound turns in and event notifications (answers, approvals) out.
//
// Boundaries kept here:
//
//   - the gateway owns routing, identity, pairing and approval deadlines;
//   - the pipeline owns sessions, sandboxes, tools and memory;
//   - this package owns the lifecycle that joins them: lazily start a session
//     per conversation, forward its events to the gateway, close on shutdown.
package serve

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/lipstick-dev/lipstick/apps/cli/internal/pipeline"
	"github.com/lipstick-dev/lipstick/apps/cli/internal/state"
	"github.com/lipstick-dev/lipstick/channel"
	"github.com/lipstick-dev/lipstick/gateway"
	"github.com/lipstick-dev/lipstick/gateway/edge"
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
	Options pipeline.Options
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
}

// Run serves until ctx is canceled. Every session it started is closed (which
// captures memory) before returning.
func Run(ctx context.Context, cfg Config) error {
	if len(cfg.Channels) == 0 {
		return errors.New("serve: at least one channel is required")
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

	base := cfg.Options
	base.Registry = db.Store()
	base.EventLog = db.EventLog()

	// Prepare once for the definition name and the loss report; sessions
	// prepare again with their own ids.
	prep, err := pipeline.Prepare(base)
	if err != nil {
		return err
	}
	proj := prep.Projection()
	if !proj.Report.Empty() {
		fmt.Fprintln(notify, proj.Report.String())
	}

	if cfg.OwnerIdentity.User != "" {
		if err := bindOwner(ctx, db.Store(), owner, cfg.OwnerIdentity); err != nil {
			return err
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

	sessions := newManager(ctx, base, db)
	gw, err := gateway.New(gateway.Config{
		AgentInstanceID: proj.Definition.Name,
		Registry:        db.Store(),
		Events:          db.EventLog(),
		Sink:            sessions,
		Approver:        sessions,
		Guard:           guard,
		ApprovalTimeout: cfg.ApprovalTimeout,
	})
	if err != nil {
		return err
	}
	sessions.dispatch = gw.DispatchEvent

	names := make([]string, 0, len(cfg.Channels))
	for _, ch := range cfg.Channels {
		if err := gw.Register(ch); err != nil {
			return err
		}
		names = append(names, ch.Info().Name)
	}
	fmt.Fprintf(notify, "serve: agent %q on %v\n", proj.Definition.Name, names)

	sweepInterval := cfg.SweepInterval
	if sweepInterval <= 0 {
		sweepInterval = DefaultSweepInterval
	}
	sweepCtx, stopSweep := context.WithCancel(ctx)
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

	serveErr := gw.Serve(ctx)
	stopSweep()
	<-sweepDone
	sessions.Close(context.Background())

	if serveErr != nil && !errors.Is(serveErr, context.Canceled) {
		return serveErr
	}
	return nil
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
