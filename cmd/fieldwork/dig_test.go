package main

import (
	"context"
	"testing"

	"fieldwork/config"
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

func TestSplitIDs(t *testing.T) {
	ids, err := splitIDs(" 2401.12345, hep-th/0002034v2 ,2612.02583v1 ")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"2401.12345", "hep-th/0002034v2", "2612.02583v1"}
	if len(ids) != len(want) {
		t.Fatalf("got %v want %v", ids, want)
	}
	for i := range want {
		if ids[i] != want[i] {
			t.Fatalf("ids[%d] = %q want %q", i, ids[i], want[i])
		}
	}

	// Empty input -> nil, no error.
	if ids, err := splitIDs("   "); err != nil || ids != nil {
		t.Fatalf("empty -> (%v, %v), want (nil, nil)", ids, err)
	}

	// Empty element -> error.
	if _, err := splitIDs("2401.12345,,2612.02583"); err == nil {
		t.Fatal("expected error for empty element, got nil")
	}
	if _, err := splitIDs("2401.12345, ,2612.02583"); err == nil {
		t.Fatal("expected error for whitespace element, got nil")
	}
}

func TestIDSetAndFilterIDs(t *testing.T) {
	var nilSet map[string]bool
	if idSet(nil) != nil {
		t.Fatal("idSet(nil) should be nil")
	}
	if idSet([]string{}) != nil {
		t.Fatal("idSet(empty) should be nil")
	}

	target := idSet([]string{" 2401.12345 ", "hep-th/0002034v2"})
	if len(target) != 2 || !target["2401.12345"] || !target["hep-th/0002034v2"] {
		t.Fatalf("target = %v", target)
	}

	all := []string{"2401.12345", "hep-th/0002034v2", "2612.02583v1"}

	// nil target -> no restriction.
	if got := filterIDs(all, nilSet); len(got) != 3 {
		t.Fatalf("nil target filtered: %v", got)
	}

	// targeted -> only the two requested IDs survive.
	got := filterIDs(all, target)
	if len(got) != 2 || got[0] != "2401.12345" || got[1] != "hep-th/0002034v2" {
		t.Fatalf("filtered = %v, want only requested IDs", got)
	}

	// D1: idSet/filterIDs are case-insensitive so a later parse/embed run
	// matches regardless of the casing used at harvest time.
	caseTarget := idSet([]string{"HEP-TH/0002034V2"})
	if got := filterIDs([]string{"hep-th/0002034v2"}, caseTarget); len(got) != 1 {
		t.Fatalf("case-insensitive filter failed: %v", got)
	}
}

func TestEffectiveMarkerTimeout(t *testing.T) {
	cases := []struct {
		name       string
		configured int
		override   int
		want       int
	}{
		{"configured only", 3600, 0, 3600},
		{"override wins", 3600, 900, 900},
		{"override above configured", 600, 3600, 3600},
		{"negative override ignored", 3600, -5, 3600},
		{"zero configured passes through", 0, 0, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := effectiveMarkerTimeout(c.configured, c.override); got != c.want {
				t.Fatalf("effectiveMarkerTimeout(%d, %d) = %d, want %d", c.configured, c.override, got, c.want)
			}
		})
	}
}

// The flag must exist and default to 0, so "no flag" means "use configured".
func TestMarkerTimeoutFlagRegistered(t *testing.T) {
	cmd := newDigCommand(&config.Config{})
	f := cmd.Flags().Lookup("marker-timeout")
	if f == nil {
		t.Fatal("--marker-timeout flag is not registered")
	}
	if f.DefValue != "0" {
		t.Fatalf("--marker-timeout default = %q, want 0", f.DefValue)
	}
}
