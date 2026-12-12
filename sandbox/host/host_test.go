package host_test

import (
	"context"
	"errors"
	"testing"

	"github.com/lipstick-dev/lipstick/sandbox"
	"github.com/lipstick-dev/lipstick/sandbox/conformance"
	"github.com/lipstick-dev/lipstick/sandbox/host"
)

func TestHostBackendConformance(t *testing.T) {
	conformance.RunBackendSuite(t, func(t *testing.T) sandbox.Backend {
		b, err := host.New(host.Options{})
		if err != nil {
			if errors.Is(err, sandbox.ErrUnavailable) {
				t.Skipf("host sandbox unavailable: %v", err)
			}
			t.Fatalf("host.New: %v", err)
		}
		t.Cleanup(func() { _ = b.Close(context.Background()) })
		return b
	})
}

func TestUnknownBinary(t *testing.T) {
	_, err := host.New(host.Options{Binary: "lipstick-nonexistent-sandbox-binary"})
	if !errors.Is(err, sandbox.ErrUnavailable) {
		t.Fatalf("err = %v, want ErrUnavailable", err)
	}
}
