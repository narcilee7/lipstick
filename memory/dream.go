package memory

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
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

// Fact is one atomic fact extracted by a consolidation pass. Facts are additive
// by default; Supersedes lets a dreamer retire earlier facts it knows are stale.
type Fact struct {
	Text       string
	Entities   []string
	ValidFrom  time.Time
	Source     Provenance
	Supersedes []string
}

// Consolidation is a Dreamer's proposal. A nil Curated means "leave the curated
// layer alone"; a non-nil empty slice means "clear the curated layer". Summary
// and Facts are optional structured layers; a dreamer may propose only those.
type Consolidation struct {
	Curated []byte
	Summary string
	Facts   []Fact
}

// Dreamer performs offline consolidation. Implementations run a cheap harness
// over DreamRequest and return a new curated document and/or structured facts.
// They must not write the store themselves; Store.Dream applies the Authorizer
// and persists atomically.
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

// DreamResult reports what changed in one consolidation pass.
type DreamResult struct {
	Changed bool
	Skipped bool
	Reason  string
	Curated bool
	Summary bool
	Facts   int
	// Notice is one line a person can be shown when this pass changed memory.
	// It is the dreamer's summary when a new one was written; empty means the
	// caller should use its own short default.
	Notice string
}

// Dream runs one consolidation pass: read curated + recent daily logs, let the
// Dreamer propose a new curated document and/or structured facts, then
// authorize and persist them.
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
	hasCurated := proposal.Curated != nil
	summaryText := strings.TrimSpace(proposal.Summary)
	hasStructured := summaryText != "" || len(proposal.Facts) > 0
	if !hasCurated && !hasStructured {
		return DreamResult{Reason: "dreamer made no proposal"}, nil
	}
	var curatedData []byte
	if hasCurated {
		curatedData = normalizeDocument(proposal.Curated)
		if len(curatedData) > MaxFileBytes {
			return DreamResult{}, fmt.Errorf("%w: %s", ErrTooLarge, CuratedFile)
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	l, err := s.loadLedger()
	if err != nil {
		return DreamResult{}, err
	}
	if hasCurated {
		if newest, ok := newestCurated(l); ok && (newest.Status == StatusForgotten || newest.Status == StatusWithheld) {
			// Structured facts may still be safe, but the curated layer is
			// under an explicit control decision. Do not resurrect it.
			hasCurated = false
			curatedData = nil
		}
	}

	derived := dailyRecordIDs(l, daily)
	result := DreamResult{}
	var indexRecs []Record
	if hasCurated {
		current, hasCurrent := latestCurated(l, time.Time{}, false)
		if hasCurrent && bytes.Equal([]byte(current.Text), curatedData) {
			// No curated change.
		} else if !hasCurrent && len(curatedData) == 0 {
			// No curated change.
		} else {
			prov := Provenance{Source: SourceDreaming, Trust: Trusted}
			if err := s.authorize(ctx, WriteRequest{Op: OpDream, Path: CuratedFile, Content: curatedData, Provenance: prov}); err != nil {
				return DreamResult{}, err
			}
			rec := Record{
				ID:        newRecordID(),
				Kind:      KindCurated,
				Path:      CuratedFile,
				Text:      string(curatedData),
				CreatedAt: now,
				ValidFrom: now,
				Status:    StatusActive,
				Source:    prov,
				Revision:  nextCuratedRevision(l),
				Digest:    digestOf(string(curatedData)),
				SessionID: SessionID(ctx),
			}
			if hasCurrent {
				rec.Supersedes = []string{current.ID}
				rec.DerivedFrom = []string{current.ID}
				l.events = append(l.events, ledgerEvent{Op: opStatus, At: now, ID: current.ID, Status: StatusSuperseded, ValidUntil: &now})
			}
			l.events = append(l.events, ledgerEvent{Op: opPut, At: now, Record: &rec})
			l.fold()
			indexRecs = append(indexRecs, rec)
			result.Curated = true
			result.Changed = true
		}
	}

	unitPath := dailyPath(now)
	summaryID := ""
	if summaryText != "" && !suppressedSummaryExists(l, unitPath, summaryText) {
		latest, hasLatest := latestForPathKind(l, unitPath, KindSummary, time.Time{}, false)
		if hasLatest && latest.Text == summaryText {
			summaryID = latest.ID
		} else {
			prov := Provenance{Source: SourceDreaming, Trust: Trusted}
			if err := s.authorize(ctx, WriteRequest{Op: OpDream, Path: unitPath, Content: []byte(summaryText), Provenance: prov}); err != nil {
				return DreamResult{}, err
			}
			rec := Record{
				ID:          newRecordID(),
				Kind:        KindSummary,
				Path:        unitPath,
				Text:        summaryText,
				CreatedAt:   now,
				ValidFrom:   now,
				DerivedFrom: derived,
				Status:      StatusActive,
				Source:      prov,
				Revision:    1,
				Digest:      digestOf(summaryText),
				SessionID:   SessionID(ctx),
			}
			if hasLatest {
				rec.Revision = latest.Revision + 1
				rec.Supersedes = []string{latest.ID}
				l.events = append(l.events, ledgerEvent{Op: opStatus, At: now, ID: latest.ID, Status: StatusSuperseded, ValidUntil: &now})
			}
			l.events = append(l.events, ledgerEvent{Op: opPut, At: now, Record: &rec})
			l.fold()
			indexRecs = append(indexRecs, rec)
			summaryID = rec.ID
			result.Summary = true
			result.Changed = true
			result.Notice = summaryText
		}
	}

	baseDerived := append([]string{}, derived...)
	if summaryID != "" {
		baseDerived = append(baseDerived, summaryID)
	}
	for _, f := range proposal.Facts {
		text := strings.TrimRight(strings.TrimSpace(f.Text), "\n")
		if text == "" {
			continue
		}
		entities := cleanEntities(f.Entities)
		if suppressedFactExists(l, unitPath, text, entities) {
			continue
		}
		if activeFactExists(l, unitPath, text, entities) {
			continue
		}
		prov := f.Source
		if prov.Source == "" {
			prov = Provenance{Source: SourceDreaming, Trust: Trusted}
		}
		prov = prov.normalize()
		validFrom := f.ValidFrom
		if validFrom.IsZero() {
			validFrom = now
		}
		if err := s.authorize(ctx, WriteRequest{Op: OpDream, Path: unitPath, Content: []byte(text), Provenance: prov}); err != nil {
			return DreamResult{}, err
		}
		rec := Record{
			ID:          newRecordID(),
			Kind:        KindFact,
			Path:        unitPath,
			Text:        text,
			CreatedAt:   now,
			ValidFrom:   validFrom,
			DerivedFrom: baseDerived,
			Status:      StatusActive,
			Source:      prov,
			Revision:    1,
			Digest:      digestOf(text),
			SessionID:   SessionID(ctx),
			Entities:    entities,
		}
		for _, id := range f.Supersedes {
			if _, ok := l.records[id]; !ok {
				continue
			}
			rec.Supersedes = append(rec.Supersedes, id)
			l.events = append(l.events, ledgerEvent{Op: opStatus, At: now, ID: id, Status: StatusSuperseded, ValidUntil: &now})
		}
		l.events = append(l.events, ledgerEvent{Op: opPut, At: now, Record: &rec})
		l.fold()
		indexRecs = append(indexRecs, rec)
		result.Facts++
		result.Changed = true
	}

	if !result.Changed {
		return DreamResult{Reason: "ledger unchanged"}, nil
	}
	if err := s.saveLedger(l); err != nil {
		return DreamResult{}, err
	}
	if result.Curated {
		if err := s.rebuildCuratedView(l); err != nil {
			return DreamResult{}, err
		}
	}
	if err := s.indexRecords(ctx, indexRecs); err != nil {
		return DreamResult{}, err
	}
	return result, nil
}

func dailyRecordIDs(l *ledger, docs []Document) []string {
	paths := make(map[string]struct{}, len(docs))
	for _, d := range docs {
		paths[d.Path] = struct{}{}
	}
	var out []string
	for _, r := range l.records {
		if r.Kind != KindDaily {
			continue
		}
		if _, ok := paths[r.Path]; ok {
			out = append(out, r.ID)
		}
	}
	return out
}

func activeFactExists(l *ledger, rel, text string, entities []string) bool {
	for _, r := range recordsForPathKind(l, rel, KindFact, time.Time{}, false) {
		if r.Text == text && slices.Equal(cleanEntities(r.Entities), entities) {
			return true
		}
	}
	return false
}

func suppressedSummaryExists(l *ledger, rel, text string) bool {
	digest := digestOf(text)
	for _, r := range l.records {
		if r.Kind != KindSummary || r.Path != rel || r.Digest != digest {
			continue
		}
		if r.Status == StatusForgotten || r.Status == StatusWithheld {
			return true
		}
	}
	return false
}

func suppressedFactExists(l *ledger, rel, text string, entities []string) bool {
	digest := digestOf(text)
	for _, r := range l.records {
		if r.Kind != KindFact || r.Path != rel || r.Digest != digest {
			continue
		}
		if !slices.Equal(cleanEntities(r.Entities), entities) {
			continue
		}
		if r.Status == StatusForgotten || r.Status == StatusWithheld {
			return true
		}
	}
	return false
}
