// Package resource is lipstick's canonical description of what an agent needs to
// be itself: skills, knowledge, context, memory, tools, policy, environment.
//
// It exists because "the same agent on any harness" is not an adapter problem.
// The same skill is three different things per engine — a discoverable command
// in Pi, a directory convention in Claude Code, and for Codex nothing at all
// except prose in AGENTS.md. Defining resources canonically and declaring each
// engine's placement separately is what keeps that difference in data instead of
// in `if harness ==` branches (ADR-0010).
//
// Canonical skill format: skills/<name>/SKILL.md plus optional sibling files.
// That format is already the de-facto standard, so existing content works
// without conversion; engines without discovery receive it as text and the
// binder says so in the loss report.
package resource

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
)

// Kind classifies a resource. Kinds are the unit of placement: every engine
// profile says, per kind, how it attaches.
type Kind string

const (
	// KindSkill is a capability bundle (SKILL.md + optional files).
	KindSkill Kind = "skill"
	// KindKnowledge is reference material the agent may consult.
	KindKnowledge Kind = "knowledge"
	// KindContext is persona/instructions that shape behavior.
	KindContext Kind = "context"
	// KindMemory points at a memory workspace (files are memory).
	KindMemory Kind = "memory"
	// KindTool is an external tool source, e.g. an MCP server descriptor.
	KindTool Kind = "tool"
	// KindPolicy is an approval/sandbox policy document.
	KindPolicy Kind = "policy"
	// KindEnvironment is an environment requirement (placement, credentials).
	KindEnvironment Kind = "environment"
)

// Placement says how faithfully a resource can be attached on one engine.
// It is the honest vocabulary the loss report is built from.
type Placement string

const (
	// PlacementNative: the engine has a first-class mechanism for this kind
	// and gets the resource as-is.
	PlacementNative Placement = "native"
	// PlacementEmulated: attached through a different mechanism with
	// declared behavioral differences (e.g. text instead of discovery).
	PlacementEmulated Placement = "emulated"
	// PlacementLossy: cannot be attached at all; the agent runs without it.
	PlacementLossy Placement = "lossy"
)

// Resource is one canonical item. Exactly one of Path (a directory tree or file
// inside the definition) or Content (inline bytes) is set.
type Resource struct {
	Kind    Kind
	Name    string
	Path    string
	Content []byte
	// Digest is content-addressed identity: it changes when the resource
	// changes, which is what makes "what did this session actually run with"
	// answerable months later.
	Digest string
}

// Key is the stable identifier used in reports and plans.
func (r Resource) Key() string { return string(r.Kind) + "/" + r.Name }

// Snapshot is an immutable, digested view of a definition's resources.
//
// Immutability matters: a session binds to a snapshot, not to a live directory,
// so editing a skill mid-conversation cannot silently change the agent
// underneath itself.
type Snapshot struct {
	// Name is the definition this snapshot came from.
	Name string
	// Resources are sorted by kind then name.
	Resources []Resource
	// Digest covers every resource digest, so one string identifies the set.
	Digest string
}

// Of builds a snapshot from resources, computing digests and the set digest.
// It does not read the filesystem; Load does that.
func Of(name string, resources []Resource) Snapshot {
	sorted := make([]Resource, len(resources))
	copy(sorted, resources)
	sort.Slice(sorted, func(i, j int) bool {
		if sorted[i].Kind != sorted[j].Kind {
			return sorted[i].Kind < sorted[j].Kind
		}
		return sorted[i].Name < sorted[j].Name
	})

	h := sha256.New()
	for i := range sorted {
		if sorted[i].Digest == "" {
			sorted[i].Digest = DigestOf(sorted[i].Content)
		}
		// Length-prefixed fields keep the set digest unambiguous even if a
		// name contains the separator.
		fmt.Fprintf(h, "%d:%s|%d:%s|%s\n", len(sorted[i].Kind), sorted[i].Kind, len(sorted[i].Name), sorted[i].Name, sorted[i].Digest)
	}
	return Snapshot{Name: name, Resources: sorted, Digest: "sha256:" + hex.EncodeToString(h.Sum(nil))}
}

// DigestOf returns the content digest in the same shape used everywhere else.
func DigestOf(b []byte) string {
	sum := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// ByKind returns resources of one kind, in name order.
func (s Snapshot) ByKind(k Kind) []Resource {
	var out []Resource
	for _, r := range s.Resources {
		if r.Kind == k {
			out = append(out, r)
		}
	}
	return out
}

// Get returns one resource by kind and name.
func (s Snapshot) Get(k Kind, name string) (Resource, bool) {
	for _, r := range s.Resources {
		if r.Kind == k && r.Name == name {
			return r, true
		}
	}
	return Resource{}, false
}

// Item is one line of a placement report.
type Item struct {
	Resource  string
	Placement Placement
	// Note explains emulation or loss in the user's terms, e.g. "this engine
	// has no skill discovery; the body is inlined into AGENTS.md".
	Note string
}

// Report is the declared outcome of attaching a snapshot to one engine.
//
// It is a first-class artifact, not a log line: the architecture requires
// lossy migrations to be declared, and a user choosing an engine needs to see
// what their definition loses before they run it.
type Report struct {
	Harness string
	Items   []Item
}

// Lossy returns the items that are not native.
func (r Report) Lossy() []Item {
	var out []Item
	for _, it := range r.Items {
		if it.Placement != PlacementNative {
			out = append(out, it)
		}
	}
	return out
}

// Empty reports whether nothing was degraded.
func (r Report) Empty() bool { return len(r.Lossy()) == 0 }

// String renders the report for humans (CLI, doctor output).
func (r Report) String() string {
	if r.Empty() {
		return fmt.Sprintf("%s: all resources attached natively", r.Harness)
	}
	out := fmt.Sprintf("%s:", r.Harness)
	for _, it := range r.Lossy() {
		out += fmt.Sprintf("\n  - %s [%s] %s", it.Resource, it.Placement, it.Note)
	}
	return out
}
