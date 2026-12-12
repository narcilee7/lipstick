package conformance_test

import (
	"testing"

	"github.com/lipstick-dev/lipstick/harness/conformance"
	"github.com/lipstick-dev/lipstick/harness/fake"
)

func TestFakeProviderConformance(t *testing.T) {
	conformance.RunProviderSuite(t, fake.New())
}
