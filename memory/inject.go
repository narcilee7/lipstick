package memory

import (
	"context"
	"fmt"
	"path"
	"strings"
	"time"
	"unicode/utf8"
)

// InjectionOptions controls what is loaded into a session at startup.
type InjectionOptions struct {
	// Now anchors "today" and "yesterday". Zero means time.Now.
	Now time.Time
	// Budget is the maximum number of bytes injected. Zero uses
	// DefaultContextBudget.
	Budget int
	// Days is how many daily logs to include, ending at Now. Zero uses
	// DefaultContextDays.
	Days int
	// IncludeQuarantine injects untrusted external material with a warning.
	// Off by default: quarantine exists precisely so poisoned content is not
	// silently placed in the model's context.
	IncludeQuarantine bool
	// At resolves the memory state at an instant instead of the current
	// views. Zero means current.
	At time.Time
}

// Injection is the prompt-ready memory block plus bookkeeping for auditing and
// for tests that assert the budget was honored.
type Injection struct {
	Text      string
	Files     []string
	Bytes     int
	Truncated bool
}

// Injection builds the startup memory block. It is a thin view over BuildPack so
// the text and the auditable pack can never diverge.
func (s *Store) Injection(ctx context.Context, opts InjectionOptions) (Injection, error) {
	p, err := s.BuildPack(ctx, opts)
	if err != nil {
		return Injection{}, err
	}
	return Injection{Text: p.Text, Files: p.Files, Bytes: p.Bytes, Truncated: p.Truncated}, nil
}

// SearchOptions controls the file scan and historical resolution.
type SearchOptions struct {
	// Limit caps returned hits. Zero uses DefaultSearchLimit (10).
	Limit int
	// IncludeQuarantine searches untrusted material. Off by default.
	IncludeQuarantine bool
	// At resolves records valid at an instant. Zero searches current views.
	At time.Time
	// IncludeSuperseded includes replaced records when searching current
	// history. It does not resurrect withheld or forgotten records.
	IncludeSuperseded bool
	// RecencyHalfLife controls ranking decay. Zero uses
	// DefaultRecencyHalfLife; a negative value disables decay.
	RecencyHalfLife time.Duration
	// Now anchors recency ranking. Zero means time.Now unless At is set.
	Now time.Time
	// Semantic uses the optional vector index instead of BM25. It errors if
	// no embedder/index was configured.
	Semantic bool
}

// DefaultSearchLimit is used when SearchOptions.Limit is zero.
const DefaultSearchLimit = 10

// Hit is one matching line. Score is the term-frequency count (kept for
// compatibility); Rank is the BM25 score after recency decay and is the sort
// key.
type Hit struct {
	Path  string
	Line  int
	Text  string
	Score int
	Rank  float64
}

// Search scans curated and daily files line by line. It is intentionally a
// grep, not an embedding index: benchmarks in the research found plain lexical
// retrieval competitive with memory products, and the vector backend remains
// an optional future implementation behind the same shape.
func (s *Store) Search(ctx context.Context, query string, opts SearchOptions) ([]Hit, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	terms := tokenize(query)
	if len(terms) == 0 {
		return nil, nil
	}
	limit := opts.Limit
	if limit <= 0 {
		limit = DefaultSearchLimit
	}
	anchor := opts.At
	if anchor.IsZero() {
		anchor = opts.Now
	}
	if anchor.IsZero() {
		anchor = time.Now()
	}
	halfLife := opts.RecencyHalfLife
	if halfLife == 0 {
		halfLife = DefaultRecencyHalfLife
	}
	if opts.Semantic {
		return s.semanticSearch(ctx, query, opts, limit)
	}

	l, err := s.loadLedger()
	if err != nil {
		return nil, err
	}
	if len(l.records) > 0 {
		sdocs, searchErr := searchDocsFromRecords(ctx, l, opts)
		if searchErr != nil {
			return nil, searchErr
		}
		return sortHits(bm25Search(sdocs, terms, anchor, halfLife), limit), nil
	}

	docs, err := s.documents(opts.IncludeQuarantine)
	if err != nil {
		return nil, err
	}
	return sortHits(bm25Search(searchDocsFromFiles(docs, opts), terms, anchor, halfLife), limit), nil
}

func tokenize(query string) []string {
	seen := make(map[string]struct{})
	var out []string
	for _, field := range splitTokens(query) {
		if field == "" {
			continue
		}
		if _, ok := seen[field]; ok {
			continue
		}
		seen[field] = struct{}{}
		out = append(out, field)
	}
	return out
}

func truncateAtBoundary(s string, n int) string {
	if n <= 0 {
		return ""
	}
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	cut := s[:n]
	if i := strings.LastIndexByte(cut, '\n'); i > len(cut)/2 {
		cut = cut[:i+1]
	}
	return cut
}

// DatedPaths is a small helper for callers that need the exact daily and
// quarantine path for a timestamp without duplicating the layout.
func DatedPaths(at time.Time) (daily, quarantine string) {
	return dailyPath(at), quarantinePath(at)
}

// IsQuarantine reports whether a logical path belongs to the quarantine area.
func IsQuarantine(rel string) bool {
	return strings.HasPrefix(path.Clean(rel), QuarantineDir+"/")
}

// formatHit renders one search hit for a model-facing tool. Keeping the format
// here (instead of in the tool adapter) means every surface lists matches the
// same way.
func formatHit(h Hit) string {
	return fmt.Sprintf("%s:%d: %s", h.Path, h.Line, h.Text)
}
