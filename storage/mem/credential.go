package mem

import (
	"context"
	"sync"

	"github.com/lipstick-dev/lipstick/storage"
)

var _ storage.CredentialStore = (*CredentialStore)(nil)

type CredentialStore struct {
	mu     sync.Mutex
	values map[string]map[string]string
}

func NewCredentialStore() *CredentialStore {
	return &CredentialStore{values: make(map[string]map[string]string)}
}

func (s *CredentialStore) Get(_ context.Context, scope, name string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.values[scope] == nil {
		return "", errNotFound
	}
	v, ok := s.values[scope][name]
	if !ok {
		return "", errNotFound
	}
	return v, nil
}

func (s *CredentialStore) Set(_ context.Context, scope, name, value string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.values[scope] == nil {
		s.values[scope] = make(map[string]string)
	}
	s.values[scope][name] = value
	return nil
}

func (s *CredentialStore) Delete(_ context.Context, scope, name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.values[scope] != nil {
		delete(s.values[scope], name)
	}
	return nil
}
