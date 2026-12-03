package ingest

// Integration test against a real Qdrant. Skipped unless QDRANT_IT_URL is set:
//
//	QDRANT_IT_URL=http://localhost:6333 go test ./internal/ingest -run Integration -v
//
// Uses a throwaway collection and a deterministic fake embedder, so it costs
// nothing and never touches the real fieldwork collection.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"sort"
	"strings"
	"testing"
	"time"

	"fieldwork/internal/arxiv"
	"fieldwork/internal/chunker"
	"fieldwork/internal/embedder"
	"fieldwork/internal/marker"
	"fieldwork/internal/parsed"
	"fieldwork/internal/qdrant"
)

type hashEmb struct{ dims int }

func (h hashEmb) vec(s string) []float32 {
	v := make([]float32, h.dims)
	for i, r := range s {
		v[(i*31+int(r))%h.dims] += 1
	}
	return v
}
func (h hashEmb) EmbedTexts(_ context.Context, t []string) ([][]float32, error) {
	out := make([][]float32, len(t))
	for i, s := range t {
		out[i] = h.vec(s)
	}
	return out, nil
}
func (h hashEmb) EmbedMultimodal(_ context.Context, in [][]embedder.Part) ([][]float32, error) {
	out := make([][]float32, len(in))
	for i, parts := range in {
		out[i] = h.vec(parts[0].Text)
	}
	return out, nil
}

func TestIntegrationQdrantRoundTrip(t *testing.T) {
	url := os.Getenv("QDRANT_IT_URL")
	if url == "" {
		t.Skip("set QDRANT_IT_URL to run")
	}
	ctx := context.Background()
	coll := "fieldwork_it_test"
	qc := qdrant.New(url, os.Getenv("QDRANT_API_KEY"), coll)
	t.Cleanup(func() {
		req, _ := http.NewRequest(http.MethodDelete, strings.TrimRight(url, "/")+"/collections/"+coll, nil)
		http.DefaultClient.Do(req)
	})

	dims := 64
	if _, err := qc.EnsureCollection(ctx, dims); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	if _, err := qc.EnsureCollection(ctx, dims); err != nil {
		t.Fatalf("ensure is not idempotent: %v", err)
	}
	if _, err := qdrant.New(url, "", coll).EnsureCollection(ctx, 128); err == nil {
		t.Fatal("expected dims mismatch error on existing collection")
	}

	var body strings.Builder
	for i := 0; i < 400; i++ {
		fmt.Fprintf(&body, "Quantum spin chain sentence number %d with $$H_%d$$ terms. ", i, i)
	}
	doc := &parsed.Document{ID: "2612.99999v1", Result: &marker.ParseResult{
		Title:    "IT Paper",
		Markdown: "# IT Paper\n\n## Abstract\n\nShort abstract here.\n\n## Results\n\n" + body.String(),
		Charts:   []marker.Chart{{Index: 0, Name: "f.jpeg", ImageB64: strings.Repeat("A", 3000), Caption: "Figure 1: x"}},
	}}
	in := &Ingester{Embedder: hashEmb{dims}, Store: qc, Model: "fake",
		Opts: Options{Chunk: chunker.Options{MaxTokens: 256, OverlapTokens: 32, MinTokens: 4}, MaxCharts: 10, MinChartB64: 1000}}

	meta := arxiv.Paper{Title: "IT Paper", Categories: []string{"quant-ph"}, SubmittedAt: time.Date(2026, 12, 2, 18, 0, 0, 0, time.UTC)}
	res, err := in.Paper(ctx, meta, doc)
	if err != nil {
		t.Fatalf("ingest: %v", err)
	}
	n, err := qc.Count(ctx, doc.ID)
	if err != nil || n != res.Total() {
		t.Fatalf("count=%d err=%v want %d", n, err, res.Total())
	}

	// Re-ingest with bigger chunks: fewer points, and no stale leftovers.
	in.Opts.Chunk.MaxTokens = 1024
	res2, err := in.Paper(ctx, meta, doc)
	if err != nil {
		t.Fatal(err)
	}
	n2, _ := qc.Count(ctx, doc.ID)
	if n2 != res2.Total() || res2.TextPoints >= res.TextPoints {
		t.Fatalf("re-ingest left stale points: count=%d want=%d (text %d -> %d)", n2, res2.Total(), res.TextPoints, res2.TextPoints)
	}

	// Read every point back from Qdrant: schema per type, submitted_at round
	// trip, and contiguous chunk indices (issues #3, #4, #5, #7).
	back, err := qc.ScrollAll(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var idx []int
	for _, h := range back {
		typ := h.Payload["point_type"].(string)
		if h.Payload["submitted_at"] != "2026-12-02T18:00:00Z" {
			t.Fatalf("%s submitted_at round trip: %v", typ, h.Payload["submitted_at"])
		}
		_, hasIdx := h.Payload["chunk_index"]
		_, hasText := h.Payload["chunk_text"]
		_, hasTok := h.Payload["token_count"]
		if (typ == "text_chunk") != (hasIdx && hasText && hasTok) || (typ != "text_chunk" && (hasIdx || hasText || hasTok)) {
			t.Fatalf("%s point has chunk fields idx=%v text=%v tok=%v", typ, hasIdx, hasText, hasTok)
		}
		if typ == "text_chunk" {
			idx = append(idx, int(h.Payload["chunk_index"].(float64)))
		}
	}
	sort.Ints(idx)
	for i, v := range idx {
		if v != i {
			t.Fatalf("chunk indices read back from Qdrant not 0..n-1: %v", idx)
		}
	}

	// A named-vector search on "text" returns text chunks with payload.
	q := hashEmb{dims}.vec("title: IT Paper | text: Results\n\nQuantum spin chain sentence number 5")
	reqBody, _ := json.Marshal(map[string]any{"query": q, "using": "text", "limit": 3, "with_payload": true})
	resp, err := http.Post(strings.TrimRight(url, "/")+"/collections/"+coll+"/points/query", "application/json", strings.NewReader(string(reqBody)))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out struct {
		Result struct {
			Points []struct {
				Payload map[string]any `json:"payload"`
			} `json:"points"`
		} `json:"result"`
	}
	json.NewDecoder(resp.Body).Decode(&out)
	if len(out.Result.Points) == 0 || out.Result.Points[0].Payload["point_type"] != "text_chunk" {
		t.Fatalf("query on text vector failed: %+v", out)
	}
	t.Logf("first ingest %+v, re-ingest %+v, top hit section=%v", res, res2, out.Result.Points[0].Payload["section"])
}

func TestIntegrationExistingIDsAndEmptyKeep(t *testing.T) {
	url := os.Getenv("QDRANT_IT_URL")
	if url == "" {
		t.Skip("set QDRANT_IT_URL to run")
	}
	ctx := context.Background()
	coll := "fieldwork_it_ids"
	qc := qdrant.New(url, "", coll)
	t.Cleanup(func() {
		req, _ := http.NewRequest(http.MethodDelete, strings.TrimRight(url, "/")+"/collections/"+coll, nil)
		http.DefaultClient.Do(req)
	})
	if _, err := qc.EnsureCollection(ctx, 4); err != nil {
		t.Fatal(err)
	}
	a, b := qdrant.PointID("p", "1"), qdrant.PointID("p", "2")
	if err := qc.Upsert(ctx, []qdrant.Point{{ID: a, Vector: map[string][]float32{"text": {1, 0, 0, 0}}, Payload: map[string]any{"arxiv_id": "p"}}}); err != nil {
		t.Fatal(err)
	}
	got, err := qc.ExistingIDs(ctx, []string{a, b})
	if err != nil || !got[a] || got[b] {
		t.Fatalf("ExistingIDs = %v, %v", got, err)
	}
	if err := qc.DeletePaperExcept(ctx, "p", nil); err == nil {
		t.Fatal("empty keep accepted")
	}
	if n, _ := qc.Count(ctx, "p"); n != 1 {
		t.Fatalf("point lost: count %d", n)
	}
}
