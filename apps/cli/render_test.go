package main

import (
	"bufio"
	"bytes"
	"strings"
	"testing"

	"github.com/lipstick-dev/lipstick/protocol"
)

func TestAskDecision(t *testing.T) {
	req := protocol.ApprovalRequestPayload{ApprovalID: "a1", Title: "rm -rf build"}
	cases := map[string]protocol.ApprovalDecision{
		"y\n":        protocol.DecisionAllowOnce,
		"a\n":        protocol.DecisionAllowSession,
		"\n":         protocol.DecisionDeny,
		"nonsense\n": protocol.DecisionDeny,
	}
	for input, want := range cases {
		var errw bytes.Buffer
		reader := bufio.NewReader(strings.NewReader(input))
		if got := askDecision(&errw, reader, req); got != want {
			t.Errorf("askDecision(%q) = %s, want %s", input, got, want)
		}
	}
}
