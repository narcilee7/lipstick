package state

import (
	"archive/tar"
	"compress/gzip"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// Export writes the state directory as a gzipped tar. The archive is the
// migration path to another machine: the database, credentials and memory
// travel together. Callers treat the bytes as secret.
func Export(dir string, w io.Writer) error {
	root, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	gz := gzip.NewWriter(w)
	tw := tar.NewWriter(gz)
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if p == root {
			return nil
		}
		rel, relErr := filepath.Rel(root, p)
		if relErr != nil {
			return relErr
		}
		rel = filepath.ToSlash(rel)
		if !cleanRelative(rel) {
			return fmt.Errorf("state: refusing to export %s", rel)
		}
		info, infoErr := d.Info()
		if infoErr != nil {
			return infoErr
		}
		hdr, headerErr := tar.FileInfoHeader(info, "")
		if headerErr != nil {
			return headerErr
		}
		hdr.Name = rel
		if writeErr := tw.WriteHeader(hdr); writeErr != nil {
			return writeErr
		}
		if d.IsDir() || !info.Mode().IsRegular() {
			return nil
		}
		f, openErr := os.Open(p)
		if openErr != nil {
			return openErr
		}
		_, copyErr := io.Copy(tw, f)
		closeErr := f.Close()
		if copyErr != nil {
			return copyErr
		}
		return closeErr
	})
	if err != nil {
		_ = tw.Close()
		_ = gz.Close()
		return err
	}
	if err := tw.Close(); err != nil {
		_ = gz.Close()
		return err
	}
	return gz.Close()
}

// Import extracts an archive produced by Export into dir. Paths that escape
// the directory are refused.
func Import(dir string, r io.Reader) error {
	root, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	if mkdirErr := os.MkdirAll(root, 0o700); mkdirErr != nil {
		return mkdirErr
	}
	gz, err := gzip.NewReader(r)
	if err != nil {
		return fmt.Errorf("state: import: %w", err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		name := path.Clean(hdr.Name)
		if !cleanRelative(name) {
			return fmt.Errorf("state: refusing to import %s", hdr.Name)
		}
		target := filepath.Join(root, filepath.FromSlash(name))
		if target != root && !strings.HasPrefix(target, root+string(os.PathSeparator)) {
			return fmt.Errorf("state: refusing to import %s", hdr.Name)
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o700); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
				return err
			}
			f, err := os.OpenFile(target, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
			if err != nil {
				return err
			}
			_, copyErr := io.Copy(f, tr)
			closeErr := f.Close()
			if copyErr != nil {
				return copyErr
			}
			if closeErr != nil {
				return closeErr
			}
		default:
			return fmt.Errorf("state: refusing to import %s", hdr.Name)
		}
	}
}

func cleanRelative(name string) bool {
	if name == "" || name == "." || path.IsAbs(name) {
		return false
	}
	return !strings.HasPrefix(name, "../") && name != ".." && !strings.Contains(name, "/../")
}
