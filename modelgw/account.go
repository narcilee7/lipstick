package modelgw

import (
	"context"
	"fmt"

	"github.com/maximhq/bifrost/core/schemas"
)

// account is the static provider account the underlying gateway reads.
//
// It exists so the gateway's provider/key abstraction is fed from this
// module's config shape instead of requiring the upstream project's config
// format. Nothing here decides routing: key selection, weights, retries and
// provider normalization stay inside the library.
type account struct {
	providers map[schemas.ModelProvider]ProviderConfig
}

var _ schemas.Account = (*account)(nil)

func newAccount(cfg *Config) *account {
	m := make(map[schemas.ModelProvider]ProviderConfig, len(cfg.Providers))
	for _, p := range cfg.Providers {
		m[schemas.ModelProvider(p.Name)] = p
	}
	return &account{providers: m}
}

// GetConfiguredProviders implements schemas.Account.
func (a *account) GetConfiguredProviders() ([]schemas.ModelProvider, error) {
	out := make([]schemas.ModelProvider, 0, len(a.providers))
	for name := range a.providers {
		out = append(out, name)
	}
	return out, nil
}

// GetKeysForProvider implements schemas.Account.
func (a *account) GetKeysForProvider(_ context.Context, providerKey schemas.ModelProvider) ([]schemas.Key, error) {
	p, ok := a.providers[providerKey]
	if !ok {
		return nil, fmt.Errorf("modelgw: provider %q is not configured", providerKey)
	}
	keys := make([]schemas.Key, 0, len(p.Keys))
	for _, k := range p.Keys {
		models := k.Models
		if len(models) == 0 {
			models = p.Models
		}
		if len(models) == 0 {
			// "*" is the library's "any model" marker; an empty list
			// would mean "nothing allowed", which silently disables a
			// working provider.
			models = []string{"*"}
		}
		keys = append(keys, schemas.Key{
			ID:     k.Name,
			Name:   k.Name,
			Value:  schemas.SecretVar{Val: k.Value},
			Models: schemas.WhiteList(models),
			Weight: k.Weight,
		})
	}
	return keys, nil
}

// GetConfigForProvider implements schemas.Account.
func (a *account) GetConfigForProvider(providerKey schemas.ModelProvider) (*schemas.ProviderConfig, error) {
	p, ok := a.providers[providerKey]
	if !ok {
		return nil, fmt.Errorf("modelgw: provider %q is not configured", providerKey)
	}
	cfg := &schemas.ProviderConfig{
		NetworkConfig: schemas.NetworkConfig{
			BaseURL:                        p.BaseURL,
			DefaultRequestTimeoutInSeconds: 120,
			MaxRetries:                     2,
		},
		ConcurrencyAndBufferSize: schemas.ConcurrencyAndBufferSize{
			Concurrency: 4,
			BufferSize:  16,
		},
	}
	return cfg, nil
}
