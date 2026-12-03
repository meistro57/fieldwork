package ingest

import (
	"context"
	"errors"
	"strings"
	"testing"

	"fieldwork/internal/arxiv"
	"fieldwork/internal/chunker"
	"fieldwork/internal/embedder"
	"fieldwork/internal/marker"
	"fieldwork/internal/parsed"
	"fieldwork/internal/qdrant"
)

type fakeEmb struct {
	texts []string
	mm    [][]embedder.Part
	fail  bool
}

func (f *fakeEmb) EmbedTexts(_ context.Context, t []string) ([][]float32, error) {
	if f.fail {
		return nil, errors.New("boom")
	}
	f.texts = append(f.texts, t...)
	out := make([][]float32, len(t))
	for i := range out {
		out[i] = []float32{1, 0}
	}
	return out, nil
}

func (f *fakeEmb) EmbedMultimodal(_ context.Context, in [][]embedder.Part) ([][]float32, error) {
	f.mm = append(f.mm, in...)
	out := make([][]float32, len(in))
	for i := range out {
		out[i] = []float32{0, 1}
	}
	return out, nil
}

// fakeStore behaves like Qdrant for one collection: points by ID, upserts
// overwrite, and Upsert can be told to fail after N points (a mid-batch
// failure) to model a partial write.
type fakeStore struct {
	byID      map[string]qdrant.Point
	points    []qdrant.Point // every point written, in order
	pruned    []string
	failAfter int // >0: Upsert writes this many points then errors
	writes    int
	// dropOnce: the next Upsert reports success but silently skips this
	// many points (models a write the store acknowledged but lost).
	dropOnce int
	// pruneNoopOnce: the next DeletePaperExcept succeeds but deletes nothing.
	pruneNoopOnce bool
	upserts       int
}

func (f *fakeStore) init() {
	if f.byID == nil {
		f.byID = map[string]qdrant.Point{}
	}
}

func (f *fakeStore) Upsert(_ context.Context, pts []qdrant.Point) error {
	f.init()
	f.upserts++
	for _, p := range pts {
		if f.dropOnce > 0 {
			f.dropOnce--
			continue
		}
		if f.failAfter > 0 && f.writes >= f.failAfter {
			return errors.New("upsert points 64-127: 503 Service Unavailable")
		}
		f.byID[p.ID] = p
		f.points = append(f.points, p)
		f.writes++
	}
	return nil
}

func (f *fakeStore) DeletePaperExcept(_ context.Context, id string, keep []string) error {
	f.init()
	if len(keep) == 0 {
		return errors.New("refusing empty keep")
	}
	f.pruned = append(f.pruned, id)
	if f.pruneNoopOnce {
		f.pruneNoopOnce = false
		return nil
	}
	k := map[string]bool{}
	for _, x := range keep {
		k[x] = true
	}
	for pid, p := range f.byID {
		if p.Payload["arxiv_id"] == id && !k[pid] {
			delete(f.byID, pid)
		}
	}
	return nil
}

func (f *fakeStore) ExistingIDs(_ context.Context, ids []string) (map[string]bool, error) {
	out := map[string]bool{}
	for _, id := range ids {
		if _, ok := f.byID[id]; ok {
			out[id] = true
		}
	}
	return out, nil
}

func (f *fakeStore) Count(_ context.Context, id string) (int, error) {
	n := 0
	for _, p := range f.byID {
		if p.Payload["arxiv_id"] == id {
			n++
		}
	}
	return n, nil
}

func doc() *parsed.Document {
	return &parsed.Document{ID: "2612.00001v1", Result: &marker.ParseResult{
		Title:    "Spin Chains",
		Markdown: "# Spin Chains\n\n## Introduction\n\nWe study spin chains with $$H=J\\sum S_i S_{i+1}$$ in detail here.\n\n## References\n\n[1] lots of reference words here to skip entirely ok.",
		Charts: []marker.Chart{
			{Index: 0, Name: "big.jpeg", ImageB64: strings.Repeat("A", 5000), Caption: "Figure 1: Phase diagram"},
			{Index: 1, Name: "tiny.jpeg", ImageB64: "AAAA"},
		},
	}}
}

func TestPaperBuildsAllPointTypes(t *testing.T) {
	emb, st := &fakeEmb{}, &fakeStore{}
	in := &Ingester{Embedder: emb, Store: st, Model: "google/gemini-embedding-2",
		Opts: Options{Chunk: chunker.Options{MaxTokens: 512, OverlapTokens: 64, MinTokens: 4, SkipSections: []string{"references"}}, MaxCharts: 10, MinChartB64: 1000}}

	meta := arxiv.Paper{Title: "Spin Chains", Authors: []string{"A. B."}, Categories: []string{"cond-mat"},
		Abstract: "arXiv:2612.00001v1 Announce Type: new \nAbstract: We find a new phase."}
	res, err := in.Paper(context.Background(), meta, doc())
	if err != nil {
		t.Fatal(err)
	}
	if res.TextPoints != 1 || res.AbstractPoints != 1 || res.ChartPoints != 1 || res.ChartsSkipped != 1 {
		t.Fatalf("unexpected result %+v", res)
	}
	if len(st.pruned) != 1 || len(st.points) != 3 || len(st.byID) != 3 {
		t.Fatalf("store calls wrong: pruned=%v written=%d live=%d", st.pruned, len(st.points), len(st.byID))
	}

	types := map[string]qdrant.Point{}
	for _, p := range st.points {
		types[p.Payload["point_type"].(string)] = p
	}
	if _, ok := types["text_chunk"].Vector[qdrant.VectorText]; !ok {
		t.Fatal("text chunk not on text vector")
	}
	if types["abstract"].Payload["abstract"] != "We find a new phase." {
		t.Fatalf("rss abstract not cleaned: %q", types["abstract"].Payload["abstract"])
	}
	if types["chart"].Payload["caption"] != "Figure 1: Phase diagram" {
		t.Fatal("chart caption missing")
	}
	if types["text_chunk"].Payload["embedding_model"] != "google/gemini-embedding-2" {
		t.Fatal("model not recorded")
	}
	if !strings.HasPrefix(emb.texts[0], "title: Spin Chains | text: Introduction") {
		t.Fatalf("document format not applied: %q", emb.texts[0])
	}
	if len(emb.mm) != 1 || emb.mm[0][1].Type != "image_url" {
		t.Fatal("chart not sent as text+image")
	}
}

func TestEmbedFailureLeavesExistingPoints(t *testing.T) {
	st := &fakeStore{}
	in := &Ingester{Embedder: &fakeEmb{fail: true}, Store: st, Opts: Options{Chunk: chunker.DefaultOptions()}}
	if _, err := in.Paper(context.Background(), arxiv.Paper{}, doc()); err == nil {
		t.Fatal("expected error")
	}
	if len(st.pruned) != 0 || len(st.points) != 0 {
		t.Fatal("store touched before embedding succeeded")
	}
}

// Issue #8: a failure partway through the upsert must not leave the paper
// with fewer points than before.
func TestPartialUpsertKeepsExistingPoints(t *testing.T) {
	st := &fakeStore{}
	in := &Ingester{Embedder: &fakeEmb{}, Store: st,
		Opts: Options{Chunk: chunker.Options{MaxTokens: 64, OverlapTokens: 8, MinTokens: 4}, MaxCharts: 10, MinChartB64: 1000}}
	d := multiChunkDoc()
	meta := arxiv.Paper{Title: "Paper", Abstract: "x"}

	first, err := in.Paper(context.Background(), meta, d)
	if err != nil {
		t.Fatal(err)
	}
	before, _ := st.Count(context.Background(), d.ID)
	if before != first.Total() || before < 10 {
		t.Fatalf("setup: %d points, want %d", before, first.Total())
	}

	// Re-ingest with different chunking; the store dies after 5 points.
	st.failAfter, st.writes = 5, 0
	in.Opts.Chunk.MaxTokens = 128
	if _, err := in.Paper(context.Background(), meta, d); err == nil {
		t.Fatal("expected upsert failure")
	}
	after, _ := st.Count(context.Background(), d.ID)
	if after < before {
		t.Fatalf("partial upsert lost points: %d -> %d", before, after)
	}
	if len(st.pruned) != 1 {
		t.Fatal("stale-point prune ran after a failed upsert")
	}

	// Recovery: next run succeeds and leaves exactly the new set.
	st.failAfter = 0
	res, err := in.Paper(context.Background(), meta, d)
	if err != nil {
		t.Fatal(err)
	}
	if n, _ := st.Count(context.Background(), d.ID); n != res.Total() {
		t.Fatalf("after recovery %d points, want %d", n, res.Total())
	}
}

// Issue #11A: a count mismatch after writing is repaired without re-embedding.
func TestReconcileRepairsLostWrites(t *testing.T) {
	st := &fakeStore{dropOnce: 3}
	emb := &fakeEmb{}
	in := &Ingester{Embedder: emb, Store: st,
		Opts: Options{Chunk: chunker.Options{MaxTokens: 64, OverlapTokens: 8, MinTokens: 4}, MaxCharts: 10, MinChartB64: 1000}}
	d := multiChunkDoc()
	res, err := in.Paper(context.Background(), arxiv.Paper{Title: "P", Abstract: "x"}, d)
	if err != nil {
		t.Fatalf("lost writes not repaired: %v", err)
	}
	if n, _ := st.Count(context.Background(), d.ID); n != res.Total() {
		t.Fatalf("after repair %d points, want %d", n, res.Total())
	}
	if st.upserts != 2 {
		t.Fatalf("want 1 write + 1 repair upsert, got %d", st.upserts)
	}
	embedded := len(emb.texts)
	if embedded == 0 || embedded > res.TextPoints+res.AbstractPoints {
		t.Fatalf("repair re-embedded (texts embedded %d)", embedded)
	}
}

func TestReconcileRepairsStalePoints(t *testing.T) {
	st := &fakeStore{}
	in := &Ingester{Embedder: &fakeEmb{}, Store: st,
		Opts: Options{Chunk: chunker.Options{MaxTokens: 64, OverlapTokens: 8, MinTokens: 4}, MaxCharts: 10, MinChartB64: 1000}}
	d := multiChunkDoc()
	meta := arxiv.Paper{Title: "P", Abstract: "x"}
	if _, err := in.Paper(context.Background(), meta, d); err != nil {
		t.Fatal(err)
	}
	// re-chunk larger (fewer points) while the first prune silently fails
	in.Opts.Chunk.MaxTokens = 256
	st.pruneNoopOnce = true
	res, err := in.Paper(context.Background(), meta, d)
	if err != nil {
		t.Fatalf("stale points not repaired: %v", err)
	}
	if n, _ := st.Count(context.Background(), d.ID); n != res.Total() {
		t.Fatalf("after repair %d points, want %d", n, res.Total())
	}
}

func TestReconcileGivesUpAfterOnePass(t *testing.T) {
	st := &fakeStore{dropOnce: 1}
	in := &Ingester{Embedder: &fakeEmb{}, Store: &stuckStore{st}, Opts: Options{Chunk: chunker.DefaultOptions()}}
	_, err := in.Paper(context.Background(), arxiv.Paper{Abstract: "x"}, doc())
	if err == nil || !strings.Contains(err.Error(), "one repair pass") {
		t.Fatalf("want persistent mismatch error, got %v", err)
	}
}

// stuckStore never stores anything beyond the first point it sees.
type stuckStore struct{ *fakeStore }

func (s *stuckStore) Upsert(ctx context.Context, pts []qdrant.Point) error {
	s.fakeStore.init()
	s.fakeStore.upserts++
	return nil
}

// Issue #12 follow-up: PRL-style papers keep their abstract as body prose;
// that copy must not become a text chunk (it acted as a cross-paper hub).
func TestStripAbstractDuplicate(t *testing.T) {
	abs := "The resource theory of entanglement (ET) and those for fermionic non-Gaussianity, both at fixed particle number (FPNG) and without this restriction (NG), are generally treated as distinct. Here we show that every invertible local operation in ET can be realized as a branch of an FPNG instrument."
	intro := "Introduction—Quantum resource theories characterize quantum states and their transformations relative to a prescribed set of free operations. In ET, these are local operations and classical communication, which can prepare precisely the convex hull of pure product states."
	body := strings.Repeat("Later sections develop the fermionic instrument construction in detail with explicit examples. ", 60)
	md := "# Nested resource theories\n\n" + abs + "\n\n" + intro + "\n\n" + body

	got := StripAbstractDuplicate(md, abs)
	if strings.Contains(got, "can be realized as a branch") {
		t.Fatal("abstract copy kept")
	}
	if !strings.Contains(got, "Introduction—Quantum resource theories") || !strings.Contains(got, "Later sections") {
		t.Fatal("body prose removed")
	}
	if StripAbstractDuplicate(md, "") != md {
		t.Fatal("no abstract must mean no change")
	}
	// a repeat of the abstract deep in a long body (e.g. a conclusion) is kept
	long := strings.Repeat("Later sections develop the fermionic instrument construction in detail with explicit examples. ", 200)
	late := "# T\n\n" + long + "\n\n" + abs
	if !strings.Contains(StripAbstractDuplicate(late, abs), "can be realized as a branch") {
		t.Fatal("late paragraph removed; only the start (max of 30% / 8000 chars) is eligible")
	}
}

func TestAbstractFromMarkdown(t *testing.T) {
	md := "# Title\n\n## Abstract\n\nThe abstract body.\n\n## 1 Introduction\n\nIntro."
	if got := AbstractFromMarkdown(md); got != "The abstract body." {
		t.Fatalf("got %q", got)
	}
	md2 := "# Title\n\n**Abstract.** " + strings.Repeat("Words here. ", 30) + "\n\nNext para."
	if got := AbstractFromMarkdown(md2); !strings.HasPrefix(got, "Words here.") || strings.Contains(got, "Next para") {
		t.Fatalf("got %q", got)
	}
}
