package memory

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/lipstick-dev/lipstick/memory/vector"
)

// SemanticSearchEnabled reports whether an embedder and index are configured.
func (s *Store) SemanticSearchEnabled() bool { return s.embedder != nil && s.vecIndex != nil }

// ReindexSemantic rebuilds the optional vector index from the ledger. It is the
// repair path after an embedder change, a crash during indexing, or a legacy
// import. Quarantine records are indexed like any other record; search filters
// them by path, so an explicit quarantine search can still find them.
func (s *Store) ReindexSemantic(ctx context.Context) error {
	if s.vecIndex == nil {
		return errors.New("memory: semantic index is not configured")
	}
	l, err := s.loadLedger()
	if err != nil {
		return err
	}
	if err := s.vecIndex.Clear(ctx); err != nil {
		return fmt.Errorf("memory: clear semantic index: %w", err)
	}
	for _, r := range l.records {
		if r.Status == StatusForgotten || strings.TrimSpace(r.Text) == "" {
			continue
		}
		if err := s.indexRecord(ctx, r); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) indexRecords(ctx context.Context, records []Record) error {
	if !s.SemanticSearchEnabled() {
		return nil
	}
	for _, r := range records {
		if err := s.indexRecord(ctx, r); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) indexRecord(ctx context.Context, r Record) error {
	if !s.SemanticSearchEnabled() || strings.TrimSpace(r.Text) == "" {
		return nil
	}
	vec, err := s.embedder.Embed(ctx, r.Text)
	if err != nil {
		return fmt.Errorf("memory: embed %s: %w", r.ID, err)
	}
	if err := s.vecIndex.Upsert(ctx, r.ID, vec); err != nil {
		return fmt.Errorf("memory: index %s: %w", r.ID, err)
	}
	return nil
}

func (s *Store) deleteIndexed(ctx context.Context, ids []string) error {
	if s.vecIndex == nil {
		return nil
	}
	for _, id := range ids {
		if err := s.vecIndex.Delete(ctx, id); err != nil {
			return fmt.Errorf("memory: remove %s from semantic index: %w", id, err)
		}
	}
	return nil
}

func (s *Store) semanticSearch(ctx context.Context, query string, opts SearchOptions, limit int) ([]Hit, error) {
	if !s.SemanticSearchEnabled() {
		return nil, errors.New("memory: semantic search is not configured")
	}
	vec, err := s.embedder.Embed(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("memory: embed query: %w", err)
	}
	matches, err := s.vecIndex.Search(ctx, vec, limit*4)
	if err != nil {
		return nil, fmt.Errorf("memory: semantic search: %w", err)
	}
	l, err := s.loadLedger()
	if err != nil {
		return nil, err
	}
	hits := make([]Hit, 0, len(matches))
	for _, m := range matches {
		if m.Score <= 0 {
			continue
		}
		r, ok := l.records[m.ID]
		if !ok || !recordVisible(r, opts.At, opts.IncludeSuperseded) {
			continue
		}
		if !opts.IncludeQuarantine && IsQuarantine(r.Path) {
			continue
		}
		hits = append(hits, Hit{
			Path: r.Path,
			Line: 1,
			Text: truncateAtBoundary(strings.TrimSpace(r.Text), 400),
			Rank: m.Score,
		})
	}
	return sortHits(hits, limit), nil
}

var _ vector.Index = (*vector.FlatIndex)(nil)
