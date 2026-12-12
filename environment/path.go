package environment

import (
	"fmt"
	"path/filepath"
	"strings"
)

// ResolvePath resolves rel against root and rejects lexical escapes outside
// root. Drivers use it for FileAccess; OS-level symlink confinement belongs
// to the sandbox enforcement layer.
func ResolvePath(root, rel string) (string, error) {
	if root == "" {
		return "", fmt.Errorf("%w: empty root", ErrPathEscape)
	}
	base, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	target := base
	if rel != "" && rel != "." {
		if filepath.IsAbs(rel) {
			target = filepath.Clean(rel)
		} else {
			target = filepath.Clean(filepath.Join(base, rel))
		}
	}
	if !WithinPath(base, target) {
		return "", fmt.Errorf("%w: %s outside %s", ErrPathEscape, rel, base)
	}
	return target, nil
}

// WithinPath reports whether path is base or a descendant of base.
func WithinPath(base, path string) bool {
	rel, err := filepath.Rel(base, path)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}
