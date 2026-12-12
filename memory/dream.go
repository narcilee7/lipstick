package memory

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"time"
)

// Document is one memory file handed to a Dreamer. Path is logical
// ("MEMORY.md", "memory/2026-12-12.md"); Content is the exact bytes.
type Document struct {
	Path    string
	Content []byte
}

// DreamRequest is the material a consolidation run sees. It contains no model
// endpoint and no harness handle on purpose: dreaming is a Host background Run,
// and the Host supplies the cheap model/harness. This package only defines the
// input, output and persistence boundary.
type DreamRequest struct {
	Now     time.Time
	Curated []byte
	Daily   []Document
}

// Consolidation is a Dreamer's proposal. A nil Curated means "no change"; a
// non-nil empty slice means "clear the curated layer".
type Consolidation struct {
	Curated []byte
}

// Dreamer performs offline consolidation. Implementations run a cheap harness
// over DreamRequest and return a new curated document. They must not write the
// store themselves; Store.Dream applies the Authorizer and persists atomically.
type Dreamer interface {
	Consolidate(ctx context.Context, req DreamRequest) (Consolidation, error)
}

// DreamOptions controls one consolidation pass.
type DreamOptions struct {
	// Now anchors the daily-log window. Zero means time.Now.
	Now time.Time
	// Days is how many daily logs to hand to the Dreamer. Zero uses
	// DefaultDreamDays.
	Days int
}

// DreamResult reports whether a pass changed the curated layer.
type DreamResult struct {
	Changed bool
	Skipped bool
	Reason  string
}

// Dream runs one consolidation pass: read curated + recent daily logs, let the
// Dreamer propose a new curated document, then authorize and persist it.
//
// A scope with no daily logs is skipped rather than invoking a model for an
// empty input. Dreaming is off the critical path, so skipping is cheap.
func (s *Store) Dream(ctx context.Context, dreamer Dreamer, opts DreamOptions) (DreamResult, error) {
	if dreamer == nil {
		return DreamResult{}, errors.New("memory: dreamer is required")
	}
	if err := ctx.Err(); err != nil {
		return DreamResult{}, err
	}
	if err := s.checkIncognito(ctx); err != nil {
		return DreamResult{}, err
	}
	now := opts.Now
	if now.IsZero() {
		now = time.Now()
	}
	days := opts.Days
	if days <= 0 {
		days = DefaultDreamDays
	}

	curated, err := s.read(CuratedFile)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return DreamResult{}, err
	}
	var daily []Document
	for i := days - 1; i >= 0; i-- {
		rel := dailyPath(now.AddDate(0, 0, -i))
		data, readErr := s.read(rel)
		if readErr != nil {
			if errors.Is(readErr, ErrNotFound) {
				continue
			}
			return DreamResult{}, readErr
		}
		daily = append(daily, Document{Path: rel, Content: stripViewMeta(data)})
	}
	if len(daily) == 0 {
		return DreamResult{Skipped: true, Reason: "no daily logs in window"}, nil
	}

	proposal, err := dreamer.Consolidate(ctx, DreamRequest{Now: now, Curated: curated, Daily: daily})
	if err != nil {
		return DreamResult{}, fmt.Errorf("memory: dream: %w", err)
	}
	if proposal.Curated == nil {
		return DreamResult{Reason: "dreamer made no proposal"}, nil
	}
	data := normalizeDocument(proposal.Curated)
	if len(data) > MaxFileBytes {
		return DreamResult{}, fmt.Errorf("%w: %s", ErrTooLarge, CuratedFile)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	l, err := s.loadLedger()
	if err != nil {
		return DreamResult{}, err
	}
	if newest, ok := newestCurated(l); ok && (newest.Status == StatusForgotten || newest.Status == StatusWithheld) {
		return DreamResult{Skipped: true, Reason: "curated layer is forgotten or withheld"}, nil
	}
	current, hasCurrent := latestCurated(l, time.Time{}, false)
	if hasCurrent && bytes.Equal([]byte(current.Text), data) {
		return DreamResult{Reason: "curated layer unchanged"}, nil
	}
	if !hasCurrent && len(data) == 0 {
		return DreamResult{Reason: "curated layer unchanged"}, nil
	}
	prov := Provenance{Source: SourceDreaming, Trust: Trusted}
	if err := s.authorize(ctx, WriteRequest{Op: OpDream, Path: CuratedFile, Content: data, Provenance: prov}); err != nil {
		return DreamResult{}, err
	}
	rec := Record{
		ID:        newRecordID(),
		Kind:      KindCurated,
		Path:      CuratedFile,
		Text:      string(data),
		CreatedAt: now,
		ValidFrom: now,
		Status:    StatusActive,
		Source:    prov,
		Revision:  nextCuratedRevision(l),
		Digest:    digestOf(string(data)),
		SessionID: SessionID(ctx),
	}
	if hasCurrent {
		rec.Supersedes = []string{current.ID}
		rec.DerivedFrom = []string{current.ID}
		l.events = append(l.events, ledgerEvent{Op: opStatus, At: now, ID: current.ID, Status: StatusSuperseded, ValidUntil: &now})
	}
	if err := s.appendRecord(l, rec); err != nil {
		return DreamResult{}, err
	}
	if err := s.rebuildCuratedView(l); err != nil {
		return DreamResult{}, err
	}
	return DreamResult{Changed: true}, nil
}
