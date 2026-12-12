package binder_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lipstick-dev/lipstick/resource"
	"github.com/lipstick-dev/lipstick/resource/binder"
)

// definition writes a small but complete definition on disk: one skill with a
// sibling script, one knowledge file, one persona file.
func definition(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	writeFile(t, root, "skills/review/SKILL.md", "# Review\n\nRead the diff, then report.\n")
	writeFile(t, root, "skills/review/check.sh", "#!/bin/sh\necho lint\n")
	writeFile(t, root, "knowledge/style.md", "Two spaces, no tabs.\n")
	writeFile(t, root, "context/persona.md", "You are a careful reviewer.\n")
	return root
}

func writeFile(t *testing.T, root, rel, content string) {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func snapDir(t *testing.T) string {
	t.Helper()
	dir, _ := load(t)
	return dir
}

func load(t *testing.T) (string, resource.Snapshot) {
	t.Helper()
	dir := definition(t)
	snap, err := resource.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	return dir, snap
}

// The same snapshot must produce different plans per engine: that is the whole
// reason the binder exists instead of an adapter per engine.
func TestSameDefinitionDifferentPlacement(t *testing.T) {
	dir, snap := load(t)

	claude, ok := binder.ProfileFor("claude")
	if !ok {
		t.Fatal("no claude profile")
	}
	codex, _ := binder.ProfileFor("codex")
	pi, _ := binder.ProfileFor("pi")

	claudePlan, err := binder.Bind(dir, snap, claude)
	if err != nil {
		t.Fatal(err)
	}
	codexPlan, err := binder.Bind(dir, snap, codex)
	if err != nil {
		t.Fatal(err)
	}
	piPlan, err := binder.Bind(dir, snap, pi)
	if err != nil {
		t.Fatal(err)
	}

	// Claude: native skill directory.
	if _, ok := fileOf(claudePlan, ".claude/skills/review/SKILL.md"); !ok {
		t.Fatalf("claude plan lacks the skill tree: %v", paths(claudePlan))
	}
	if _, ok := fileOf(claudePlan, ".claude/skills/review/check.sh"); !ok {
		t.Fatal("claude plan dropped the skill's sibling file")
	}
	if !strings.Contains(claudePlan.SystemPrompt, "careful reviewer") {
		t.Fatalf("claude system prompt = %q", claudePlan.SystemPrompt)
	}
	// Ambient is the default: the engine keeps its own configuration and auth.
	// --bare is opt-in per definition, because it also drops CLAUDE.md and
	// restricts auth to an API key.
	if hasArg(claudePlan.Args, "--bare") {
		t.Fatalf("ambient claude must not run --bare: %v", claudePlan.Args)
	}
	if !hasArg(claudePlan.Args, "--append-system-prompt") {
		t.Fatalf("claude persona was not routed to the system prompt flag: %v", claudePlan.Args)
	}

	// Pi: workspace dir, no discovery assumption.
	if _, ok := fileOf(piPlan, "skills/review/SKILL.md"); !ok {
		t.Fatalf("pi plan lacks workspace skill: %v", paths(piPlan))
	}
	if piPlan.SystemPrompt != "" {
		t.Fatal("pi has no system prompt flag; persona belongs in AGENTS.md")
	}
	if _, ok := fileOf(piPlan, "AGENTS.md"); !ok {
		t.Fatal("pi plan has no AGENTS.md")
	}

	// Codex: no skill directory at all, body inlined, and it says so.
	for _, p := range paths(codexPlan) {
		if strings.Contains(p, "skills/") {
			t.Fatalf("codex plan wrote a skill tree it cannot discover: %v", p)
		}
	}
	agents, ok := fileOf(codexPlan, "AGENTS.md")
	if !ok {
		t.Fatal("codex plan has no AGENTS.md")
	}
	if !strings.Contains(string(agents.Content), "## Skill: review") {
		t.Fatalf("codex AGENTS.md lacks the inlined skill:\n%s", agents.Content)
	}
	if !strings.Contains(string(agents.Content), "Read the diff") {
		t.Fatal("codex AGENTS.md has the skill heading but not its body")
	}
}

// Strict isolation must move the context index into the system prompt, because
// the engine stops reading the context file entirely.
func TestStrictIsolationFoldsContextIntoSystemPrompt(t *testing.T) {
	dir, snap := load(t)
	claude, _ := binder.ProfileFor("claude")

	strict, err := binder.Bind(dir, snap, claude, binder.WithStrictIsolation(true))
	if err != nil {
		t.Fatal(err)
	}
	if !hasArg(strict.Args, "--bare") {
		t.Fatalf("strict claude must run --bare: %v", strict.Args)
	}
	if _, ok := fileOf(strict, "CLAUDE.md"); ok {
		t.Fatal("strict mode wrote a context file the engine will not read")
	}
	// The index must survive: it is the only way the agent finds the skill.
	prompt := argAfter(strict.Args, "--append-system-prompt")
	if !strings.Contains(prompt, "skills/review/SKILL.md") {
		t.Fatalf("system prompt lacks the skill index:\n%s", prompt)
	}
	if !strings.Contains(prompt, "knowledge/style.md") {
		t.Fatalf("system prompt lacks the knowledge index:\n%s", prompt)
	}
	// Skill discovery is off, so the placement is declared, not assumed.
	if item := findItem(strict.Report.Items, "skill/review"); item == nil || item.Placement == resource.PlacementNative {
		t.Fatalf("strict skill placement = %+v, want non-native", item)
	}
}

func argAfter(args []string, flag string) string {
	for i, a := range args {
		if a == flag && i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}

func TestLossReportIsHonest(t *testing.T) {
	dir, snap := load(t)

	claude, _ := binder.ProfileFor("claude")
	codex, _ := binder.ProfileFor("codex")

	claudePlan, err := binder.Bind(dir, snap, claude)
	if err != nil {
		t.Fatal(err)
	}
	if !claudePlan.Report.Empty() {
		t.Fatalf("claude should attach everything natively, lost: %v", claudePlan.Report.Lossy())
	}

	codexPlan, err := binder.Bind(dir, snap, codex)
	if err != nil {
		t.Fatal(err)
	}
	lossy := codexPlan.Report.Lossy()
	if len(lossy) == 0 {
		t.Fatal("codex lost the skill's discovery and sibling file but reported nothing")
	}
	skill := findItem(lossy, "skill/review")
	if skill == nil {
		t.Fatalf("skill/review missing from the loss report: %+v", lossy)
	}
	// Losing check.sh changes what the skill can do, so it must be lossy, not
	// merely emulated.
	if skill.Placement != resource.PlacementLossy {
		t.Fatalf("placement = %q, want lossy (sibling file unavailable)", skill.Placement)
	}
	if !strings.Contains(skill.Note, "sibling") {
		t.Fatalf("note does not explain the loss: %q", skill.Note)
	}

	// The report must be renderable: this is what the CLI shows before a run.
	text := codexPlan.Report.String()
	if !strings.Contains(text, "codex:") || !strings.Contains(text, "skill/review") {
		t.Fatalf("report renders poorly:\n%s", text)
	}
}

func TestInlineSkillWithoutSiblingsIsEmulatedOnly(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "skills/simple/SKILL.md", "Just prose.\n")
	snap, err := resource.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	codex, _ := binder.ProfileFor("codex")
	plan, err := binder.Bind(root, snap, codex)
	if err != nil {
		t.Fatal(err)
	}
	item := findItem(plan.Report.Items, "skill/simple")
	if item == nil {
		t.Fatal("skill/simple not reported")
	}
	if item.Placement != resource.PlacementEmulated {
		t.Fatalf("placement = %q, want emulated (body kept, discovery lost)", item.Placement)
	}
}

func TestKnowledgeIsWrittenAndIndexed(t *testing.T) {
	dir, snap := load(t)
	claude, _ := binder.ProfileFor("claude")
	plan, err := binder.Bind(dir, snap, claude)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := fileOf(plan, "knowledge/style.md"); !ok {
		t.Fatalf("knowledge file not materialized: %v", paths(plan))
	}
	contextFile, ok := fileOf(plan, "CLAUDE.md")
	if !ok {
		t.Fatal("no CLAUDE.md")
	}
	if !strings.Contains(string(contextFile.Content), "knowledge/style.md") {
		t.Fatalf("knowledge not indexed for the agent:\n%s", contextFile.Content)
	}
}

func TestWriteMaterializesThePlan(t *testing.T) {
	dir, snap := load(t)
	claude, _ := binder.ProfileFor("claude")
	plan, err := binder.Bind(dir, snap, claude)
	if err != nil {
		t.Fatal(err)
	}
	workspace := t.TempDir()
	if err := binder.Write(workspace, plan); err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{".claude/skills/review/SKILL.md", "knowledge/style.md", "CLAUDE.md"} {
		if _, err := os.Stat(filepath.Join(workspace, filepath.FromSlash(rel))); err != nil {
			t.Fatalf("%s not written: %v", rel, err)
		}
	}
}

func TestUnknownHarnessHasNoProfile(t *testing.T) {
	if _, ok := binder.ProfileFor("mystery-engine"); ok {
		t.Fatal("unknown harness reported a profile")
	}
}

func TestBindRejectsIncompleteProfile(t *testing.T) {
	dir, snap := load(t)
	if _, err := binder.Bind(dir, snap, binder.Profile{Harness: "x"}); err == nil {
		t.Fatal("profile without skill placement accepted")
	}
	if _, err := binder.Bind(dir, snap, binder.Profile{Skills: binder.SkillsNativeDir}); err == nil {
		t.Fatal("profile without harness name accepted")
	}
}

func TestDeterministicOutput(t *testing.T) {
	dir, snap := load(t)
	claude, _ := binder.ProfileFor("claude")
	first, err := binder.Bind(dir, snap, claude)
	if err != nil {
		t.Fatal(err)
	}
	second, err := binder.Bind(dir, snap, claude)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(paths(first), ",") != strings.Join(paths(second), ",") {
		t.Fatalf("file order is not stable:\n%v\n%v", paths(first), paths(second))
	}
	if first.Report.String() != second.Report.String() {
		t.Fatal("report is not stable across binds")
	}
}

func paths(p binder.Plan) []string {
	out := make([]string, 0, len(p.Files))
	for _, f := range p.Files {
		out = append(out, f.RelPath)
	}
	return out
}

func fileOf(p binder.Plan, rel string) (resource.File, bool) {
	for _, f := range p.Files {
		if f.RelPath == rel {
			return f, true
		}
	}
	return resource.File{}, false
}

func hasArg(args []string, want string) bool {
	for _, a := range args {
		if a == want {
			return true
		}
	}
	return false
}

func findItem(items []resource.Item, key string) *resource.Item {
	for i := range items {
		if items[i].Resource == key {
			return &items[i]
		}
	}
	return nil
}

// MCP placement is engine data, like every other resource: a workspace-level
// config file gets the declaration, an engine without one gets a lossy report.
func TestMCPServersDeclaredPerEngine(t *testing.T) {
	dir, snap := load(t)
	servers := []binder.MCPServer{{
		Name:    "lipstick",
		Command: "/usr/local/bin/lipstick",
		Args:    []string{"mcp", "--stdio", "--upstream", "/tmp/mcp.sock"},
	}}

	claude, _ := binder.ProfileFor("claude")
	plan, err := binder.Bind(dir, snap, claude, binder.WithMCPServers(servers))
	if err != nil {
		t.Fatal(err)
	}
	file, ok := fileOf(plan, ".mcp.json")
	if !ok {
		t.Fatalf("claude plan lacks .mcp.json: %v", paths(plan))
	}
	if file.Mode != 0o600 {
		t.Fatalf("mcp config mode = %o", file.Mode)
	}
	var decoded struct {
		Servers map[string]struct {
			Command string   `json:"command"`
			Args    []string `json:"args"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal(file.Content, &decoded); err != nil {
		t.Fatalf("config is not JSON: %v", err)
	}
	got, ok := decoded.Servers["lipstick"]
	if !ok || got.Command != "/usr/local/bin/lipstick" || len(got.Args) != 4 {
		t.Fatalf("server = %+v", got)
	}
	if item := findItem(plan.Report.Items, "tool/lipstick"); item == nil || item.Placement != resource.PlacementNative {
		t.Fatalf("report item = %+v", item)
	}

	// Codex takes servers as `-c` config overrides (verified against the CLI:
	// `codex mcp list -c mcp_servers.<name>.command=...` lists the server).
	codex, _ := binder.ProfileFor("codex")
	plan, err = binder.Bind(dir, snap, codex, binder.WithMCPServers(servers))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := fileOf(plan, ".mcp.json"); ok {
		t.Fatal("codex has no workspace MCP file; a config was fabricated")
	}
	if item := findItem(plan.Report.Items, "tool/lipstick"); item == nil || item.Placement != resource.PlacementNative {
		t.Fatalf("report item = %+v", item)
	}
	argText := strings.Join(plan.Args, " ")
	if !strings.Contains(argText, `-c mcp_servers.lipstick.command="/usr/local/bin/lipstick"`) {
		t.Fatalf("codex args = %v", plan.Args)
	}
	if !strings.Contains(argText, `mcp_servers.lipstick.args=["mcp","--stdio","--upstream","/tmp/mcp.sock"]`) {
		t.Fatalf("codex args = %v", plan.Args)
	}

	// Pi reads the same JSON shape from .pi/mcp.json in the project.
	pi, _ := binder.ProfileFor("pi")
	plan, err = binder.Bind(dir, snap, pi, binder.WithMCPServers(servers))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := fileOf(plan, ".pi/mcp.json"); !ok {
		t.Fatalf("pi plan lacks .pi/mcp.json: %v", paths(plan))
	}
	if item := findItem(plan.Report.Items, "tool/lipstick"); item == nil || item.Placement != resource.PlacementNative {
		t.Fatalf("report item = %+v", item)
	} else if !strings.Contains(item.Note, ".pi/mcp.json") || !strings.Contains(item.Note, "trusted") {
		t.Fatalf("pi note = %q", item.Note)
	}

	// Strict isolation turns MCP discovery off, so the declaration would be
	// dead weight in the workspace.
	plan, err = binder.Bind(dir, snap, claude, binder.WithMCPServers(servers), binder.WithStrictIsolation(true))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := fileOf(plan, ".mcp.json"); ok {
		t.Fatal("strict isolation still wrote a discoverable MCP config")
	}
	if item := findItem(plan.Report.Items, "tool/lipstick"); item == nil || item.Placement != resource.PlacementEmulated {
		t.Fatalf("report item = %+v", item)
	}
}

// Remote placement declares the MCP server over HTTP: Claude marks the
// transport, Pi uses url+headers without a type, Codex takes a url plus an
// environment-variable bearer token.
func TestMCPHTTPServersPerEngine(t *testing.T) {
	dir := snapDir(t)
	_, snap := load(t)
	servers := []binder.MCPServer{{
		Name:     "lipstick",
		URL:      "http://127.0.0.1:7777/mcp",
		Headers:  map[string]string{"Authorization": "Bearer t"},
		TokenEnv: "LIPSTICK_MCP_TOKEN",
	}}

	claude, _ := binder.ProfileFor("claude")
	plan, err := binder.Bind(dir, snap, claude, binder.WithMCPServers(servers))
	if err != nil {
		t.Fatal(err)
	}
	file, ok := fileOf(plan, ".mcp.json")
	if !ok {
		t.Fatal("no claude mcp config")
	}
	var claudeCfg struct {
		Servers map[string]struct {
			Type    string            `json:"type"`
			URL     string            `json:"url"`
			Headers map[string]string `json:"headers"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal(file.Content, &claudeCfg); err != nil {
		t.Fatal(err)
	}
	entry := claudeCfg.Servers["lipstick"]
	if entry.Type != "http" || entry.URL != "http://127.0.0.1:7777/mcp" || entry.Headers["Authorization"] != "Bearer t" {
		t.Fatalf("claude entry = %+v", entry)
	}

	pi, _ := binder.ProfileFor("pi")
	plan, err = binder.Bind(dir, snap, pi, binder.WithMCPServers(servers))
	if err != nil {
		t.Fatal(err)
	}
	pifile, ok := fileOf(plan, ".pi/mcp.json")
	if !ok {
		t.Fatal("no pi mcp config")
	}
	if strings.Contains(string(pifile.Content), `"type"`) {
		t.Fatalf("pi config has a type field: %s", pifile.Content)
	}
	if !strings.Contains(string(pifile.Content), "http://127.0.0.1:7777/mcp") {
		t.Fatalf("pi config = %s", pifile.Content)
	}

	codex, _ := binder.ProfileFor("codex")
	plan, err = binder.Bind(dir, snap, codex, binder.WithMCPServers(servers))
	if err != nil {
		t.Fatal(err)
	}
	args := strings.Join(plan.Args, " ")
	if !strings.Contains(args, `mcp_servers.lipstick.url="http://127.0.0.1:7777/mcp"`) {
		t.Fatalf("codex args = %s", args)
	}
	if !strings.Contains(args, `mcp_servers.lipstick.bearer_token_env_var="LIPSTICK_MCP_TOKEN"`) {
		t.Fatalf("codex args = %s", args)
	}
}
