package serve

import (
	"context"
	"errors"

	"github.com/lipstick-dev/lipstick/memory"
)

// ownerMemory is the daemon's memory store as the gateway's owner control.
type ownerMemory struct{ store *memory.Store }

func (o ownerMemory) Read(ctx context.Context) (string, error) {
	if o.store == nil {
		return "", errors.New("memory store is not open")
	}
	b, err := o.store.ReadCurated(ctx)
	if errors.Is(err, memory.ErrNotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func (o ownerMemory) Correct(ctx context.Context, text string) error {
	if o.store == nil {
		return errors.New("memory store is not open")
	}
	return o.store.Curate(ctx, []byte(text), memory.Provenance{
		Source: memory.SourceUser,
		Ref:    "owner command",
		Trust:  memory.Trusted,
	})
}

func (o ownerMemory) Forget(ctx context.Context, query string) (int, error) {
	if o.store == nil {
		return 0, errors.New("memory store is not open")
	}
	return o.store.Forget(ctx, memory.Filter{Contains: query})
}
