package main

// The catalog's product surface: `lipstick connectors list|show`.
//
// These tests assert the two things a discoverable catalog has to do — name
// every preset, and tell the truth about what is not one — plus the rule that
// `show` prints instructions instead of a credential.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lipstick-dev/lipstick/connector"
)

func TestConnectorsListNamesEveryPreset(t *testing.T) {
	out, err := runCLI(t, "connectors", "list")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range connector.All() {
		if !strings.Contains(out, p.Name) {
			t.Fatalf("list is missing preset %q:\n%s", p.Name, out)
		}
	}
	// The honest half: a system that cannot be signed in says so.
	for _, m := range connector.Missing() {
		if !strings.Contains(out, m.Name) {
			t.Fatalf("list does not mention the unavailable %q:\n%s", m.Name, out)
		}
	}
	if !strings.Contains(out, "not preset") {
		t.Fatalf("list does not separate presets from unavailable systems:\n%s", out)
	}
}

func TestConnectorsShowPrintsTheInjectionSiteNotTheValue(t *testing.T) {
	out, err := runCLI(t, "connectors", "show", "github")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"type: github",
		"secret: github",
		"lipstick secrets set github",
		"Authorization",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("show output is missing %q:\n%s", want, out)
		}
	}
	// No token can appear: show never reads the credential store.
	if strings.Contains(out, "${secret:") {
		t.Fatalf("show printed a raw reference instead of prose:\n%s", out)
	}
}

func TestConnectorsShowExplainsAnUnavailableSystem(t *testing.T) {
	missing := connector.Missing()
	if len(missing) == 0 {
		t.Skip("nothing on the not-ready list")
	}
	out, err := runCLI(t, "connectors", "show", missing[0].Name)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "not a preset") || !strings.Contains(out, missing[0].Why) {
		t.Fatalf("show did not explain %q:\n%s", missing[0].Name, out)
	}
}

func TestConnectorsShowRejectsAnUnknownType(t *testing.T) {
	out, err := runCLI(t, "connectors", "show", "gihub")
	if err == nil {
		t.Fatalf("unknown type accepted: %s", out)
	}
	if !strings.Contains(err.Error(), "github") {
		t.Fatalf("error does not suggest the known names: %v", err)
	}
}

// doctor is the last gate before a session: a missing prerequisite or secret
// has to be a line here, not a mystery at the first tool call.
func TestDoctorChecksPresetConnectors(t *testing.T) {
	t.Setenv("LIPSTICK_CREDENTIAL_BACKEND", "file")
	agent := t.TempDir()
	body := "name: a\nharness: fake\nconnectors:\n  - {name: github, type: github, secret: github}\n"
	if err := os.WriteFile(filepath.Join(agent, "agent.yaml"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	stateDir := t.TempDir()

	out, err := runCLI(t, "doctor", "--agent", agent, "--state", stateDir)
	if err == nil {
		t.Fatalf("doctor passed with a missing connector secret: %s", out)
	}
	// A preset connector's reference lives in the catalog, not in agent.yaml,
	// so this is the regression guard for a doctor that only scans the file.
	if !strings.Contains(out, "missing github") {
		t.Fatalf("doctor did not notice the preset connector's secret:\n%s", out)
	}

	if _, err := runCLI(t, "secrets", "set", "github", "--value", "tok", "--state", stateDir); err != nil {
		t.Fatal(err)
	}
	out, err = runCLI(t, "doctor", "--agent", agent, "--state", stateDir)
	if err != nil {
		t.Fatalf("doctor err=%v out=%q", err, out)
	}
	if !strings.Contains(out, "connector: ok (github via github") {
		t.Fatalf("doctor did not report the connector binding:\n%s", out)
	}
}

// The catalog has two acquisition paths, and the commands must respect which
// one a type uses: a static-token preset cannot be signed in, an OAuth preset
// cannot be pasted.
func TestConnectorsLoginRefusesATokenPreset(t *testing.T) {
	out, err := runCLI(t, "connectors", "login", "github", "--state", t.TempDir())
	if err == nil {
		t.Fatalf("login accepted a static-token preset: %s", out)
	}
	if !strings.Contains(err.Error(), "secrets set") {
		t.Fatalf("error does not point at the right command: %v", err)
	}
}

func TestConnectorsListNamesTheAuthKind(t *testing.T) {
	out, err := runCLI(t, "connectors", "list")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range connector.All() {
		if p.Auth == connector.AuthOAuth && !strings.Contains(out, "login "+p.Name) && !strings.Contains(out, "oauth") {
			t.Fatalf("list does not mention oauth for %q:\n%s", p.Name, out)
		}
	}
	if !strings.Contains(out, "AUTH") {
		t.Fatalf("list has no auth column:\n%s", out)
	}
}

// An OAuth preset is signed in, not pasted: `show` must say which command.
func TestConnectorsShowOAuthPresetPointsAtLogin(t *testing.T) {
	oauth := ""
	for _, p := range connector.All() {
		if p.Auth == connector.AuthOAuth {
			oauth = p.Name
			break
		}
	}
	if oauth == "" {
		t.Skip("no oauth preset")
	}
	out, err := runCLI(t, "connectors", "show", oauth)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "lipstick connectors login "+oauth) {
		t.Fatalf("show does not point at login:\n%s", out)
	}
	if strings.Contains(out, "lipstick secrets set "+oauth) {
		t.Fatalf("show suggests pasting a token into an oauth connector:\n%s", out)
	}
}

// doctor distinguishes "signed in with a credential that renews" from "signed
// in with something that will quietly stop working".
func TestDoctorReportsWhetherAnOAuthCredentialRefreshes(t *testing.T) {
	t.Setenv("LIPSTICK_CREDENTIAL_BACKEND", "file")
	agent := t.TempDir()
	oauth := ""
	for _, p := range connector.All() {
		if p.Auth == connector.AuthOAuth {
			oauth = p.Name
			break
		}
	}
	if oauth == "" {
		t.Skip("no oauth preset")
	}
	body := "name: a\nharness: fake\nconnectors:\n  - {name: " + oauth + ", type: " + oauth + ", secret: " + oauth + "}\n"
	if err := os.WriteFile(filepath.Join(agent, "agent.yaml"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	stateDir := t.TempDir()

	out, err := runCLI(t, "doctor", "--agent", agent, "--state", stateDir)
	if err == nil || !strings.Contains(out, "not signed in yet") {
		t.Fatalf("doctor err=%v out=%q", err, out)
	}

	// A pasted long-lived token works but cannot renew itself.
	if _, err := runCLI(t, "secrets", "set", oauth, "--value", "pasted", "--state", stateDir); err != nil {
		t.Fatal(err)
	}
	out, err = runCLI(t, "doctor", "--agent", agent, "--state", stateDir)
	if err != nil || !strings.Contains(out, "does not refresh") {
		t.Fatalf("doctor err=%v out=%q", err, out)
	}

	// A refreshable credential is the state `connectors login` leaves behind.
	doc := `{"access_token":"a","refresh_token":"r","token_url":"https://x.test/token","client_id":"c","expires_at":"2099-01-01T00:00:00Z"}`
	if _, err := runCLI(t, "secrets", "set", oauth, "--value", doc, "--state", stateDir); err != nil {
		t.Fatal(err)
	}
	out, err = runCLI(t, "doctor", "--agent", agent, "--state", stateDir)
	if err != nil || !strings.Contains(out, "refreshes itself") {
		t.Fatalf("doctor err=%v out=%q", err, out)
	}
}

// status is the answer to "which of these still works?" — it must distinguish
// the four store outcomes, name the right remedy per auth kind, and not fail
// the shell (it is a report; doctor is the gate).
func TestConnectorsStatusReportsEachOutcome(t *testing.T) {
	t.Setenv("LIPSTICK_CREDENTIAL_BACKEND", "file")
	agent := t.TempDir()
	body := `name: demo
harness: fake
connectors:
  - {name: gh, type: github, secret: gh}
  - {name: notion, type: notion, secret: notion}
  - {name: figma, type: figma, secret: figma}
`
	if err := os.WriteFile(filepath.Join(agent, "agent.yaml"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	stateDir := t.TempDir()

	// Nothing stored yet: three remedies, each naming the right command.
	out, err := runCLI(t, "connectors", "status", "--agent", agent, "--state", stateDir)
	if err != nil {
		t.Fatalf("status is a report and must not fail: %v (%s)", err, out)
	}
	for _, want := range []string{
		"lipstick secrets set gh",          // token preset
		"lipstick connectors login notion", // oauth preset
		"3 of 3 not signed in",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("status output is missing %q:\n%s", want, out)
		}
	}

	// A static token, a valid refreshable one, and an expired-but-renewing one.
	if _, err := runCLI(t, "secrets", "set", "gh", "--value", "ghp_x", "--state", stateDir); err != nil {
		t.Fatal(err)
	}
	valid := `{"access_token":"a","refresh_token":"r","token_url":"https://x.test/token","client_id":"c","expires_at":"2099-01-01T00:00:00Z"}`
	if _, err := runCLI(t, "secrets", "set", "notion", "--value", valid, "--state", stateDir); err != nil {
		t.Fatal(err)
	}
	expired := `{"access_token":"a","refresh_token":"r","token_url":"https://x.test/token","client_id":"c","expires_at":"2001-01-01T00:00:00Z"}`
	if _, err := runCLI(t, "secrets", "set", "figma", "--value", expired, "--state", stateDir); err != nil {
		t.Fatal(err)
	}

	out, err = runCLI(t, "connectors", "status", "--agent", agent, "--state", stateDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"static token", "refreshable", "expires 2099-01-01", "renews on the next tool call"} {
		if !strings.Contains(out, want) {
			t.Fatalf("status output is missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "not signed in") {
		t.Fatalf("status claims an unsigned connector after all three were signed in:\n%s", out)
	}

	// An OAuth preset holding a pasted token is a specific hazard worth naming.
	if _, err := runCLI(t, "secrets", "set", "notion", "--value", "ntn_pasted", "--state", stateDir); err != nil {
		t.Fatal(err)
	}
	out, err = runCLI(t, "connectors", "status", "--agent", agent, "--state", stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "will not renew") {
		t.Fatalf("status hid a non-renewing credential on an oauth connector:\n%s", out)
	}
}

func TestConnectorsStatusJSONIsMachineReadable(t *testing.T) {
	t.Setenv("LIPSTICK_CREDENTIAL_BACKEND", "file")
	agent := t.TempDir()
	if err := os.WriteFile(filepath.Join(agent, "agent.yaml"),
		[]byte("name: demo\nharness: fake\nconnectors:\n  - {name: notion, type: notion, secret: notion}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := runCLI(t, "connectors", "status", "--agent", agent, "--state", t.TempDir(), "--json")
	if err != nil {
		t.Fatal(err)
	}
	var got []connector.Status
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("json: %v (%s)", err, out)
	}
	if len(got) != 1 || got[0].Name != "notion" || got[0].Auth != connector.AuthOAuth || got[0].State != connector.StateUnsigned {
		t.Fatalf("status = %+v", got)
	}
	if got[0].Remedy != "lipstick connectors login notion" {
		t.Fatalf("remedy = %q", got[0].Remedy)
	}
}
