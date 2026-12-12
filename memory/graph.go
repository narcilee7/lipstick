package memory

import (
	"context"
	"sort"
	"time"
)

// Graph is a temporal lineage view over ledger records. It does not extract
// entities with a model: entities are supplied by the host (AppendDaily) or by
// Dreaming facts, and the graph answers lineage, entity timeline and
// point-in-time questions over them.
type Graph struct {
	nodes    map[string]Record
	byEntity map[string][]string
	byPath   map[string][]string
	parents  map[string][]string
	children map[string][]string
}

// NewGraph builds a graph from records. Missing edge endpoints are tolerated:
// a record can reference a purged/forgotten predecessor without breaking the
// rest of the graph.
func NewGraph(records []Record) *Graph {
	g := &Graph{
		nodes:    make(map[string]Record, len(records)),
		byEntity: make(map[string][]string),
		byPath:   make(map[string][]string),
		parents:  make(map[string][]string),
		children: make(map[string][]string),
	}
	for _, r := range records {
		g.nodes[r.ID] = r
		g.byPath[r.Path] = append(g.byPath[r.Path], r.ID)
		for _, e := range r.Entities {
			g.byEntity[e] = append(g.byEntity[e], r.ID)
		}
	}
	for _, r := range records {
		for _, id := range append(append([]string{}, r.Supersedes...), r.DerivedFrom...) {
			if id == "" || id == r.ID {
				continue
			}
			g.parents[r.ID] = appendUnique(g.parents[r.ID], id)
			g.children[id] = appendUnique(g.children[id], r.ID)
		}
	}
	return g
}

// Graph loads the current ledger and builds a graph.
func (s *Store) Graph(ctx context.Context) (*Graph, error) {
	records, err := s.History(ctx)
	if err != nil {
		return nil, err
	}
	return NewGraph(records), nil
}

// Node returns one record by ID.
func (g *Graph) Node(id string) (Record, bool) {
	r, ok := g.nodes[id]
	return r, ok
}

// Lineage returns the ancestors of id (supersedes/derived_from), oldest first,
// excluding id itself.
func (g *Graph) Lineage(id string) []Record { return g.walk(id, g.parents) }

// Descendants returns records derived from or superseding id, oldest first.
func (g *Graph) Descendants(id string) []Record { return g.walk(id, g.children) }

func (g *Graph) walk(id string, edges map[string][]string) []Record {
	seen := make(map[string]struct{})
	var out []Record
	var visit func(string)
	visit = func(cur string) {
		for _, next := range edges[cur] {
			if _, ok := seen[next]; ok {
				continue
			}
			seen[next] = struct{}{}
			if r, ok := g.nodes[next]; ok {
				out = append(out, r)
				visit(next)
			}
		}
	}
	visit(id)
	sortRecords(out)
	return out
}

// Timeline returns records carrying entity that are visible at at. A zero at
// means currently active.
func (g *Graph) Timeline(entity string, at time.Time) []Record {
	var out []Record
	for _, id := range g.byEntity[entity] {
		r, ok := g.nodes[id]
		if !ok || !recordVisible(r, at, false) {
			continue
		}
		out = append(out, r)
	}
	sortRecords(out)
	return out
}

// Path returns records written to one logical path that are visible at at.
func (g *Graph) Path(rel string, at time.Time) []Record {
	var out []Record
	for _, id := range g.byPath[rel] {
		r, ok := g.nodes[id]
		if !ok || !recordVisible(r, at, false) {
			continue
		}
		out = append(out, r)
	}
	sortRecords(out)
	return out
}

// Related returns both ancestors and descendants of id, deduplicated.
func (g *Graph) Related(id string) []Record {
	seen := make(map[string]struct{})
	var out []Record
	for _, r := range append(g.Lineage(id), g.Descendants(id)...) {
		if _, ok := seen[r.ID]; ok {
			continue
		}
		seen[r.ID] = struct{}{}
		out = append(out, r)
	}
	sortRecords(out)
	return out
}

func sortRecords(records []Record) {
	sort.Slice(records, func(i, j int) bool {
		if !records[i].CreatedAt.Equal(records[j].CreatedAt) {
			return records[i].CreatedAt.Before(records[j].CreatedAt)
		}
		return records[i].ID < records[j].ID
	})
}

func appendUnique(values []string, value string) []string {
	for _, v := range values {
		if v == value {
			return values
		}
	}
	return append(values, value)
}
