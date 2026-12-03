package harvester

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"fieldwork/internal/arxiv"
	"fieldwork/internal/store"
)

type PaperSource interface {
	FetchLatest(ctx context.Context, categories []string, limit int) ([]arxiv.Paper, error)
}

// PapersByIDsFetcher is satisfied by clients that can look up papers by
// explicit arXiv ID (e.g. *arxiv.Client.FetchByIDs). Used for targeted
// single-paper ingestion.
type PapersByIDsFetcher interface {
	FetchByIDs(ctx context.Context, ids []string) ([]arxiv.Paper, error)
}

type Harvester struct {
	PaperClient PaperSource
	Store       *store.RedisStore
	PDFCacheDir string
	RateLimit   time.Duration
	HTTPClient  *http.Client

	lastDownload time.Time
}

type Result struct {
	Total      int
	Downloaded int
	Skipped    int
	Failed     int
}

func New(paperClient PaperSource, redisStore *store.RedisStore, pdfCacheDir string, rateLimit time.Duration) *Harvester {
	return &Harvester{
		PaperClient: paperClient,
		Store:       redisStore,
		PDFCacheDir: pdfCacheDir,
		RateLimit:   rateLimit,
		HTTPClient:  &http.Client{Timeout: 2 * time.Minute},
	}
}

func (h *Harvester) Harvest(ctx context.Context, categories []string, limit int) (*Result, error) {
	if err := h.validate(); err != nil {
		return nil, err
	}
	if h.PaperClient == nil {
		return nil, fmt.Errorf("paper client is required")
	}

	papers, err := h.PaperClient.FetchLatest(ctx, categories, limit)
	if err != nil {
		return nil, fmt.Errorf("fetch latest papers: %w", err)
	}

	return h.harvestPapers(ctx, "latest", papers)
}

// HarvestByIDs fetches an explicit set of arXiv IDs and downloads their PDFs,
// recording the same downloaded status flow as Harvest. Unlike Harvest it does
// not touch RSS/category feeds, so it is the targeted-ingestion path.
//
// Behaviour:
//   - IDs are trimmed and deduplicated (first occurrence wins, order preserved).
//   - Missing results are rejected: a requested ID the client does not return
//     is counted as failed rather than silently accepted. Extra records the
//     client returns that were not requested are ignored.
//   - PDFs already present are skipped (resumable), never re-downloaded.
func (h *Harvester) HarvestByIDs(ctx context.Context, ids []string) (*Result, error) {
	if err := h.validate(); err != nil {
		return nil, err
	}
	fetcher, ok := h.PaperClient.(PapersByIDsFetcher)
	if !ok {
		return nil, fmt.Errorf("paper client does not support ID lookup (FetchByIDs)")
	}

	normalized := normalizeIDs(ids)
	if len(normalized) == 0 {
		return nil, fmt.Errorf("no arXiv IDs provided")
	}

	papers, err := fetcher.FetchByIDs(ctx, normalized)
	if err != nil {
		return nil, fmt.Errorf("fetch papers by IDs: %w", err)
	}

	// Match returned papers to requested IDs, tolerating version-suffix
	// differences (e.g. requested 2401.12345, returned 2401.12345v2). Any
	// requested ID with no match is a not-found; any returned paper matching
	// no request is ignored.
	byRequest := make(map[string]string, len(normalized))
	for _, id := range normalized {
		byRequest[canonicalID(id)] = id
	}
	matched := make([]arxiv.Paper, 0, len(normalized))
	used := make(map[string]bool)
	for _, p := range papers {
		canon := canonicalID(p.ID)
		if canon == "" {
			continue
		}
		reqID, ok := byRequest[canon]
		if !ok || used[canon] {
			continue
		}
		used[canon] = true
		// Normalise the paper's ID back to the requested spelling so the PDF
		// path and Redis keys match what parse/embed look for.
		p.ID = reqID
		matched = append(matched, p)
	}

	notFound := 0
	for canon := range byRequest {
		if !used[canon] {
			notFound++
		}
	}

	res, err := h.harvestPapers(ctx, "targeted", matched)
	if err != nil {
		return nil, err
	}
	res.Total = len(normalized)
	res.Failed += notFound
	return res, nil
}

func (h *Harvester) validate() error {
	if h.Store == nil {
		return fmt.Errorf("redis store is required")
	}
	if strings.TrimSpace(h.PDFCacheDir) == "" {
		return fmt.Errorf("pdf cache dir is required")
	}
	if h.RateLimit <= 0 {
		return fmt.Errorf("rate limit must be greater than zero")
	}
	if h.HTTPClient == nil {
		h.HTTPClient = &http.Client{Timeout: 2 * time.Minute}
	}
	return nil
}

// harvestPapers runs the shared download+status flow for an already-fetched
// set of papers. kind is a label used only for the dig:stats digest.
func (h *Harvester) harvestPapers(ctx context.Context, kind string, papers []arxiv.Paper) (*Result, error) {
	if err := os.MkdirAll(h.PDFCacheDir, 0o755); err != nil {
		return nil, fmt.Errorf("create PDF cache directory: %w", err)
	}

	runTimestamp := time.Now().UTC().Format(time.RFC3339)
	if err := h.Store.SetDigCurrent(ctx, runTimestamp); err != nil {
		return nil, fmt.Errorf("set current dig timestamp: %w", err)
	}

	result := &Result{Total: len(papers)}
	for _, paper := range papers {
		id := strings.TrimSpace(paper.ID)
		if id == "" {
			result.Failed++
			continue
		}

		pdfPath := filepath.Join(h.PDFCacheDir, arxiv.FileName(id)+".pdf")
		exists, err := fileExists(pdfPath)
		if err != nil {
			result.Failed++
			_ = h.Store.SetStatus(ctx, id, "failed")
			continue
		}

		if !exists {
			if err := h.waitForRateLimit(ctx); err != nil {
				return nil, err
			}

			if err := h.downloadPDF(ctx, paper.PDFURL, pdfPath); err != nil {
				result.Failed++
				_ = h.Store.SetStatus(ctx, id, "failed")
				continue
			}
			result.Downloaded++
		} else {
			result.Skipped++
		}

		if err := h.Store.SetMeta(ctx, id, paper); err != nil {
			result.Failed++
			_ = h.Store.SetStatus(ctx, id, "failed")
			continue
		}
		if err := h.Store.SetStatus(ctx, id, "downloaded"); err != nil {
			result.Failed++
			continue
		}
	}

	_ = h.Store.SetDigStats(ctx, map[string]any{
		"total":      result.Total,
		"downloaded": result.Downloaded,
		"parsed":     0,
		"embedded":   0,
		"done":       0,
		"failed":     result.Failed,
		"mode":       kind,
	})

	return result, nil
}

// normalizeIDs trims whitespace, drops empties, and deduplicates (first
// occurrence wins, order preserved). Dedup is on the canonical (version-
// stripped, lowercase) form so that "2401.12345" and "2401.12345v3" collapse
// to one request instead of double-counting the same paper.
func normalizeIDs(ids []string) []string {
	seen := make(map[string]bool, len(ids))
	out := make([]string, 0, len(ids))
	for _, raw := range ids {
		id := strings.TrimSpace(raw)
		if id == "" {
			continue
		}
		canon := canonicalID(id)
		if canon == "" || seen[canon] {
			continue
		}
		seen[canon] = true
		out = append(out, id)
	}
	return out
}

// canonicalID maps an arXiv ID to a comparable canonical form: lowercased,
// version suffix stripped, so that 2401.12345 and 2401.12345v2 (and legacy
// hep-th/0002034 vs hep-th/0002034v2) match one another.
func canonicalID(id string) string {
	s := strings.ToLower(strings.TrimSpace(id))
	// Legacy IDs look like hep-th/0002034v2; modern like 2401.12345v2.
	if i := strings.LastIndex(s, "v"); i > 0 && i < len(s)-1 {
		if _, err := strconv.Atoi(s[i+1:]); err == nil {
			s = s[:i]
		}
	}
	return s
}

func (h *Harvester) waitForRateLimit(ctx context.Context) error {
	wait := h.RateLimit
	if !h.lastDownload.IsZero() {
		nextAllowed := h.lastDownload.Add(h.RateLimit)
		wait = time.Until(nextAllowed)
	}

	if wait > 0 {
		timer := time.NewTimer(wait)
		defer timer.Stop()

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
		}
	}

	h.lastDownload = time.Now()
	return nil
}

func (h *Harvester) downloadPDF(ctx context.Context, pdfURL, destination string) error {
	if strings.TrimSpace(pdfURL) == "" {
		return fmt.Errorf("pdf URL cannot be empty")
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, pdfURL, nil)
	if err != nil {
		return fmt.Errorf("create PDF request: %w", err)
	}

	resp, err := h.HTTPClient.Do(req)
	if err != nil {
		return fmt.Errorf("download PDF: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("download PDF status: %s", resp.Status)
	}

	tmpPath := destination + ".tmp"
	file, err := os.Create(tmpPath)
	if err != nil {
		return fmt.Errorf("create temp PDF file: %w", err)
	}

	_, copyErr := io.Copy(file, resp.Body)
	closeErr := file.Close()
	if copyErr != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("write PDF file: %w", copyErr)
	}
	if closeErr != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("close PDF file: %w", closeErr)
	}

	if err := os.Rename(tmpPath, destination); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("finalize PDF file: %w", err)
	}

	return nil
}

func fileExists(filePath string) (bool, error) {
	_, err := os.Stat(filePath)
	if err == nil {
		return true, nil
	}
	if os.IsNotExist(err) {
		return false, nil
	}
	return false, err
}
