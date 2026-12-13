package serve

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/lipstick-dev/lipstick/protocol"
	"github.com/lipstick-dev/lipstick/state"
)

// inboxHandoff stores a note for another named instance. When that instance
// is running in this process, the note is also submitted as a turn.
func inboxHandoff(stateDir string, running map[string]*manager) func(context.Context, string, string) error {
	return func(ctx context.Context, name, note string) error {
		name = strings.TrimPrefix(strings.TrimSpace(name), "@")
		if name == "" || strings.TrimSpace(note) == "" {
			return fmt.Errorf("handoff needs a name and a note")
		}
		dir := filepath.Join(stateDir, "inbox")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
		path := filepath.Join(dir, state.Sanitize(name))
		line := fmt.Sprintf("%s %s\n", time.Now().UTC().Format(time.RFC3339), strings.TrimSpace(note))
		f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			return err
		}
		_, werr := f.WriteString(line)
		cerr := f.Close()
		if werr != nil {
			return werr
		}
		if cerr != nil {
			return cerr
		}
		if m := running[name]; m != nil {
			return m.Accept(ctx, "handoff-"+state.Sanitize(name), protocol.Input{
				Messages: []protocol.Message{{
					Role:    "user",
					Content: []protocol.Block{{Type: protocol.BlockText, Text: "Handoff: " + strings.TrimSpace(note)}},
				}},
			})
		}
		return nil
	}
}
