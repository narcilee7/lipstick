package vector_test

import (
	"context"
	"errors"
	"testing"

	"github.com/lipstick-dev/lipstick/memory/vector"
)

func TestFlatIndexSearchAndDelete(t *testing.T) {
	ctx := context.Background()
	idx := vector.NewFlatIndex(3)
	if err := idx.Upsert(ctx, "a", []float32{1, 0, 0}); err != nil {
		t.Fatal(err)
	}
	if err := idx.Upsert(ctx, "b", []float32{0.9, 0.1, 0}); err != nil {
		t.Fatal(err)
	}
	if err := idx.Upsert(ctx, "c", []float32{0, 1, 0}); err != nil {
		t.Fatal(err)
	}
	matches, err := idx.Search(ctx, []float32{1, 0, 0}, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(matches) != 2 || matches[0].ID != "a" || matches[1].ID != "b" {
		t.Fatalf("matches = %+v", matches)
	}
	if err := idx.Delete(ctx, "a"); err != nil {
		t.Fatal(err)
	}
	if idx.Len() != 2 {
		t.Fatalf("len = %d, want 2", idx.Len())
	}
	if err := idx.Upsert(ctx, "bad", []float32{1, 2}); !errors.Is(err, vector.ErrDimension) {
		t.Fatalf("dimension = %v, want ErrDimension", err)
	}
	if err := idx.Clear(ctx); err != nil {
		t.Fatal(err)
	}
	if idx.Len() != 0 {
		t.Fatal("clear did not empty the index")
	}
}

func TestHashEmbedderIsDeterministic(t *testing.T) {
	ctx := context.Background()
	e := vector.NewHashEmbedder(64)
	a, err := e.Embed(ctx, "likes green tea")
	if err != nil {
		t.Fatal(err)
	}
	b, err := e.Embed(ctx, "likes green tea")
	if err != nil {
		t.Fatal(err)
	}
	if len(a) != 64 || len(b) != 64 {
		t.Fatalf("dims = %d, %d", len(a), len(b))
	}
	for i := range a {
		if a[i] != b[i] {
			t.Fatalf("embedding differs at %d", i)
		}
	}
	c, err := e.Embed(ctx, "unrelated text")
	if err != nil {
		t.Fatal(err)
	}
	if a[0] == c[0] && a[1] == c[1] {
		// Not a hard guarantee, but a useful smoke check for a broken hash.
		t.Log("hash embeddings overlap; check test corpus")
	}
}
