package compose

// Approval wiring: one engine, one broker, every surface.
//
// The driver asks synchronously; the engine applies rules and the definition's
// posture; only an unmatched "ask" reaches the broker, which is what the
// terminal/TUI/IM surfaces answer through. Before this, each surface re-derived
// the posture and drivers were handed no handler at all (Codex auto-declined).

import (
	"context"

	"github.com/lipstick-dev/lipstick/agent"
	"github.com/lipstick-dev/lipstick/host"
	"github.com/lipstick-dev/lipstick/policy"
	"github.com/lipstick-dev/lipstick/protocol"
)

// approvalHandler is the shape drivers accept; it avoids importing one
// driver's named function type into the composition layer.
type approvalHandler func(ctx context.Context, req protocol.ApprovalRequestPayload) protocol.ApprovalDecision

// approvalEngine builds the decider for a definition. Rules first, then the
// mode, then the broker (a human), then deny if no surface can answer.
func approvalEngine(def agent.Definition, broker *host.Broker) approvalHandler {
	engine := policy.New(approvalPosture(def))
	engine.Escalate = func(ctx context.Context, req policy.Request) protocol.ApprovalDecision {
		return broker.Handler(ctx, approvalPayload(req))
	}
	return decideWith(engine)
}

// approvalPosture is the definition's mode and prefix rules, shared by the
// harness callback and the connector tool guard so the two cannot drift.
func approvalPosture(def agent.Definition) (policy.Mode, []policy.Rule) {
	mode := policy.Ask
	switch def.ApprovalsMode() {
	case agent.ApprovalsAllow:
		mode = policy.Allow
	case agent.ApprovalsDeny:
		mode = policy.Deny
	}
	var rules []policy.Rule
	if def.ApprovalPolicy != nil {
		for _, prefix := range def.ApprovalPolicy.Deny {
			rules = append(rules, policy.Rule{TitlePrefix: prefix, Decision: protocol.DecisionDeny})
		}
		for _, prefix := range def.ApprovalPolicy.Allow {
			rules = append(rules, policy.Rule{TitlePrefix: prefix, Decision: protocol.DecisionAllowOnce})
		}
	}
	return mode, rules
}

func approvalPayload(req policy.Request) protocol.ApprovalRequestPayload {
	return protocol.ApprovalRequestPayload{
		ApprovalID: req.ApprovalID,
		Kind:       req.Kind,
		Title:      req.Title,
		Detail:     req.Detail,
	}
}

func decideWith(engine *policy.Engine) approvalHandler {
	return func(ctx context.Context, req protocol.ApprovalRequestPayload) protocol.ApprovalDecision {
		return engine.Decide(ctx, policy.Request{
			ApprovalID: req.ApprovalID,
			Tool:       "", // drivers surface a title, not a tool name; rules match the title
			Title:      req.Title,
			Kind:       req.Kind,
			Detail:     req.Detail,
		})
	}
}
