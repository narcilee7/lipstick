package memory

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Materialize copies the durable memory scope into a session workspace. This
// is the whole binding mechanism: after this call, the harness sees ordinary
// files and uses its own read/write/edit tools. No memory protocol exists.
//
// A missing curated file is created empty so the agent always has a place to
// curate; the daily directory is created even when it has no logs yet.
func (s *Store) Materialize(ctx context.Context, workspace string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	dst, err := workspaceRoot(workspace, true)
	if err != nil {
		return err
	}
	l, err := s.loadLedger()
	if err != nil {
		return err
	}
	if len(l.records) > 0 {
		if matErr := s.materializeLedger(ctx, dst, l); matErr != nil {
			return matErr
		}
		return mkdirAllSafe(dst, DailyDir)
	}

	docs, err := s.documents(false)
	if err != nil {
		return err
	}
	hasCurated := false
	for _, d := range docs {
		if d.path == CuratedFile {
			hasCurated = true
			break
		}
	}
	if !hasCurated {
		docs = append(docs, document{path: CuratedFile})
	}
	for _, d := range docs {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := atomicWrite(dst, d.path, d.content); err != nil {
			return fmt.Errorf("memory: materialize %s: %w", d.path, err)
		}
	}
	if err := mkdirAllSafe(dst, DailyDir); err != nil {
		return fmt.Errorf("memory: materialize daily dir: %w", err)
	}
	return nil
}

func (s *Store) materializeLedger(ctx context.Context, dst string, l *ledger) error {
	curated := []byte{}
	if r, ok := latestCurated(l, time.Time{}, false); ok {
		curated = []byte(r.Text)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := atomicWrite(dst, CuratedFile, curated); err != nil {
		return fmt.Errorf("memory: materialize %s: %w", CuratedFile, err)
	}
	paths := make(map[string]struct{})
	for _, r := range l.records {
		if r.Kind == KindDaily && strings.HasPrefix(r.Path, DailyDir+"/") {
			paths[r.Path] = struct{}{}
		}
	}
	ordered := make([]string, 0, len(paths))
	for p := range paths {
		ordered = append(ordered, p)
	}
	sort.Strings(ordered)
	for _, rel := range ordered {
		if err := ctx.Err(); err != nil {
			return err
		}
		data, err := buildDailyView(l, rel)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, filepath.FromSlash(rel))
		if len(data) == 0 {
			if err := os.Remove(target); err != nil && !os.IsNotExist(err) {
				return fmt.Errorf("memory: remove stale %s: %w", rel, err)
			}
			continue
		}
		if err := atomicWrite(dst, rel, data); err != nil {
			return fmt.Errorf("memory: materialize %s: %w", rel, err)
		}
	}
	return nil
}

// CaptureResult reports what a session wrote back. Unchanged files are listed
// separately so a host can log a meaningful audit trail instead of "sync ran".
type CaptureResult struct {
	Written   []string
	Unchanged []string
}

// Capture copies workspace memory files back into the durable store. It is the
// governance point for native file writes: content the agent edited is
// authorized before it becomes durable. Only MEMORY.md and dated daily logs are
// captured; quarantine is host-written and never promoted by this path.
func (s *Store) Capture(ctx context.Context, workspace string) (CaptureResult, error) {
	if err := ctx.Err(); err != nil {
		return CaptureResult{}, err
	}
	if err := s.checkIncognito(ctx); err != nil {
		return CaptureResult{}, err
	}
	src, err := workspaceRoot(workspace, false)
	if err != nil {
		return CaptureResult{}, err
	}
	docs, err := workspaceDocuments(src)
	if err != nil {
		return CaptureResult{}, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	l, err := s.loadLedger()
	if err != nil {
		return CaptureResult{}, err
	}
	now := time.Now()
	prov := Provenance{Source: SourceAgent, Ref: "workspace", Trust: Trusted}
	states := make(map[string]bool) // true = written, false = unchanged
	changed := false
	var indexRecs []Record

	for _, d := range docs {
		if err := ctx.Err(); err != nil {
			return CaptureResult{}, err
		}
		switch d.path {
		case CuratedFile:
			content := normalizeDocument(d.content)
			if newest, ok := newestCurated(l); ok && (newest.Status == StatusForgotten || newest.Status == StatusWithheld) {
				// A stale workspace copy must not resurrect content the
				// user explicitly forgot or withheld.
				states[d.path] = false
				continue
			}
			current, hasCurrent := latestCurated(l, time.Time{}, false)
			if hasCurrent && bytes.Equal([]byte(current.Text), content) {
				states[d.path] = false
				continue
			}
			if !hasCurrent && len(content) == 0 {
				states[d.path] = false
				continue
			}
			if err := s.authorize(ctx, WriteRequest{Op: OpSync, Path: d.path, Content: content, Provenance: prov}); err != nil {
				return CaptureResult{}, err
			}
			rec := Record{
				ID:        newRecordID(),
				Kind:      KindCurated,
				Path:      CuratedFile,
				Text:      string(content),
				CreatedAt: now,
				ValidFrom: now,
				Status:    StatusActive,
				Source:    prov,
				Revision:  nextCuratedRevision(l),
				Digest:    digestOf(string(content)),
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
			states[d.path] = true
			changed = true
		default:
			entries := parseDailyEntries(d.content)
			if len(entries) == 0 {
				raw := strings.TrimSpace(string(d.content))
				if raw == "" {
					states[d.path] = false
					continue
				}
				entries = []parsedEntry{{Text: raw}}
			}
			pathChanged := false
			for _, ent := range entries {
				text := strings.TrimRight(ent.Text, "\n")
				if strings.TrimSpace(text) == "" {
					continue
				}
				var existing *Record
				if ent.ID != "" {
					if r, ok := l.records[ent.ID]; ok && r.Path == d.path {
						existing = &r
					}
				}
				if existing != nil {
					switch existing.Status {
					case StatusForgotten, StatusWithheld:
						// Control wins over a stale workspace copy.
						continue
					}
				}
				if existing != nil && existing.Text == text {
					continue
				}
				if existing == nil && textExists(l, d.path, text) {
					continue
				}
				if err := s.authorize(ctx, WriteRequest{Op: OpSync, Path: d.path, Content: []byte(text), Provenance: prov}); err != nil {
					return CaptureResult{}, err
				}
				validFrom := now
				if existing == nil {
					if t := dailyPathTime(d.path); !t.IsZero() {
						validFrom = t
					}
				}
				rec := Record{
					ID:        newRecordID(),
					Kind:      KindDaily,
					Path:      d.path,
					Text:      text,
					CreatedAt: now,
					ValidFrom: validFrom,
					Status:    StatusActive,
					Source:    prov,
					Revision:  1,
					Digest:    digestOf(text),
					SessionID: SessionID(ctx),
				}
				if existing != nil {
					rec.Supersedes = []string{existing.ID}
					rec.DerivedFrom = []string{existing.ID}
					rec.Revision = existing.Revision + 1
				}
				l.events = append(l.events, ledgerEvent{Op: opPut, At: now, Record: &rec})
				if existing != nil {
					l.events = append(l.events, ledgerEvent{Op: opStatus, At: now, ID: existing.ID, Status: StatusSuperseded, ValidUntil: &now})
				}
				l.fold()
				indexRecs = append(indexRecs, rec)
				pathChanged = true
				changed = true
			}
			if pathChanged {
				states[d.path] = true
			} else if _, ok := states[d.path]; !ok {
				states[d.path] = false
			}
		}
	}

	if changed {
		if err := validateLedgerViews(l); err != nil {
			return CaptureResult{}, err
		}
		if err := s.saveLedger(l); err != nil {
			return CaptureResult{}, err
		}
		if err := s.rebuildViews(l); err != nil {
			return CaptureResult{}, err
		}
		if err := s.indexRecords(ctx, indexRecs); err != nil {
			return CaptureResult{}, err
		}
	}

	var result CaptureResult
	for _, d := range docs {
		if states[d.path] {
			result.Written = append(result.Written, d.path)
		} else {
			result.Unchanged = append(result.Unchanged, d.path)
		}
	}
	return result, nil
}

func textExists(l *ledger, rel, text string) bool {
	for _, r := range l.records {
		if r.Kind == KindDaily && r.Path == rel && r.Text == text {
			return true
		}
	}
	return false
}

func workspaceRoot(workspace string, create bool) (string, error) {
	if workspace == "" {
		return "", errors.New("memory: workspace is required")
	}
	abs, err := filepath.Abs(workspace)
	if err != nil {
		return "", fmt.Errorf("memory: resolve workspace: %w", err)
	}
	if create {
		if mkErr := os.MkdirAll(abs, DirMode); mkErr != nil {
			return "", fmt.Errorf("memory: create workspace: %w", mkErr)
		}
	}
	info, err := os.Lstat(abs)
	if err != nil {
		if os.IsNotExist(err) {
			return "", fmt.Errorf("%w: workspace %s", ErrNotFound, workspace)
		}
		return "", fmt.Errorf("memory: stat workspace: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return "", fmt.Errorf("%w: workspace is not a directory", ErrInvalidPath)
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", fmt.Errorf("memory: resolve workspace: %w", err)
	}
	return resolved, nil
}

func workspaceDocuments(src string) ([]document, error) {
	var out []document
	if data, err := readFileIn(src, CuratedFile); err == nil {
		out = append(out, document{path: CuratedFile, content: data})
	} else if !errors.Is(err, ErrNotFound) {
		return nil, err
	}

	dailyDir := filepath.Join(src, DailyDir)
	info, err := os.Lstat(dailyDir)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return out, nil
	case err != nil:
		return nil, fmt.Errorf("memory: stat workspace daily: %w", err)
	case info.Mode()&os.ModeSymlink != 0 || !info.IsDir():
		return nil, fmt.Errorf("%w: workspace daily is not a directory", ErrInvalidPath)
	}
	daily, err := listDated(src, DailyDir)
	if err != nil {
		return nil, err
	}
	return append(out, daily...), nil
}
