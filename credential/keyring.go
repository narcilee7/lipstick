package credential

// OS keyring backend. The file store is the portable default, but the port was
// designed for this: on macOS Keychain, Linux Secret Service/keyctl, Windows
// Credential Manager, secrets belong in the platform store rather than a JSON
// file next to the sessions.
//
// Selected with LIPSTICK_CREDENTIAL_BACKEND=keyring.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/99designs/keyring"
)

// KeyringStore is a Store over an OS credential backend.
type KeyringStore struct {
	ring keyring.Keyring
}

// NewKeyringStore wraps an already-opened keyring. It exists so embedders and
// tests can inject a backend (keyring.NewArrayKeyring in tests).
func NewKeyringStore(ring keyring.Keyring) *KeyringStore { return &KeyringStore{ring: ring} }

// OpenKeyring opens the platform's default backend under service.
func OpenKeyring(service string) (*KeyringStore, error) {
	if strings.TrimSpace(service) == "" {
		service = "lipstick"
	}
	ring, err := keyring.Open(keyring.Config{ServiceName: service})
	if err != nil {
		return nil, fmt.Errorf("credential: open keyring: %w", err)
	}
	return &KeyringStore{ring: ring}, nil
}

// Get implements Store.
func (s *KeyringStore) Get(_ context.Context, name string) (string, error) {
	item, err := s.ring.Get(name)
	if err != nil {
		if errors.Is(err, keyring.ErrKeyNotFound) {
			return "", fmt.Errorf("%w: %s", ErrNotFound, name)
		}
		return "", fmt.Errorf("credential: keyring get %s: %w", name, err)
	}
	return string(item.Data), nil
}

// Set implements Store.
func (s *KeyringStore) Set(_ context.Context, name, value string) error {
	if strings.TrimSpace(name) == "" {
		return ErrEmpty
	}
	if err := s.ring.Set(keyring.Item{Key: name, Data: []byte(value)}); err != nil {
		return fmt.Errorf("credential: keyring set %s: %w", name, err)
	}
	return nil
}

// Delete implements Store.
func (s *KeyringStore) Delete(_ context.Context, name string) error {
	if err := s.ring.Remove(name); err != nil {
		if errors.Is(err, keyring.ErrKeyNotFound) {
			return fmt.Errorf("%w: %s", ErrNotFound, name)
		}
		return fmt.Errorf("credential: keyring delete %s: %w", name, err)
	}
	return nil
}

// Names implements Store. Values are never returned.
func (s *KeyringStore) Names(_ context.Context) ([]string, error) {
	keys, err := s.ring.Keys()
	if err != nil {
		return nil, fmt.Errorf("credential: keyring list: %w", err)
	}
	sort.Strings(keys)
	return keys, nil
}

// Open selects the backend: keyring when LIPSTICK_CREDENTIAL_BACKEND=keyring,
// otherwise the owner-only file store under stateDir.
func Open(stateDir string) (Store, error) {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("LIPSTICK_CREDENTIAL_BACKEND"))) {
	case "keyring":
		return OpenKeyring("lipstick")
	case "", "file":
		if strings.TrimSpace(stateDir) == "" {
			return nil, errors.New("credential: state dir is required for the file backend")
		}
		return OpenFile(filepath.Join(stateDir, "credentials.json"))
	default:
		return nil, fmt.Errorf("credential: unknown backend %q (want keyring or file)",
			os.Getenv("LIPSTICK_CREDENTIAL_BACKEND"))
	}
}

var _ Store = (*KeyringStore)(nil)
