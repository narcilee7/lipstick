package resource

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
)

// Definition layout on disk. Only these directories are read; anything else in
// the definition folder is ignored, so a definition can carry a README or a
// .git without being mistaken for resources.
//
//	<definition>/
//	  skills/<name>/SKILL.md      (plus optional sibling files)
//	  knowledge/**                (reference material)
//	  context/*.md                (persona / instructions)
const (
	SkillsDir    = "skills"
	KnowledgeDir = "knowledge"
	ContextDir   = "context"
	SkillFile    = "SKILL.md"
)

// Load reads a definition directory into a snapshot.
//
// A missing directory is not an error: most definitions have one or two kinds.
// A present-but-broken one is: a skill directory without SKILL.md is a typo, and
// silently ignoring it would make the agent quietly dumber.
func Load(dir string) (Snapshot, error) {
	info, err := os.Stat(dir)
	if err != nil {
		return Snapshot{}, fmt.Errorf("resource: definition %q: %w", dir, err)
	}
	if !info.IsDir() {
		return Snapshot{}, fmt.Errorf("resource: definition %q is not a directory", dir)
	}

	var out []Resource
	skills, err := loadSkills(filepath.Join(dir, SkillsDir))
	if err != nil {
		return Snapshot{}, err
	}
	out = append(out, skills...)

	knowledge, err := loadFiles(KindKnowledge, filepath.Join(dir, KnowledgeDir))
	if err != nil {
		return Snapshot{}, err
	}
	out = append(out, knowledge...)

	contexts, err := loadFiles(KindContext, filepath.Join(dir, ContextDir))
	if err != nil {
		return Snapshot{}, err
	}
	out = append(out, contexts...)

	return Of(filepath.Base(filepath.Clean(dir)), out), nil
}

// loadSkills reads skills/<name>/SKILL.md and digests the whole directory,
// because a skill's sibling files are part of it (scripts, templates, data).
func loadSkills(root string) ([]Resource, error) {
	entries, err := os.ReadDir(root)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("resource: skills: %w", err)
	}

	var out []Resource
	for _, e := range entries {
		if !e.IsDir() {
			// A stray file in skills/ is a mistake worth reporting: skills
			// are directories by the canonical format.
			return nil, fmt.Errorf("resource: skills/%s is not a directory", e.Name())
		}
		dir := filepath.Join(root, e.Name())
		if _, err := os.Stat(filepath.Join(dir, SkillFile)); err != nil {
			return nil, fmt.Errorf("resource: skill %q has no %s", e.Name(), SkillFile)
		}
		digest, err := digestTree(dir)
		if err != nil {
			return nil, err
		}
		out = append(out, Resource{
			Kind:   KindSkill,
			Name:   e.Name(),
			Path:   filepath.ToSlash(filepath.Join(SkillsDir, e.Name())),
			Digest: digest,
		})
	}
	return out, nil
}

// loadFiles reads one file per resource under root (non-recursive names keep
// the mapping obvious; nested material is still readable by the agent because
// the whole tree is materialized).
func loadFiles(kind Kind, root string) ([]Resource, error) {
	if _, err := os.Stat(root); os.IsNotExist(err) {
		return nil, nil
	}
	var out []Resource
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		out = append(out, Resource{
			Kind:    kind,
			Name:    filepath.ToSlash(rel),
			Path:    filepath.ToSlash(filepath.Join(string(kind), rel)),
			Content: data,
			Digest:  DigestOf(data),
		})
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("resource: %s: %w", kind, err)
	}
	return out, nil
}

// digestTree hashes a directory deterministically: sorted relative paths and
// file contents. Two checkouts of the same skill must produce the same digest,
// so git metadata, mtimes and filesystem order must not participate.
func digestTree(root string) (string, error) {
	var paths []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, rerr := filepath.Rel(root, path)
		if rerr != nil {
			return rerr
		}
		paths = append(paths, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		return "", fmt.Errorf("resource: walk %s: %w", root, err)
	}
	sort.Strings(paths)

	h := sha256.New()
	for _, rel := range paths {
		data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			return "", err
		}
		fmt.Fprintf(h, "%d:%s|%s\n", len(rel), rel, DigestOf(data))
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil)), nil
}

// ReadDir returns the files of a resource path (used by the binder to materialize
// skill directories without re-reading the definition).
func ReadDir(dir string) ([]File, error) {
	var out []File
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		out = append(out, File{RelPath: filepath.ToSlash(rel), Content: data})
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool { return out[i].RelPath < out[j].RelPath })
	return out, nil
}

// File is one file a binder will write. It lives here so resource readers and
// binders agree on the shape without importing each other's packages.
type File struct {
	RelPath string
	Content []byte
	// Mode defaults to 0644 when zero.
	Mode os.FileMode
}
