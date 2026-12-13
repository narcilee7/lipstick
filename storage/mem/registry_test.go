package mem_test

import (
	"testing"

	"github.com/lipstick-dev/lipstick/storage"
	"github.com/lipstick-dev/lipstick/storage/conformance"
	"github.com/lipstick-dev/lipstick/storage/mem"
)

func TestRegistryStore(t *testing.T) {
	conformance.RunRegistrySuite(t, func() storage.Store {
		return mem.NewStore()
	})

	conformance.RunSessionRetentionSuite(t, func() storage.Store {
		return mem.NewStore()
	})
}
