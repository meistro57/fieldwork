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
	// Force re-harvests papers that already reached parsed/done at the same
	// version. Without it, a repeat request leaves completed work untouched so
	// an idempotent re-run costs nothing.
	Force bool
	// ExistingKeys maps a version-stripped ID to the Redis key already holding
	// that paper, so a new spelling reuses the old record instead of
	// duplicating it. Optional.
	ExistingKeys map[string]string

	lastDownload time.Time
}

type Result struct {
	Total      int
	Downloaded int
	Skipped    int
	// Completed counts papers already parsed/embedded at the requested
	// version that were left alone rather than re-downloaded.
	Completed int
	Failed    int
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

// HarvestSelection downloads PDFs for an already-resolved set of papers, such
// as the results of a keyword search. It shares the download, dedupe and status
// flow with the other harvest paths and makes no discovery requests of its own.
func (h *Harvester) HarvestSelection(ctx context.Context, papers []arxiv.Paper) (*Result, error) {
	if err := h.validate(); err != nil {
		return nil, err
	}
	return h.harvestPapers(ctx, "query", papers)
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
		requestedID := id

		// A paper keeps the Redis key it already has, whatever spelling this
		// run used, so one paper never becomes two records.
		if stored, ok := h.ExistingKeys[canonicalID(id)]; ok && stored != id {
			if pid := resolvedID(paper); pid == "" || pid == id {
				paper.ResolvedID = id
			}
			id = stored
		}

		requestedVersion := versionOf(resolvedID(paper))
		status, statusErr := h.Store.GetStatus(ctx, id)
		if statusErr != nil {
			result.Failed++
			continue
		}
		storedVersion := h.storedVersion(ctx, id)
		locked := h.completed(ctx, id, status)
		// Only an explicitly known, different version is an upgrade. An unknown
		// requested version must never look like a change, or an unversioned
		// request would re-embed the same paper on every run.
		upgrade := locked && requestedVersion != "" && storedVersion != "" && storedVersion != requestedVersion

		// An exact repeat must not re-download or re-embed: when the paper is
		// already past harvest at the requested version, leave every key alone.
		if locked && !h.Force && !upgrade {
			result.Completed++
			continue
		}

		// A different version is a genuine upgrade. Keep the previous
		// version's provenance (and its artifacts) so it is never silently
		// discarded.
		if upgrade {
			h.preserveSuperseded(ctx, id, storedVersion, requestedVersion)
		}

		pdfPath := filepath.Join(h.PDFCacheDir, arxiv.FileName(id)+".pdf")
		exists, err := fileExists(pdfPath)
		if err != nil {
			result.Failed++
			_ = h.Store.SetStatus(ctx, id, "failed")
			continue
		}

		redownload := exists && (upgrade || h.Force)
		if exists && upgrade {
			_ = copyFile(pdfPath, strings.TrimSuffix(pdfPath, ".pdf")+".superseded"+storedVersion+".pdf")
		}

		if !exists || redownload {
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
		provenance := map[string]any{
			"requested_id":   requestedID,
			"resolved_id":    resolvedID(paper),
			"version":        requestedVersion,
			"harvest_source": kind,
		}
		if err := h.Store.SetMetaFields(ctx, id, provenance); err != nil {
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
		"skipped":    result.Skipped,
		"completed":  result.Completed,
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

// versionOf returns the version suffix of an arXiv ID ("v2"), or "" when the
// ID carries none.
func versionOf(id string) string {
	s := strings.ToLower(strings.TrimSpace(id))
	if i := strings.LastIndex(s, "v"); i > 0 && i < len(s)-1 {
		if _, err := strconv.Atoi(s[i+1:]); err == nil {
			return s[i:]
		}
	}
	return ""
}

// completed reports whether a paper is already past harvest, treating a
// recorded successful embed as durable evidence even when its status key was
// lost or reset. That mirrors how the published catalogue decides a paper is
// verified, so re-harvesting can never silently demote verified work.
func (h *Harvester) completed(ctx context.Context, id, status string) bool {
	if status == "parsed" || status == "done" {
		return true
	}
	if h.metaField(ctx, id, "embedded_at") == "" {
		return false
	}
	return h.metaField(ctx, id, "embed_error") == ""
}

// storedVersion resolves the version currently recorded for a paper, in order
// of trust: the explicit meta field, the key's own suffix, then the resolved
// ID remembered at harvest.
func (h *Harvester) storedVersion(ctx context.Context, key string) string {
	if v, _ := h.Store.GetMetaField(ctx, key, "version"); v != "" {
		return v
	}
	if v := versionOf(key); v != "" {
		return v
	}
	if v, _ := h.Store.GetMetaField(ctx, key, "resolved_id"); v != "" {
		return versionOf(v)
	}
	return ""
}

// resolvedID is the source's own spelling of the paper's ID when it differs
// from the requested one, falling back to ID.
func resolvedID(paper arxiv.Paper) string {
	if id := strings.TrimSpace(paper.ResolvedID); id != "" {
		return id
	}
	return strings.TrimSpace(paper.ID)
}

// preserveSuperseded records the previous version's provenance before a newer
// version replaces it, and copies its parse artifact aside so a re-parse of the
// same ID cannot destroy the older version's markdown.
func (h *Harvester) preserveSuperseded(ctx context.Context, id, storedVersion, requestedVersion string) {
	fields := map[string]any{
		"superseded_version":         storedVersion,
		"superseding_version":        requestedVersion,
		"superseded_resolved_id":     h.metaField(ctx, id, "resolved_id"),
		"superseded_pdf_url":         h.metaField(ctx, id, "pdf_url"),
		"superseded_abstract":        h.metaField(ctx, id, "abstract"),
		"superseded_parsed_at":       h.metaField(ctx, id, "parsed_at"),
		"superseded_parsed_path":     h.metaField(ctx, id, "parsed_path"),
		"superseded_embedded_at":     h.metaField(ctx, id, "embedded_at"),
		"superseded_embedding_model": h.metaField(ctx, id, "embedding_model"),
		"superseded_points_text":     h.metaField(ctx, id, "points_text"),
		"superseded_points_abstract": h.metaField(ctx, id, "points_abstract"),
		"superseded_points_chart":    h.metaField(ctx, id, "points_chart"),
		"superseded_at":              time.Now().UTC().Format(time.RFC3339),
	}
	// Copy the parse artifact to a versioned sibling so it survives the next
	// parse writing to the same path.
	if path := h.metaField(ctx, id, "parsed_path"); path != "" {
		dest := strings.TrimSuffix(path, ".json") + "." + strings.TrimPrefix(storedVersion, "v") + ".superseded.json"
		if err := copyFile(path, dest); err == nil {
			fields["superseded_parsed_path"] = dest
		} else {
			fields["superseded_parse_error"] = err.Error()
		}
	}
	_ = h.Store.SetMetaFields(ctx, id, fields)
}

func (h *Harvester) metaField(ctx context.Context, id, field string) string {
	v, _ := h.Store.GetMetaField(ctx, id, field)
	return v
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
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
