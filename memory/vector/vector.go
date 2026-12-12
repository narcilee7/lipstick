// Package vector is an optional semantic retrieval backend for memory.
//
// It contains no model calls and no storage dependency: the host supplies an
// Embedder (a real embedding model, or HashEmbedder for tests/local use) and an
// Index. The default FlatIndex is a brute-force cosine index suitable for the
// modest corpus of a personal memory scope; a larger deployment can supply an
// HNSW/pgvector implementation behind the same interface.
package vector

import (
	"context"
	"errors"
	"hash/fnv"
	"math"
	"sort"
	"strings"
	"sync"
	"unicode"
)

// Embedder turns text into a vector. It is the only place a model endpoint may
// enter semantic memory; the memory layer never owns model traffic.
type Embedder interface {
	Embed(ctx context.Context, text string) ([]float32, error)
}

// Match is one vector search result.
type Match struct {
	ID    string
	Score float64
}

// Index stores vectors by record ID. Implementations must be safe for
// concurrent use because appends and searches may overlap.
type Index interface {
	Upsert(ctx context.Context, id string, vec []float32) error
	Delete(ctx context.Context, id string) error
	Search(ctx context.Context, vec []float32, limit int) ([]Match, error)
	Clear(ctx context.Context) error
	Len() int
}

// ErrDimension is returned when a vector has a different size than the index.
var ErrDimension = errors.New("vector: dimension mismatch")

// FlatIndex is a brute-force cosine index. It keeps normalized vectors, so a
// search is a single dot product per item.
type FlatIndex struct {
	mu   sync.RWMutex
	dim  int
	data map[string][]float32
}

// NewFlatIndex builds an empty index with the given dimension. A zero dimension
// is inferred from the first Upsert.
func NewFlatIndex(dim int) *FlatIndex {
	return &FlatIndex{dim: dim, data: make(map[string][]float32)}
}

func (f *FlatIndex) Upsert(_ context.Context, id string, vec []float32) error {
	if id == "" {
		return errors.New("vector: id is required")
	}
	if len(vec) == 0 {
		return errors.New("vector: empty vector")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.dim == 0 {
		f.dim = len(vec)
	}
	if len(vec) != f.dim {
		return ErrDimension
	}
	f.data[id] = normalize(vec)
	return nil
}

func (f *FlatIndex) Delete(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.data, id)
	return nil
}

func (f *FlatIndex) Search(_ context.Context, vec []float32, limit int) ([]Match, error) {
	f.mu.RLock()
	defer f.mu.RUnlock()
	if f.dim != 0 && len(vec) != f.dim {
		return nil, ErrDimension
	}
	q := normalize(vec)
	out := make([]Match, 0, len(f.data))
	for id, v := range f.data {
		var score float64
		for i := range q {
			score += float64(q[i] * v[i])
		}
		out = append(out, Match{ID: id, Score: score})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Score != out[j].Score {
			return out[i].Score > out[j].Score
		}
		return out[i].ID < out[j].ID
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (f *FlatIndex) Clear(_ context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.data = make(map[string][]float32)
	return nil
}

func (f *FlatIndex) Len() int {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return len(f.data)
}

func normalize(vec []float32) []float32 {
	var norm float64
	for _, x := range vec {
		norm += float64(x * x)
	}
	if norm == 0 {
		return vec
	}
	norm = math.Sqrt(norm)
	out := make([]float32, len(vec))
	for i, x := range vec {
		out[i] = float32(float64(x) / norm)
	}
	return out
}

// HashEmbedder is a deterministic bag-of-words hashing embedder. It is useful
// for tests and local demos, not a semantic model: it preserves lexical overlap
// and nothing else. Production deployments should supply a real Embedder.
type HashEmbedder struct {
	Dim int
}

// NewHashEmbedder returns a hashing embedder with a sane default dimension.
func NewHashEmbedder(dim int) *HashEmbedder {
	if dim <= 0 {
		dim = 256
	}
	return &HashEmbedder{Dim: dim}
}

func (h *HashEmbedder) Embed(ctx context.Context, text string) ([]float32, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	dim := h.Dim
	if dim <= 0 {
		dim = 256
	}
	vec := make([]float32, dim)
	for _, token := range strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsNumber(r) && r != '_' && r != '-' && r != '/'
	}) {
		if token == "" {
			continue
		}
		fn := fnv.New32a()
		_, _ = fn.Write([]byte(token))
		idx := int(fn.Sum32() % uint32(dim))
		vec[idx]++
	}
	return vec, nil
}
