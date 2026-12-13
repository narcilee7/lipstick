// Package credential is the secret store seam: definitions reference secrets by
// name, values live outside the definition and outside the digest.
//
// ADR-0028: the reference (${secret:name}) participates in identity; the value
// does not. Rotating a token must not create a "different agent", and the
// definition file must be safe to commit.
package credential

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

// Errors the store reports.
var (
	ErrNotFound = errors.New("credential: not found")
	ErrEmpty    = errors.New("credential: name must not be empty")
)

// Store is the secret lookup port. Values are plain strings; callers expand
// references before they reach a harness or channel.
type Store interface {
	Get(ctx context.Context, name string) (string, error)
	Set(ctx context.Context, name, value string) error
	Delete(ctx context.Context, name string) error
	Names(ctx context.Context) ([]string, error)
}

// FileStore is a local JSON store with 0600 permissions. It is the default
// backend until an OS keyring adapter is wired; the port is what matters.
type FileStore struct {
	path string
	mu   sync.Mutex
}

// OpenFile opens (or creates) a credential store at path. The directory is
// created 0700 and the file 0600: a world-readable secret file is a bug, not a
// configuration.
func OpenFile(path string) (*FileStore, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("credential: path is required")
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("credential: create dir: %w", err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return nil, fmt.Errorf("credential: secure dir: %w", err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("credential: open store: %w", err)
	}
	_ = f.Close()
	if err := os.Chmod(path, 0o600); err != nil {
		return nil, fmt.Errorf("credential: secure store: %w", err)
	}
	return &FileStore{path: path}, nil
}

func (s *FileStore) load() (map[string]string, error) {
	data, err := os.ReadFile(s.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return map[string]string{}, nil
		}
		return nil, fmt.Errorf("credential: read: %w", err)
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return map[string]string{}, nil
	}
	var vals map[string]string
	if err := json.Unmarshal(data, &vals); err != nil {
		return nil, fmt.Errorf("credential: parse: %w", err)
	}
	return vals, nil
}

func (s *FileStore) save(vals map[string]string) error {
	data, err := json.MarshalIndent(vals, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, append(data, '\n'), 0o600); err != nil {
		return fmt.Errorf("credential: write: %w", err)
	}
	// Rename is atomic; the temp file is created 0600 so there is no window
	// where the secret is readable by others.
	if err := os.Rename(tmp, s.path); err != nil {
		return fmt.Errorf("credential: commit: %w", err)
	}
	return nil
}

// Get implements Store.
func (s *FileStore) Get(_ context.Context, name string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	vals, err := s.load()
	if err != nil {
		return "", err
	}
	v, ok := vals[name]
	if !ok {
		return "", fmt.Errorf("%w: %s", ErrNotFound, name)
	}
	return v, nil
}

// Set implements Store.
func (s *FileStore) Set(_ context.Context, name, value string) error {
	if strings.TrimSpace(name) == "" {
		return ErrEmpty
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	vals, err := s.load()
	if err != nil {
		return err
	}
	vals[name] = value
	return s.save(vals)
}

// Delete implements Store.
func (s *FileStore) Delete(_ context.Context, name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	vals, err := s.load()
	if err != nil {
		return err
	}
	if _, ok := vals[name]; !ok {
		return fmt.Errorf("%w: %s", ErrNotFound, name)
	}
	delete(vals, name)
	return s.save(vals)
}

// Names implements Store. Values are never returned: listing is for humans
// checking what exists, not a way to exfiltrate secrets.
func (s *FileStore) Names(_ context.Context) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	vals, err := s.load()
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(vals))
	for name := range vals {
		out = append(out, name)
	}
	sort.Strings(out)
	return out, nil
}

// Resolve expands ${secret:name} references in a value. An unknown secret is an
// error: silently passing the literal "${secret:x}" to a harness would leak the
// reference into logs and fail in a confusing place.
func Resolve(ctx context.Context, value string, store Store) (string, error) {
	const prefix = "${secret:"
	var out strings.Builder
	rest := value
	for {
		start := strings.Index(rest, prefix)
		if start < 0 {
			out.WriteString(rest)
			return out.String(), nil
		}
		end := strings.Index(rest[start:], "}")
		if end < 0 {
			return "", fmt.Errorf("credential: unterminated secret reference in %q", value)
		}
		name := strings.TrimSpace(rest[start+len(prefix) : start+end])
		if name == "" {
			return "", errors.New("credential: empty secret reference")
		}
		secret, err := store.Get(ctx, name)
		if err != nil {
			return "", err
		}
		out.WriteString(rest[:start])
		out.WriteString(secret)
		rest = rest[start+end+1:]
	}
}

// ResolveMap expands every value of an environment map. A nil map is nil: an
// agent without env does not need a store.
func ResolveMap(ctx context.Context, env map[string]string, store Store) (map[string]string, error) {
	if len(env) == 0 {
		return env, nil
	}
	out := make(map[string]string, len(env))
	for k, v := range env {
		if !strings.Contains(v, "${secret:") {
			out[k] = v
			continue
		}
		if store == nil {
			return nil, fmt.Errorf("credential: %s references a secret but no store is configured", k)
		}
		resolved, err := Resolve(ctx, v, store)
		if err != nil {
			return nil, fmt.Errorf("credential: %s: %w", k, err)
		}
		out[k] = resolved
	}
	return out, nil
}

var _ Store = (*FileStore)(nil)

// Resolved is one value that came out of the credential store, with the name it
// came from. Redaction needs both: the value to remove, and the name to keep, so
// a log line says which secret leaked without saying what it was.
type Resolved struct {
	Name  string
	Value string
}

// ResolveTracked resolves a map like ResolveMap and additionally reports every
// value that came from a ${secret:name} reference.
//
// It exists so the caller does not have to re-parse the references to learn what
// to redact: this function already knows exactly which substrings were secrets
// and which were ordinary configuration.
func ResolveTracked(ctx context.Context, env map[string]string, store Store) (map[string]string, []Resolved, error) {
	if len(env) == 0 {
		return env, nil, nil
	}
	out := make(map[string]string, len(env))
	var secrets []Resolved
	for k, v := range env {
		if !strings.Contains(v, "${secret:") {
			out[k] = v
			continue
		}
		if store == nil {
			return nil, nil, fmt.Errorf("credential: %s references a secret but no store is configured", k)
		}
		resolved, err := Resolve(ctx, v, store)
		if err != nil {
			return nil, nil, fmt.Errorf("credential: %s: %w", k, err)
		}
		out[k] = resolved
		for _, name := range secretNames(v) {
			// The resolved value is registered whole: for a header like
			// "Authorization: Bearer ${secret:x}" the whole string is what
			// appears in a log line, so redacting it leaves the scheme word and
			// the name behind.
			value, err := store.Get(ctx, name)
			if err != nil {
				continue
			}
			secrets = append(secrets, Resolved{Name: name, Value: value})
		}
	}
	return out, secrets, nil
}

// secretNames lists the ${secret:name} references in a value.
func secretNames(value string) []string {
	const prefix = "${secret:"
	var out []string
	rest := value
	for {
		start := strings.Index(rest, prefix)
		if start < 0 {
			return out
		}
		rest = rest[start+len(prefix):]
		end := strings.IndexByte(rest, '}')
		if end < 0 {
			return out
		}
		if name := strings.TrimSpace(rest[:end]); name != "" {
			out = append(out, name)
		}
		rest = rest[end+1:]
	}
}
