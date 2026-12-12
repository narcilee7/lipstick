package serve

// Dreaming is memory consolidation off the critical path (architecture §10).
// The scheduler here is deliberately dumb — a ticker that asks the memory
// store to run one pass — because the interesting part is the dreamer, not the
// timing.
//
// The default dreamer runs the agent's own harness on a consolidation prompt.
// lipstick has no model layer (ADR-0004), so "a cheap model" cannot be a
// direct API call from here; background runs through the same pipeline are the
// only path that keeps that boundary.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/lipstick-dev/lipstick/apps/cli/internal/pipeline"
	"github.com/lipstick-dev/lipstick/memory"
	"github.com/lipstick-dev/lipstick/protocol"
)

// DefaultDreamTimeout bounds one consolidation run. Dreaming must never hold a
// daemon hostage; a slow model simply skips this cycle.
const DefaultDreamTimeout = 5 * time.Minute

// HarnessDreamer consolidates memory by running the agent's harness once with a
// strict JSON-only prompt, then parsing the proposal.
type HarnessDreamer struct {
	base    pipeline.Options
	log     io.Writer
	timeout time.Duration
}

// NewHarnessDreamer builds the default dreamer. base should carry AgentDir,
// Harness/Binary and StateDir; the per-run prompt and session id are set here.
func NewHarnessDreamer(base pipeline.Options, log io.Writer) *HarnessDreamer {
	if log == nil {
		log = io.Discard
	}
	return &HarnessDreamer{base: base, log: log, timeout: DefaultDreamTimeout}
}

var _ memory.Dreamer = (*HarnessDreamer)(nil)

// Consolidate implements memory.Dreamer.
func (d *HarnessDreamer) Consolidate(ctx context.Context, req memory.DreamRequest) (memory.Consolidation, error) {
	opts := d.base
	opts.Prompt = consolidationPrompt(req)
	opts.SessionID = ""
	// Maintenance runs are not conversations: no session record, no turn
	// recorder, no event log noise.
	opts.NoPersist = true
	opts.NoRecord = true
	opts.Registry = nil
	opts.EventLog = nil

	prep, err := pipeline.Prepare(opts)
	if err != nil {
		return memory.Consolidation{}, err
	}
	runCtx, cancel := context.WithTimeout(ctx, d.timeout)
	defer cancel()

	sess, err := pipeline.Start(runCtx, prep, opts)
	if err != nil {
		return memory.Consolidation{}, err
	}
	defer func() { _ = sess.Close(context.Background()) }()

	answer, err := collectAnswer(runCtx, sess.Events)
	if err != nil {
		return memory.Consolidation{}, err
	}
	fmt.Fprintf(d.log, "dream: consolidation answer received (%d bytes)\n", len(answer))
	return parseConsolidation(answer)
}

// collectAnswer reads the run until the turn completes.
func collectAnswer(ctx context.Context, events <-chan protocol.Event) (string, error) {
	var answer strings.Builder
	for {
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case ev, ok := <-events:
			if !ok {
				return "", fmt.Errorf("dream: event stream closed")
			}
			switch ev.Type {
			case protocol.EventAgentMessage:
				p, ok := protocol.PayloadAs[protocol.AgentMessagePayload](ev)
				if ok {
					answer.WriteString(p.Text)
				}
			case protocol.EventError:
				p, _ := protocol.PayloadAs[protocol.ErrorPayload](ev)
				return "", fmt.Errorf("dream run failed: %s", p.Message)
			case protocol.EventTurnCompleted:
				if strings.TrimSpace(answer.String()) == "" {
					return "", fmt.Errorf("dream: empty answer")
				}
				return answer.String(), nil
			}
		}
	}
}

// consolidationPrompt asks for a curated document plus optional facts. The
// daily logs are appended raw: the model is told what to keep, not what to
// summarize away.
func consolidationPrompt(req memory.DreamRequest) string {
	var b strings.Builder
	b.WriteString("You are consolidating an agent's durable memory. Read the curated memory and the daily logs.\n")
	b.WriteString("Return ONLY a JSON object, no prose, with this shape:\n")
	b.WriteString(`{"curated":"<new MEMORY.md, markdown>","summary":"<one line>","facts":[{"text":"...","entities":["..."]}]}`)
	b.WriteString("\n\nRules: keep durable preferences, decisions, identities and constraints; drop small talk and duplicated lines; ")
	b.WriteString("never invent facts; never include secrets, tokens or passwords; if nothing should change return {\"curated\":null}.\n\n")
	b.WriteString("<curated>\n")
	b.Write(req.Curated)
	b.WriteString("\n</curated>\n")
	for _, doc := range req.Daily {
		fmt.Fprintf(&b, "\n<daily path=%q>\n%s\n</daily>\n", doc.Path, doc.Content)
	}
	return b.String()
}

// parseConsolidation extracts the JSON object from an answer that may be
// wrapped in code fences or prose.
func parseConsolidation(answer string) (memory.Consolidation, error) {
	start := strings.Index(answer, "{")
	end := strings.LastIndex(answer, "}")
	if start < 0 || end <= start {
		return memory.Consolidation{}, fmt.Errorf("dream: no JSON object in answer")
	}
	var raw struct {
		Curated *string `json:"curated"`
		Summary string  `json:"summary"`
		Facts   []struct {
			Text     string   `json:"text"`
			Entities []string `json:"entities"`
		} `json:"facts"`
	}
	if err := json.Unmarshal([]byte(answer[start:end+1]), &raw); err != nil {
		return memory.Consolidation{}, fmt.Errorf("dream: parse consolidation: %w", err)
	}
	out := memory.Consolidation{Summary: strings.TrimSpace(raw.Summary)}
	if raw.Curated != nil {
		out.Curated = []byte(*raw.Curated)
	}
	for _, f := range raw.Facts {
		if strings.TrimSpace(f.Text) == "" {
			continue
		}
		out.Facts = append(out.Facts, memory.Fact{Text: f.Text, Entities: f.Entities})
	}
	return out, nil
}
