package mem

import (
	"context"
	"sort"
	"sync"

	"github.com/lipstick-dev/lipstick/storage"
)

// Store is the in-memory metadata backend. It exists for tests and for
// embedding; its transaction implementation is snapshot-based copy-on-write,
// which is what gives the shared conformance suite the same rollback semantics
// it asserts against SQLite.
type Store struct {
	mu   sync.RWMutex
	data *state
}

// state is one consistent snapshot of all metadata. A Tx clones it, mutates the
// clone, and swaps it in on commit.
type state struct {
	sessions   map[string]storage.SessionRecord
	principals map[string]storage.PrincipalRecord
	identities map[string]storage.IdentityBinding // keyed by channel\x00user
	routes     map[string]storage.RouteRecord
}

func newState() *state {
	return &state{
		sessions:   make(map[string]storage.SessionRecord),
		principals: make(map[string]storage.PrincipalRecord),
		identities: make(map[string]storage.IdentityBinding),
		routes:     make(map[string]storage.RouteRecord),
	}
}

func (s *state) clone() *state {
	c := &state{
		sessions:   make(map[string]storage.SessionRecord, len(s.sessions)),
		principals: make(map[string]storage.PrincipalRecord, len(s.principals)),
		identities: make(map[string]storage.IdentityBinding, len(s.identities)),
		routes:     make(map[string]storage.RouteRecord, len(s.routes)),
	}
	for k, v := range s.sessions {
		c.sessions[k] = v
	}
	for k, v := range s.principals {
		c.principals[k] = v
	}
	for k, v := range s.identities {
		c.identities[k] = v
	}
	for k, v := range s.routes {
		c.routes[k] = v
	}
	return c
}

// NewStore builds an empty metadata store.
func NewStore() *Store { return &Store{data: newState()} }

var _ storage.Store = (*Store)(nil)

// Sessions implements storage.Store.
func (s *Store) Sessions() storage.SessionRepo { return sessionRepo{store: s, tx: nil} }

// Identities implements storage.Store.
func (s *Store) Identities() storage.IdentityRepo { return identityRepo{store: s, tx: nil} }

// Routes implements storage.Store.
func (s *Store) Routes() storage.RouteRepo { return routeRepo{store: s, tx: nil} }

// WithTx runs fn against a private snapshot and commits only if fn succeeds.
func (s *Store) WithTx(_ context.Context, fn func(storage.Tx) error) error {
	s.mu.RLock()
	working := s.data.clone()
	s.mu.RUnlock()

	tx := &txState{st: working}
	if err := fn(tx); err != nil {
		return err // the clone is dropped: rollback
	}
	s.mu.Lock()
	s.data = working
	s.mu.Unlock()
	return nil
}

// txState implements storage.Tx.
type txState struct {
	st *state
}

func (t *txState) Sessions() storage.SessionRepo    { return sessionRepo{store: nil, tx: t} }
func (t *txState) Identities() storage.IdentityRepo { return identityRepo{store: nil, tx: t} }
func (t *txState) Routes() storage.RouteRepo        { return routeRepo{store: nil, tx: t} }

// with resolves the state to operate on: the transaction's snapshot, or the
// store's current state under a lock. Callers always pass a lock mode so reads
// and writes pick the right mutex.
func (r *sessionRepo) with(fn func(*state) error) error { return withState(r.store, r.tx, fn) }

func withState(store *Store, tx *txState, fn func(*state) error) error {
	if tx != nil {
		return fn(tx.st)
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	return fn(store.data)
}

type sessionRepo struct {
	store *Store
	tx    *txState
}

func (r sessionRepo) Upsert(_ context.Context, rec storage.SessionRecord) error {
	return r.with(func(st *state) error {
		st.sessions[rec.ID] = rec
		return nil
	})
}

func (r sessionRepo) Get(_ context.Context, id string) (storage.SessionRecord, error) {
	var out storage.SessionRecord
	err := r.with(func(st *state) error {
		rec, ok := st.sessions[id]
		if !ok {
			return storage.ErrNotFound
		}
		out = rec
		return nil
	})
	return out, err
}

func (r sessionRepo) List(_ context.Context) ([]storage.SessionRecord, error) {
	var out []storage.SessionRecord
	err := r.with(func(st *state) error {
		out = make([]storage.SessionRecord, 0, len(st.sessions))
		for _, rec := range st.sessions {
			out = append(out, rec)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].ID > out[j].ID
		}
		return out[i].CreatedAt.After(out[j].CreatedAt)
	})
	return out, nil
}

func (r sessionRepo) Delete(_ context.Context, id string) error {
	return r.with(func(st *state) error {
		if _, ok := st.sessions[id]; !ok {
			return storage.ErrNotFound
		}
		delete(st.sessions, id)
		return nil
	})
}

func (r sessionRepo) ListByInstance(_ context.Context, agentInstanceID string) ([]storage.SessionRecord, error) {
	var out []storage.SessionRecord
	err := r.with(func(st *state) error {
		for _, rec := range st.sessions {
			if rec.AgentInstanceID == agentInstanceID {
				out = append(out, rec)
			}
		}
		sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
		return nil
	})
	return out, err
}

type identityRepo struct {
	store *Store
	tx    *txState
}

func (r identityRepo) with(fn func(*state) error) error { return withState(r.store, r.tx, fn) }

func (r identityRepo) UpsertPrincipal(_ context.Context, rec storage.PrincipalRecord) error {
	return r.with(func(st *state) error {
		st.principals[rec.ID] = rec
		return nil
	})
}

func (r identityRepo) GetPrincipal(_ context.Context, id string) (storage.PrincipalRecord, error) {
	var out storage.PrincipalRecord
	err := r.with(func(st *state) error {
		rec, ok := st.principals[id]
		if !ok {
			return storage.ErrNotFound
		}
		out = rec
		return nil
	})
	return out, err
}

func (r identityRepo) Bind(_ context.Context, b storage.IdentityBinding) error {
	return r.with(func(st *state) error {
		st.identities[identityKey(b.Channel, b.UserID)] = b
		return nil
	})
}

func (r identityRepo) Lookup(_ context.Context, channel, userID string) (storage.IdentityBinding, error) {
	var out storage.IdentityBinding
	err := r.with(func(st *state) error {
		b, ok := st.identities[identityKey(channel, userID)]
		if !ok {
			return storage.ErrNotFound
		}
		out = b
		return nil
	})
	return out, err
}

func (r identityRepo) ListByIdentity(_ context.Context, principalID string) ([]storage.IdentityBinding, error) {
	var out []storage.IdentityBinding
	err := r.with(func(st *state) error {
		for _, b := range st.identities {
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
		return nil
	})
	return out, err
}

type routeRepo struct {
	store *Store
	tx    *txState
}

func (r routeRepo) with(fn func(*state) error) error { return withState(r.store, r.tx, fn) }

func (r routeRepo) Put(_ context.Context, rec storage.RouteRecord) error {
	return r.with(func(st *state) error {
		if existing, ok := st.routes[rec.SessionKey]; ok {
			// A rebound session must not look newly created.
			rec.CreatedAt = existing.CreatedAt
		}
		st.routes[rec.SessionKey] = rec
		return nil
	})
}

func (r routeRepo) Get(_ context.Context, sessionKey string) (storage.RouteRecord, error) {
	var out storage.RouteRecord
	err := r.with(func(st *state) error {
		rec, ok := st.routes[sessionKey]
		if !ok {
			return storage.ErrNotFound
		}
		out = rec
		return nil
	})
	return out, err
}

func (r routeRepo) BySession(_ context.Context, sessionID string) (storage.RouteRecord, error) {
	var out storage.RouteRecord
	err := r.with(func(st *state) error {
		var found []storage.RouteRecord
		for _, rec := range st.routes {
			if rec.SessionID == sessionID {
				found = append(found, rec)
			}
		}
		if len(found) == 0 {
			return storage.ErrNotFound
		}
		sort.Slice(found, func(i, j int) bool { return found[i].SessionKey < found[j].SessionKey })
		out = found[0]
		return nil
	})
	return out, err
}

func (r routeRepo) ListByInstance(_ context.Context, agentInstanceID string) ([]storage.RouteRecord, error) {
	var out []storage.RouteRecord
	err := r.with(func(st *state) error {
		for _, rec := range st.routes {
			if rec.AgentInstanceID == agentInstanceID {
				out = append(out, rec)
			}
		}
		sort.Slice(out, func(i, j int) bool { return out[i].SessionKey < out[j].SessionKey })
		return nil
	})
	return out, err
}

func identityKey(channel, userID string) string { return channel + "\x00" + userID }
