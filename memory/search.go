package memory

import (
	"context"
	"math"
	"sort"
	"strings"
	"time"
	"unicode"
)

// DefaultRecencyHalfLife is the ranking half-life for memory search. It follows
// the 30-day half-life used by file-memory systems: old entries remain
// searchable, but current facts rank above stale ones unless the query resolves
// a historical instant.
const DefaultRecencyHalfLife = 30 * 24 * time.Hour

const (
	bm25K1 = 1.2
	bm25B  = 0.75
)

func splitTokens(text string) []string {
	return strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsNumber(r) && r != '_' && r != '-' && r != '/'
	})
}

type searchDoc struct {
	path      string
	line      int
	text      string
	tokens    []string
	createdAt time.Time
}

// bm25Search ranks lines with Okapi BM25 and applies an exponential recency
// factor. It is deliberately line-oriented so a hit still points at a concrete
// memory line, while scoring uses the whole candidate set instead of raw term
// counts.
func bm25Search(docs []searchDoc, terms []string, anchor time.Time, halfLife time.Duration) []Hit {
	if len(docs) == 0 || len(terms) == 0 {
		return nil
	}
	df := make(map[string]int, len(terms))
	totalLen := 0
	for _, d := range docs {
		seen := make(map[string]struct{}, len(d.tokens))
		for _, tok := range d.tokens {
			if _, ok := seen[tok]; ok {
				continue
			}
			seen[tok] = struct{}{}
			df[tok]++
		}
		totalLen += len(d.tokens)
	}
	avgLen := float64(totalLen) / float64(len(docs))
	if avgLen == 0 {
		avgLen = 1
	}

	var hits []Hit
	for _, d := range docs {
		tf := make(map[string]int, len(terms))
		for _, tok := range d.tokens {
			tf[tok]++
		}
		score := 0
		rank := 0.0
		dl := float64(len(d.tokens))
		for _, term := range terms {
			n := tf[term]
			if n == 0 {
				continue
			}
			score += n
			idf := math.Log(1 + (float64(len(docs))-float64(df[term])+0.5)/(float64(df[term])+0.5))
			denom := float64(n) + bm25K1*(1-bm25B+bm25B*dl/avgLen)
			rank += idf * (float64(n) * (bm25K1 + 1)) / denom
		}
		if score == 0 {
			continue
		}
		rank *= recencyFactor(d.createdAt, anchor, halfLife)
		hits = append(hits, Hit{
			Path:  d.path,
			Line:  d.line,
			Text:  truncateAtBoundary(strings.TrimSpace(d.text), 400),
			Score: score,
			Rank:  rank,
		})
	}
	return hits
}

func recencyFactor(created, anchor time.Time, halfLife time.Duration) float64 {
	if halfLife <= 0 || created.IsZero() || anchor.IsZero() {
		return 1
	}
	age := anchor.Sub(created)
	if age <= 0 {
		return 1
	}
	return math.Exp(-math.Ln2 * float64(age) / float64(halfLife))
}

func searchDocsFromRecords(ctx context.Context, l *ledger, opts SearchOptions) ([]searchDoc, error) {
	var docs []searchDoc
	for _, r := range l.records {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !opts.IncludeQuarantine && IsQuarantine(r.Path) {
			continue
		}
		if !recordVisible(r, opts.At, opts.IncludeSuperseded) {
			continue
		}
		docs = appendLineDocs(docs, r.Path, r.Text, r.CreatedAt)
	}
	return docs, nil
}

func searchDocsFromFiles(docs []document, opts SearchOptions) []searchDoc {
	var out []searchDoc
	for _, d := range docs {
		content := d.content
		if d.path != CuratedFile {
			content = stripViewMeta(content)
		}
		created := dailyPathTime(d.path)
		if created.IsZero() {
			created = opts.Now
			if created.IsZero() {
				created = time.Now()
			}
		}
		out = appendLineDocs(out, d.path, string(content), created)
	}
	return out
}

func appendLineDocs(dst []searchDoc, path, text string, created time.Time) []searchDoc {
	for i, line := range strings.Split(text, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		dst = append(dst, searchDoc{
			path:      path,
			line:      i + 1,
			text:      line,
			tokens:    splitTokens(line),
			createdAt: created,
		})
	}
	return dst
}

func sortHits(hits []Hit, limit int) []Hit {
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].Rank != hits[j].Rank {
			return hits[i].Rank > hits[j].Rank
		}
		if hits[i].Score != hits[j].Score {
			return hits[i].Score > hits[j].Score
		}
		if hits[i].Path != hits[j].Path {
			return hits[i].Path < hits[j].Path
		}
		return hits[i].Line < hits[j].Line
	})
	if len(hits) > limit {
		hits = hits[:limit]
	}
	return hits
}
