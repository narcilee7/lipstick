package agent_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lipstick-dev/lipstick/agent"
	"github.com/lipstick-dev/lipstick/agentfile"
)

func writeDef(t *testing.T, content string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "agent.yaml"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestLoadYAML(t *testing.T) {
	dir := writeDef(t, `
name: reviewer
harness: claude
model: anthropic/claude-sonnet-4
workspace: spaces/reviewer
approvals: ask
env:
  GIT_AUTHOR_NAME: lipstick
`)
	def, err := agentfile.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if def.Name != "reviewer" || def.Harness != "claude" {
		t.Fatalf("definition = %+v", def)
	}
	if def.Model != "anthropic/claude-sonnet-4" || def.Workspace != "spaces/reviewer" {
		t.Fatalf("definition = %+v", def)
	}
	if def.Env["GIT_AUTHOR_NAME"] != "lipstick" {
		t.Fatalf("env = %v", def.Env)
	}
	if def.Digest() == "" {
		t.Fatal("no digest")
	}
}

// A typo in a field name must fail: silently ignoring it gives the agent a
// configuration the author never wrote.
func TestUnknownFieldIsRejected(t *testing.T) {
	dir := writeDef(t, "name: x\nharness: pi\nnot_a_field: typo\n")
	if _, err := agentfile.Load(dir); err == nil {
		t.Fatal("unknown field accepted")
	}
}

func TestValidation(t *testing.T) {
	cases := map[string]string{
		"missing name":    "harness: pi\n",
		"missing harness": "name: x\n",
		"bad approvals":   "name: x\nharness: pi\napprovals: maybe\n",
		"bad env name":    "name: x\nharness: pi\nenv:\n  \"A=B\": v\n",
		"good":            "name: x\nharness: pi\n",
	}
	for name, content := range cases {
		dir := writeDef(t, content)
		_, err := agentfile.Load(dir)
		wantErr := name != "good"
		if wantErr && err == nil {
			t.Fatalf("%s: accepted", name)
		}
		if !wantErr && err != nil {
			t.Fatalf("%s: rejected: %v", name, err)
		}
	}
}

func TestDefaultsApprovalsToAsk(t *testing.T) {
	def, err := agentfile.Load(writeDef(t, "name: x\nharness: pi\n"))
	if err != nil {
		t.Fatal(err)
	}
	if def.ApprovalsMode() != agent.ApprovalsAsk {
		t.Fatalf("approvals = %q, want ask", def.ApprovalsMode())
	}
}

// The digest identifies a configuration snapshot: an edited definition must not
// look like the same agent that ran last month.
func TestDigestTracksConfiguration(t *testing.T) {
	a, err := agentfile.Load(writeDef(t, "name: x\nharness: pi\nmodel: a\n"))
	if err != nil {
		t.Fatal(err)
	}
	b, err := agentfile.Load(writeDef(t, "name: x\nharness: pi\nmodel: b\n"))
	if err != nil {
		t.Fatal(err)
	}
	if a.Digest() == b.Digest() {
		t.Fatal("digest ignored the model change")
	}
	c, err := agentfile.Load(writeDef(t, "name: x\nharness: pi\nmodel: a\n"))
	if err != nil {
		t.Fatal(err)
	}
	if a.Digest() != c.Digest() {
		t.Fatal("digest is not stable for identical configuration")
	}
}

func TestExplicitFilePath(t *testing.T) {
	dir := writeDef(t, "name: x\nharness: pi\n")
	def, err := agentfile.Load(filepath.Join(dir, "agent.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if def.Dir != dir {
		t.Fatalf("Dir = %q, want %q", def.Dir, dir)
	}
}

func TestMissingDefinition(t *testing.T) {
	_, err := agentfile.Load(t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "no definition file") {
		t.Fatalf("err = %v", err)
	}
}

func TestSandboxPolicyIsParsedAndDigested(t *testing.T) {
	dir := writeDef(t, `
name: sandboxed
harness: pi
sandbox:
  filesystem: workspace-write
  network: allowlist
  allowlist: ["localhost:8080"]
  enforcement: host
`)
	def, err := agentfile.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if def.Sandbox == nil {
		t.Fatal("sandbox block was ignored")
	}
	if def.Sandbox.Filesystem != "workspace-write" || def.Sandbox.Network != "allowlist" {
		t.Fatalf("sandbox = %+v", def.Sandbox)
	}

	other, err := agentfile.Load(writeDef(t, "name: sandboxed\nharness: pi\n"))
	if err != nil {
		t.Fatal(err)
	}
	if def.Digest() == other.Digest() {
		t.Fatal("digest ignored the sandbox policy: two sessions with different isolation look identical")
	}
}

func TestInvalidSandboxPolicyIsRejected(t *testing.T) {
	dir := writeDef(t, `
name: broken
harness: pi
sandbox:
  filesystem: writable-ish
  network: off
`)
	if _, err := agentfile.Load(dir); err == nil {
		t.Fatal("unknown filesystem mode was accepted")
	}
}

func TestEnvironmentsAreParsedValidatedAndDigested(t *testing.T) {
	dir := writeDef(t, `
name: multi
harness: pi
environments:
  - kind: browser
    name: web
    browser:
      visible: false
  - kind: ssh
    name: prod
    ssh:
      addr: bastion.example.com:22
      user: deploy
      key_file: ~/.ssh/id_ed25519
      root: /srv/app
  - kind: computer
    name: computer
    computer:
      headless: true
`)
	def, err := agentfile.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(def.Environments) != 3 {
		t.Fatalf("environments = %+v", def.Environments)
	}
	if def.Environments[1].SSH.Addr != "bastion.example.com:22" {
		t.Fatalf("ssh = %+v", def.Environments[1].SSH)
	}

	plain, err := agentfile.Load(writeDef(t, "name: multi\nharness: pi\n"))
	if err != nil {
		t.Fatal(err)
	}
	if def.Digest() == plain.Digest() {
		t.Fatal("digest ignored the declared environments")
	}
}

func TestInvalidEnvironmentsAreRejected(t *testing.T) {
	cases := map[string]string{
		"missing name":   "name: a\nharness: pi\nenvironments:\n  - kind: browser\n",
		"duplicate name": "name: a\nharness: pi\nenvironments:\n  - {kind: browser, name: web}\n  - {kind: mcp, name: web, mcp: {command: [echo]}}\n",
		"bad ssh":        "name: a\nharness: pi\nenvironments:\n  - {kind: ssh, name: prod, ssh: {addr: host}}\n",
		"bad kind":       "name: a\nharness: pi\nenvironments:\n  - {kind: toaster, name: t}\n",
		"mcp no source":  "name: a\nharness: pi\nenvironments:\n  - {kind: mcp, name: tools}\n",
	}
	for name, content := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := agentfile.Load(writeDef(t, content)); err == nil {
				t.Fatal("invalid environment was accepted")
			}
		})
	}
}

func TestApprovalPolicyParsedAndDigested(t *testing.T) {
	dir := writeDef(t, `
name: ruled
harness: pi
approvals: ask
approval_policy:
  allow: ["git status", "make test"]
  deny: ["rm -rf"]
`)
	def, err := agentfile.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if def.ApprovalPolicy == nil || len(def.ApprovalPolicy.Deny) != 1 {
		t.Fatalf("policy = %+v", def.ApprovalPolicy)
	}

	plain, err := agentfile.Load(writeDef(t, "name: ruled\nharness: pi\n"))
	if err != nil {
		t.Fatal(err)
	}
	if def.Digest() == plain.Digest() {
		t.Fatal("digest ignored the approval policy")
	}

	bad := writeDef(t, "name: ruled\nharness: pi\napproval_policy:\n  allow: [\"\"]\n")
	if _, err := agentfile.Load(bad); err == nil {
		t.Fatal("empty policy prefix was accepted")
	}
}

func TestAPIVersionIsValidatedAndHashed(t *testing.T) {
	v1, err := agentfile.Load(writeDef(t, "apiVersion: v1\nname: a\nharness: pi\n"))
	if err != nil {
		t.Fatal(err)
	}
	implicit, err := agentfile.Load(writeDef(t, "name: a\nharness: pi\n"))
	if err != nil {
		t.Fatal(err)
	}
	if v1.Digest() != implicit.Digest() {
		t.Fatal("explicit v1 and implicit v1 should be the same identity")
	}
	if _, err := agentfile.Load(writeDef(t, "apiVersion: v2\nname: a\nharness: pi\n")); err == nil {
		t.Fatal("unknown apiVersion was accepted")
	}
}

func TestSecretReferencesArePartOfIdentityNotValues(t *testing.T) {
	a, err := agentfile.Load(writeDef(t, "name: a\nharness: pi\nenv:\n  TOKEN: ${secret:deploy}\n"))
	if err != nil {
		t.Fatal(err)
	}
	b, err := agentfile.Load(writeDef(t, "name: a\nharness: pi\nenv:\n  TOKEN: ${secret:deploy}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if a.Digest() != b.Digest() {
		t.Fatal("same reference produced a different identity")
	}
	c, err := agentfile.Load(writeDef(t, "name: a\nharness: pi\nenv:\n  TOKEN: ${secret:other}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if a.Digest() == c.Digest() {
		t.Fatal("digest ignored which secret is referenced")
	}
}

func TestEnvironmentPlacementIsValidated(t *testing.T) {
	bad := writeDef(t, "name: a\nharness: pi\nenvironments:\n  - {kind: browser, name: web, placement: toaster}\n")
	if _, err := agentfile.Load(bad); err == nil {
		t.Fatal("unknown placement accepted")
	}
	ok := writeDef(t, "name: a\nharness: pi\nenvironments:\n  - {kind: browser, name: web, placement: container, image: agent:1, browser: {}}\n")
	def, err := agentfile.Load(ok)
	if err != nil {
		t.Fatal(err)
	}
	if def.Environments[0].Placement != agent.PlacementContainer || def.Environments[0].Image != "agent:1" {
		t.Fatalf("environment = %+v", def.Environments[0])
	}
}

func TestConnectorIsIdentityAndInjection(t *testing.T) {
	body := `
name: a
harness: pi
connectors:
  - name: github
    secret: github
    mcp:
      command: ["github-mcp"]
      env:
        GITHUB_TOKEN: ${secret:github}
`
	def, err := agentfile.Load(writeDef(t, body))
	if err != nil {
		t.Fatal(err)
	}
	if def.Connectors[0].Name != "github" || def.Connectors[0].Secret != "github" {
		t.Fatalf("connector = %+v", def.Connectors[0])
	}
	swapped := strings.ReplaceAll(body, "secret: github", "secret: lab")
	swapped = strings.ReplaceAll(swapped, "${secret:github}", "${secret:lab}")
	other, err := agentfile.Load(writeDef(t, swapped))
	if err != nil {
		t.Fatal(err)
	}
	if def.Digest() == other.Digest() {
		t.Fatal("digest ignored which secret the connector is signed in with")
	}

	for _, bad := range []string{
		"name: a\nharness: pi\nconnectors:\n  - {name: github, secret: github, mcp: {command: [x]}}\n",
		"name: a\nharness: pi\nconnectors:\n  - {name: github, secret: ${secret:github}, mcp: {command: [x], env: {T: ${secret:github}}}}\n",
		"name: a\nharness: pi\nconnectors:\n  - {name: git__hub, secret: github, mcp: {command: [x], env: {T: ${secret:github}}}}\n",
		"name: a\nharness: pi\nenvironments:\n  - {kind: mcp, name: github, mcp: {command: [x]}}\nconnectors:\n  - {name: github, secret: github, mcp: {command: [y], env: {T: ${secret:github}}}}\n",
	} {
		if _, err := agentfile.Load(writeDef(t, bad)); err == nil {
			t.Fatalf("accepted invalid connector:\n%s", bad)
		}
	}
}

func TestBudgetIsACeiling(t *testing.T) {
	def, err := agentfile.Load(writeDef(t, "name: a\nharness: pi\nbudget:\n  session_tokens: 100\n  daily_tokens: 1000\n"))
	if err != nil {
		t.Fatal(err)
	}
	if def.Budget == nil || def.Budget.SessionTokens != 100 || def.Budget.DailyTokens != 1000 {
		t.Fatalf("budget = %+v", def.Budget)
	}
	plain, err := agentfile.Load(writeDef(t, "name: a\nharness: pi\n"))
	if err != nil {
		t.Fatal(err)
	}
	if def.Digest() == plain.Digest() {
		t.Fatal("digest ignored the budget")
	}
	if _, err := agentfile.Load(writeDef(t, "name: a\nharness: pi\nbudget:\n  session_tokens: -1\n")); err == nil {
		t.Fatal("a negative budget was accepted")
	}
}

// A preset connector says "this known system" and an explicit mcp block says
// "this server". Declaring both is a definition that cannot be answered, so it
// fails at load with the reason (ADR-0040).
func TestConnectorPresetAndExplicitMCPAreExclusive(t *testing.T) {
	def, err := agentfile.Load(writeDef(t, `
name: a
harness: pi
connectors:
  - name: github
    type: github
    secret: github
`))
	if err != nil {
		t.Fatal(err)
	}
	if def.Connectors[0].Type != "github" || def.Connectors[0].MCP != nil {
		t.Fatalf("connector = %+v", def.Connectors[0])
	}

	for _, bad := range []string{
		// both forms
		"name: a\nharness: pi\nconnectors:\n  - {name: github, type: github, secret: github, mcp: {command: [x], env: {T: ${secret:github}}}}\n",
		// unknown preset: fails at load, not at the first tool call
		"name: a\nharness: pi\nconnectors:\n  - {name: github, type: gihub, secret: github}\n",
		// a type is a name, not a reference or a tool prefix
		"name: a\nharness: pi\nconnectors:\n  - {name: github, type: \"git__hub\", secret: github}\n",
		"name: a\nharness: pi\nconnectors:\n  - {name: github, type: \"${secret:x}\", secret: github}\n",
		// the secret name is still what identifies the credential
		"name: a\nharness: pi\nconnectors:\n  - {name: github, type: github}\n",
	} {
		if _, err := agentfile.Load(writeDef(t, bad)); err == nil {
			t.Fatalf("accepted invalid connector:\n%s", bad)
		}
	}
}

// Swapping which secret a preset connector uses is a new identity; swapping the
// value behind the name is not.
func TestPresetConnectorDigestNamesTheSecret(t *testing.T) {
	def, err := agentfile.Load(writeDef(t, "name: a\nharness: pi\nconnectors:\n  - {name: github, type: github, secret: work}\n"))
	if err != nil {
		t.Fatal(err)
	}
	other, err := agentfile.Load(writeDef(t, "name: a\nharness: pi\nconnectors:\n  - {name: github, type: github, secret: personal}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if def.Digest() == other.Digest() {
		t.Fatal("digest ignored which secret the preset connector is signed in with")
	}
}
