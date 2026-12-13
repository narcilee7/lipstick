// Package redact removes known secret values from events on their way to the
// log and to live subscribers.
//
// The problem it solves is not theoretical: a tool's output is stored verbatim,
// and `printenv` is a shell command. So is `cat ~/.aws/credentials`. A model
// that runs one of those, or repeats a key pasted into its prompt, writes the
// value into the session log — which is then replayed, exported, printed and
// shipped in a bug report.
//
// What this is:
//
//   - a seatbelt for the values lipstick itself injected (connector tokens,
//     ${secret:…} env), which it knows exactly, plus the shapes of common
//     credentials for values it did not inject.
//   - applied at the two places an event leaves the system: the durable append
//     and the fan-out to subscribers. One event, one policy.
//
// What this is not:
//
//   - a defence against an agent that transforms the value first. base64 of a
//     token is unreadable to a value match (that was measured, not assumed).
//     A log redacted this way is safe against accidents, not against a hostile
//     model — the sandbox and the policy engine are the answer to that.
//   - encryption at rest, and not a reason to keep secrets somewhere the agent
//     can read them.
//
// The package is pure: no I/O, no clock, no store. It holds values in memory
// only, and its labels say *which* secret leaked without saying what it was.
package redact

import (
	"encoding/base64"
	"regexp"
	"sort"
	"strings"
	"sync"

	"github.com/lipstick-dev/lipstick/protocol"
)

// Label is the marker left in place of a value: `[redacted:notion]`.
//
// It keeps the secret's *name* because "something secret was here" is useless
// during an incident — which one, and from where, is the question.
func Label(name string) string {
	if name == "" {
		name = "secret"
	}
	return "[redacted:" + name + "]"
}

// minValueLen keeps short values from being redacted: a two-character secret is
// not worth corrupting every occurrence of those two characters in a log.
const minValueLen = 6

// Redactor holds the values to remove. A nil *Redactor is a valid no-op, so a
// host without one behaves exactly as before.
type Redactor struct {
	mu     sync.RWMutex
	exact  map[string]string // value (and its base64 form) -> label
	shapes []*shape
}

type shape struct {
	re    *regexp.Regexp
	label string
}

// New builds an empty redactor.
func New() *Redactor {
	return &Redactor{
		exact: make(map[string]string),
		shapes: []*shape{
			// Bearer tokens in headers, args and pasted curl commands.
			{regexp.MustCompile(`(?i)\bBearer\s+[A-Za-z0-9._~+/=-]{16,}`), "bearer"},
			{regexp.MustCompile(`xox[abprs]-[A-Za-z0-9-]{10,}`), "slack"},
			{regexp.MustCompile(`gh[pousr]_[A-Za-z0-9]{20,}`), "github"},
			{regexp.MustCompile(`github_pat_[A-Za-z0-9_]{20,}`), "github"},
			{regexp.MustCompile(`ntn_[A-Za-z0-9]{20,}`), "notion"},
			{regexp.MustCompile(`sk_(live|test)_[A-Za-z0-9]{10,}`), "stripe"},
			{regexp.MustCompile(`sk-[A-Za-z0-9]{20,}`), "api-key"},
			{regexp.MustCompile(`AKIA[0-9A-Z]{16}`), "aws"},
			// A whole PEM private key, which is the one shape whose length makes
			// a log useless to read and a leak impossible to undo.
			{regexp.MustCompile(`(?s)-----BEGIN [A-Z ]*PRIVATE KEY-----.*?-----END [A-Z ]*PRIVATE KEY-----`), "private-key"},
		},
	}
}

// Add registers a value to remove, labelled with the secret's name. Values
// shorter than a plausible token are ignored rather than redacted.
//
// The base64 form is registered too: `printenv TOKEN | base64` is one shell
// pipe away and is what an agent does when it means to be helpful about
// "encoding". It is the only transform covered — see the package comment.
func (r *Redactor) Add(value, name string) {
	if r == nil || len(value) < minValueLen {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	label := Label(name)
	r.exact[value] = label
	if len(value) >= 12 {
		r.exact[base64.StdEncoding.EncodeToString([]byte(value))] = label
	}
}

// Empty reports whether any *registered value* is held.
//
// It is not a shortcut for "nothing to do": the credential-shape patterns are
// always active, because the value a user pasted into a prompt was never
// registered anywhere. Calling this to skip String would silently disable them
// — which is exactly the bug this comment replaces.
func (r *Redactor) Empty() bool {
	if r == nil {
		return true
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return len(r.exact) == 0
}

// String redacts one string. Longest values first, so a token that contains
// another token does not leave a fragment behind.
func (r *Redactor) String(s string) string {
	if r == nil || s == "" {
		return s
	}
	r.mu.RLock()
	values := make([]string, 0, len(r.exact))
	for v := range r.exact {
		values = append(values, v)
	}
	r.mu.RUnlock()

	sort.Slice(values, func(i, j int) bool { return len(values[i]) > len(values[j]) })
	for _, v := range values {
		if strings.Contains(s, v) {
			s = strings.ReplaceAll(s, v, r.exact[v])
		}
	}
	for _, sh := range r.shapes {
		s = sh.re.ReplaceAllStringFunc(s, func(m string) string {
			// Keep the scheme word ("Bearer") so the line still reads as a
			// header rather than an unexplained hole.
			if sh.label == "bearer" {
				return "Bearer " + Label(sh.label)
			}
			return Label(sh.label)
		})
	}
	return s
}

// Event redacts one event: the raw harness frame, and the typed payload.
//
// The payload is redacted through its own JSON so this file does not need a
// case per payload type — a new payload carrying free text is covered the day it
// is added, not the day somebody remembers.
func (r *Redactor) Event(ev protocol.Event) protocol.Event {
	if r == nil {
		return ev
	}
	if len(ev.Raw) > 0 {
		ev.Raw = []byte(r.String(string(ev.Raw)))
	}
	if ev.Payload == nil {
		return ev
	}
	data, err := protocol.MarshalPayload(ev.Payload)
	if err != nil {
		return ev
	}
	redacted := r.String(string(data))
	if redacted == string(data) {
		// Nothing to hide: keep the original payload, including its shape.
		return ev
	}
	if typed, err := protocol.UnmarshalPayload(ev.Type, []byte(redacted)); err == nil && typed != nil {
		ev.Payload = typed
	}
	return ev
}
