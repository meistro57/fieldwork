package qdrant

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
)

type fake struct {
	mu         sync.Mutex
	exists     bool
	dims       int
	created    map[string]any
	indexes    []string
	upserts    [][]Point
	deletes    int
	lastDelete map[string]any
}

func (f *fake) handler(t *testing.T) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/collections/fw":
			if !f.exists {
				w.WriteHeader(404)
				w.Write([]byte(`{"status":{"error":"Not found"}}`))
				return
			}
			json.NewEncoder(w).Encode(map[string]any{"result": map[string]any{"config": map[string]any{"params": map[string]any{
				"vectors": map[string]any{
					"text":     map[string]any{"size": f.dims, "distance": "Cosine"},
					"abstract": map[string]any{"size": f.dims, "distance": "Cosine"},
					"chart":    map[string]any{"size": f.dims, "distance": "Cosine"},
				}}}}})
		case r.Method == http.MethodPut && r.URL.Path == "/collections/fw":
			json.NewDecoder(r.Body).Decode(&f.created)
			f.exists = true
			w.Write([]byte(`{"result":true}`))
		case r.Method == http.MethodPut && r.URL.Path == "/collections/fw/index":
			var b map[string]any
			json.NewDecoder(r.Body).Decode(&b)
			f.indexes = append(f.indexes, b["field_name"].(string))
			w.Write([]byte(`{"result":{}}`))
		case r.Method == http.MethodPut && r.URL.Path == "/collections/fw/points":
			var b struct{ Points []Point }
			json.NewDecoder(r.Body).Decode(&b)
			f.upserts = append(f.upserts, b.Points)
			w.Write([]byte(`{"result":{}}`))
		case r.Method == http.MethodPost && r.URL.Path == "/collections/fw/points/delete":
			f.deletes++
			f.lastDelete = nil
			json.NewDecoder(r.Body).Decode(&f.lastDelete)
			w.Write([]byte(`{"result":{}}`))
		case r.Method == http.MethodPost && r.URL.Path == "/collections/fw/points/count":
			w.Write([]byte(`{"result":{"count":7}}`))
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			w.WriteHeader(500)
		}
	})
}

func TestEnsureCollectionCreatesNamedVectors(t *testing.T) {
	f := &fake{}
	srv := httptest.NewServer(f.handler(t))
	defer srv.Close()

	created, err := New(srv.URL, "", "fw").EnsureCollection(context.Background(), 3072)
	if err != nil || !created {
		t.Fatalf("created=%v err=%v", created, err)
	}
	vectors := f.created["vectors"].(map[string]any)
	for _, name := range VectorNames {
		v := vectors[name].(map[string]any)
		if v["size"].(float64) != 3072 || v["distance"] != "Cosine" {
			t.Fatalf("vector %s wrong: %v", name, v)
		}
	}
	if len(f.indexes) != 4 {
		t.Fatalf("expected 4 payload indexes, got %v", f.indexes)
	}
}

func TestEnsureCollectionRejectsWrongDims(t *testing.T) {
	f := &fake{exists: true, dims: 768}
	srv := httptest.NewServer(f.handler(t))
	defer srv.Close()

	_, err := New(srv.URL, "", "fw").EnsureCollection(context.Background(), 3072)
	if err == nil || !strings.Contains(err.Error(), "768") {
		t.Fatalf("expected dims error, got %v", err)
	}
}

func TestUpsertBatchesDeleteCount(t *testing.T) {
	f := &fake{exists: true, dims: 4}
	srv := httptest.NewServer(f.handler(t))
	defer srv.Close()
	c := New(srv.URL, "", "fw")
	c.BatchSize = 2

	pts := make([]Point, 5)
	for i := range pts {
		pts[i] = Point{ID: PointID("x", "text", string(rune('a'+i))), Vector: map[string][]float32{"text": {1, 0, 0, 0}}}
	}
	if err := c.Upsert(context.Background(), pts); err != nil {
		t.Fatal(err)
	}
	if len(f.upserts) != 3 {
		t.Fatalf("want 3 batches, got %d", len(f.upserts))
	}
	if err := c.DeletePaper(context.Background(), "x"); err != nil || f.deletes != 1 {
		t.Fatalf("delete: %v (%d)", err, f.deletes)
	}
	if err := c.DeletePaperExcept(context.Background(), "x", []string{pts[0].ID}); err != nil || f.deletes != 2 {
		t.Fatalf("delete except: %v (%d)", err, f.deletes)
	}
	mf := f.lastDelete["filter"].(map[string]any)
	if mf["must_not"].([]any)[0].(map[string]any)["has_id"].([]any)[0] != pts[0].ID {
		t.Fatalf("keep ids not sent as has_id: %v", mf)
	}
	if n, err := c.Count(context.Background(), "x"); err != nil || n != 7 {
		t.Fatalf("count: %d %v", n, err)
	}
}

// Issue #11B: an empty keep list must never mean "delete everything".
func TestDeletePaperExceptRefusesEmptyKeep(t *testing.T) {
	f := &fake{exists: true, dims: 4}
	srv := httptest.NewServer(f.handler(t))
	defer srv.Close()
	c := New(srv.URL, "", "fw")
	for _, keep := range [][]string{nil, {}} {
		if err := c.DeletePaperExcept(context.Background(), "x", keep); err == nil {
			t.Fatalf("empty keep %v accepted", keep)
		}
	}
	if f.deletes != 0 {
		t.Fatalf("delete request sent for empty keep (%d)", f.deletes)
	}
}

func TestPointIDStableUUID(t *testing.T) {
	a := PointID("2401.1v1", "text", "3")
	if a != PointID("2401.1v1", "text", "3") || a == PointID("2401.1v1", "text", "4") {
		t.Fatal("not stable/unique")
	}
	if !regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-5[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`).MatchString(a) {
		t.Fatalf("not a v5 uuid: %s", a)
	}
}
