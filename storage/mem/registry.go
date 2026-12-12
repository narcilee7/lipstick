package mem

import (
	"context"
	"sort"
	"sync"

	"github.com/lipstick-dev/lipstick/storage"
)

var _ storage.RegistryStore = (*RegistryStore)(nil)

type RegistryStore struct {
	mu       sync.Mutex
	sessions map[string]storage.SessionRecord
}

func NewRegistryStore() *RegistryStore {
	return &RegistryStore{sessions: make(map[string]storage.SessionRecord)}
}

func (s *RegistryStore) UpsertSession(_ context.Context, rec storage.SessionRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sessions[rec.ID] = rec
	return nil
}

func (s *RegistryStore) GetSession(_ context.Context, id string) (storage.SessionRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.sessions[id]
	if !ok {
		return storage.SessionRecord{}, errNotFound
	}
	return rec, nil
}

func (s *RegistryStore) ListSessions(_ context.Context, agentInstanceID string) ([]storage.SessionRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []storage.SessionRecord
	for _, rec := range s.sessions {
		if rec.AgentInstanceID == agentInstanceID {
			out = append(out, rec)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out, nil
}
