package harness_test

import (
	"strings"
	"testing"

	"github.com/lipstick-dev/lipstick/harness"
)

func TestParseVersionFromBanners(t *testing.T) {
	cases := map[string]string{
		"pi 1.2.3":            "1.2.3",
		"codex-cli 0.167.0":   "0.167.0",
		"2.1.0 (Claude Code)": "2.1.0",
		"v1.4.0-beta.2":       "1.4.0",
		"build 3.10":          "3.10.0",
	}
	for banner, want := range cases {
		v, err := harness.ParseVersion(banner)
		if err != nil {
			t.Errorf("%q: %v", banner, err)
			continue
		}
		if v.String() != want {
			t.Errorf("%q = %s, want %s", banner, v, want)
		}
	}
	if _, err := harness.ParseVersion("no version here"); err == nil {
		t.Fatal("accepted a versionless banner")
	}
}

func TestRangeMatching(t *testing.T) {
	cases := []struct {
		rng     string
		version string
		ok      bool
	}{
		{"", "9.9.9", true},
		{"*", "9.9.9", true},
		{">=1.2.0 <2.0.0", "1.9.9", true},
		{">=1.2.0 <2.0.0", "2.0.0", false},
		{">=1.2.0 <2.0.0", "1.1.9", false},
		{"=1.2.3", "1.2.3", true},
		{"1.2.3", "1.2.3", true},
		{"!=1.2.3", "1.2.3", false},
		{">1.2", "1.2.9", true},
		{">1.2", "1.2.0", false},
	}
	for _, tc := range cases {
		rng, err := harness.ParseRange(tc.rng)
		if err != nil {
			t.Fatalf("%q: %v", tc.rng, err)
		}
		v, err := harness.ParseVersion(tc.version)
		if err != nil {
			t.Fatal(err)
		}
		if got := rng.Contains(v); got != tc.ok {
			t.Errorf("range %q contains %s = %v, want %v", tc.rng, tc.version, got, tc.ok)
		}
	}
	if _, err := harness.ParseRange(">=x"); err == nil {
		t.Fatal("invalid range accepted")
	}
}

func TestEnforceVersion(t *testing.T) {
	if err := harness.EnforceVersion("pi 1.2.3", "1.2.3", ""); err != nil {
		t.Fatalf("empty range gated: %v", err)
	}
	if err := harness.EnforceVersion("pi 1.2.3", "1.2.3", ">=1.0.0 <2.0.0"); err != nil {
		t.Fatalf("in-range version rejected: %v", err)
	}
	err := harness.EnforceVersion("pi 2.1.0", "1.2.3", ">=1.0.0 <2.0.0")
	if err == nil || !strings.Contains(err.Error(), "outside the supported range") {
		t.Fatalf("out-of-range = %v", err)
	}

	t.Setenv("LIPSTICK_UNSAFE_HARNESS", "1")
	if err := harness.EnforceVersion("pi 2.1.0", "1.2.3", ">=1.0.0 <2.0.0"); err != nil {
		t.Fatalf("override did not work: %v", err)
	}
}
