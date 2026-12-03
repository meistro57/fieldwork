package main

// End-to-end test of `fieldwork verify` against a real Qdrant and a fake
// OpenRouter. Skipped unless QDRANT_IT_URL is set.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"fieldwork/config"
	"fieldwork/internal/arxiv"
	"fieldwork/internal/chunker"
	"fieldwork/internal/embedder"
	"fieldwork/internal/ingest"
	"fieldwork/internal/marker"
	"fieldwork/internal/parsed"
	"fieldwork/internal/qdrant"
)

const itDims = 64

// fakeIgnoresImages simulates a provider that silently drops image parts.
var fakeIgnoresImages bool

// fakeVec: bag-of-words over text parts (strip query/doc prefixes) plus a
// strong hashed component per image, so images genuinely move the vector.
func fakeVec(parts []map[string]any) []float64 {
	v := make([]float64, itDims)
	for _, p := range parts {
		switch p["type"] {
		case "text":
			t := p["text"].(string)
			for _, pre := range []string{"task: search result | query: ", "title: "} {
				t = strings.TrimPrefix(t, pre)
			}
			for _, w := range strings.Fields(strings.ToLower(t)) {
				h := sha256.Sum256([]byte(w))
				v[int(h[0])%itDims] += 1
			}
		case "image_url":
			if fakeIgnoresImages {
				continue
			}
			u := p["image_url"].(map[string]any)["url"].(string)
			h := sha256.Sum256([]byte(u))
			for i := 0; i < 8; i++ {
				v[int(h[i])%itDims] += 6
			}
		}
	}
	return v
}

func TestIntegrationVerifyCommand(t *testing.T) {
	out := runVerifyIT(t, "fieldwork_verify_it")
	if !strings.Contains(out, "VERDICT: images ARE embedded") {
		t.Fatalf("expected images verdict:\n%s", out)
	}
}

func TestIntegrationVerifyDetectsIgnoredImages(t *testing.T) {
	fakeIgnoresImages = true
	defer func() { fakeIgnoresImages = false }()
	out := runVerifyIT(t, "fieldwork_verify_it_noimg")
	if !strings.Contains(out, "VERDICT: images are NOT contributing") {
		t.Fatalf("detector missed ignored images:\n%s", out)
	}
}

func runVerifyIT(t *testing.T, coll string) string {
	url := os.Getenv("QDRANT_IT_URL")
	if url == "" {
		t.Skip("set QDRANT_IT_URL to run")
	}
	or := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Input json.RawMessage }
		json.NewDecoder(r.Body).Decode(&req)
		var inputs [][]map[string]any
		var texts []string
		if json.Unmarshal(req.Input, &texts) == nil {
			for _, s := range texts {
				inputs = append(inputs, []map[string]any{{"type": "text", "text": s}})
			}
		} else {
			var mm []struct{ Content []map[string]any }
			json.Unmarshal(req.Input, &mm)
			for _, m := range mm {
				inputs = append(inputs, m.Content)
			}
		}
		data := []map[string]any{}
		for i, in := range inputs {
			data = append(data, map[string]any{"index": i, "embedding": fakeVec(in)})
		}
		json.NewEncoder(w).Encode(map[string]any{"data": data, "usage": map[string]any{"prompt_tokens": 1}})
	}))
	defer or.Close()

	ctx := context.Background()
	qc := qdrant.New(url, "", coll)
	t.Cleanup(func() {
		req, _ := http.NewRequest(http.MethodDelete, strings.TrimRight(url, "/")+"/collections/"+coll, nil)
		http.DefaultClient.Do(req)
	})
	if _, err := qc.EnsureCollection(ctx, itDims); err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	emb := embedder.New(or.URL, "k", "fake", itDims, 8)
	in := &ingest.Ingester{Embedder: emb, Store: qc, Model: "fake",
		Opts: ingest.Options{Chunk: chunker.DefaultOptions(), MaxCharts: 10, MinChartB64: 10}}
	topics := map[string][3]string{
		"2612.10001v1": {"Photonic crystal cavities in silicon carbide", "We design photonic crystal cavities in silicon carbide with high quality factors.", "cavity resonance spectrum"},
		"2612.10002v1": {"Entanglement entropy of spin chains", "We compute entanglement entropy of critical spin chains using tensor networks.", "entropy scaling plot"},
		"2612.10003v1": {"Gravitational wave quantization", "We quantize gravitational fields with an entropy corrected action.", "graviton dispersion"},
	}
	for id, tp := range topics {
		res := &marker.ParseResult{
			Title:    tp[0],
			Markdown: "# " + tp[0] + "\n\n## Introduction\n\n" + strings.Repeat(tp[1]+" ", 20),
			Charts: []marker.Chart{
				{Index: 0, Name: "a.jpeg", ImageB64: "QUJD" + id + "A", Caption: "Figure 1: " + tp[2]},
				{Index: 1, Name: "b.jpeg", ImageB64: "REVG" + id + "B", Caption: "Figure 2: " + tp[2] + " detail"},
			},
		}
		if _, err := parsed.Save(dir, id, res); err != nil {
			t.Fatal(err)
		}
		doc, _ := parsed.Load(dir, id)
		if _, err := in.Paper(ctx, arxiv.Paper{Title: tp[0], Abstract: tp[1], SubmittedAt: time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)}, doc); err != nil {
			t.Fatal(err)
		}
	}

	cfg := &config.Config{
		OpenRouterAPIKey: "k", OpenRouterBaseURL: or.URL, EmbeddingModel: "fake", EmbeddingDimensions: itDims,
		EmbedBatchSize: 8, QdrantURL: url, QdrantCollection: coll, RedisURL: "redis://127.0.0.1:1", ParsedDir: dir,
	}
	cmd := newVerifyCommand(cfg)
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"--charts", "4", "--query", "silicon carbide cavity"})
	cmd.SetContext(ctx)
	if err := cmd.Execute(); err != nil {
		t.Fatalf("verify failed: %v\n%s", err, out.String())
	}
	got := out.String()
	for _, want := range []string{"papers 3", "abstract 3", "payload audit: OK", "title    -> abstract", "[chart]"} {
		if !strings.Contains(got, want) {
			t.Fatalf("output missing %q:\n%s", want, got)
		}
	}
	t.Log("\n" + got)
	return got
}
