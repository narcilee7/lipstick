package state

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/lipstick-dev/lipstick/storage"
	"github.com/lipstick-dev/lipstick/storage/sqlite"
)

// Retention decides which sessions are history.
//
// The database grows by one event per tool call, forever: a daemon that runs
// for a month is a file that only gets bigger, and nothing in the tool trims
// it. Keeping "the last N sessions" and "nothing older than D" are the two
// answers an operator actually gives, so both are here, and a session is
// removed when it fails either bound.
type Retention struct {
	// KeepSessions keeps the newest N sessions. Zero means no limit.
	KeepSessions int
	// OlderThan removes sessions last touched more than this long ago. Zero
	// means no limit.
	OlderThan time.Duration
}

// Validate rejects a retention that would delete everything or nothing.
func (r Retention) Validate() error {
	if r.KeepSessions < 0 || r.OlderThan < 0 {
		return errors.New("state: retention bounds must not be negative")
	}
	if r.KeepSessions == 0 && r.OlderThan == 0 {
		return errors.New("state: retention needs at least one bound (--keep or --older-than)")
	}
	return nil
}

// PruneResult reports what was removed.
type PruneResult struct {
	Sessions int
	Events   int
}

// Prune removes sessions outside the retention window.
//
// Events go first: a session record with events and no owner is a leak, while a
// session with no events is inert (it replays as empty and can be pruned again).
// The two aggregates are deleted in that order for the same reason.
func Prune(ctx context.Context, db *sqlite.DB, ret Retention, now time.Time) (PruneResult, error) {
	var out PruneResult
	if err := ret.Validate(); err != nil {
		return out, err
	}
	sessions, err := db.Store().Sessions().List(ctx)
	if err != nil {
		return out, fmt.Errorf("state: list sessions: %w", err)
	}

	for i, rec := range sessions {
		if !ret.removes(i, rec, now) {
			continue
		}
		n, derr := db.EventLog().DeleteSession(ctx, rec.ID)
		if derr != nil {
			return out, fmt.Errorf("state: delete events of %s: %w", rec.ID, derr)
		}
		if derr := db.Store().Sessions().Delete(ctx, rec.ID); derr != nil && !errors.Is(derr, storage.ErrNotFound) {
			return out, fmt.Errorf("state: delete session %s: %w", rec.ID, derr)
		}
		out.Sessions++
		out.Events += n
	}
	return out, nil
}

// removes is the whole retention rule, in one place. Prune acts on it and
// Preview counts it, so `--dry-run` cannot disagree with what a real run does.
//
// sessions arrive newest first, so "position beyond the count bound" is the
// same as "older than the ones being kept".
func (r Retention) removes(index int, rec storage.SessionRecord, now time.Time) bool {
	if r.KeepSessions > 0 && index >= r.KeepSessions {
		return true
	}
	if r.OlderThan > 0 && rec.UpdatedAt.Before(now.Add(-r.OlderThan)) {
		return true
	}
	return false
}

// Preview reports how many sessions a retention would remove.
func (ret Retention) Preview(sessions []storage.SessionRecord, now time.Time) int {
	n := 0
	for i, rec := range sessions {
		if ret.removes(i, rec, now) {
			n++
		}
	}
	return n
}
