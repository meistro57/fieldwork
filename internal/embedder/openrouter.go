// Package embedder turns text and chart images into vectors through
// OpenRouter's OpenAI-compatible /embeddings endpoint.
//
// Default model: google/gemini-embedding-2 (3072-dim, multimodal).
// Gemini Embedding 2 takes no task_type parameter; Google recommends putting
// the task in the text itself, which FormatQuery / FormatDocument do.
package embedder

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Part is one piece of a multimodal input (text or image).
type Part struct {
	Type     string    `json:"type"`
	Text     string    `json:"text,omitempty"`
	ImageURL *ImageURL `json:"image_url,omitempty"`
}

// ImageURL holds an http(s) URL or a data: URL.
type ImageURL struct {
	URL string `json:"url"`
}

// TextPart and ImagePNGPart build multimodal parts.
func TextPart(s string) Part { return Part{Type: "text", Text: s} }
func ImagePNGPart(b64 string) Part {
	return Part{Type: "image_url", ImageURL: &ImageURL{URL: "data:image/png;base64," + b64}}
}

type multimodalInput struct {
	Content []Part `json:"content"`
}

// Usage accumulates token and credit spend across calls.
type Usage struct {
	mu           sync.Mutex
	Requests     int
	PromptTokens int
	Cost         float64
}

func (u *Usage) add(tokens int, cost float64) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.Requests++
	u.PromptTokens += tokens
	u.Cost += cost
}

// Snapshot returns a copy safe to read.
func (u *Usage) Snapshot() (requests, tokens int, cost float64) {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.Requests, u.PromptTokens, u.Cost
}

// Client calls OpenRouter embeddings.
type Client struct {
	BaseURL    string
	APIKey     string
	Model      string
	Dimensions int
	BatchSize  int
	HTTPClient *http.Client
	MaxRetries int
	Backoff    time.Duration
	Usage      *Usage
	// Provider is sent as the OpenRouter "provider" routing object when non-nil.
	Provider map[string]any
}

// New builds a client with sane defaults.
func New(baseURL, apiKey, model string, dimensions, batchSize int) *Client {
	if batchSize <= 0 {
		batchSize = 16
	}
	return &Client{
		BaseURL:    strings.TrimRight(baseURL, "/"),
		APIKey:     apiKey,
		Model:      model,
		Dimensions: dimensions,
		BatchSize:  batchSize,
		HTTPClient: &http.Client{Timeout: 120 * time.Second},
		MaxRetries: 5,
		Backoff:    2 * time.Second,
		Usage:      &Usage{},
	}
}

// FormatDocument applies Gemini Embedding 2's asymmetric document format.
func FormatDocument(title, text string) string {
	title = strings.TrimSpace(title)
	if title == "" {
		title = "none"
	}
	return "title: " + title + " | text: " + strings.TrimSpace(text)
}

// FormatQuery applies Gemini Embedding 2's asymmetric query format.
func FormatQuery(q string) string {
	return "task: search result | query: " + strings.TrimSpace(q)
}

// EmbedTexts embeds strings, batching BatchSize per request. Output order
// matches input order.
func (c *Client) EmbedTexts(ctx context.Context, texts []string) ([][]float32, error) {
	out := make([][]float32, 0, len(texts))
	for start := 0; start < len(texts); start += c.BatchSize {
		end := min(start+c.BatchSize, len(texts))
		vecs, err := c.embed(ctx, texts[start:end], end-start)
		if err != nil {
			return nil, fmt.Errorf("embed texts %d-%d: %w", start, end-1, err)
		}
		out = append(out, vecs...)
	}
	return out, nil
}

// EmbedMultimodal embeds one joint vector per input, where each input is a
// list of parts (e.g. caption/context text plus a chart image).
func (c *Client) EmbedMultimodal(ctx context.Context, inputs [][]Part) ([][]float32, error) {
	out := make([][]float32, 0, len(inputs))
	// images are heavy; keep multimodal batches small
	batch := max(1, min(c.BatchSize, 4))
	for start := 0; start < len(inputs); start += batch {
		end := min(start+batch, len(inputs))
		payload := make([]multimodalInput, 0, end-start)
		for _, parts := range inputs[start:end] {
			payload = append(payload, multimodalInput{Content: parts})
		}
		vecs, err := c.embed(ctx, payload, end-start)
		if err != nil {
			return nil, fmt.Errorf("embed multimodal %d-%d: %w", start, end-1, err)
		}
		out = append(out, vecs...)
	}
	return out, nil
}

type request struct {
	Model          string         `json:"model"`
	Input          any            `json:"input"`
	Dimensions     int            `json:"dimensions,omitempty"`
	EncodingFormat string         `json:"encoding_format"`
	Provider       map[string]any `json:"provider,omitempty"`
}

type response struct {
	Data []struct {
		Index     int       `json:"index"`
		Embedding []float64 `json:"embedding"`
	} `json:"data"`
	Usage struct {
		PromptTokens int     `json:"prompt_tokens"`
		Cost         float64 `json:"cost"`
	} `json:"usage"`
	Error *struct {
		Code    any    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

// embed sends one request and returns want vectors in input order.
func (c *Client) embed(ctx context.Context, input any, want int) ([][]float32, error) {
	if strings.TrimSpace(c.APIKey) == "" {
		return nil, fmt.Errorf("OPENROUTER_API_KEY is not set")
	}
	body, err := json.Marshal(request{
		Model:          c.Model,
		Input:          input,
		Dimensions:     c.Dimensions,
		EncodingFormat: "float",
		Provider:       c.Provider,
	})
	if err != nil {
		return nil, fmt.Errorf("marshal request: %w", err)
	}

	var lastErr error
	for attempt := 0; attempt <= c.MaxRetries; attempt++ {
		if attempt > 0 {
			if err := sleep(ctx, lastErr, c.Backoff, attempt); err != nil {
				return nil, err
			}
		}

		resp, retry, err := c.do(ctx, body)
		if err != nil {
			lastErr = err
			if retry {
				continue
			}
			return nil, err
		}

		if len(resp.Data) != want {
			return nil, fmt.Errorf("expected %d embeddings, got %d", want, len(resp.Data))
		}
		vecs := make([][]float32, want)
		for i, d := range resp.Data {
			idx := d.Index
			if idx < 0 || idx >= want || vecs[idx] != nil {
				idx = i // provider without/with bad indexes: trust order
			}
			if c.Dimensions > 0 && len(d.Embedding) != c.Dimensions {
				return nil, fmt.Errorf("model returned %d dims, expected %d (EMBEDDING_DIMENSIONS)", len(d.Embedding), c.Dimensions)
			}
			vecs[idx] = normalize(d.Embedding)
		}
		if c.Usage != nil {
			c.Usage.add(resp.Usage.PromptTokens, resp.Usage.Cost)
		}
		return vecs, nil
	}
	return nil, fmt.Errorf("giving up after %d attempts: %w", c.MaxRetries+1, lastErr)
}

// retryAfterError carries a server-suggested wait.
type retryAfterError struct {
	wait time.Duration
	msg  string
}

func (e *retryAfterError) Error() string { return e.msg }

func (c *Client) do(ctx context.Context, body []byte) (*response, bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+"/embeddings", bytes.NewReader(body))
	if err != nil {
		return nil, false, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.APIKey)
	req.Header.Set("HTTP-Referer", "https://github.com/meistro57/fieldwork")
	req.Header.Set("X-Title", "fieldwork")

	res, err := c.HTTPClient.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, false, ctx.Err()
		}
		return nil, true, fmt.Errorf("call openrouter: %w", err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 64<<20))

	if res.StatusCode == http.StatusTooManyRequests || res.StatusCode >= 500 || res.StatusCode == 408 {
		msg := fmt.Sprintf("openrouter %s: %s", res.Status, snippet(raw))
		if wait := parseRetryAfter(res.Header.Get("Retry-After")); wait > 0 {
			return nil, true, &retryAfterError{wait: wait, msg: msg}
		}
		return nil, true, fmt.Errorf("%s", msg)
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return nil, false, fmt.Errorf("openrouter %s: %s", res.Status, snippet(raw))
	}

	var out response
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, false, fmt.Errorf("decode openrouter response: %w", err)
	}
	// OpenRouter can return 200 with an error body when the upstream fails.
	if out.Error != nil {
		return nil, true, fmt.Errorf("openrouter upstream error: %s", out.Error.Message)
	}
	return &out, false, nil
}

func sleep(ctx context.Context, lastErr error, base time.Duration, attempt int) error {
	wait := base * time.Duration(1<<(attempt-1))
	if ra, ok := lastErr.(*retryAfterError); ok && ra.wait > wait {
		wait = ra.wait
	}
	if wait > 60*time.Second {
		wait = 60 * time.Second
	}
	t := time.NewTimer(wait)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func parseRetryAfter(v string) time.Duration {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0
	}
	if secs, err := strconv.Atoi(v); err == nil {
		return time.Duration(secs) * time.Second
	}
	if t, err := http.ParseTime(v); err == nil {
		return time.Until(t)
	}
	return 0
}

// normalize scales to unit length. Gemini only pre-normalizes full 3072-dim
// output; truncated (MRL) dimensions need it for cosine/dot to behave.
func normalize(v []float64) []float32 {
	var sum float64
	for _, x := range v {
		sum += x * x
	}
	norm := math.Sqrt(sum)
	out := make([]float32, len(v))
	for i, x := range v {
		if norm > 0 {
			out[i] = float32(x / norm)
		} else {
			out[i] = float32(x)
		}
	}
	return out
}

func snippet(b []byte) string {
	s := strings.TrimSpace(string(b))
	if len(s) > 500 {
		s = s[:500] + "..."
	}
	return s
}
