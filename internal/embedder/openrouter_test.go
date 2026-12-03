package embedder

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

type capturedReq struct {
	Model      string          `json:"model"`
	Input      json.RawMessage `json:"input"`
	Dimensions int             `json:"dimensions"`
}

func fakeServer(t *testing.T, dims int, fail *int32, seen chan<- capturedReq) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/embeddings" || r.Header.Get("Authorization") != "Bearer k" {
			t.Errorf("bad request: %s auth=%q", r.URL.Path, r.Header.Get("Authorization"))
		}
		if fail != nil && atomic.AddInt32(fail, -1) >= 0 {
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusTooManyRequests)
			w.Write([]byte(`{"error":{"message":"slow down"}}`))
			return
		}
		var req capturedReq
		json.NewDecoder(r.Body).Decode(&req)
		if seen != nil {
			seen <- req
		}
		var items []json.RawMessage
		json.Unmarshal(req.Input, &items)
		type item struct {
			Index     int       `json:"index"`
			Embedding []float64 `json:"embedding"`
		}
		data := make([]item, len(items))
		// return in reverse order to prove we honour "index"
		for i := range items {
			v := make([]float64, dims)
			v[0] = float64(i + 1)
			v[1] = 3
			data[len(items)-1-i] = item{Index: i, Embedding: v}
		}
		json.NewEncoder(w).Encode(map[string]any{
			"data":  data,
			"usage": map[string]any{"prompt_tokens": 10 * len(items), "cost": 0.0001},
		})
	}))
}

func TestEmbedTextsBatchesOrdersAndNormalizes(t *testing.T) {
	seen := make(chan capturedReq, 10)
	srv := fakeServer(t, 8, nil, seen)
	defer srv.Close()

	c := New(srv.URL, "k", "google/gemini-embedding-2", 8, 2)
	vecs, err := c.EmbedTexts(context.Background(), []string{"a", "b", "c"})
	if err != nil {
		t.Fatal(err)
	}
	if len(vecs) != 3 || len(seen) != 2 {
		t.Fatalf("want 3 vecs over 2 requests, got %d vecs, %d reqs", len(vecs), len(seen))
	}
	first := <-seen
	if first.Model != "google/gemini-embedding-2" || first.Dimensions != 8 {
		t.Fatalf("request fields wrong: %+v", first)
	}
	// input i got v[0]=i+1 within its batch; batch 1 = a,b ; batch 2 = c
	if vecs[0][0] >= vecs[1][0] {
		t.Fatalf("order not preserved: %v vs %v", vecs[0][0], vecs[1][0])
	}
	var n float64
	for _, x := range vecs[1] {
		n += float64(x) * float64(x)
	}
	if math.Abs(n-1) > 1e-5 {
		t.Fatalf("not unit length: %f", n)
	}
	_, tokens, cost := c.Usage.Snapshot()
	if tokens != 30 || cost <= 0 {
		t.Fatalf("usage not tracked: tokens=%d cost=%f", tokens, cost)
	}
}

func TestRetriesOn429(t *testing.T) {
	fails := int32(2)
	srv := fakeServer(t, 4, &fails, nil)
	defer srv.Close()
	c := New(srv.URL, "k", "m", 4, 8)
	c.Backoff = time.Millisecond
	if _, err := c.EmbedTexts(context.Background(), []string{"x"}); err != nil {
		t.Fatalf("expected success after retries: %v", err)
	}
}

func TestDimensionMismatchIsAnError(t *testing.T) {
	srv := fakeServer(t, 4, nil, nil)
	defer srv.Close()
	c := New(srv.URL, "k", "m", 3072, 8)
	if _, err := c.EmbedTexts(context.Background(), []string{"x"}); err == nil {
		t.Fatal("expected dims mismatch error")
	}
}

func TestMultimodalPayloadShape(t *testing.T) {
	seen := make(chan capturedReq, 10)
	srv := fakeServer(t, 4, nil, seen)
	defer srv.Close()
	c := New(srv.URL, "k", "m", 4, 8)
	_, err := c.EmbedMultimodal(context.Background(), [][]Part{
		{TextPart("caption"), ImagePNGPart("aGk=")},
	})
	if err != nil {
		t.Fatal(err)
	}
	req := <-seen
	var input []struct {
		Content []struct {
			Type     string `json:"type"`
			Text     string `json:"text"`
			ImageURL struct {
				URL string `json:"url"`
			} `json:"image_url"`
		} `json:"content"`
	}
	if err := json.Unmarshal(req.Input, &input); err != nil {
		t.Fatalf("input not multimodal array: %v (%s)", err, req.Input)
	}
	if len(input) != 1 || len(input[0].Content) != 2 ||
		input[0].Content[0].Type != "text" ||
		input[0].Content[1].Type != "image_url" ||
		input[0].Content[1].ImageURL.URL != "data:image/png;base64,aGk=" {
		t.Fatalf("unexpected payload: %s", req.Input)
	}
}

func TestMissingKey(t *testing.T) {
	c := New("http://unused", "", "m", 4, 8)
	if _, err := c.EmbedTexts(context.Background(), []string{"x"}); err == nil {
		t.Fatal("expected missing key error")
	}
}

func TestFormats(t *testing.T) {
	if got := FormatQuery(" spin chains "); got != "task: search result | query: spin chains" {
		t.Fatal(got)
	}
	if got := FormatDocument("", "body"); got != "title: none | text: body" {
		t.Fatal(got)
	}
}
