// Package qdrant is a small REST client for the fieldwork collection:
// bootstrap with named vectors, upsert in batches, replace a paper's points.
package qdrant

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"
)

// Named vectors in the fieldwork collection.
const (
	VectorText     = "text"
	VectorAbstract = "abstract"
	VectorChart    = "chart"
)

// VectorNames lists every named vector the collection carries.
var VectorNames = []string{VectorText, VectorAbstract, VectorChart}

// Point is one upsert. Each point fills exactly one named vector.
type Point struct {
	ID      string               `json:"id"`
	Vector  map[string][]float32 `json:"vector"`
	Payload map[string]any       `json:"payload"`
}

// Client talks to Qdrant's HTTP API.
type Client struct {
	BaseURL    string
	APIKey     string
	Collection string
	HTTPClient *http.Client
	BatchSize  int
}

// New builds a client.
func New(baseURL, apiKey, collection string) *Client {
	return &Client{
		BaseURL:    strings.TrimRight(baseURL, "/"),
		APIKey:     apiKey,
		Collection: collection,
		HTTPClient: &http.Client{Timeout: 60 * time.Second},
		BatchSize:  64,
	}
}

// PointID makes a stable UUID from its parts, so re-ingesting a paper
// overwrites the same points instead of duplicating them.
func PointID(parts ...string) string {
	h := sha1.Sum([]byte(strings.Join(parts, "\x1f")))
	h[6] = (h[6] & 0x0f) | 0x50 // version 5
	h[8] = (h[8] & 0x3f) | 0x80 // RFC 4122 variant
	return fmt.Sprintf("%x-%x-%x-%x-%x", h[0:4], h[4:6], h[6:8], h[8:10], h[10:16])
}

// EnsureCollection creates the collection with text/abstract/chart named
// vectors (cosine) if missing, verifies sizes if present, and creates the
// payload indexes used for filtering.
func (c *Client) EnsureCollection(ctx context.Context, dims int) (created bool, err error) {
	var info struct {
		Result struct {
			Config struct {
				Params struct {
					Vectors json.RawMessage `json:"vectors"`
				} `json:"params"`
			} `json:"config"`
		} `json:"result"`
	}
	status, err := c.call(ctx, http.MethodGet, "/collections/"+c.Collection, nil, &info)
	switch {
	case err != nil && status != http.StatusNotFound:
		return false, err
	case status == http.StatusNotFound:
		vectors := map[string]any{}
		for _, name := range VectorNames {
			vectors[name] = map[string]any{"size": dims, "distance": "Cosine", "on_disk": true}
		}
		if _, err := c.call(ctx, http.MethodPut, "/collections/"+c.Collection, map[string]any{
			"vectors":           vectors,
			"on_disk_payload":   true,
			"optimizers_config": map[string]any{"default_segment_number": 2},
		}, nil); err != nil {
			return false, fmt.Errorf("create collection %s: %w", c.Collection, err)
		}
		created = true
	default:
		var named map[string]struct {
			Size int `json:"size"`
		}
		if err := json.Unmarshal(info.Result.Config.Params.Vectors, &named); err != nil || len(named) == 0 {
			return false, fmt.Errorf("collection %s exists but has no named vectors; it was not created by fieldwork (pick another QDRANT_COLLECTION)", c.Collection)
		}
		var problems []string
		for _, name := range VectorNames {
			v, ok := named[name]
			switch {
			case !ok:
				problems = append(problems, fmt.Sprintf("missing vector %q", name))
			case v.Size != dims:
				problems = append(problems, fmt.Sprintf("vector %q is %d dims, EMBEDDING_DIMENSIONS is %d", name, v.Size, dims))
			}
		}
		if len(problems) > 0 {
			sort.Strings(problems)
			return false, fmt.Errorf("collection %s incompatible: %s", c.Collection, strings.Join(problems, "; "))
		}
	}

	for field, schema := range map[string]string{
		"arxiv_id":     "keyword",
		"point_type":   "keyword",
		"categories":   "keyword",
		"submitted_at": "datetime",
	} {
		if _, err := c.call(ctx, http.MethodPut, "/collections/"+c.Collection+"/index?wait=true",
			map[string]any{"field_name": field, "field_schema": schema}, nil); err != nil {
			return created, fmt.Errorf("create payload index %s: %w", field, err)
		}
	}
	return created, nil
}

// DeletePaper removes every point for an arXiv ID (used before re-ingest so
// a paper that now chunks differently leaves no stale points behind).
func (c *Client) DeletePaper(ctx context.Context, arxivID string) error {
	_, err := c.call(ctx, http.MethodPost, "/collections/"+c.Collection+"/points/delete?wait=true", map[string]any{
		"filter": map[string]any{"must": []any{
			map[string]any{"key": "arxiv_id", "match": map[string]any{"value": arxivID}},
		}},
	}, nil)
	return err
}

// DeletePaperExcept removes a paper's points whose IDs are not in keep. Run
// after a fully successful Upsert to drop stale points (e.g. chunks that no
// longer exist after re-chunking) without ever leaving the paper empty.
// An empty keep is refused: it would delete every point for the paper,
// which is exactly what this function exists to avoid. Use DeletePaper for
// that on purpose.
func (c *Client) DeletePaperExcept(ctx context.Context, arxivID string, keep []string) error {
	if len(keep) == 0 {
		return fmt.Errorf("DeletePaperExcept: refusing to delete every point for %s (keep is empty)", arxivID)
	}
	filter := map[string]any{
		"must": []any{
			map[string]any{"key": "arxiv_id", "match": map[string]any{"value": arxivID}},
		},
		"must_not": []any{map[string]any{"has_id": keep}},
	}
	_, err := c.call(ctx, http.MethodPost, "/collections/"+c.Collection+"/points/delete?wait=true",
		map[string]any{"filter": filter}, nil)
	return err
}

// Upsert writes points in batches.
func (c *Client) Upsert(ctx context.Context, points []Point) error {
	size := c.BatchSize
	if size <= 0 {
		size = 64
	}
	for start := 0; start < len(points); start += size {
		end := min(start+size, len(points))
		if _, err := c.call(ctx, http.MethodPut, "/collections/"+c.Collection+"/points?wait=true",
			map[string]any{"points": points[start:end]}, nil); err != nil {
			return fmt.Errorf("upsert points %d-%d: %w", start, end-1, err)
		}
	}
	return nil
}

// ExistingIDs returns which of ids are present in the collection.
func (c *Client) ExistingIDs(ctx context.Context, ids []string) (map[string]bool, error) {
	found := make(map[string]bool, len(ids))
	for start := 0; start < len(ids); start += 256 {
		end := min(start+256, len(ids))
		var out struct {
			Result []struct {
				ID string `json:"id"`
			} `json:"result"`
		}
		if _, err := c.call(ctx, http.MethodPost, "/collections/"+c.Collection+"/points",
			map[string]any{"ids": ids[start:end], "with_payload": false, "with_vector": false}, &out); err != nil {
			return nil, err
		}
		for _, r := range out.Result {
			found[r.ID] = true
		}
	}
	return found, nil
}

// Count returns the exact number of points, optionally for one paper.
func (c *Client) Count(ctx context.Context, arxivID string) (int, error) {
	body := map[string]any{"exact": true}
	if arxivID != "" {
		body["filter"] = map[string]any{"must": []any{
			map[string]any{"key": "arxiv_id", "match": map[string]any{"value": arxivID}},
		}}
	}
	var out struct {
		Result struct {
			Count int `json:"count"`
		} `json:"result"`
	}
	if _, err := c.call(ctx, http.MethodPost, "/collections/"+c.Collection+"/points/count", body, &out); err != nil {
		return 0, err
	}
	return out.Result.Count, nil
}

func (c *Client) call(ctx context.Context, method, path string, body any, out any) (int, error) {
	var rdr io.Reader
	if body != nil {
		buf, err := json.Marshal(body)
		if err != nil {
			return 0, err
		}
		rdr = bytes.NewReader(buf)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+path, rdr)
	if err != nil {
		return 0, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.APIKey != "" {
		req.Header.Set("api-key", c.APIKey)
	}
	res, err := c.HTTPClient.Do(req)
	if err != nil {
		return 0, fmt.Errorf("qdrant %s %s: %w", method, path, err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 8<<20))
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		msg := strings.TrimSpace(string(raw))
		if len(msg) > 400 {
			msg = msg[:400]
		}
		return res.StatusCode, fmt.Errorf("qdrant %s %s: %s %s", method, path, res.Status, msg)
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			return res.StatusCode, fmt.Errorf("decode qdrant response: %w", err)
		}
	}
	return res.StatusCode, nil
}

// Hit is a search or scroll result.
type Hit struct {
	ID      string         `json:"id"`
	Score   float64        `json:"score"`
	Payload map[string]any `json:"payload"`
}

// Search runs a nearest-neighbour query against one named vector.
func (c *Client) Search(ctx context.Context, using string, vec []float32, limit int, filter map[string]any) ([]Hit, error) {
	body := map[string]any{"query": vec, "using": using, "limit": limit, "with_payload": true}
	if filter != nil {
		body["filter"] = filter
	}
	var out struct {
		Result struct {
			Points []Hit `json:"points"`
		} `json:"result"`
	}
	if _, err := c.call(ctx, http.MethodPost, "/collections/"+c.Collection+"/points/query", body, &out); err != nil {
		return nil, err
	}
	return out.Result.Points, nil
}

// ScrollAll returns every point's payload matching filter (no vectors).
func (c *Client) ScrollAll(ctx context.Context, filter map[string]any) ([]Hit, error) {
	var all []Hit
	var offset any
	for {
		body := map[string]any{"limit": 256, "with_payload": true, "with_vector": false}
		if filter != nil {
			body["filter"] = filter
		}
		if offset != nil {
			body["offset"] = offset
		}
		var out struct {
			Result struct {
				Points     []Hit `json:"points"`
				NextOffset any   `json:"next_page_offset"`
			} `json:"result"`
		}
		if _, err := c.call(ctx, http.MethodPost, "/collections/"+c.Collection+"/points/scroll", body, &out); err != nil {
			return nil, err
		}
		all = append(all, out.Result.Points...)
		if out.Result.NextOffset == nil {
			return all, nil
		}
		offset = out.Result.NextOffset
	}
}

// Vectors fetches one named vector for the given point IDs.
func (c *Client) Vectors(ctx context.Context, name string, ids []string) (map[string][]float32, error) {
	var out struct {
		Result []struct {
			ID     string               `json:"id"`
			Vector map[string][]float32 `json:"vector"`
		} `json:"result"`
	}
	if _, err := c.call(ctx, http.MethodPost, "/collections/"+c.Collection+"/points",
		map[string]any{"ids": ids, "with_vector": []string{name}, "with_payload": false}, &out); err != nil {
		return nil, err
	}
	m := make(map[string][]float32, len(out.Result))
	for _, r := range out.Result {
		m[r.ID] = r.Vector[name]
	}
	return m, nil
}
