package serve_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lipstick-dev/lipstick/apps/cli/internal/serve"
	"github.com/lipstick-dev/lipstick/channel"
	channelfake "github.com/lipstick-dev/lipstick/channel/fake"
	"github.com/lipstick-dev/lipstick/compose"
	"github.com/lipstick-dev/lipstick/memory"
	"github.com/lipstick-dev/lipstick/protocol"
	"github.com/lipstick-dev/lipstick/state"
	"github.com/lipstick-dev/lipstick/storage"
)

func definition(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	write(t, dir, "agent.yaml", "name: daemon\nharness: fake\nmodel: fake-model\n")
	write(t, dir, "context/persona.md", "You are reachable from a phone.\n")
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

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func textInbound(from, text string) channel.Inbound {
	return channel.Inbound{
		MessageID: "m-" + text,
		Channel:   "fake",
		Surface:   channel.Surface{Kind: channel.SurfaceDM, ID: from},
		From:      channel.Identity{Channel: "fake", User: from},
		Blocks:    []protocol.Block{{Type: protocol.BlockText, Text: text}},
	}
}

func waitForText(t *testing.T, ch *channelfake.Channel, want string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		for _, out := range ch.Sent() {
			if strings.Contains(out.Text(), want) {
				return
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	var got []string
	for _, out := range ch.Sent() {
		got = append(got, out.Text())
	}
	t.Fatalf("no outbound containing %q; sent: %v", want, got)
}

// An inbound IM message reaches the pipeline, and the answer comes back out on
// the same channel. This is the Phase-03 main line minus the phone.
func TestServeAnswersInboundOnChannel(t *testing.T) {
	dir := definition(t)
	state := t.TempDir()
	ch := channelfake.New(channelfake.Options{Caps: channelfake.AllCaps()})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var log lockedBuffer
	done := make(chan error, 1)
	go func() {
		done <- serve.Run(ctx, serve.Config{
			Options:       compose.Options{AgentDir: dir, StateDir: state, Version: "test"},
			Channels:      []channel.Channel{ch},
			OwnerIdentity: channel.Identity{Channel: "fake", User: "owner"},
			Notify:        &log,
		})
	}()

	if !ch.WaitReady(5 * time.Second) {
		t.Fatalf("channel did not start; log:\n%s", log.String())
	}
	if err := ch.Deliver(textInbound("owner", "hello daemon")); err != nil {
		t.Fatal(err)
	}
	waitForText(t, ch, "hello daemon")

	// Shutdown closes sessions (memory capture) and returns cleanly.
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("serve returned %v; log:\n%s", err, log.String())
		}
	case <-time.After(15 * time.Second):
		t.Fatalf("serve did not stop; log:\n%s", log.String())
	}

	daily, err := filepath.Glob(filepath.Join(state, "memory", "daemon", "memory", "*.md"))
	if err != nil || len(daily) == 0 {
		t.Fatalf("memory not captured on shutdown: %v %v", daily, err)
	}
}

// Unknown identities never reach the agent.
func TestServeRejectsUnpairedIdentity(t *testing.T) {
	dir := definition(t)
	state := t.TempDir()
	ch := channelfake.New(channelfake.Options{Caps: channelfake.AllCaps()})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var log lockedBuffer
	done := make(chan error, 1)
	go func() {
		done <- serve.Run(ctx, serve.Config{
			Options:       compose.Options{AgentDir: dir, StateDir: state, Version: "test"},
			Channels:      []channel.Channel{ch},
			OwnerIdentity: channel.Identity{Channel: "fake", User: "owner"},
			Notify:        &log,
		})
	}()
	if !ch.WaitReady(5 * time.Second) {
		t.Fatalf("channel did not start; log:\n%s", log.String())
	}

	if err := ch.Deliver(textInbound("stranger", "let me in")); err != nil {
		t.Fatal(err)
	}

	// The stranger is told pairing is required; the agent never answers.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		for _, out := range ch.Sent() {
			if strings.Contains(out.Text(), "let me in") {
				t.Fatalf("agent answered an unpaired identity: %q", out.Text())
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !strings.Contains(log.String(), "pairing requested") {
		t.Fatalf("operator was not told about the pairing request:\n%s", log.String())
	}

	cancel()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("serve did not stop")
	}
}

type countingDreamer struct {
	mu    sync.Mutex
	calls int
}

func (d *countingDreamer) Consolidate(context.Context, memory.DreamRequest) (memory.Consolidation, error) {
	d.mu.Lock()
	d.calls++
	d.mu.Unlock()
	return memory.Consolidation{Curated: []byte("# Memory\n- consolidated by dream\n")}, nil
}

func (d *countingDreamer) count() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.calls
}

// Dreaming runs off the critical path: a ticker asks the memory store for one
// pass, and the store persists whatever the dreamer proposes.
func TestDreamingRunsOnInterval(t *testing.T) {
	dir := definition(t)
	state := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Seed a daily log so Dream has material; an empty scope is skipped by
	// design (no model call for nothing).
	seed, err := memory.Open(filepath.Join(state, "memory", "daemon"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := seed.AppendDaily(ctx, memory.Entry{
		At:         time.Now(),
		Text:       "user: ship on Friday",
		Provenance: memory.Provenance{Source: memory.SourceUser, Trust: memory.Trusted},
	}); err != nil {
		t.Fatal(err)
	}

	ch := channelfake.New(channelfake.Options{Caps: channelfake.AllCaps()})
	dreamer := &countingDreamer{}
	var log lockedBuffer
	done := make(chan error, 1)
	go func() {
		done <- serve.Run(ctx, serve.Config{
			Options:       compose.Options{AgentDir: dir, StateDir: state, Version: "test"},
			Channels:      []channel.Channel{ch},
			OwnerIdentity: channel.Identity{Channel: "fake", User: "owner"},
			DreamEvery:    50 * time.Millisecond,
			Dreamer:       dreamer,
			Notify:        &log,
		})
	}()

	if !ch.WaitReady(5 * time.Second) {
		t.Fatalf("channel did not start; log:\n%s", log.String())
	}
	deadline := time.Now().Add(8 * time.Second)
	for dreamer.count() == 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if dreamer.count() == 0 {
		t.Fatalf("dream never ran; log:\n%s", log.String())
	}
	deadline = time.Now().Add(8 * time.Second)
	var told bool
	for !told && time.Now().Before(deadline) {
		for _, out := range ch.Sent() {
			if strings.Contains(out.Text(), "Memory consolidated") && out.To.User == "owner" {
				told = true
			}
		}
		if !told {
			time.Sleep(20 * time.Millisecond)
		}
	}
	if !told {
		t.Fatalf("owner was not told; sent=%+v log:\n%s", ch.Sent(), log.String())
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("serve returned %v; log:\n%s", err, log.String())
		}
	case <-time.After(15 * time.Second):
		t.Fatalf("serve did not stop; log:\n%s", log.String())
	}

	curated, err := os.ReadFile(filepath.Join(state, "memory", "daemon", "MEMORY.md"))
	if err != nil {
		t.Fatalf("curated memory missing: %v", err)
	}
	if !strings.Contains(string(curated), "consolidated by dream") {
		t.Fatalf("dream result not persisted:\n%s", curated)
	}
}

func TestStartupTellsTheOwnerAboutPreviousSessions(t *testing.T) {
	dir := definition(t)
	stateDir := t.TempDir()
	db, err := state.Open(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := db.Store().Sessions().Upsert(context.Background(), storage.SessionRecord{
		ID: "old", AgentInstanceID: "daemon", Name: "daemon", CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch := channelfake.New(channelfake.Options{Caps: channelfake.AllCaps()})
	var log lockedBuffer
	done := make(chan error, 1)
	go func() {
		done <- serve.Run(ctx, serve.Config{
			Options:       compose.Options{AgentDir: dir, StateDir: stateDir, Version: "test"},
			Channels:      []channel.Channel{ch},
			OwnerIdentity: channel.Identity{Channel: "fake", User: "owner"},
			Notify:        &log,
		})
	}()
	if !ch.WaitReady(5 * time.Second) {
		t.Fatalf("channel did not start; log:\n%s", log.String())
	}
	deadline := time.Now().Add(5 * time.Second)
	var told bool
	for !told && time.Now().Before(deadline) {
		for _, out := range ch.Sent() {
			if strings.Contains(out.Text(), "still here") && out.To.User == "owner" {
				told = true
			}
		}
		if !told {
			time.Sleep(20 * time.Millisecond)
		}
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("serve returned %v; log:\n%s", err, log.String())
		}
	case <-time.After(15 * time.Second):
		t.Fatal("serve did not stop")
	}
	if !told {
		t.Fatalf("owner was not told about the previous session; sent=%+v log:\n%s", ch.Sent(), log.String())
	}
}

func TestServeHTTPWithoutAChannel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var log lockedBuffer
	done := make(chan error, 1)
	go func() {
		done <- serve.Run(ctx, serve.Config{
			Options:  compose.Options{AgentDir: definition(t), StateDir: t.TempDir(), Version: "test"},
			HTTPAddr: "127.0.0.1:0",
			Notify:   &log,
		})
	}()
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(log.String(), "http on") && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if !strings.Contains(log.String(), "http on") {
		t.Fatalf("http face did not start; log:\n%s", log.String())
	}
	if err := serve.Run(context.Background(), serve.Config{
		Options: compose.Options{AgentDir: definition(t), StateDir: t.TempDir(), Version: "test"},
	}); err == nil {
		t.Fatal("serve with neither a channel nor HTTP was accepted")
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("serve returned %v; log:\n%s", err, log.String())
		}
	case <-time.After(15 * time.Second):
		t.Fatal("serve did not stop")
	}
}

func TestOwnerManagesMemoryFromTheChannel(t *testing.T) {
	dir := definition(t)
	stateDir := t.TempDir()
	seed, err := memory.Open(filepath.Join(stateDir, "memory", "daemon"))
	if err != nil {
		t.Fatal(err)
	}
	if err := seed.Curate(context.Background(), []byte("the password is swordfish"), memory.Provenance{
		Source: memory.SourceUser, Trust: memory.Trusted,
	}); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch := channelfake.New(channelfake.Options{Caps: channelfake.AllCaps()})
	var log lockedBuffer
	done := make(chan error, 1)
	go func() {
		done <- serve.Run(ctx, serve.Config{
			Options:       compose.Options{AgentDir: dir, StateDir: stateDir, Version: "test"},
			Channels:      []channel.Channel{ch},
			OwnerIdentity: channel.Identity{Channel: "fake", User: "owner"},
			Notify:        &log,
		})
	}()
	if !ch.WaitReady(5 * time.Second) {
		t.Fatalf("channel did not start; log:\n%s", log.String())
	}
	if err := ch.Deliver(textInbound("owner", "memory")); err != nil {
		t.Fatal(err)
	}
	waitForText(t, ch, "swordfish")
	if err := ch.Deliver(textInbound("owner", "forget swordfish")); err != nil {
		t.Fatal(err)
	}
	waitForText(t, ch, "Forgot 1")
	if err := ch.Deliver(textInbound("owner", "memory set likes tea")); err != nil {
		t.Fatal(err)
	}
	waitForText(t, ch, "Memory updated")
	if err := ch.Deliver(textInbound("owner", "memory")); err != nil {
		t.Fatal(err)
	}
	waitForText(t, ch, "likes tea")

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("serve returned %v; log:\n%s", err, log.String())
		}
	case <-time.After(15 * time.Second):
		t.Fatal("serve did not stop")
	}
}

func TestOwnerSeesStatusAndCanHandOff(t *testing.T) {
	dir := definition(t)
	beta := t.TempDir()
	write(t, beta, "agent.yaml", "name: beta\nharness: fake\nmodel: fake-model\n")
	write(t, beta, "context/persona.md", "You are the other one.\n")
	stateDir := t.TempDir()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch := channelfake.New(channelfake.Options{Caps: channelfake.AllCaps()})
	var log lockedBuffer
	done := make(chan error, 1)
	go func() {
		done <- serve.Run(ctx, serve.Config{
			Options:       compose.Options{AgentDir: dir, StateDir: stateDir, Version: "test"},
			Agents:        []string{beta},
			Channels:      []channel.Channel{ch},
			OwnerIdentity: channel.Identity{Channel: "fake", User: "owner"},
			Notify:        &log,
		})
	}()
	if !ch.WaitReady(5 * time.Second) {
		t.Fatalf("channel did not start; log:\n%s", log.String())
	}
	if err := ch.Deliver(textInbound("owner", "status")); err != nil {
		t.Fatal(err)
	}
	waitForText(t, ch, "daemon: idle")
	if err := ch.Deliver(textInbound("owner", "handoff beta take the deploy")); err != nil {
		t.Fatal(err)
	}
	waitForText(t, ch, "Handed to beta")
	note, err := os.ReadFile(filepath.Join(stateDir, "inbox", "beta"))
	if err != nil || !strings.Contains(string(note), "take the deploy") {
		t.Fatalf("inbox = %q err=%v", note, err)
	}
	if err := ch.Deliver(textInbound("owner", "@beta hello beta")); err != nil {
		t.Fatal(err)
	}
	waitForText(t, ch, "hello beta")

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("serve returned %v; log:\n%s", err, log.String())
		}
	case <-time.After(20 * time.Second):
		t.Fatal("serve did not stop")
	}
}
