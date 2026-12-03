package main

import (
	"context"
	"testing"

	"fieldwork/internal/arxiv"
	"fieldwork/internal/store"

	"github.com/alicebob/miniredis/v2"
)

type fakeFetcher struct{ asked []string }

func (f *fakeFetcher) FetchByIDs(_ context.Context, ids []string) ([]arxiv.Paper, error) {
	f.asked = ids
	// arXiv may answer with a different version suffix
	return []arxiv.Paper{{ID: "2612.00002v2", Abstract: "Backfilled abstract.", Title: "T2"}}, nil
}

func TestBackfillAbstractsOnlyMissing(t *testing.T) {
	mr := miniredis.RunT(t)
	s, err := store.NewRedisStore("redis://" + mr.Addr())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	s.SetMetaFields(ctx, "2612.00001v1", map[string]any{"abstract": "already here", "title": "T1"})
	s.SetMetaFields(ctx, "2612.00002v1", map[string]any{"title": ""})

	f := &fakeFetcher{}
	n, err := backfillAbstracts(ctx, s, f, []string{"2612.00001v1", "2612.00002v1"})
	if err != nil || n != 1 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	if len(f.asked) != 1 || f.asked[0] != "2612.00002v1" {
		t.Fatalf("asked for %v, want only the missing one", f.asked)
	}
	if v, _ := s.GetMetaField(ctx, "2612.00002v1", "abstract"); v != "Backfilled abstract." {
		t.Fatalf("abstract not stored: %q", v)
	}
	if v, _ := s.GetMetaField(ctx, "2612.00002v1", "title"); v != "T2" {
		t.Fatalf("empty title not filled: %q", v)
	}
	if v, _ := s.GetMetaField(ctx, "2612.00001v1", "abstract"); v != "already here" {
		t.Fatal("existing abstract overwritten")
	}
}

func TestStripVersion(t *testing.T) {
	for in, want := range map[string]string{"2612.02583v1": "2612.02583", "2612.02583": "2612.02583", "hep-th/9901001v3": "hep-th/9901001", "v": "v"} {
		if got := stripVersion(in); got != want {
			t.Fatalf("%s -> %s want %s", in, got, want)
		}
	}
}
