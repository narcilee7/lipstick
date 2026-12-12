package gateway

import (
	"context"
	"strings"
	"unicode/utf8"

	"github.com/lipstick-dev/lipstick/channel"
)

// Memory is the owner's control of long-term memory: read the curated
// document, replace it, or forget records whose text contains a query.
type Memory interface {
	Read(ctx context.Context) (string, error)
	Correct(ctx context.Context, text string) error
	Forget(ctx context.Context, query string) (int, error)
}

// parseOwnerMemory recognizes the owner's memory commands. Anything else,
// including a sentence that merely starts with a similar word, is left for
// the agent.
func parseOwnerMemory(text string) (verb, arg string, ok bool) {
	raw := strings.TrimSpace(text)
	if strings.HasPrefix(raw, "/") {
		raw = strings.TrimSpace(raw[1:])
	}
	fields := strings.Fields(raw)
	if len(fields) == 0 {
		return "", "", false
	}
	switch strings.ToLower(fields[0]) {
	case "memory":
		if len(fields) == 1 {
			return "show", "", true
		}
		if strings.ToLower(fields[1]) != "set" {
			return "", "", false
		}
		rest := strings.TrimSpace(raw[len(fields[0]):])
		rest = strings.TrimSpace(rest[len(fields[1]):])
		return "set", rest, true
	case "forget":
		return "forget", strings.TrimSpace(raw[len(fields[0]):]), true
	default:
		return "", "", false
	}
}

func (s *Service) handleMemoryCommand(ctx context.Context, in channel.Inbound) (bool, error) {
	if s.cfg.Memory == nil {
		return false, nil
	}
	verb, arg, ok := parseOwnerMemory(in.Text())
	if !ok {
		return false, nil
	}
	addr := addressOfInbound(s.cfg.AgentInstanceID, in)
	reply := func(msg string) { _, _ = s.sendTo(ctx, addr, textOutbound(addr, msg)) }

	switch verb {
	case "show":
		text, err := s.cfg.Memory.Read(ctx)
		if err != nil {
			reply("Memory: " + err.Error())
			return true, nil //nolint:nilerr // the owner is told
		}
		text = strings.TrimSpace(text)
		if text == "" {
			text = "(empty)"
		}
		reply("Memory:\n" + oneLineBlock(text, 2000))
	case "set":
		if strings.TrimSpace(arg) == "" {
			reply("Usage: memory set <text>")
			return true, nil
		}
		if err := s.cfg.Memory.Correct(ctx, arg); err != nil {
			reply("Memory: " + err.Error())
			return true, nil //nolint:nilerr // the owner is told
		}
		reply("Memory updated.")
	case "forget":
		if strings.TrimSpace(arg) == "" {
			reply("Usage: forget <text>")
			return true, nil
		}
		n, err := s.cfg.Memory.Forget(ctx, arg)
		if err != nil {
			reply("Memory: " + err.Error())
			return true, nil //nolint:nilerr // the owner is told
		}
		reply("Forgot " + itoa(n) + ".")
	}
	return true, nil
}

func oneLineBlock(text string, max int) string {
	if max <= 0 || utf8.RuneCountInString(text) <= max {
		return text
	}
	runes := []rune(text)
	return string(runes[:max]) + "…"
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	neg := n < 0
	if neg {
		n = -n
	}
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}
