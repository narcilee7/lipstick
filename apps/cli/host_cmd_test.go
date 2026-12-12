package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInitDoctorInstallAndMachines(t *testing.T) {
	t.Setenv("LIPSTICK_CREDENTIAL_BACKEND", "file")
	dir := t.TempDir()
	out, err := runCLI(t, "init", dir, "--kind", "personal")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "personal") {
		t.Fatalf("init output = %q", out)
	}
	if _, err := os.Stat(filepath.Join(dir, "agent.yaml")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "skills", "notes", "SKILL.md")); err != nil {
		t.Fatal(err)
	}
	if _, err := runCLI(t, "init", dir); err == nil {
		t.Fatal("init over an existing agent was accepted")
	}

	agent := t.TempDir()
	if err := os.WriteFile(filepath.Join(agent, "agent.yaml"), []byte("name: daemon\nharness: fake\nenv:\n  TOKEN: ${secret:lab}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	stateDir := t.TempDir()
	out, err = runCLI(t, "doctor", "--agent", agent, "--state", stateDir)
	if err == nil || !strings.Contains(out, "missing lab") {
		t.Fatalf("doctor err=%v out=%q", err, out)
	}
	if _, err := runCLI(t, "secrets", "set", "lab", "--value", "tok", "--state", stateDir); err != nil {
		t.Fatal(err)
	}
	out, err = runCLI(t, "doctor", "--agent", agent, "--state", stateDir)
	if err != nil || !strings.Contains(out, "secrets: ok") {
		t.Fatalf("doctor err=%v out=%q", err, out)
	}

	skill := t.TempDir()
	if err := os.WriteFile(filepath.Join(skill, "SKILL.md"), []byte("# Review\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// install skill uses the directory base name.
	named := filepath.Join(t.TempDir(), "review")
	if err := os.Mkdir(named, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(named, "SKILL.md"), []byte("# Review\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := runCLI(t, "install", "skill", named, "--agent", agent); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(agent, "skills", "review", "SKILL.md")); err != nil {
		t.Fatal(err)
	}

	dest := filepath.Join(t.TempDir(), "copy")
	if _, err := runCLI(t, "install", "agent", agent, dest); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dest, "agent.yaml")); err != nil {
		t.Fatal(err)
	}

	if _, err := runCLI(t, "machines", "add", "lab", "me@lab.example", "--state", stateDir); err != nil {
		t.Fatal(err)
	}
	out, err = runCLI(t, "machines", "--agent", agent, "--state", stateDir)
	if err != nil || !strings.Contains(out, "lab") || !strings.Contains(out, "me@lab.example") {
		t.Fatalf("machines err=%v out=%q", err, out)
	}

	archive := filepath.Join(t.TempDir(), "state.tar.gz")
	if _, err := runCLI(t, "state", "export", "--state", stateDir, "--file", archive); err != nil {
		t.Fatal(err)
	}
	other := t.TempDir()
	if _, err := runCLI(t, "state", "import", "--state", other, "--file", archive); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(other, "credentials.json")); err != nil {
		t.Fatal(err)
	}
}
