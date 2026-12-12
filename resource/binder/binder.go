// Package binder projects a canonical resource snapshot onto one harness
// (ADR-0010).
//
// This is where the engines' differences live. They are expressed as data (a
// Profile per harness), not as branches inside drivers, so:
//
//   - a driver stays a thin protocol adapter, and
//   - what a definition loses on a given engine can be computed, reported and
//     tested without spawning anything.
//
// The output is a Plan: the files to write into the workspace, the flags to add,
// and a Report that says honestly what could not be attached.
package binder

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/lipstick-dev/lipstick/resource"
)

// SkillMode says how skills reach an engine.
type SkillMode string

const (
	// SkillsNativeDir: the engine discovers skills from a directory with a
	// known convention (Claude Code reads .claude/skills/).
	SkillsNativeDir SkillMode = "native-dir"
	// SkillsWorkspaceDir: the engine has no discovery but reads the
	// workspace, so the skill tree lands in the workspace and the context
	// file points at it (Pi).
	SkillsWorkspaceDir SkillMode = "workspace-dir"
	// SkillsInlineText: no discovery and no workspace convention; the body
	// is inlined as prose (Codex). Progressive disclosure is lost.
	SkillsInlineText SkillMode = "inline-text"
)

// Profile is one harness's placement matrix. It is data: adding an engine means
// adding a profile, not touching the binder.
type Profile struct {
	Harness string
	// Skills placement plus the directory it uses, relative to the workspace.
	Skills   SkillMode
	SkillDir string
	// ContextFile receives persona/instructions and resource indexes
	// (CLAUDE.md, AGENTS.md).
	ContextFile string
	// SystemPromptNative means the engine accepts instructions through a
	// first-class channel: a CLI flag (SystemPromptArg) or a protocol parameter
	// the driver applies (Codex's developerInstructions). When false the
	// persona is written into the context file instead.
	SystemPromptNative bool
	// SystemPromptArg is the CLI flag carrying the instructions, when the
	// native channel is a flag. Empty means the driver applies them through its
	// protocol.
	SystemPromptArg string
	// StrictFlags disable the engine's ambient discovery so that what the
	// binder injects is the only source of truth. They are applied only when
	// the definition asks for strict isolation: on Claude Code that mode also
	// drops CLAUDE.md auto-discovery and restricts auth to an API key, which
	// is the owner's trade-off to make, not the framework's.
	StrictFlags []string
	// MCPFile is the workspace config file MCP servers are declared in
	// (Claude .mcp.json, Pi .pi/mcp.json). Empty means the engine does not
	// read one from the workspace.
	MCPFile string
	// MCPArg is the CLI config-override flag for engines that take MCP servers
	// as flags rather than a file (Codex: `-c key=value`). Empty means the
	// engine has no such mechanism.
	MCPArg string
	// MCPHTTPType adds a `"type":"http"` field to the config entry (Claude).
	// Pi's format is url+headers without a type; an unknown field may be
	// rejected there.
	MCPHTTPType bool
	// MCPNote is an engine-specific caveat printed with the placement, e.g.
	// Pi only reading project config in trusted projects.
	MCPNote string
	// ApprovalArgs maps a definition's approvals mode ("ask" / "allow" /
	// "deny") onto engine flags.
	//
	// This is data, not a driver branch: it is a fact about one engine's CLI.
	// An engine that decides permissions internally cannot route them back to
	// us, so leaving "ask" untranslated is deliberate — the report says so
	// rather than implying our approval plane covers that engine.
	ApprovalArgs map[string][]string
}

// Profiles returns the known placement matrices.
func Profiles() map[string]Profile {
	return map[string]Profile{
		"claude": {
			Harness:            "claude",
			Skills:             SkillsNativeDir,
			SkillDir:           ".claude/skills",
			ContextFile:        "CLAUDE.md",
			SystemPromptNative: true,
			SystemPromptArg:    "--append-system-prompt",
			StrictFlags:        []string{"--bare"},
			// Claude decides permissions internally: with --print it cannot
			// hand a prompt back to us unless --permission-prompts host is
			// wired, which the driver does not implement. So "ask" is left to
			// the engine, while allow/deny become explicit modes.
			ApprovalArgs: map[string][]string{
				"allow": {"--permission-mode", "bypassPermissions"},
				"deny":  {"--permission-mode", "dontAsk"},
			},
			MCPFile: ".mcp.json",
			// Claude's .mcp.json marks non-stdio transports explicitly.
			MCPHTTPType: true,
		},
		"pi": {
			Harness:     "pi",
			Skills:      SkillsWorkspaceDir,
			SkillDir:    "skills",
			ContextFile: "AGENTS.md",
			// Pi reads .pi/mcp.json in the project (and the global
			// ~/.pi/agent/mcp.json); the project file keeps the definition
			// self-contained.
			MCPFile: ".pi/mcp.json",
			MCPNote: "Pi reads the project config only in trusted projects",
		},
		// The scripted driver used by tests and conformance. It reads the
		// workspace like Pi does, so the projection under test is a real one
		// rather than a no-op.
		"fake": {
			Harness:     "fake",
			Skills:      SkillsWorkspaceDir,
			SkillDir:    "skills",
			ContextFile: "AGENTS.md",
		},
		"codex": {
			Harness:     "codex",
			Skills:      SkillsInlineText,
			ContextFile: "AGENTS.md",
			// Codex receives approvalPolicy as a protocol parameter and
			// intercepts decisions back to us, so no CLI mapping is needed.
			ApprovalArgs: nil,
			// Codex app-server takes developerInstructions on thread/start,
			// so persona is native; the driver applies it from SessionSpec.
			SystemPromptNative: true,
			// Codex has no workspace MCP file, but it accepts config
			// overrides on the command line, including mcp_servers.*.
			MCPArg: "-c",
		},
	}
}

// ProfileFor looks up a profile by harness name.
func ProfileFor(harness string) (Profile, bool) {
	p, ok := Profiles()[harness]
	return p, ok
}

// Option adjusts a bind.
type Option func(*bindOptions)

type bindOptions struct {
	strict    bool
	mcp       []MCPServer
	approvals string
}

// WithApprovals sets the definition's approvals mode ("ask" / "allow" /
// "deny"). The profile decides what that means for its engine.
func WithApprovals(mode string) Option {
	return func(o *bindOptions) { o.approvals = mode }
}

// WithStrictIsolation disables the engine's ambient discovery (Claude Code's
// --bare). It is off by default because it costs CLAUDE.md discovery and
// restricts auth; a definition opts in explicitly.
func WithStrictIsolation(strict bool) Option {
	return func(o *bindOptions) { o.strict = strict }
}

// MCPServer is one tool server the harness should connect to. The binder does
// not care where it comes from (environment, definition, host); it only knows
// how each engine declares one.
type MCPServer struct {
	Name    string
	Command string
	Args    []string
	Env     map[string]string
	// URL declares a Streamable HTTP server instead of a stdio command.
	URL string
	// Headers are sent with HTTP requests (file-based engines render them
	// into the config; Codex uses TokenEnv instead).
	Headers map[string]string
	// TokenEnv names an environment variable carrying a bearer token, for
	// engines (Codex) that reference a token by env rather than by header.
	TokenEnv string
}

// WithMCPServers asks the binder to declare these servers for engines that
// take a workspace-level MCP config file. Engines without one get a lossy
// placement in the report, never a silent no-op.
func WithMCPServers(servers []MCPServer) Option {
	return func(o *bindOptions) { o.mcp = servers }
}

// Plan is what the binder decided to do. Everything here is deterministic from
// (snapshot, profile), which is what makes it testable without an engine.
type Plan struct {
	// Files to write into the session workspace.
	Files []resource.File
	// Args to add to the engine's command line.
	Args []string
	// SystemPrompt is set when the profile routes persona through a flag or an
	// RPC parameter rather than only a file.
	SystemPrompt string
	// Report declares the placement of every resource.
	Report resource.Report
}

// Bind projects a snapshot onto a profile.
//
// srcDir is the definition root, needed to copy skill directories (a skill's
// sibling files are part of it).
func Bind(srcDir string, snap resource.Snapshot, p Profile, opts ...Option) (Plan, error) {
	if p.Harness == "" {
		return Plan{}, fmt.Errorf("binder: profile has no harness name")
	}
	if p.Skills == "" {
		return Plan{}, fmt.Errorf("binder: profile %q has no skill placement", p.Harness)
	}

	var o bindOptions
	for _, opt := range opts {
		opt(&o)
	}

	plan := Plan{Report: resource.Report{Harness: p.Harness}}
	if o.approvals != "" {
		if args, ok := p.ApprovalArgs[o.approvals]; ok {
			plan.Args = append(plan.Args, args...)
		} else if o.approvals == "ask" {
			plan.Report.Items = append(plan.Report.Items, resource.Item{
				Resource: "policy/approvals", Placement: resource.PlacementEmulated,
				Note: p.Harness + " decides permission prompts itself; lipstick does not intercept them",
			})
		}
	}
	if o.strict {
		plan.Args = append(plan.Args, p.StrictFlags...)
	}

	// The context file is assembled in memory and written last, because it may
	// carry indexes of resources materialized earlier.
	var context strings.Builder
	if existing, ok := findFile(plan.Files, p.ContextFile); ok && len(existing.Content) > 0 {
		context.WriteString(string(existing.Content))
	}

	placeSkills(srcDir, snap, p, &plan, &context, o.strict)
	placeKnowledge(snap, p, &plan, &context)
	placeContext(snap, p, &plan, &context)
	placeOpaque(snap, p, &plan)
	placeMCP(p, &plan, o.mcp, o.strict)

	// Where the assembled context lands depends on isolation:
	//   - ambient + a system-prompt flag: the file is read by the engine, so
	//     it keeps the index and the persona arrives through the flag.
	//   - strict: the engine skips the file entirely (Claude's --bare skips
	//     CLAUDE.md), so the index has to travel in the system prompt or it is
	//     silently lost.
	writeContextFile := p.ContextFile != "" && context.Len() > 0
	if o.strict && p.SystemPromptNative {
		writeContextFile = false
	}
	if writeContextFile {
		plan.Files = append(plan.Files, resource.File{
			RelPath: p.ContextFile,
			Content: []byte(strings.TrimLeft(context.String(), "\n")),
		})
	} else if p.ContextFile != "" && context.Len() > 0 {
		plan.Report.Items = append(plan.Report.Items, resource.Item{
			Resource: "context/" + p.ContextFile, Placement: resource.PlacementEmulated,
			Note: p.ContextFile + " is not read under strict isolation; its content is folded into the system prompt instead",
		})
	}
	if plan.SystemPrompt != "" && p.SystemPromptArg != "" {
		prompt := plan.SystemPrompt
		if o.strict && context.Len() > 0 {
			prompt += "\n\n" + strings.TrimSpace(context.String())
		}
		plan.Args = append(plan.Args, p.SystemPromptArg, prompt)
	}

	sort.SliceStable(plan.Files, func(i, j int) bool { return plan.Files[i].RelPath < plan.Files[j].RelPath })
	sort.SliceStable(plan.Report.Items, func(i, j int) bool { return plan.Report.Items[i].Resource < plan.Report.Items[j].Resource })
	return plan, nil
}

func placeSkills(srcDir string, snap resource.Snapshot, p Profile, plan *Plan, context *strings.Builder, strict bool) {
	for _, r := range snap.ByKind(resource.KindSkill) {
		switch p.Skills {
		case SkillsNativeDir, SkillsWorkspaceDir:
			files, err := resource.ReadDir(filepath.Join(srcDir, filepath.FromSlash(r.Path)))
			if err != nil {
				// A snapshot whose source disappeared cannot be bound
				// faithfully; report it rather than bind a partial skill.
				plan.Report.Items = append(plan.Report.Items, resource.Item{
					Resource: r.Key(), Placement: resource.PlacementLossy,
					Note: "source unreadable: " + err.Error(),
				})
				continue
			}
			base := filepath.ToSlash(filepath.Join(p.SkillDir, r.Name))
			for _, f := range files {
				plan.Files = append(plan.Files, resource.File{
					RelPath: base + "/" + f.RelPath,
					Content: f.Content,
				})
			}
			note := ""
			placement := resource.PlacementNative
			switch {
			case strict && p.Skills == SkillsNativeDir:
				// Strict mode turns the engine's discovery off, so the
				// directory convention no longer applies: the agent finds
				// the skill through the index instead.
				placement = resource.PlacementEmulated
				note = "written to " + p.SkillDir + "/, but strict isolation disables skill discovery; " +
					"the index is in the injected context and the agent reads the file on demand"
			case p.Skills == SkillsWorkspaceDir:
				note = "written to " + p.SkillDir + "/; the engine has no skill discovery, " +
					p.ContextFile + " lists it so the agent can read it on demand"
			}
			plan.Report.Items = append(plan.Report.Items, resource.Item{
				Resource: r.Key(), Placement: placement, Note: note,
			})
			// A one-line index keeps progressive disclosure working: the
			// agent knows the skill exists and its body stays out of the
			// prompt until read.
			fmt.Fprintf(context, "\n- skill `%s`: read `%s/%s/%s` before using it\n",
				r.Name, p.SkillDir, r.Name, resource.SkillFile)

		case SkillsInlineText:
			files, err := resource.ReadDir(filepath.Join(srcDir, filepath.FromSlash(r.Path)))
			if err != nil {
				plan.Report.Items = append(plan.Report.Items, resource.Item{
					Resource: r.Key(), Placement: resource.PlacementLossy,
					Note: "source unreadable: " + err.Error(),
				})
				continue
			}
			body, ok := findContent(files, resource.SkillFile)
			if !ok {
				plan.Report.Items = append(plan.Report.Items, resource.Item{
					Resource: r.Key(), Placement: resource.PlacementLossy,
					Note: "skill has no " + resource.SkillFile,
				})
				continue
			}
			fmt.Fprintf(context, "\n## Skill: %s\n\n%s\n", r.Name, strings.TrimSpace(string(body)))
			note := "this engine has no skill discovery; the body is inlined into " +
				p.ContextFile + ", so it is always in context and cannot be loaded on demand"
			if len(files) > 1 {
				note += fmt.Sprintf("; %d sibling file(s) are NOT available", len(files)-1)
			}
			placement := resource.PlacementEmulated
			if len(files) > 1 {
				// Losing sibling files changes what the skill can do.
				placement = resource.PlacementLossy
			}
			plan.Report.Items = append(plan.Report.Items, resource.Item{
				Resource: r.Key(), Placement: placement, Note: note,
			})
		}
	}
}

func placeKnowledge(snap resource.Snapshot, p Profile, plan *Plan, context *strings.Builder) {
	knowledge := snap.ByKind(resource.KindKnowledge)
	if len(knowledge) == 0 {
		return
	}
	for _, r := range knowledge {
		plan.Files = append(plan.Files, resource.File{
			RelPath: filepath.ToSlash(filepath.Join(string(resource.KindKnowledge), r.Name)),
			Content: r.Content,
		})
		plan.Report.Items = append(plan.Report.Items, resource.Item{
			Resource: r.Key(), Placement: resource.PlacementNative,
		})
	}
	fmt.Fprintf(context, "\n## Knowledge\n\nReference material in `%s/`:\n", resource.KnowledgeDir)
	for _, r := range knowledge {
		fmt.Fprintf(context, "- `%s/%s`\n", resource.KnowledgeDir, r.Name)
	}
}

func placeContext(snap resource.Snapshot, p Profile, plan *Plan, context *strings.Builder) {
	contexts := snap.ByKind(resource.KindContext)
	if len(contexts) == 0 {
		return
	}
	var persona strings.Builder
	for _, r := range contexts {
		persona.Write(r.Content)
		if !strings.HasSuffix(string(r.Content), "\n") {
			persona.WriteString("\n")
		}
		plan.Report.Items = append(plan.Report.Items, resource.Item{
			Resource: r.Key(), Placement: resource.PlacementNative,
		})
	}
	if p.SystemPromptNative {
		// Engines with a first-class instructions channel get the persona
		// there, which outranks the context file.
		plan.SystemPrompt = strings.TrimSpace(persona.String())
		return
	}
	context.WriteString("\n")
	context.WriteString(persona.String())
}

// placeOpaque handles kinds the binder cannot materialize itself. They are
// reported rather than silently dropped: "attached by lipstick" and "attached by
// the engine" are different promises.
func placeOpaque(snap resource.Snapshot, p Profile, plan *Plan) {
	for _, r := range snap.ByKind(resource.KindTool) {
		if p.MCPFile == "" {
			plan.Report.Items = append(plan.Report.Items, resource.Item{
				Resource: r.Key(), Placement: resource.PlacementEmulated,
				Note: "this engine declares MCP servers in its own config file; " +
					"the server is not injected by the workspace",
			})
			continue
		}
		plan.Report.Items = append(plan.Report.Items, resource.Item{
			Resource: r.Key(), Placement: resource.PlacementEmulated,
			Note: "declared in " + p.MCPFile + " (written by the MCP configuration step)",
		})
	}
	for _, r := range snap.ByKind(resource.KindMemory) {
		plan.Report.Items = append(plan.Report.Items, resource.Item{
			Resource: r.Key(), Placement: resource.PlacementNative,
			Note: "materialized into the workspace by the memory layer, not by the engine",
		})
	}
	for _, r := range snap.ByKind(resource.KindPolicy) {
		plan.Report.Items = append(plan.Report.Items, resource.Item{
			Resource: r.Key(), Placement: resource.PlacementNative,
			Note: "enforced by lipstick's policy/sandbox, which the engine cannot bypass",
		})
	}
	for _, r := range snap.ByKind(resource.KindEnvironment) {
		plan.Report.Items = append(plan.Report.Items, resource.Item{
			Resource: r.Key(), Placement: resource.PlacementNative,
			Note: "opened by the environment layer for this session",
		})
	}
}

// placeMCP declares tool servers in the engine's workspace-level config file.
//
// The config is data (Profile.MCPFile), so adding an engine means declaring
// where it reads MCP servers, not branching inside the binder. When there is no
// such file the servers are reported lossy: an agent silently missing its tools
// is worse than an agent that was told its tools are unavailable.
func placeMCP(p Profile, plan *Plan, servers []MCPServer, strict bool) {
	if len(servers) == 0 {
		return
	}
	for _, s := range servers {
		item := resource.Item{Resource: "tool/" + s.Name}
		switch {
		case p.MCPFile == "" && p.MCPArg == "":
			item.Placement = resource.PlacementLossy
			item.Note = "this engine declares MCP servers in its own configuration, outside the workspace; " +
				"lipstick started the server but did not wire it"
		case strict && p.MCPFile != "":
			item.Placement = resource.PlacementEmulated
			item.Note = "strict isolation disables MCP discovery; the server is running but unreachable"
		case p.MCPFile != "":
			item.Placement = resource.PlacementNative
			item.Note = "declared in " + p.MCPFile
			if p.MCPNote != "" {
				item.Note += "; " + p.MCPNote
			}
		default:
			item.Placement = resource.PlacementNative
			item.Note = "declared through " + p.MCPArg + " config overrides"
		}
		plan.Report.Items = append(plan.Report.Items, item)
	}
	// Codex-style engines take servers as config overrides on argv.
	if p.MCPArg != "" {
		for _, srv := range servers {
			if srv.Name == "" || (srv.Command == "" && srv.URL == "") {
				continue
			}
			key := "mcp_servers." + srv.Name
			if srv.URL != "" {
				plan.Args = append(plan.Args, p.MCPArg, key+".url="+tomlString(srv.URL))
				if srv.TokenEnv != "" {
					plan.Args = append(plan.Args, p.MCPArg, key+".bearer_token_env_var="+tomlString(srv.TokenEnv))
				}
				continue
			}
			plan.Args = append(plan.Args, p.MCPArg, key+".command="+tomlString(srv.Command))
			if len(srv.Args) > 0 {
				plan.Args = append(plan.Args, p.MCPArg, key+".args="+tomlArray(srv.Args))
			}
		}
	}

	if p.MCPFile == "" || strict {
		return
	}

	type entry struct {
		Type    string            `json:"type,omitempty"`
		Command string            `json:"command,omitempty"`
		Args    []string          `json:"args,omitempty"`
		Env     map[string]string `json:"env,omitempty"`
		URL     string            `json:"url,omitempty"`
		Headers map[string]string `json:"headers,omitempty"`
	}
	file := struct {
		Servers map[string]entry `json:"mcpServers"`
	}{Servers: make(map[string]entry, len(servers))}
	for _, s := range servers {
		if s.Name == "" {
			continue
		}
		if s.URL != "" {
			e := entry{URL: s.URL, Headers: s.Headers}
			if p.MCPHTTPType {
				e.Type = "http"
			}
			file.Servers[s.Name] = e
			continue
		}
		if s.Command == "" {
			continue
		}
		file.Servers[s.Name] = entry{Command: s.Command, Args: s.Args, Env: s.Env}
	}
	if len(file.Servers) == 0 {
		return
	}
	data, err := json.MarshalIndent(file, "", "  ")
	if err != nil {
		return // structurally impossible: the shape contains only strings
	}
	plan.Files = append(plan.Files, resource.File{
		RelPath: p.MCPFile,
		Content: append(data, '\n'),
		Mode:    0o600, // the file names executable tool servers; not world-readable
	})
}

// tomlString renders a TOML basic string. Tool paths and argument values are
// simple, but quoting is still done rather than interpolated: a path with a
// space or a quote must not turn into two config keys.
func tomlString(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	return `"` + s + `"`
}

// tomlArray renders a TOML array of strings.
func tomlArray(items []string) string {
	parts := make([]string, len(items))
	for i, item := range items {
		parts[i] = tomlString(item)
	}
	return "[" + strings.Join(parts, ",") + "]"
}

func findFile(files []resource.File, relPath string) (resource.File, bool) {
	for _, f := range files {
		if f.RelPath == relPath {
			return f, true
		}
	}
	return resource.File{}, false
}

func findContent(files []resource.File, name string) ([]byte, bool) {
	for _, f := range files {
		if f.RelPath == name {
			return f.Content, true
		}
	}
	return nil, false
}

// Write materializes a plan's files under dir (creating parents). It is the only
// place the binder touches the filesystem; Bind itself stays pure so tests and
// `lipstick doctor` can inspect a plan without writing anything.
func Write(dir string, plan Plan) error {
	for _, f := range plan.Files {
		path := filepath.Join(dir, filepath.FromSlash(f.RelPath))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return fmt.Errorf("binder: mkdir for %s: %w", f.RelPath, err)
		}
		mode := f.Mode
		if mode == 0 {
			mode = 0o644
		}
		if err := os.WriteFile(path, f.Content, mode); err != nil {
			return fmt.Errorf("binder: write %s: %w", f.RelPath, err)
		}
	}
	return nil
}
