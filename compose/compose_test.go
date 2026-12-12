package compose_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lipstick-dev/lipstick/compose"
	"github.com/lipstick-dev/lipstick/credential"
	"github.com/lipstick-dev/lipstick/protocol"
	statelayout "github.com/lipstick-dev/lipstick/state"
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

func drain(t *testing.T, ch <-chan protocol.Event) []protocol.Event {
	t.Helper()
	var out []protocol.Event
	timeout := time.After(5 * time.Second)
	for {
		select {
		case ev, ok := <-ch:
			if !ok {
				return out
			}
			out = append(out, ev)
			if ev.Type == protocol.EventTurnCompleted {
				return out
			}
		case <-timeout:
			t.Fatalf("timed out after %d events", len(out))
		}
	}
}

func TestStartProjectsWorkspaceAndRecordsSession(t *testing.T) {
	dir := definition(t, "fake")
	state := t.TempDir()

	prep, err := compose.Prepare(compose.Options{AgentDir: dir, StateDir: state, Prompt: "hello world"})
	if err != nil {
		t.Fatal(err)
	}
	proj := prep.Projection()
	// fake has no MCP file, so the tool plane is lossy: the report must say so
	// before anything runs.
	if proj.Harness != "fake" || proj.Report.Empty() {
		t.Fatalf("projection = harness %q report empty %v", proj.Harness, proj.Report.Empty())
	}

	sess, err := compose.Start(context.Background(), prep, compose.Options{AgentDir: dir, StateDir: state, Prompt: "hello world"})
	if err != nil {
		t.Fatal(err)
	}
	events := drain(t, sess.Events)
	if len(events) == 0 || events[len(events)-1].Type != protocol.EventTurnCompleted {
		t.Fatalf("events = %v", events)
	}
	if err := sess.Close(context.Background()); err != nil {
		t.Fatal(err)
	}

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

	db, err := sqlite.Open(filepath.Join(state, "lipstick.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	rec, err := db.Store().Sessions().Get(context.Background(), sess.ID)
	if err != nil {
		t.Fatalf("session not recorded: %v", err)
	}
	if rec.Provider != "fake" || rec.Model != "fake-model" {
		t.Fatalf("session record = %+v", rec)
	}
	durable, err := db.EventLog().Read(context.Background(), sess.ID, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	kinds := make([]protocol.EventType, 0, len(durable))
	for _, ev := range durable {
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
	if msg, ok := durable[2].Payload.(*protocol.AgentMessagePayload); !ok || msg.Text != "hello world" {
		t.Fatalf("durable message = %#v", durable[2].Payload)
	}

	// The turn was recorded into the durable memory scope on Close.
	daily, err := filepath.Glob(filepath.Join(state, "memory", "reviewer", "memory", "*.md"))
	if err != nil || len(daily) == 0 {
		t.Fatalf("memory daily log missing: %v %v", daily, err)
	}
	body, err := os.ReadFile(daily[0])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), "hello world") {
		t.Fatalf("turn not recorded into memory:\n%s", body)
	}
}

// A dry run must answer without creating a workspace, a database or a socket.
func TestProjectHasNoSideEffects(t *testing.T) {
	dir := definition(t, "claude")
	state := t.TempDir()

	proj, err := compose.Project(context.Background(), compose.Options{
		AgentDir: dir, StateDir: state, Prompt: "x",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(proj.Files) == 0 || proj.SnapshotDigest == "" {
		t.Fatalf("projection = %+v", proj)
	}
	if _, err := os.Stat(filepath.Join(state, "lipstick.db")); !os.IsNotExist(err) {
		t.Fatal("project created a database")
	}
	if _, err := os.Stat(proj.Workspace); !os.IsNotExist(err) {
		t.Fatalf("project created the workspace: %v", err)
	}
}

func TestResumeKeepsSessionIdentity(t *testing.T) {
	dir := definition(t, "fake")
	state := t.TempDir()
	ctx := context.Background()

	run := func(prompt, sessionID string) *compose.Session {
		t.Helper()
		prep, err := compose.Prepare(compose.Options{AgentDir: dir, StateDir: state, SessionID: sessionID, Prompt: prompt})
		if err != nil {
			t.Fatal(err)
		}
		sess, err := compose.Start(ctx, prep, compose.Options{
			AgentDir: dir, StateDir: state, SessionID: sessionID, Prompt: prompt,
		})
		if err != nil {
			t.Fatal(err)
		}
		drain(t, sess.Events)
		if err := sess.Close(ctx); err != nil {
			t.Fatal(err)
		}
		return sess
	}

	first := run("first", "")
	second := run("second", first.ID)
	if second.ID != first.ID {
		t.Fatalf("session id changed: %s -> %s", first.ID, second.ID)
	}

	db, err := sqlite.Open(filepath.Join(state, "lipstick.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	sessions, err := db.Store().Sessions().ListByInstance(ctx, "reviewer")
	if err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 1 {
		t.Fatalf("sessions = %d, want 1 (resume must not fork identity)", len(sessions))
	}
}

func TestNoPersistLeavesNoDatabase(t *testing.T) {
	dir := definition(t, "fake")
	state := t.TempDir()
	ctx := context.Background()

	prep, err := compose.Prepare(compose.Options{AgentDir: dir, StateDir: state, Prompt: "hi", NoPersist: true})
	if err != nil {
		t.Fatal(err)
	}
	sess, err := compose.Start(ctx, prep, compose.Options{AgentDir: dir, StateDir: state, Prompt: "hi", NoPersist: true})
	if err != nil {
		t.Fatal(err)
	}
	drain(t, sess.Events)
	if err := sess.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(state, "lipstick.db")); !os.IsNotExist(err) {
		t.Fatal("database written despite NoPersist")
	}
}

// Close is idempotent: a command that defers it and also closes explicitly must
// not double-capture or panic.
func TestCloseIsIdempotent(t *testing.T) {
	dir := definition(t, "fake")
	state := t.TempDir()
	ctx := context.Background()

	prep, err := compose.Prepare(compose.Options{AgentDir: dir, StateDir: state, Prompt: "hi"})
	if err != nil {
		t.Fatal(err)
	}
	sess, err := compose.Start(ctx, prep, compose.Options{AgentDir: dir, StateDir: state, Prompt: "hi"})
	if err != nil {
		t.Fatal(err)
	}
	drain(t, sess.Events)
	if err := sess.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if err := sess.Close(ctx); err != nil {
		t.Fatalf("second Close = %v", err)
	}
}

// The projection is where a lossy engine announces its losses; the command
// layer prints it before a run that may fail to spawn.
func TestLossyEngineAppearsInProjection(t *testing.T) {
	dir := definition(t, "codex")
	prep, err := compose.Prepare(compose.Options{AgentDir: dir, StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	report := prep.Projection().Report.String()
	if !strings.Contains(report, "skill/review") || !strings.Contains(report, "lossy") {
		t.Fatalf("report = %q", report)
	}
}

func TestStartRequiresReferencedSecrets(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	write(t, dir, "agent.yaml", "name: secretive\nharness: fake\nenv:\n  TOKEN: ${secret:DEPLOY}\n")
	stateDir := t.TempDir()
	opts := compose.Options{AgentDir: dir, StateDir: stateDir}

	if _, err := compose.StartNew(ctx, opts); err == nil || !strings.Contains(err.Error(), "credential") {
		t.Fatalf("missing secret err = %v", err)
	}

	store, err := credential.OpenFile(statelayout.CredentialsPath(stateDir))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Set(ctx, "DEPLOY", "s3cret"); err != nil {
		t.Fatal(err)
	}
	sess, err := compose.StartNew(ctx, opts)
	if err != nil {
		t.Fatalf("start with secret: %v", err)
	}
	if err := sess.Close(ctx); err != nil {
		t.Fatal(err)
	}
}
