package mem

import (
	"context"
	"sort"
	"sync"

	"github.com/lipstick-dev/lipstick/storage"
)

var _ storage.RegistryStore = (*RegistryStore)(nil)

type RegistryStore struct {
	mu         sync.Mutex
	sessions   map[string]storage.SessionRecord
	principals map[string]storage.PrincipalRecord
	// identities is keyed by channel + "\x00" + userID to keep the
	// (channel, userID) uniqueness rule structural.
	identities map[string]storage.IdentityBinding
	routes     map[string]storage.RouteRecord
}

func NewRegistryStore() *RegistryStore {
	return &RegistryStore{
		sessions:   make(map[string]storage.SessionRecord),
		principals: make(map[string]storage.PrincipalRecord),
		identities: make(map[string]storage.IdentityBinding),
		routes:     make(map[string]storage.RouteRecord),
	}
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
		return storage.SessionRecord{}, storage.ErrNotFound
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

func (s *RegistryStore) UpsertPrincipal(_ context.Context, rec storage.PrincipalRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.principals[rec.ID] = rec
	return nil
}

func (s *RegistryStore) GetPrincipal(_ context.Context, id string) (storage.PrincipalRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.principals[id]
	if !ok {
		return storage.PrincipalRecord{}, storage.ErrNotFound
	}
	return rec, nil
}

func (s *RegistryStore) BindIdentity(_ context.Context, b storage.IdentityBinding) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.identities[identityKey(b.Channel, b.UserID)] = b
	return nil
}

func (s *RegistryStore) LookupIdentity(_ context.Context, channel, userID string) (storage.IdentityBinding, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, ok := s.identities[identityKey(channel, userID)]
	if !ok {
		return storage.IdentityBinding{}, storage.ErrNotFound
	}
	return b, nil
}

func (s *RegistryStore) ListIdentities(_ context.Context, principalID string) ([]storage.IdentityBinding, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []storage.IdentityBinding
	for _, b := range s.identities {
		if b.PrincipalID == principalID {
			out = append(out, b)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Channel != out[j].Channel {
			return out[i].Channel < out[j].Channel
		}
		return out[i].UserID < out[j].UserID
	})
	return out, nil
}

func (s *RegistryStore) PutRoute(_ context.Context, r storage.RouteRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if existing, ok := s.routes[r.SessionKey]; ok {
		// Preserve the original creation time across upserts.
		r.CreatedAt = existing.CreatedAt
	}
	s.routes[r.SessionKey] = r
	return nil
}

func (s *RegistryStore) GetRoute(_ context.Context, sessionKey string) (storage.RouteRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.routes[sessionKey]
	if !ok {
		return storage.RouteRecord{}, storage.ErrNotFound
	}
	return r, nil
}

func (s *RegistryStore) FindRouteBySession(_ context.Context, sessionID string) (storage.RouteRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var found []storage.RouteRecord
	for _, r := range s.routes {
		if r.SessionID == sessionID {
			found = append(found, r)
		}
	}
	if len(found) == 0 {
		return storage.RouteRecord{}, storage.ErrNotFound
	}
	// Deterministic pick when a session is reachable from several surfaces.
	sort.Slice(found, func(i, j int) bool { return found[i].SessionKey < found[j].SessionKey })
	return found[0], nil
}

func (s *RegistryStore) ListRoutes(_ context.Context, agentInstanceID string) ([]storage.RouteRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []storage.RouteRecord
	for _, r := range s.routes {
		if r.AgentInstanceID == agentInstanceID {
			out = append(out, r)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].SessionKey < out[j].SessionKey })
	return out, nil
}

func identityKey(channel, userID string) string { return channel + "\x00" + userID }
