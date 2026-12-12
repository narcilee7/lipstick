package harness

import (
	"strings"

	"github.com/lipstick-dev/lipstick/protocol"
)

// PromptText renders one turn as the text a harness receives.
//
// The assembled world-state goes first, wrapped in a stable delimiter so both
// the model and a human reading a transcript can tell "what it knew" from
// "what was asked". When there is no assembled context the text is exactly the
// user's message, which keeps drivers that were tested against bare prompts
// behaving the same way.
func PromptText(in protocol.Input) string {
	var user strings.Builder
	for _, m := range in.Messages {
		for _, b := range m.Content {
			if b.Type == protocol.BlockText {
				user.WriteString(b.Text)
			}
		}
	}
	context := strings.TrimSpace(in.Context)
	if context == "" {
		return user.String()
	}
	return "<world-state>\n" + context + "\n</world-state>\n\n" + user.String()
}

// HasContext reports whether the turn carries assembled context.
func HasContext(in protocol.Input) bool { return strings.TrimSpace(in.Context) != "" }
