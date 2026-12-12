// Package assembly builds the world-state a harness sees on one turn.
//
// It is deliberately not an orchestrator. It never decides what the agent
// should do; it decides only what is observable when the agent starts a turn:
// which memory lines are relevant, which skills are in reach, how much of the
// session history still fits. The harness still plans, calls tools and
// corrects itself (documents/vision/vision-first.md).
//
// The layer exists because the resource projection of ADR-0010 is a one-shot
// static projection: it answers "what does this agent look like at session
// start". Intelligence also needs the dynamic half — "what does this agent
// know *now*, on turn 30, under a token budget". Without it the agent gets
// monotonically dumber as the conversation grows.
//
// Providers are independent, ordered deterministically, and never allowed to
// fail the turn: a broken memory index must degrade the context, not the run.
package assembly

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/lipstick-dev/lipstick/protocol"
)

const (
	// DefaultBudget is the byte budget for assembled context. It is a byte
	// budget, not a token budget, because lipstick never tokenizes: the
	// model's tokenizer is the model gateway's business (ADR-0004). Bytes
	// are a stable, backend-independent proxy.
	DefaultBudget = 32 << 10 // 32 KiB
	// DefaultMaxFragment bounds one provider's contribution. A memory
	// retrieval that returns the whole log must not crowd out everything
	// else.
	DefaultMaxFragment = 8 << 10 // 8 KiB
)

// Fragment is one unit contributed to the turn's context.
//
// Source is a stable, human-readable label ("memory", "skill/review",
// "environment/filesystem"). It is what appears in the transcript, the audit
// event and the truncation report, so it must not be a pointer or an id.
type Fragment struct {
	Source string
	// Priority orders fragments when the budget is tight. Higher survives.
	// Conventional bands: 100 = safety/policy, 80 = memory, 60 = skills,
	// 40 = environment, 20 = history.
	Priority int
	Text     string
}

// Turn is the state a provider may reason about.
type Turn struct {
	SessionID string
	// TurnID is the host-assigned id for this user turn.
	TurnID string
	// Agent is the agent instance (definition name) the session belongs to.
	Agent string
	RunID string
	// InputTokens is the last prompt size the engine reported. Providers may
	// use it to be more conservative; the assembler itself keeps a byte budget
	// because lipstick does not tokenize (ADR-0004).
	InputTokens int
	// Prompt is the text the user (or channel, or delegating agent) sent.
	Prompt string
	// History is the session's recent durable events, oldest first. It is a
	// copy; providers must not mutate it.
	History []protocol.Event
	Now     time.Time
}

// Provider contributes fragments for one turn. Implementations must be safe
// for concurrent use: a host may assemble for several sessions at once.
type Provider interface {
	// Name is the stable identity used in reports and audit events.
	Name() string
	// Contribute returns fragments. Returning an error is allowed and is
	// recorded in Result.Errors; the turn proceeds without that provider.
	Contribute(ctx context.Context, turn Turn) ([]Fragment, error)
}

// ProviderError records one provider's failure without failing the turn.
type ProviderError struct {
	Provider string
	Err      error
}

func (e ProviderError) Error() string { return e.Provider + ": " + e.Err.Error() }
func (e ProviderError) Unwrap() error { return e.Err }

// Result is the assembled turn context plus the accounting needed to explain
// it. Truncation and drops are first-class: "the agent did not know" must be
// diagnosable, not invisible.
type Result struct {
	Text      string
	Fragments []Fragment // included, in assembly order
	Dropped   []Fragment // excluded by the budget, in assembly order
	Bytes     int
	// Budget is the byte ceiling this assembly ran under.
	Budget    int
	Truncated bool
	Errors    []ProviderError
}

// Empty reports whether nothing was assembled.
func (r Result) Empty() bool { return r.Text == "" }

// Sources lists the included fragment sources in assembly order.
func (r Result) Sources() []string {
	out := make([]string, 0, len(r.Fragments))
	for _, f := range r.Fragments {
		out = append(out, f.Source)
	}
	return out
}

// Assembler collects fragments under a byte budget.
type Assembler struct {
	providers   []Provider
	budget      int
	maxFragment int
	now         func() time.Time
}

// New returns an assembler over the given providers, in registration order.
func New(providers ...Provider) *Assembler {
	return &Assembler{
		providers:   providers,
		budget:      DefaultBudget,
		maxFragment: DefaultMaxFragment,
		now:         time.Now,
	}
}

// WithBudget sets the total byte budget. Non-positive restores the default.
func (a *Assembler) WithBudget(n int) *Assembler {
	if n <= 0 {
		n = DefaultBudget
	}
	a.budget = n
	return a
}

// WithMaxFragment caps one fragment. Non-positive restores the default.
func (a *Assembler) WithMaxFragment(n int) *Assembler {
	if n <= 0 {
		n = DefaultMaxFragment
	}
	a.maxFragment = n
	return a
}

// WithClock injects time, for deterministic tests and for providers that rank
// by recency.
func (a *Assembler) WithClock(now func() time.Time) *Assembler {
	if now != nil {
		a.now = now
	}
	return a
}

// Providers exposes the registered providers (read-only use).
func (a *Assembler) Providers() []Provider { return a.providers }

// Assemble collects every provider's fragments, orders them deterministically,
// and fits them into the budget.
//
// It returns an error only when the caller's context is done; provider
// failures are reported in Result.Errors so one broken source cannot stop a
// turn.
func (a *Assembler) Assemble(ctx context.Context, turn Turn) (Result, error) {
	if a == nil {
		return Result{}, nil
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	if turn.Now.IsZero() {
		turn.Now = a.now()
	}

	type collected struct {
		fragment Fragment
		order    int
	}
	var all []collected
	var errs []ProviderError
	for _, p := range a.providers {
		if p == nil {
			continue
		}
		frags, err := p.Contribute(ctx, turn)
		if err != nil {
			errs = append(errs, ProviderError{Provider: p.Name(), Err: err})
			continue
		}
		for _, f := range frags {
			f.Source = strings.TrimSpace(f.Source)
			f.Text = strings.TrimSpace(f.Text)
			if f.Source == "" || f.Text == "" {
				continue
			}
			all = append(all, collected{fragment: f, order: len(all)})
		}
	}

	// Deterministic order: priority desc, source asc, then registration
	// order. Two runs with the same inputs must produce the same context —
	// otherwise "why did it answer that" is not reproducible.
	sort.SliceStable(all, func(i, j int) bool {
		if all[i].fragment.Priority != all[j].fragment.Priority {
			return all[i].fragment.Priority > all[j].fragment.Priority
		}
		if all[i].fragment.Source != all[j].fragment.Source {
			return all[i].fragment.Source < all[j].fragment.Source
		}
		return all[i].order < all[j].order
	})

	res := Result{Errors: errs, Budget: a.budget}
	var b strings.Builder
	remaining := a.budget
	included := 0
	for _, c := range all {
		text := c.fragment.Text
		if len(text) > a.maxFragment {
			text = truncateUTF8(text, a.maxFragment)
			res.Truncated = true
		}
		// Account for the rendered header so the budget is the budget of
		// what actually reaches the model.
		header := len(c.fragment.Source) + len("## \n")
		cost := header + len(text) + 2
		if cost > remaining {
			// Truncate only the best fragment: a half sentence of low-priority
			// history is worse than no history at all, and it hides how much
			// was lost. Everything else is dropped and reported.
			if included > 0 || remaining <= header {
				res.Dropped = append(res.Dropped, c.fragment)
				continue
			}
			text = truncateUTF8(text, remaining-header-2)
			res.Truncated = true
			cost = header + len(text) + 2
		}
		if text == "" {
			res.Dropped = append(res.Dropped, c.fragment)
			continue
		}
		fmt.Fprintf(&b, "## %s\n%s\n\n", c.fragment.Source, text)
		res.Fragments = append(res.Fragments, Fragment{Source: c.fragment.Source, Priority: c.fragment.Priority, Text: text})
		included++
		remaining -= cost
		if remaining <= 0 {
			// Everything after this is dropped; keep reporting them so the
			// budget decision is visible.
			for _, rest := range all[included+len(res.Dropped):] {
				res.Dropped = append(res.Dropped, rest.fragment)
			}
			break
		}
	}
	res.Text = strings.TrimSpace(b.String())
	res.Bytes = len(res.Text)
	return res, nil
}

// truncateUTF8 cuts s to at most n bytes without splitting a rune.
func truncateUTF8(s string, n int) string {
	if n <= 0 {
		return ""
	}
	if len(s) <= n {
		return s
	}
	cut := n
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

// ErrNoProviders is returned by helpers that require at least one provider.
var ErrNoProviders = errors.New("assembly: no providers")

// WithHistoryFilter returns the durable events of a history, oldest first,
// excluding ephemeral ones. Convenience for providers that only need durable
// state (tool results, prior answers).
func WithoutEphemeral(events []protocol.Event) []protocol.Event {
	out := make([]protocol.Event, 0, len(events))
	for _, ev := range events {
		if ev.Type.Durable() {
			out = append(out, ev)
		}
	}
	return out
}
