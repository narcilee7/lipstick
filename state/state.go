// Package state resolves where lipstick keeps durable things: the state
// directory, per-agent workspace names, and the session database.
//
// It is shared by commands and by the run pipeline so "where does this live"
// has exactly one answer. Before this package, the CLI encoded the same rules
// in three places and the pipeline had to import the command layer to find
// them.
package state

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/lipstick-dev/lipstick/storage/sqlite"
)

// Dir resolves the state directory: the flag, then $LIPSTICK_STATE, then
// ~/.lipstick. It creates the directory with 0700 because it holds session
// logs, credentials-adjacent metadata and memory.
func Dir(flag string) (string, error) {
	dir := flag
	if dir == "" {
		if env := os.Getenv("LIPSTICK_STATE"); env != "" {
			dir = env
		} else {
			home, err := os.UserHomeDir()
			if err != nil {
				return "", fmt.Errorf("resolve state dir: %w", err)
			}
			dir = filepath.Join(home, ".lipstick")
		}
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("state dir: %w", err)
	}
	return dir, nil
}

// DBPath is the session database inside a state directory.
func DBPath(dir string) string { return filepath.Join(dir, "lipstick.db") }

// CredentialsPath is where the local credential store lives.
func CredentialsPath(dir string) string { return filepath.Join(dir, "credentials.json") }

// Open opens the session database inside the resolved state directory.
// Callers own closing it.
func Open(flag string) (*sqlite.DB, error) {
	dir, err := Dir(flag)
	if err != nil {
		return nil, err
	}
	return sqlite.Open(DBPath(dir))
}

// Sanitize turns an agent name into a single path segment. Workspace names
// come from user-defined definitions, so they must not be able to traverse.
func Sanitize(s string) string {
	out := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			return r
		default:
			return '-'
		}
	}, s)
	if out == "" || out == "." || out == ".." {
		return "agent"
	}
	return out
}
