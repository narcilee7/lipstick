package serve

import (
	"context"
	"errors"
	"path/filepath"
	"sort"
	"strings"

	"github.com/lipstick-dev/lipstick/compose"
	"github.com/lipstick-dev/lipstick/memory"
	"github.com/lipstick-dev/lipstick/protocol"
	"github.com/lipstick-dev/lipstick/state"
	"github.com/lipstick-dev/lipstick/storage/sqlite"
)

// fleet is one process hosting several named agents. The primary agent owns
// the channel. "@name ..." and a handoff note reach another instance.
type fleet struct {
	primary string
	running map[string]*manager
}

func (f *fleet) Accept(ctx context.Context, sessionID string, in protocol.Input) error {
	if name, rest, ok := addressed(inputText(in), f.running); ok {
		return f.running[name].Accept(ctx, sessionID, textInput(rest))
	}
	return f.running[f.primary].Accept(ctx, sessionID, in)
}

func (f *fleet) Resolve(ctx context.Context, sessionID, approvalID string, decision protocol.ApprovalDecision, reason string) error {
	var first error
	for _, m := range f.running {
		err := m.Resolve(ctx, sessionID, approvalID, decision, reason)
		if err == nil {
			return nil
		}
		if !errors.Is(err, ErrUnknownSession) {
			return err
		}
		if first == nil {
			first = err
		}
	}
	if first == nil {
		return ErrUnknownSession
	}
	return first
}

func (f *fleet) phase(sessionID string) string {
	for _, m := range f.running {
		if m.Phase(sessionID) == "working" {
			return "working"
		}
	}
	return "idle"
}

func startInstance(ctx context.Context, base compose.Options, db *sqlite.DB, stateDir, dir string) (*manager, *memory.Store, string, error) {
	opts := base
	opts.AgentDir = dir
	opts.StateDir = stateDir
	opts.Prompt = ""
	opts.SessionID = ""
	prep, err := compose.Prepare(opts)
	if err != nil {
		return nil, nil, "", err
	}
	name := prep.Projection().Definition.Name
	memStore, err := memory.Open(filepath.Join(stateDir, "memory", state.Sanitize(name)))
	if err != nil {
		return nil, nil, "", err
	}
	opts.Memory = memStore
	// StateDir on the copy may still be the flag, not the resolved directory.
	// Prepare and the shared database both key off the flag the caller passed.
	if opts.StateDir == "" {
		opts.StateDir = base.StateDir
	}
	return newManager(ctx, opts, db), memStore, name, nil
}

func namesOf(running map[string]*manager) []string {
	out := make([]string, 0, len(running))
	for name := range running {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

func addressed(text string, running map[string]*manager) (name, rest string, ok bool) {
	fields := strings.Fields(strings.TrimSpace(text))
	if len(fields) < 2 || !strings.HasPrefix(fields[0], "@") {
		return "", "", false
	}
	name = strings.TrimPrefix(fields[0], "@")
	if _, known := running[name]; !known {
		return "", "", false
	}
	return name, strings.TrimSpace(text[len(fields[0]):]), true
}

func inputText(in protocol.Input) string {
	var b strings.Builder
	for _, m := range in.Messages {
		for _, block := range m.Content {
			if block.Type == protocol.BlockText {
				if b.Len() > 0 {
					b.WriteByte('\n')
				}
				b.WriteString(block.Text)
			}
		}
	}
	return b.String()
}

func textInput(text string) protocol.Input {
	return protocol.Input{Messages: []protocol.Message{{
		Role:    "user",
		Content: []protocol.Block{{Type: protocol.BlockText, Text: text}},
	}}}
}
