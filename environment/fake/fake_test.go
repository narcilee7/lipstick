package fake_test

import (
	"errors"
	"testing"

	"github.com/lipstick-dev/lipstick/environment"
	"github.com/lipstick-dev/lipstick/environment/conformance"
	"github.com/lipstick-dev/lipstick/environment/fake"
)

func TestFakeConformance(t *testing.T) {
	conformance.RunEnvironmentSuite(t, func(t *testing.T) environment.Environment {
		return fake.New(fake.Options{
			Capabilities: environment.Capabilities{Filesystem: true, Shell: true},
		})
	})
}

func TestOpenError(t *testing.T) {
	want := errors.New("boom")
	env := fake.New(fake.Options{OpenErr: want})
	if _, err := env.Open(t.Context(), environment.SessionSpec{}); !errors.Is(err, want) {
		t.Fatalf("Open = %v, want %v", err, want)
	}
}
