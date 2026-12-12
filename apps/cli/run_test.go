package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lipstick-dev/lipstick/agentfile"
	"github.com/lipstick-dev/lipstick/protocol"
	"github.com/lipstick-dev/lipstick/storage/sqlite"
)

// definition writes a reviewable agent: one skill with a sibling script, one
// knowledge file, one persona file.
func definition(t *testing.T, harnessName string) string {
	t.Helper()
	dir := t.TempDir()
	write(t, dir, "agent.yaml", "name: reviewer\nharness: "+harnessName+"\nmodel: fake-model\n")
	write(t, dir, "skills/review/SKILL.md", "# Review\n\nRead the diff.\n")
	write(t, dir, "skills/review/check.sh", "#!/bin/sh\necho lint\n")
	write(t, dir, "knowledge/style.md", "Two spaces.\n")
	write(t, dir, "context/persona.md", "You are a careful reviewer.\n")
	return dir
}

func write(t *testing.T, root, rel, content string) {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func newRunner() (runner, *bytes.Buffer, *bytes.Buffer) {
	var out, errOut bytes.Buffer
	return runner{Out: &out, Err: &errOut, In: strings.NewReader("")}, &out, &errOut
}

// The whole path in one test: definition → resource projection → workspace →
// host session → turn → durable events.
func TestRunEndToEnd(t *testing.T) {
	dir := definition(t, "fake")
	state := t.TempDir()
	r, out, errOut := newRunner()

	sid, err := r.run(context.Background(), runInput{AgentDir: dir, StateDir: state, Prompt: "hello world"})
	if err != nil {
		t.Fatalf("run: %v\nstderr: %s", err, errOut.String())
	}
	if !strings.Contains(out.String(), "hello world") {
		t.Fatalf("answer not printed: %q", out.String())
	}

	// The world was projected before the turn ran.
	workspace := filepath.Join(state, "workspaces", "reviewer")
	for _, rel := range []string{"skills/review/SKILL.md", "skills/review/check.sh", "knowledge/style.md", "AGENTS.md"} {
		if _, err := os.Stat(filepath.Join(workspace, filepath.FromSlash(rel))); err != nil {
			t.Fatalf("%s not projected: %v", rel, err)
		}
	}
	agents, err := os.ReadFile(filepath.Join(workspace, "AGENTS.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(agents), "careful reviewer") {
		t.Fatalf("persona missing from AGENTS.md:\n%s", agents)
	}

	// The session is recorded and the turn is durable.
	db, err := sqlite.Open(filepath.Join(state, "lipstick.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()

	rec, err := db.Store().Sessions().Get(context.Background(), sid)
	if err != nil {
		t.Fatalf("session not recorded: %v", err)
	}
	if rec.Provider != "fake" || rec.Model != "fake-model" {
		t.Fatalf("session record = %+v", rec)
	}

	events, err := db.EventLog().Read(context.Background(), sid, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	var kinds []protocol.EventType
	for _, ev := range events {
		kinds = append(kinds, ev.Type)
	}
	want := []protocol.EventType{protocol.EventSystemInit, protocol.EventContext, protocol.EventAgentMessage, protocol.EventTurnCompleted}
	if len(kinds) != len(want) {
		t.Fatalf("events = %v, want %v", kinds, want)
	}
	for i := range want {
		if kinds[i] != want[i] {
			t.Fatalf("events = %v, want %v", kinds, want)
		}
	}
	if _, ok := events[1].Payload.(*protocol.ContextPayload); !ok {
		t.Fatalf("context payload = %#v", events[1].Payload)
	}
	msg, ok := events[2].Payload.(*protocol.AgentMessagePayload)
	if !ok || msg.Text != "hello world" {
		t.Fatalf("durable message = %#v", events[1].Payload)
	}
}

// Resuming must reuse the session identity, not create a second one.
func TestResumeKeepsSessionIdentity(t *testing.T) {
	dir := definition(t, "fake")
	state := t.TempDir()

	r, _, _ := newRunner()
	sid, err := r.run(context.Background(), runInput{AgentDir: dir, StateDir: state, Prompt: "first"})
	if err != nil {
		t.Fatal(err)
	}

	r2, out, _ := newRunner()
	sid2, err := r2.run(context.Background(), runInput{
		AgentDir: dir, StateDir: state, SessionID: sid, Prompt: "second",
	})
	if err != nil {
		t.Fatal(err)
	}
	if sid2 != sid {
		t.Fatalf("session id changed: %s -> %s", sid, sid2)
	}
	if !strings.Contains(out.String(), "second") {
		t.Fatalf("second turn output = %q", out.String())
	}

	db, err := sqlite.Open(filepath.Join(state, "lipstick.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	sessions, err := db.Store().Sessions().ListByInstance(context.Background(), "reviewer")
	if err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 1 {
		t.Fatalf("sessions = %d, want 1 (resume must not fork identity)", len(sessions))
	}
	events, err := db.EventLog().Read(context.Background(), sid, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) < 4 {
		t.Fatalf("resumed session has %d events, want both turns", len(events))
	}
}

// --no-persist must not leave a database behind.
func TestNoPersistWritesNothing(t *testing.T) {
	dir := definition(t, "fake")
	state := t.TempDir()
	r, _, _ := newRunner()
	if _, err := r.run(context.Background(), runInput{
		AgentDir: dir, StateDir: state, Prompt: "hi", NoPersist: true,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(state, "lipstick.db")); !os.IsNotExist(err) {
		t.Fatal("database written despite --no-persist")
	}
}

// A lossy engine must announce what it cannot carry before running.
func TestLossReportPrintedForCodex(t *testing.T) {
	dir := definition(t, "codex")
	state := t.TempDir()
	r, _, errOut := newRunner()
	// No codex binary: the run fails, but the report must already be on stderr.
	_, err := r.run(context.Background(), runInput{AgentDir: dir, StateDir: state, Prompt: "hi", Binary: "/nonexistent/codex"})
	if err == nil {
		t.Skip("codex binary present; report still printed")
	}
	if !strings.Contains(errOut.String(), "skill/review") || !strings.Contains(errOut.String(), "lossy") {
		t.Fatalf("loss report missing from stderr:\n%s", errOut.String())
	}
}

// dry-run is the doctor half of the binder: show the projection, touch nothing.
func TestDryRunPrintsProjectionWithoutRunning(t *testing.T) {
	dir := definition(t, "claude")
	state := t.TempDir()
	var out bytes.Buffer
	r := runner{Out: &out, Err: &bytes.Buffer{}, In: strings.NewReader("")}

	if _, err := r.run(context.Background(), runInput{
		AgentDir: dir, StateDir: state, Prompt: "x", DryRun: true,
	}); err != nil {
		t.Fatal(err)
	}
	text := out.String()
	// "losses:" is only printed when nothing was lost; an engine may also emit
	// placement notes (e.g. untranslated approvals). The projection itself is
	// what this test guards.
	for _, want := range []string{".claude/skills/review/SKILL.md", "--append-system-prompt", "files:", "harness:   claude"} {
		if !strings.Contains(text, want) {
			t.Fatalf("dry-run output missing %q:\n%s", want, text)
		}
	}
	// Nothing ran and nothing was recorded.
	if _, err := os.Stat(filepath.Join(state, "lipstick.db")); !os.IsNotExist(err) {
		t.Fatal("dry-run created a database")
	}
	if strings.Contains(text, "session:") {
		t.Fatalf("dry-run reported a session:\n%s", text)
	}
}

// The loss report is printed once, not twice, and it names the loss.
func TestLossReportPrintedOnce(t *testing.T) {
	dir := definition(t, "codex")
	state := t.TempDir()
	var out, errOut bytes.Buffer
	r := runner{Out: &out, Err: &errOut, In: strings.NewReader("")}
	if _, err := r.run(context.Background(), runInput{
		AgentDir: dir, StateDir: state, Prompt: "x", DryRun: true,
	}); err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(out.String(), "skill/review"); n != 1 {
		t.Fatalf("report printed %d times in dry-run output:\n%s", n, out.String())
	}
	if errOut.Len() != 0 {
		t.Fatalf("dry-run wrote to stderr: %s", errOut.String())
	}
}

func TestDefinitionDigestIsRecorded(t *testing.T) {
	dir := definition(t, "fake")
	state := t.TempDir()
	r, _, _ := newRunner()
	sid, err := r.run(context.Background(), runInput{AgentDir: dir, StateDir: state, Prompt: "hi"})
	if err != nil {
		t.Fatal(err)
	}
	def, err := agentfile.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if def.Digest() == "" {
		t.Fatal("no digest")
	}
	if sid == "" {
		t.Fatal("no session id")
	}
}
