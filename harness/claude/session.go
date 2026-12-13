package claude

import (
	"context"

	"github.com/lipstick-dev/lipstick/harness"
	"github.com/lipstick-dev/lipstick/internal/runwatch"
	"github.com/lipstick-dev/lipstick/protocol"
)

type session struct {
	rt *runtime
}

func (s *session) Ref() harness.SessionRef {
	return harness.SessionRef{Driver: "claude-code", Value: s.rt.currentSessionID()}
}

// Run writes one user message onto the persistent stdin stream.
func (s *session) Run(ctx context.Context, input protocol.Input) (harness.RunHandle, error) {
	msg := map[string]any{
		"type": "user",
		"message": map[string]any{
			"role":    "user",
			"content": contentBlocks(input),
		},
	}
	// Claude can answer immediately after the write. Subscribe first so a fast
	// engine cannot publish system_init or the final result before this run is
	// listening; the bus does not replay events to late subscribers.
	h := runwatch.Start(s.rt.bus, s.rt.exited)
	if err := s.rt.write(msg); err != nil {
		h.Finish(harness.RunResult{}, err)
		return nil, err
	}
	return h, nil
}

// Interrupt asks the CLI to stop the current turn; it resolves through the
// event stream like every other driver.
func (s *session) Interrupt(ctx context.Context) error {
	return s.rt.write(map[string]any{"type": "interrupt"})
}

func (s *session) Close(ctx context.Context) error { return nil }

var _ harness.BoundSession = (*session)(nil)
var _ harness.Interruptible = (*session)(nil)

func contentBlocks(input protocol.Input) []map[string]any {
	var out []map[string]any
	if harness.HasContext(input) {
		// Assembled world-state is per-turn material, so it travels as a
		// text block ahead of the user's own content rather than through
		// --append-system-prompt (which is fixed at process start).
		out = append(out, map[string]any{"type": "text", "text": harness.PromptText(protocol.Input{Context: input.Context})})
	}
	for _, m := range input.Messages {
		for _, b := range m.Content {
			switch b.Type {
			case protocol.BlockText:
				out = append(out, map[string]any{"type": "text", "text": b.Text})
			case protocol.BlockImage:
				out = append(out, map[string]any{
					"type":   "image",
					"source": map[string]any{"type": "base64", "media_type": b.MIMEType, "data": b.Data},
				})
			}
		}
	}
	return out
}
