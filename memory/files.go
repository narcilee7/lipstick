package memory

import (
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// cleanMemoryPath validates a logical path and returns it in canonical
// slash-separated form. Only the curated document and dated logs are addressable;
// this is what keeps a model-supplied path from reaching the rest of the disk.
func cleanMemoryPath(rel string) (string, error) {
	rel = strings.TrimSpace(rel)
	if rel == "" || strings.ContainsRune(rel, '\\') {
		return "", fmt.Errorf("%w: %q", ErrInvalidPath, rel)
	}
	clean := path.Clean(rel)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") || strings.HasPrefix(clean, "/") {
		return "", fmt.Errorf("%w: %q", ErrInvalidPath, rel)
	}
	if clean == CuratedFile {
		return clean, nil
	}
	for _, dir := range []string{DailyDir, QuarantineDir} {
		if !strings.HasPrefix(clean, dir+"/") {
			continue
		}
		name := strings.TrimPrefix(clean, dir+"/")
		if !strings.Contains(name, "/") {
			if _, ok := parseDatedFile(name); ok {
				return clean, nil
			}
		}
	}
	return "", fmt.Errorf("%w: %q", ErrInvalidPath, rel)
}

// readFileIn reads a validated logical file under root, rejecting symlinks and
// non-regular files. Every path component is checked, not just the leaf: an
// intermediate symlink is enough to redirect a read outside the scope.
func readFileIn(root, rel string) ([]byte, error) {
	info, p, err := lstatSafe(root, rel)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: %s is not a regular file", ErrInvalidPath, rel)
	}
	if info.Size() > MaxFileBytes {
		return nil, fmt.Errorf("%w: %s", ErrTooLarge, rel)
	}
	data, err := os.ReadFile(p)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("memory: read %s: %w", rel, err)
	}
	return data, nil
}

// lstatSafe walks rel from root one component at a time and refuses symlinks.
func lstatSafe(root, rel string) (os.FileInfo, string, error) {
	parts := strings.Split(rel, "/")
	cur := root
	var info os.FileInfo
	for i, part := range parts {
		if part == "" || part == "." || part == ".." {
			return nil, "", fmt.Errorf("%w: %q", ErrInvalidPath, rel)
		}
		cur = filepath.Join(cur, part)
		var err error
		info, err = os.Lstat(cur)
		if err != nil {
			if os.IsNotExist(err) {
				return nil, cur, ErrNotFound
			}
			return nil, cur, fmt.Errorf("memory: stat %s: %w", rel, err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return nil, cur, fmt.Errorf("%w: %s contains a symlink", ErrInvalidPath, rel)
		}
		if i < len(parts)-1 && !info.IsDir() {
			return nil, cur, fmt.Errorf("%w: %s is not a directory", ErrInvalidPath, rel)
		}
	}
	return info, cur, nil
}

// atomicWrite writes data to root/rel through a temporary file and rename. The
// rename replaces a symlink rather than following it, and the temporary file is
// created 0600 in a directory this package created 0700.
func atomicWrite(root, rel string, data []byte) error {
	dirRel := path.Dir(rel)
	if dirRel == "." {
		dirRel = ""
	}
	if err := mkdirAllSafe(root, dirRel); err != nil {
		return err
	}
	dir := filepath.Join(root, filepath.FromSlash(dirRel))
	f, err := os.CreateTemp(dir, ".memory-*")
	if err != nil {
		return fmt.Errorf("memory: create temp: %w", err)
	}
	tmp := f.Name()
	// Best effort: if anything below fails, the temp file must not linger.
	defer func() { _ = os.Remove(tmp) }()

	if err := f.Chmod(FileMode); err != nil {
		_ = f.Close()
		return fmt.Errorf("memory: chmod temp: %w", err)
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return fmt.Errorf("memory: write temp: %w", err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return fmt.Errorf("memory: sync temp: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("memory: close temp: %w", err)
	}
	if err := os.Rename(tmp, filepath.Join(root, filepath.FromSlash(rel))); err != nil {
		return fmt.Errorf("memory: rename: %w", err)
	}
	return nil
}

// mkdirAllSafe creates rel under root one component at a time, refusing to
// traverse a symlink. os.MkdirAll would happily follow one, which is how a
// workspace can redirect memory writes outside the sandbox.
func mkdirAllSafe(root, rel string) error {
	if rel == "" || rel == "." {
		return nil
	}
	cur := root
	for _, part := range strings.Split(rel, "/") {
		if part == "" || part == "." || part == ".." {
			return fmt.Errorf("%w: %q", ErrInvalidPath, rel)
		}
		cur = filepath.Join(cur, part)
		info, err := os.Lstat(cur)
		switch {
		case errors.Is(err, os.ErrNotExist):
			if mkErr := os.Mkdir(cur, DirMode); mkErr != nil && !errors.Is(mkErr, os.ErrExist) {
				return fmt.Errorf("memory: create dir %s: %w", cur, mkErr)
			}
			// Re-stat after mkdir: another writer may have won the race
			// with a symlink, which must not be followed or chmod'ed.
			info, err = os.Lstat(cur)
			if err != nil {
				return fmt.Errorf("memory: stat dir %s: %w", cur, err)
			}
			if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
				return fmt.Errorf("%w: %s is not a directory", ErrInvalidPath, cur)
			}
		case err != nil:
			return fmt.Errorf("memory: stat dir %s: %w", cur, err)
		default:
			if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
				return fmt.Errorf("%w: %s is not a directory", ErrInvalidPath, cur)
			}
		}
		if err := os.Chmod(cur, DirMode); err != nil {
			return fmt.Errorf("memory: secure dir %s: %w", cur, err)
		}
	}
	return nil
}
