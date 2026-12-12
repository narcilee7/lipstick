package memory

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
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
	src, err := workspaceRoot(workspace, false)
	if err != nil {
		return CaptureResult{}, err
	}
	docs, err := workspaceDocuments(src)
	if err != nil {
		return CaptureResult{}, err
	}

	var result CaptureResult
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, d := range docs {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		prov := Provenance{Source: SourceAgent, Ref: "workspace", Trust: Trusted}
		if err := s.authorize(ctx, WriteRequest{Op: OpSync, Path: d.path, Content: d.content, Provenance: prov}); err != nil {
			return result, err
		}
		existing, err := s.read(d.path)
		switch {
		case err == nil && bytes.Equal(existing, d.content):
			result.Unchanged = append(result.Unchanged, d.path)
			continue
		case err != nil && !errors.Is(err, ErrNotFound):
			return result, err
		}
		if err := atomicWrite(s.root, d.path, d.content); err != nil {
			return result, fmt.Errorf("memory: capture %s: %w", d.path, err)
		}
		result.Written = append(result.Written, d.path)
	}
	return result, nil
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
