package mem_test

import (
	"testing"

	"github.com/lipstick-dev/lipstick/storage"
	"github.com/lipstick-dev/lipstick/storage/conformance"
	"github.com/lipstick-dev/lipstick/storage/mem"
)

func TestBlobStore(t *testing.T) {
	conformance.RunBlobSuite(t, func() storage.BlobStore {
		return mem.NewBlobStore()
	})
}

func TestCredentialStore(t *testing.T) {
	conformance.RunCredentialSuite(t, func(testing.TB) storage.CredentialStore {
		return mem.NewCredentialStore()
	})
}
