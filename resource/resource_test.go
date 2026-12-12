package resource_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lipstick-dev/lipstick/resource"
)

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

func TestLoadReadsCanonicalLayout(t *testing.T) {
	root := t.TempDir()
	write(t, root, "skills/review/SKILL.md", "# Review\n")
	write(t, root, "skills/review/run.sh", "echo hi\n")
	write(t, root, "knowledge/a.md", "alpha")
	write(t, root, "context/persona.md", "be careful")

	snap, err := resource.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Resources) != 3 {
		t.Fatalf("resources = %d, want 3", len(snap.Resources))
	}
	// Sorted by kind then name, so output and digests are stable.
	keys := make([]string, 0, len(snap.Resources))
	for _, r := range snap.Resources {
		keys = append(keys, r.Key())
	}
	want := []string{"context/persona.md", "knowledge/a.md", "skill/review"}
	if strings.Join(keys, ",") != strings.Join(want, ",") {
		t.Fatalf("keys = %v, want %v", keys, want)
	}
	if snap.Resources[2].Path != "skills/review" {
		t.Fatalf("skill path = %q", snap.Resources[2].Path)
	}
}

// A skill's digest must cover its sibling files: editing run.sh changes what the
// skill does, so it must change what the session was bound to.
func TestSkillDigestCoversSiblings(t *testing.T) {
	root := t.TempDir()
	write(t, root, "skills/s/SKILL.md", "body")
	first, err := resource.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	write(t, root, "skills/s/helper.sh", "echo changed")
	second, err := resource.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	if first.Digest == second.Digest {
		t.Fatal("adding a sibling file did not change the snapshot digest")
	}
	if first.Resources[0].Digest == second.Resources[0].Digest {
		t.Fatal("adding a sibling file did not change the skill digest")
	}
}

// Filesystem order, mtimes and git metadata must not participate: two checkouts
// of the same skill are the same resource.
func TestDigestIsStableAcrossReloads(t *testing.T) {
	root := t.TempDir()
	write(t, root, "skills/s/SKILL.md", "body")
	write(t, root, "skills/s/b.sh", "b")
	write(t, root, "skills/s/a.sh", "a")
	a, err := resource.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	b, err := resource.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	if a.Digest != b.Digest {
		t.Fatalf("digest changed between loads: %s vs %s", a.Digest, b.Digest)
	}
}

func TestBrokenDefinitionIsAnError(t *testing.T) {
	root := t.TempDir()
	// A skill directory without SKILL.md is a typo; ignoring it would make the
	// agent quietly dumber.
	if err := os.MkdirAll(filepath.Join(root, "skills", "broken"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := resource.Load(root); err == nil {
		t.Fatal("skill without SKILL.md accepted")
	}

	// A stray file in skills/ is likewise a mistake.
	root2 := t.TempDir()
	write(t, root2, "skills/notadir.md", "x")
	if _, err := resource.Load(root2); err == nil {
		t.Fatal("file in skills/ accepted")
	}
}

func TestEmptyDefinitionIsValid(t *testing.T) {
	snap, err := resource.Load(t.TempDir())
	if err != nil {
		t.Fatalf("empty definition rejected: %v", err)
	}
	if len(snap.Resources) != 0 || snap.Digest == "" {
		t.Fatalf("snapshot = %+v", snap)
	}
}

func TestMissingDirectoryIsAnError(t *testing.T) {
	if _, err := resource.Load(filepath.Join(t.TempDir(), "nope")); err == nil {
		t.Fatal("missing definition accepted")
	}
}

func TestReportRendering(t *testing.T) {
	empty := resource.Report{Harness: "claude"}
	if !empty.Empty() || !strings.Contains(empty.String(), "natively") {
		t.Fatalf("empty report = %q", empty.String())
	}
	lossy := resource.Report{Harness: "codex", Items: []resource.Item{
		{Resource: "skill/review", Placement: resource.PlacementLossy, Note: "no discovery"},
	}}
	if lossy.Empty() {
		t.Fatal("lossy report claims to be empty")
	}
	if got := lossy.String(); !strings.Contains(got, "skill/review") || !strings.Contains(got, "no discovery") {
		t.Fatalf("report = %q", got)
	}
}
