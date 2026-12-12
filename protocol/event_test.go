package protocol

import "testing"

func TestDurableClassification(t *testing.T) {
	durable := []EventType{
		EventSystemInit, EventToolCall, EventApprovalRequest, EventApprovalResolved,
		EventTurnCompleted, EventError, EventUsage, EventSessionState, EventAudit, EventAgentMessage,
	}
	for _, et := range durable {
		if !et.Durable() {
			t.Errorf("%s should be durable", et)
		}
	}
	ephemeral := []EventType{EventTextDelta, EventThoughtDelta, EventProgress}
	for _, et := range ephemeral {
		if et.Durable() {
			t.Errorf("%s should be ephemeral", et)
		}
	}
}
