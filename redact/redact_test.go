package redact

import (
	"encoding/base64"
	"strings"
	"testing"

	"github.com/lipstick-dev/lipstick/protocol"
)

const token = "ntn_SUPERSECRET1234567890"

func TestKnownValuesAreReplacedWithALabel(t *testing.T) {
	r := New()
	r.Add(token, "notion")

	got := r.String("curl -H 'Authorization: Bearer " + token + "' https://x")
	if strings.Contains(got, token) {
		t.Fatalf("value survived: %s", got)
	}
	if !strings.Contains(got, "[redacted:notion]") {
		t.Fatalf("no label, so the log cannot say which secret leaked: %s", got)
	}
}

// One shell pipe away from the value, and the shape an agent reaches for when
// it wants to "helpfully" encode something.
func TestBase64OfAKnownValueIsRedactedToo(t *testing.T) {
	r := New()
	r.Add(token, "notion")
	encoded := base64.StdEncoding.EncodeToString([]byte(token))
	got := r.String("printenv TOKEN | base64 -> " + encoded)
	if strings.Contains(got, encoded) {
		t.Fatalf("base64 form survived: %s", got)
	}
}

// Values lipstick did not inject are caught by shape, because a user's own key
// pasted into a prompt has no registration anywhere.
func TestCredentialShapesAreCaught(t *testing.T) {
	r := New()
	cases := map[string]string{
		"header": `{"Authorization":"Bearer eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.abc"}`,
		"slack":  "token is xoxb-123456789012-abcdefghijkl",
		"github": "ghp_abcdefghijklmnopqrstuvwxyz0123456789",
		"notion": "ntn_abcdefghijklmnopqrstuvwxyz",
		"stripe": "sk_live_abcdefghijklmnop",
		"aws":    "AKIAIOSFODNN7EXAMPLE",
		"pem":    "-----BEGIN RSA PRIVATE KEY-----\nMIIEow\n-----END RSA PRIVATE KEY-----",
	}
	for name, in := range cases {
		out := r.String(in)
		if out == in {
			t.Errorf("%s: nothing was redacted from %q", name, in)
		}
	}
	// A Bearer header keeps its scheme word: the line still reads as a header.
	if out := r.String(cases["header"]); !strings.Contains(out, "Bearer [redacted:bearer]") {
		t.Fatalf("bearer redaction = %q", out)
	}
}

func TestNothingIsRedactedWithoutValues(t *testing.T) {
	r := New()
	plain := "just a line about tea"
	if got := r.String(plain); got != plain {
		t.Fatalf("plain text was touched: %q", got)
	}
	if !r.Empty() {
		t.Fatal("a fresh redactor is not empty")
	}
	var nilRedactor *Redactor
	if got := nilRedactor.String(plain); got != plain {
		t.Fatal("a nil redactor must be a no-op")
	}
	if !nilRedactor.Empty() {
		t.Fatal("nil redactor is not empty")
	}
}

// Short values are ignored on purpose: redacting every "a1" would turn the log
// into confetti.
func TestShortValuesAreNotRegistered(t *testing.T) {
	r := New()
	r.Add("a1", "tiny")
	if !r.Empty() {
		t.Fatal("a two-character value was registered")
	}
}

func TestEventRedactsBothPayloadAndRaw(t *testing.T) {
	r := New()
	r.Add(token, "notion")

	ev := protocol.Event{
		Type: protocol.EventToolCall,
		Payload: protocol.ToolCallPayload{
			ToolCallID: "c1",
			Name:       "bash",
			Result:     "the token is " + token,
		},
		Raw: []byte(`{"raw":{"out":"` + token + `"}}`),
	}
	out := r.Event(ev)
	if strings.Contains(out.Payload.(*protocol.ToolCallPayload).Result, token) {
		t.Fatalf("payload survived: %+v", out.Payload)
	}
	if strings.Contains(string(out.Raw), token) {
		t.Fatalf("raw survived: %s", out.Raw)
	}
	// The rest of the payload is intact and still typed: consumers must not
	// notice redaction happened.
	p := out.Payload.(*protocol.ToolCallPayload)
	if p.ToolCallID != "c1" || p.Name != "bash" {
		t.Fatalf("redaction damaged the payload: %+v", p)
	}
}

// A payload with nothing to hide keeps its original shape: redaction must be
// invisible when there is nothing to redact.
func TestUnchangedPayloadKeepsItsShape(t *testing.T) {
	r := New()
	r.Add(token, "notion")
	ev := protocol.Event{
		Type:    protocol.EventAgentMessage,
		Payload: protocol.AgentMessagePayload{Text: "nothing secret here"},
	}
	out := r.Event(ev)
	if _, ok := out.Payload.(protocol.AgentMessagePayload); !ok {
		t.Fatalf("payload shape changed to %T", out.Payload)
	}
}

// The value is held in memory only: nothing here writes it anywhere, and the
// label carries the name, never the value.
func TestLabelDoesNotContainTheValue(t *testing.T) {
	r := New()
	r.Add(token, "notion")
	out := r.String("x " + token + " y")
	if strings.Contains(out, token) || !strings.Contains(out, "notion") {
		t.Fatalf("label = %q", out)
	}
}
