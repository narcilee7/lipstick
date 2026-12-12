package memory

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// ErrIncognito means the session is in incognito mode and no new memory may be
// written. It is deliberately an error rather than a silent no-op: callers must
// know their memory write did not happen.
var ErrIncognito = errors.New("memory: session is incognito")

type sessionContextKey struct{}

// WithSession attaches a session ID to the context. AppendDaily, Curate,
// Capture and Dream consult it for incognito and ledger provenance. Existing
// call sites keep working; a context without a session ID is never incognito.
func WithSession(ctx context.Context, sessionID string) context.Context {
	return context.WithValue(ctx, sessionContextKey{}, sessionID)
}

// SessionID returns the session attached by WithSession, or "".
func SessionID(ctx context.Context) string {
	id, _ := ctx.Value(sessionContextKey{}).(string)
	return id
}

// SetIncognito turns incognito on or off for one session. Incognito is a
// session-scoped control: existing memory stays readable, but new writes are
// refused until it is turned off.
func (s *Store) SetIncognito(sessionID string, on bool) {
	if sessionID == "" {
		return
	}
	s.incogMu.Lock()
	defer s.incogMu.Unlock()
	if on {
		s.incognito[sessionID] = true
		return
	}
	delete(s.incognito, sessionID)
}

// IsIncognito reports whether a session is currently incognito.
func (s *Store) IsIncognito(sessionID string) bool {
	if sessionID == "" {
		return false
	}
	s.incogMu.RLock()
	defer s.incogMu.RUnlock()
	return s.incognito[sessionID]
}

func (s *Store) checkIncognito(ctx context.Context) error {
	if s.IsIncognito(SessionID(ctx)) {
		return ErrIncognito
	}
	return nil
}

// Filter selects ledger records for control operations. Empty fields are
// wildcards. Time bounds compare CreatedAt.
type Filter struct {
	IDs      []string
	Kind     RecordKind
	Path     string
	Source   string
	Trust    Trust
	Contains string // substring match against record text
	Entity   string // records carrying this entity
	Since    time.Time
	Until    time.Time
}

func (f Filter) matches(r Record) bool {
	if len(f.IDs) > 0 && !containsID(f.IDs, r.ID) {
		return false
	}
	if f.Kind != "" && r.Kind != f.Kind {
		return false
	}
	if f.Path != "" && r.Path != f.Path {
		return false
	}
	if f.Source != "" && r.Source.Source != f.Source {
		return false
	}
	if f.Trust != "" && r.Source.Trust != f.Trust {
		return false
	}
	if f.Contains != "" && !strings.Contains(r.Text, f.Contains) {
		return false
	}
	if f.Entity != "" && !containsString(r.Entities, f.Entity) {
		return false
	}
	if !f.Since.IsZero() && r.CreatedAt.Before(f.Since) {
		return false
	}
	if !f.Until.IsZero() && r.CreatedAt.After(f.Until) {
		return false
	}
	return true
}

func (f Filter) describe() string {
	switch {
	case len(f.IDs) == 1:
		return f.IDs[0]
	case f.Path != "":
		return f.Path
	default:
		return "*"
	}
}

func (f Filter) match(l *ledger) []string {
	var ids []string
	for id, r := range l.records {
		if f.matches(r) {
			ids = append(ids, id)
		}
	}
	return ids
}

func containsString(values []string, want string) bool {
	for _, v := range values {
		if v == want {
			return true
		}
	}
	return false
}

func containsID(ids []string, id string) bool {
	for _, x := range ids {
		if x == id {
			return true
		}
	}
	return false
}

// Forget removes matching records from all views and redacts their text in the
// ledger. The record identity, digest and lineage remain for audit, but the
// content is gone; this is the user-visible deletion operation. Use Purge for a
// hard removal of the audit row as well.
func (s *Store) Forget(ctx context.Context, f Filter) (int, error) {
	if err := s.authorize(ctx, WriteRequest{Op: OpForget, Path: f.describe(), IDs: f.IDs}); err != nil {
		return 0, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	l, err := s.loadLedger()
	if err != nil {
		return 0, err
	}
	ids := f.match(l)
	if len(ids) == 0 {
		return 0, nil
	}
	now := time.Now()
	for i := range l.events {
		ev := &l.events[i]
		if ev.Record != nil && containsID(ids, ev.Record.ID) {
			redacted := *ev.Record
			redacted.Text = ""
			redacted.Status = StatusForgotten
			ev.Record = &redacted
		}
		if ev.ID != "" && containsID(ids, ev.ID) && ev.Op == opStatus {
			ev.Status = StatusForgotten
		}
	}
	for _, id := range ids {
		l.events = append(l.events, ledgerEvent{Op: opRedact, At: now, ID: id, Status: StatusForgotten})
	}
	if err := s.saveLedger(l); err != nil {
		return 0, err
	}
	l.fold()
	if err := s.rebuildViews(l); err != nil {
		return 0, err
	}
	return len(ids), s.deleteIndexed(ctx, ids)
}

// Withhold hides matching records from injection, search and materialized
// views without deleting content. Release restores them.
func (s *Store) Withhold(ctx context.Context, f Filter) (int, error) {
	return s.statusControl(ctx, OpWithhold, f, StatusWithheld)
}

// Release restores matching withheld records to active. It does not
// resurrect forgotten or superseded records.
func (s *Store) Release(ctx context.Context, f Filter) (int, error) {
	if err := s.authorize(ctx, WriteRequest{Op: OpRelease, Path: f.describe(), IDs: f.IDs}); err != nil {
		return 0, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	l, err := s.loadLedger()
	if err != nil {
		return 0, err
	}
	var ids []string
	for id, r := range l.records {
		if r.Status == StatusWithheld && f.matches(r) {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return 0, nil
	}
	if err := s.setRecordStatus(l, ids, StatusActive, time.Now()); err != nil {
		return 0, err
	}
	if err := s.rebuildViews(l); err != nil {
		return 0, err
	}
	return len(ids), nil
}

func (s *Store) statusControl(ctx context.Context, op WriteOp, f Filter, status RecordStatus) (int, error) {
	if err := s.authorize(ctx, WriteRequest{Op: op, Path: f.describe(), IDs: f.IDs}); err != nil {
		return 0, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	l, err := s.loadLedger()
	if err != nil {
		return 0, err
	}
	var ids []string
	for id, r := range l.records {
		if r.Status != StatusActive && r.Status != "" {
			continue
		}
		if f.matches(r) {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return 0, nil
	}
	if err := s.setRecordStatus(l, ids, status, time.Now()); err != nil {
		return 0, err
	}
	if err := s.rebuildViews(l); err != nil {
		return 0, err
	}
	return len(ids), nil
}

// Purge hard-deletes matching records from the ledger and their views. Unlike
// Forget it leaves no audit row. It exists for explicit data-destruction paths
// where even a tombstone is not acceptable.
func (s *Store) Purge(ctx context.Context, f Filter) (int, error) {
	if err := s.authorize(ctx, WriteRequest{Op: OpPurge, Path: f.describe(), IDs: f.IDs}); err != nil {
		return 0, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	l, err := s.loadLedger()
	if err != nil {
		return 0, err
	}
	ids := f.match(l)
	if len(ids) == 0 {
		return 0, nil
	}
	kept := l.events[:0]
	for _, ev := range l.events {
		if ev.Record != nil && containsID(ids, ev.Record.ID) {
			continue
		}
		if ev.ID != "" && containsID(ids, ev.ID) {
			continue
		}
		kept = append(kept, ev)
	}
	l.events = kept
	if err := s.saveLedger(l); err != nil {
		return 0, err
	}
	l.fold()
	if err := s.rebuildViews(l); err != nil {
		return 0, err
	}
	return len(ids), s.deleteIndexed(ctx, ids)
}

// RollbackCurated restores the content of an earlier curated record as a new
// active revision. History is never rewritten; the rollback itself is a
// revision, so it is auditable and can be rolled back again.
func (s *Store) RollbackCurated(ctx context.Context, id string) error {
	if strings.TrimSpace(id) == "" {
		return errors.New("memory: record id is required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	l, err := s.loadLedger()
	if err != nil {
		return err
	}
	target, ok := l.records[id]
	if !ok {
		return ErrNotFound
	}
	if target.Kind != KindCurated {
		return fmt.Errorf("%w: %s is not a curated record", ErrInvalidPath, id)
	}
	if target.Status == StatusForgotten {
		return fmt.Errorf("%w: %s was forgotten", ErrNotFound, id)
	}
	data := normalizeDocument([]byte(target.Text))
	if err := s.authorize(ctx, WriteRequest{
		Op:         OpRollback,
		Path:       CuratedFile,
		IDs:        []string{id},
		Content:    data,
		Provenance: Provenance{Source: SourceAgent, Ref: "rollback", Trust: Trusted},
	}); err != nil {
		return err
	}
	current, hasCurrent := latestCurated(l, time.Time{}, false)
	now := time.Now()
	rec := Record{
		ID:          newRecordID(),
		Kind:        KindCurated,
		Path:        CuratedFile,
		Text:        string(data),
		CreatedAt:   now,
		ValidFrom:   now,
		DerivedFrom: []string{target.ID},
		Status:      StatusActive,
		Source:      Provenance{Source: SourceAgent, Ref: "rollback", Trust: Trusted},
		Revision:    nextCuratedRevision(l),
		Digest:      digestOf(string(data)),
		SessionID:   SessionID(ctx),
	}
	if hasCurrent {
		rec.Supersedes = []string{current.ID}
		l.events = append(l.events, ledgerEvent{Op: opStatus, At: now, ID: current.ID, Status: StatusSuperseded, ValidUntil: &now})
	}
	if err := s.appendRecord(l, rec); err != nil {
		return err
	}
	if err := s.rebuildCuratedView(l); err != nil {
		return err
	}
	return s.indexRecords(ctx, []Record{rec})
}
