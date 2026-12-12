package main

import (
	"bufio"
	"bytes"
	"strings"
	"testing"

	"github.com/lipstick-dev/lipstick/agent"
	"github.com/lipstick-dev/lipstick/protocol"
)

func TestDecideApprovalPolicy(t *testing.T) {
	req := protocol.ApprovalRequestPayload{ApprovalID: "a1", Title: "rm -rf build"}
	cases := []struct {
		mode  agent.ApprovalsMode
		input string
		want  protocol.ApprovalDecision
	}{
		{agent.ApprovalsAllow, "", protocol.DecisionAllowOnce},
		{agent.ApprovalsDeny, "", protocol.DecisionDeny},
		{agent.ApprovalsAsk, "y\n", protocol.DecisionAllowOnce},
		{agent.ApprovalsAsk, "a\n", protocol.DecisionAllowSession},
		{agent.ApprovalsAsk, "\n", protocol.DecisionDeny},
		{agent.ApprovalsAsk, "nonsense\n", protocol.DecisionDeny},
	}
	for _, c := range cases {
		var errw bytes.Buffer
		reader := bufio.NewReader(strings.NewReader(c.input))
		if got := decide(c.mode, &errw, reader, req); got != c.want {
			t.Errorf("decide(%s, %q) = %s, want %s", c.mode, c.input, got, c.want)
		}
	}
}
