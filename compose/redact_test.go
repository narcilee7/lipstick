package compose

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lipstick-dev/lipstick/agent"
	"github.com/lipstick-dev/lipstick/credential"
	"github.com/lipstick-dev/lipstick/harness/fake"
	"github.com/lipstick-dev/lipstick/protocol"
	"github.com/lipstick-dev/lipstick/redact"
)

// The claim under test is the one that matters after an incident: the value
// never reached the disk. A test that only inspects the in-memory event would
// pass while the log on disk held the secret, so this greps the bytes.

const leakToken = "TOPSECRET-abc123-do-not-store"

// diskBytes is everything the database keeps on disk, including the WAL: the
// value can sit in either file.
func diskBytes(t *testing.T, stateDir string) []byte {
	t.Helper()
	var all []byte
	for _, name := range []string{"lipstick.db", "lipstick.db-wal"} {
		data, err := os.ReadFile(filepath.Join(stateDir, name))
		if err != nil {
			continue
		}
		all = append(all, data...)
	}
	if len(all) == 0 {
		t.Fatal("no database file was written")
	}
	return all
}

func TestASecretNeverReachesTheLog(t *testing.T) {
	dir := t.TempDir()
	stateDir := filepath.Join(dir, "state")
	body := "name: leaky\nharness: fake\nworkspace: " + filepath.Join(dir, "work") + "\n" +
		"env:\n  MY_TOKEN: ${secret:demo-token}\n"
	if err := os.WriteFile(filepath.Join(dir, "agent.yaml"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	store, err := credential.OpenFile(filepath.Join(stateDir, "credentials.json"))
	if err != nil {
		createErr := os.MkdirAll(stateDir, 0o700)
		if createErr != nil {
			t.Fatal(createErr)
		}
		store, err = credential.OpenFile(filepath.Join(stateDir, "credentials.json"))
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Set(context.Background(), "demo-token", leakToken); err != nil {
		t.Fatal(err)
	}

	// The engine does what an agent does when asked to prove a variable is
	// set: it prints it. Nothing in this path is adversarial — that is the
	// point: it is an accident, and accidents are what a seatbelt is for.
	driver := fake.New()
	driver.Script = []fake.ScriptStep{
		{Event: protocol.Event{
			Type:     protocol.EventToolCall,
			CausedBy: "c1",
			Payload: protocol.ToolCallPayload{
				ToolCallID: "c1",
				Name:       "bash",
				Args:       []byte(`{"command":"printenv MY_TOKEN"}`),
				Status:     protocol.ToolCallStarted,
			},
		}},
		{Event: protocol.Event{
			Type:     protocol.EventToolCall,
			CausedBy: "c1",
			Payload: protocol.ToolCallPayload{
				ToolCallID: "c1",
				Name:       "bash",
				Status:     protocol.ToolCallCompleted,
				Result:     leakToken + "\n",
			},
		}},
		{Event: protocol.Event{
			Type:    protocol.EventTextDelta,
			Payload: protocol.TextDeltaPayload{Delta: "the token is " + leakToken},
		}},
	}

	opts := Options{
		AgentDir: dir, StateDir: stateDir, Prompt: "prove it is set",
		Provider: driver, Credentials: store,
	}
	prep, err := Prepare(opts)
	if err != nil {
		t.Fatal(err)
	}
	sess, err := Start(context.Background(), prep, opts)
	if err != nil {
		t.Fatal(err)
	}

	// Drain the run so every event is published.
	timeout := time.After(5 * time.Second)
	for {
		select {
		case ev, ok := <-sess.Events:
			if !ok {
				goto finished
			}
			if ev.Type == protocol.EventTurnCompleted {
				goto finished
			}
		case <-timeout:
			t.Fatal("the scripted run never finished")
		}
	}
finished:
	if err := sess.Close(context.Background()); err != nil {
		t.Fatal(err)
	}

	if data := diskBytes(t, stateDir); bytes.Contains(data, []byte(leakToken)) {
		t.Fatalf("the secret is in the database on disk:\n%s", excerpt(data, leakToken))
	}

	// And the log still explains itself: the event survives, the value does not,
	// and the label names the secret.
	events := durable(t, stateDir, sess.ID)
	var results []string
	for _, ev := range events {
		if p, ok := protocol.PayloadAs[protocol.ToolCallPayload](ev); ok && ev.Type == protocol.EventToolCall {
			results = append(results, p.Result)
		}
	}
	joined := strings.Join(results, "\n")
	if !strings.Contains(joined, redact.Label("demo-token")) {
		t.Fatalf("no label in the log, so nobody can tell a secret was removed: %q", joined)
	}
}

// excerpt shows enough context to debug without re-printing the secret.
func excerpt(data []byte, value string) string {
	i := bytes.Index(data, []byte(value))
	if i < 0 {
		return ""
	}
	start := i - 80
	if start < 0 {
		start = 0
	}
	end := i + len(value) + 40
	if end > len(data) {
		end = len(data)
	}
	return strings.ReplaceAll(string(data[start:i]), "\x00", ".") + "«HERE»" +
		strings.ReplaceAll(string(data[i+len(value):end]), "\x00", ".")
}

// Connector tokens are registered when the store is read, not by a caller who
// happens to remember: a header value is exactly as leakable as an env value.
func TestConnectorSecretsAreRegisteredForRedaction(t *testing.T) {
	ctx := context.Background()
	store, err := credential.OpenFile(filepath.Join(t.TempDir(), "credentials.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Set(ctx, "github", "ghp_abcdefghijklmnopqrstuvwxyz0123456789"); err != nil {
		t.Fatal(err)
	}
	def := agent.Definition{
		Name:       "a",
		Harness:    "fake",
		Connectors: []agent.Connector{{Name: "github", Type: "github", Secret: "github"}},
	}
	red := redact.New()
	if _, err := buildConnectors(def, store, red); err != nil {
		t.Fatal(err)
	}
	if red.Empty() {
		t.Fatal("the connector's secret was not registered")
	}
	if got := red.String("Authorization: Bearer ghp_abcdefghijklmnopqrstuvwxyz0123456789"); strings.Contains(got, "ghp_abcdefghijklmnopqrstuvwxyz0123456789") {
		t.Fatalf("token survived: %s", got)
	}
}
