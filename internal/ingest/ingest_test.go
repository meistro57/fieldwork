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

type fakeStore struct {
	deleted []string
	points  []qdrant.Point
}

func (f *fakeStore) DeletePaper(_ context.Context, id string) error {
	f.deleted = append(f.deleted, id)
	return nil
}
func (f *fakeStore) Upsert(_ context.Context, p []qdrant.Point) error {
	f.points = append(f.points, p...)
	return nil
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
	if len(st.deleted) != 1 || len(st.points) != 3 {
		t.Fatalf("store calls wrong: deleted=%v points=%d", st.deleted, len(st.points))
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
	if len(st.deleted) != 0 {
		t.Fatal("deleted old points before embedding succeeded")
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
