package gateway

import (
	"context"
	"fmt"
	"strings"

	"github.com/lipstick-dev/lipstick/channel"
)

// SessionPhase is one conversation the owner can see.
type SessionPhase struct {
	ID    string `json:"id"`
	Phase string `json:"phase"`
}

// Activity is the owner's view of the daemon: one phase for the agent, and
// one per live session. Phase is working, blocked, or idle.
type Activity struct {
	Agent    string         `json:"agent"`
	Phase    string         `json:"phase"`
	Sessions []SessionPhase `json:"sessions"`
}

// Activity reads the session list and the approval book. A pending approval
// is blocked even when the process is still inside the turn.
func (s *Service) Activity(ctx context.Context) (Activity, error) {
	act := Activity{Agent: s.cfg.AgentInstanceID, Phase: "idle"}
	if s == nil || s.cfg.Registry == nil {
		return act, nil
	}
	recs, err := s.cfg.Registry.Sessions().ListByInstance(ctx, s.cfg.AgentInstanceID)
	if err != nil {
		return act, err
	}
	blocked := s.approvals.blockedSessions()
	for _, rec := range recs {
		phase := "idle"
		if s.cfg.Phase != nil {
			if p := s.cfg.Phase(rec.ID); p == "working" || p == "idle" {
				phase = p
			}
		}
		if blocked[rec.ID] {
			phase = "blocked"
		}
		act.Sessions = append(act.Sessions, SessionPhase{ID: rec.ID, Phase: phase})
	}
	act.Phase = rollup(act.Sessions)
	return act, nil
}

func rollup(sessions []SessionPhase) string {
	phase := "idle"
	for _, s := range sessions {
		switch s.Phase {
		case "blocked":
			return "blocked"
		case "working":
			phase = "working"
		}
	}
	return phase
}

func (s *Service) handleStatusCommand(ctx context.Context, in channel.Inbound) (bool, error) {
	if !isStatusCommand(in.Text()) && !isHandoffCommand(in.Text()) {
		return false, nil
	}
	addr := addressOfInbound(s.cfg.AgentInstanceID, in)
	reply := func(msg string) { _, _ = s.sendTo(ctx, addr, textOutbound(addr, msg)) }

	if name, note, ok := parseHandoff(in.Text()); ok {
		if s.cfg.Handoff == nil {
			return false, nil
		}
		if name == "" || strings.TrimSpace(note) == "" {
			reply("Usage: handoff <name> <note>")
			return true, nil
		}
		if err := s.cfg.Handoff(ctx, name, note); err != nil {
			reply("Handoff failed: " + err.Error())
			return true, nil //nolint:nilerr // the owner is told
		}
		reply("Handed to " + name + ".")
		return true, nil
	}

	act, err := s.Activity(ctx)
	if err != nil {
		reply("Status: " + err.Error())
		return true, nil //nolint:nilerr // the owner is told
	}
	reply(formatActivity(act))
	return true, nil
}

func isStatusCommand(text string) bool {
	raw := strings.TrimSpace(text)
	raw = strings.TrimPrefix(raw, "/")
	return strings.EqualFold(raw, "status")
}

func isHandoffCommand(text string) bool {
	_, _, ok := parseHandoff(text)
	return ok
}

func parseHandoff(text string) (name, note string, ok bool) {
	raw := strings.TrimSpace(text)
	if strings.HasPrefix(raw, "/") {
		raw = strings.TrimSpace(raw[1:])
	}
	fields := strings.Fields(raw)
	if len(fields) == 0 || !strings.EqualFold(fields[0], "handoff") {
		return "", "", false
	}
	if len(fields) == 1 {
		return "", "", true
	}
	rest := strings.TrimSpace(raw[len(fields[0]):])
	name = fields[1]
	note = strings.TrimSpace(rest[len(fields[1]):])
	return name, note, true
}

func formatActivity(act Activity) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s: %s", act.Agent, act.Phase)
	for _, s := range act.Sessions {
		fmt.Fprintf(&b, "\n%s: %s", s.ID, s.Phase)
	}
	return b.String()
}
