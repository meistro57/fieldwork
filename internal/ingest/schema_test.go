package ingest

// Regression tests for issues #3, #4, #5, #6, #7: every point type carries
// exactly its own payload fields, chunk indices run 0..n-1, submitted_at
// reaches the payload, and unusable chunking is rejected.

import (
	"context"
	"sort"
	"strings"
	"testing"
	"time"

	"fieldwork/internal/arxiv"
	"fieldwork/internal/chunker"
	"fieldwork/internal/marker"
	"fieldwork/internal/parsed"
)

var commonFields = []string{"arxiv_id", "title", "authors", "categories", "pdf_url", "embedding_model", "ingested_at", "submitted_at", "point_type"}

var wantFields = map[string][]string{
	"text_chunk": append([]string{"section", "chunk_index", "chunk_text", "latex_blocks", "token_count"}, commonFields...),
	"abstract":   append([]string{"abstract"}, commonFields...),
	"chart":      append([]string{"chart_index", "chart_name", "caption", "context_before", "context_after", "parsed_path"}, commonFields...),
}

func multiChunkDoc() *parsed.Document {
	var b strings.Builder
	b.WriteString("# Paper\n\n## Abstract\n\nShort abstract text for the paper.\n\n")
	for s := 1; s <= 3; s++ {
		b.WriteString("## Section " + string(rune('0'+s)) + "\n\n")
		for i := 0; i < 300; i++ {
			b.WriteString("Words about lattice gauge theory and $$U_\\mu$$ links. ")
		}
		b.WriteString("\n\n")
	}
	b.WriteString("## References\n\n[1] skipped reference list entry with words.\n")
	return &parsed.Document{ID: "2612.02594v1", Result: &marker.ParseResult{
		Markdown: b.String(),
		Charts:   []marker.Chart{{Index: 0, Name: "f.jpeg", ImageB64: strings.Repeat("A", 3000), Caption: "Figure 1: x"}},
	}}
}

func TestPayloadSchemaPerPointType(t *testing.T) {
	st := &fakeStore{}
	in := &Ingester{Embedder: &fakeEmb{}, Store: st, Model: "m",
		Opts: Options{Chunk: chunker.DefaultOptions(), MaxCharts: 10, MinChartB64: 100}}
	submitted := time.Date(2026, 12, 2, 18, 0, 0, 0, time.UTC)
	meta := arxiv.Paper{Title: "Paper", Authors: []string{"A"}, Categories: []string{"hep-lat"}, SubmittedAt: submitted, Abstract: "Abstract: x"}

	if _, err := in.Paper(context.Background(), meta, multiChunkDoc()); err != nil {
		t.Fatal(err)
	}

	var idx []int
	for _, p := range st.points {
		typ, _ := p.Payload["point_type"].(string)
		want, ok := wantFields[typ]
		if !ok {
			t.Fatalf("unknown point_type %q", typ)
		}
		got := make([]string, 0, len(p.Payload))
		for k := range p.Payload {
			got = append(got, k)
		}
		sort.Strings(got)
		w := append([]string(nil), want...)
		sort.Strings(w)
		if strings.Join(got, ",") != strings.Join(w, ",") {
			t.Fatalf("%s payload fields\n got  %v\n want %v", typ, got, w)
		}
		if p.Payload["submitted_at"] != "2026-12-02T18:00:00Z" {
			t.Fatalf("%s submitted_at = %v", typ, p.Payload["submitted_at"])
		}
		if len(p.Vector) != 1 {
			t.Fatalf("%s point fills %d named vectors, want exactly 1", typ, len(p.Vector))
		}
		if typ == "text_chunk" {
			idx = append(idx, p.Payload["chunk_index"].(int))
		}
	}

	if len(idx) < 3 {
		t.Fatalf("expected several chunks, got %d", len(idx))
	}
	sort.Ints(idx)
	for i, v := range idx {
		if v != i {
			t.Fatalf("chunk indices not 0..n-1: %v", idx)
		}
	}
}

func TestValidateChunks(t *testing.T) {
	long := strings.Repeat("word ", 1000)
	ok := chunker.Split("# S\n\n"+long, chunker.DefaultOptions())
	if err := ValidateChunks(ok, long); err != nil {
		t.Fatalf("valid chunks rejected: %v", err)
	}

	shifted := append([]chunker.Chunk(nil), ok...)
	shifted[0].Index = 53
	if err := ValidateChunks(shifted, long); err == nil {
		t.Fatal("chunks not starting at 0 accepted")
	}

	if err := ValidateChunks(nil, long); err == nil {
		t.Fatal("no chunks from long markdown accepted")
	}
	if err := ValidateChunks(nil, "tiny"); err != nil {
		t.Fatal("tiny doc with no chunks should be allowed (abstract/charts may still embed)")
	}

	sliver := []chunker.Chunk{{Index: 0, Text: "only a sliver"}}
	if err := ValidateChunks(sliver, long); err == nil {
		t.Fatal("chunks covering <15% of markdown accepted")
	}
}

func TestChunkErrorStopsBeforeStore(t *testing.T) {
	st := &fakeStore{}
	in := &Ingester{Embedder: &fakeEmb{}, Store: st,
		Opts: Options{Chunk: chunker.Options{MaxTokens: 512, MinTokens: 100000}}} // drops every chunk
	doc := &parsed.Document{ID: "x", Result: &marker.ParseResult{Markdown: "# T\n\n" + strings.Repeat("word ", 2000)}}
	_, err := in.Paper(context.Background(), arxiv.Paper{}, doc)
	if _, isChunk := err.(*ChunkError); !isChunk {
		t.Fatalf("want *ChunkError, got %v", err)
	}
	if len(st.deleted)+len(st.points) != 0 {
		t.Fatal("store touched after chunk validation failed")
	}
}
