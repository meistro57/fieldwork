package harvester

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"fieldwork/internal/arxiv"
	"fieldwork/internal/store"

	"github.com/alicebob/miniredis/v2"
)

// countingPDFServer serves a PDF and counts how many downloads it served.
func countingPDFServer(hits *int32) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(hits, 1)
		w.Header().Set("Content-Type", "application/pdf")
		_, _ = w.Write([]byte("%PDF-1.4 served"))
	}))
}

func newTestStore(t *testing.T) (*store.RedisStore, *miniredis.Miniredis) {
	t.Helper()
	mr := miniredis.RunT(t)
	s, err := store.NewRedisStore("redis://" + mr.Addr())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s, mr
}

// seedCompleted marks a paper as parsed+embedded at a given version.
func seedCompleted(t *testing.T, s *store.RedisStore, id, version, parsedPath string) {
	t.Helper()
	ctx := context.Background()
	if err := s.SetMeta(ctx, id, arxiv.Paper{ID: id, Title: "Seeded", Abstract: "Seed abstract."}); err != nil {
		t.Fatal(err)
	}
	fields := map[string]any{
		"version":         version,
		"embedded_at":     time.Now().UTC().Format(time.RFC3339),
		"points_text":     "7",
		"points_abstract": "1",
		"points_chart":    "2",
		"embedding_model": "google/gemini-embedding-2",
	}
	if parsedPath != "" {
		fields["parsed_path"] = parsedPath
		fields["parsed_at"] = time.Now().UTC().Format(time.RFC3339)
	}
	if err := s.SetMetaFields(ctx, id, fields); err != nil {
		t.Fatal(err)
	}
	if err := s.SetStatus(ctx, id, "done"); err != nil {
		t.Fatal(err)
	}
}

func TestHarvestRepeatLeavesCompletedPaperUntouched(t *testing.T) {
	t.Parallel()

	s, _ := newTestStore(t)
	ctx := context.Background()
	seedCompleted(t, s, "2401.12345v1", "v1", "")

	var hits int32
	pdf := countingPDFServer(&hits)
	defer pdf.Close()

	fake := &byIDsFake{papers: map[string]arxiv.Paper{
		"2401.12345": {ID: "2401.12345v1", Title: "T", PDFURL: pdf.URL + "/2401.12345v1.pdf"},
	}}
	h := New(fake, s, t.TempDir(), time.Millisecond)
	h.HTTPClient = pdf.Client()

	res, err := h.HarvestByIDs(ctx, []string{"2401.12345v1"})
	if err != nil {
		t.Fatalf("HarvestByIDs: %v", err)
	}
	if res.Completed != 1 || res.Downloaded != 0 {
		t.Fatalf("completed=%d downloaded=%d, want 1/0", res.Completed, res.Downloaded)
	}
	if hits != 0 {
		t.Fatalf("PDF downloaded %d time(s); a repeat must cost nothing", hits)
	}
	if status, _ := s.GetStatus(ctx, "2401.12345v1"); status != "done" {
		t.Fatalf("status = %q, want done (must not be reset to downloaded)", status)
	}
}

func TestHarvestUpgradePreservesPreviousVersion(t *testing.T) {
	t.Parallel()

	s, _ := newTestStore(t)
	ctx := context.Background()

	dir := t.TempDir()
	parsedPath := filepath.Join(dir, "2401.12345v1.json")
	if err := os.WriteFile(parsedPath, []byte(`{"markdown":"old version"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	seedCompleted(t, s, "2401.12345v1", "v1", parsedPath)

	// A cached PDF from the previous version must be kept aside, not silently
	// replaced.
	pdfPath := filepath.Join(dir, "2401.12345v1.pdf")
	if err := os.WriteFile(pdfPath, []byte("%PDF-1.4 old"), 0o644); err != nil {
		t.Fatal(err)
	}

	var hits int32
	pdf := countingPDFServer(&hits)
	defer pdf.Close()

	fake := &byIDsFake{papers: map[string]arxiv.Paper{
		"2401.12345": {ID: "2401.12345v2", Title: "T v2", PDFURL: pdf.URL + "/2401.12345v2.pdf"},
	}}
	h := New(fake, s, dir, time.Millisecond)
	h.HTTPClient = pdf.Client()
	h.ExistingKeys = map[string]string{"2401.12345": "2401.12345v1"}

	res, err := h.HarvestByIDs(ctx, []string{"2401.12345v2"})
	if err != nil {
		t.Fatalf("HarvestByIDs: %v", err)
	}
	if res.Downloaded != 1 {
		t.Fatalf("downloaded = %d, want 1 (new version needs its own PDF)", res.Downloaded)
	}
	if hits != 1 {
		t.Fatalf("PDF served %d time(s), want 1", hits)
	}

	// Previous version is retained, not discarded.
	if v, _ := s.GetMetaField(ctx, "2401.12345v1", "superseded_version"); v != "v1" {
		t.Fatalf("superseded_version = %q, want v1", v)
	}
	if v, _ := s.GetMetaField(ctx, "2401.12345v1", "superseded_embedded_at"); v == "" {
		t.Fatal("previous embedded_at was discarded")
	}
	if v, _ := s.GetMetaField(ctx, "2401.12345v1", "superseded_abstract"); v != "Seed abstract." {
		t.Fatalf("previous abstract lost: %q", v)
	}
	copied, _ := s.GetMetaField(ctx, "2401.12345v1", "superseded_parsed_path")
	if copied == "" {
		t.Fatal("previous parse artifact was not preserved")
	}
	if _, err := os.Stat(copied); err != nil {
		t.Fatalf("preserved parse artifact missing: %v", err)
	}
	if body, err := os.ReadFile(copied); err != nil || string(body) != `{"markdown":"old version"}` {
		t.Fatalf("preserved artifact content = %q, err %v", body, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "2401.12345v1.supersededv1.pdf")); err != nil {
		t.Fatalf("previous PDF not kept aside: %v", err)
	}
	if status, _ := s.GetStatus(ctx, "2401.12345v1"); status != "downloaded" {
		t.Fatalf("status = %q, want downloaded", status)
	}
}

func TestHarvestForceRedownloadsCompletedPaper(t *testing.T) {
	t.Parallel()

	s, _ := newTestStore(t)
	ctx := context.Background()
	dir := t.TempDir()
	seedCompleted(t, s, "2401.12345v1", "v1", "")

	var hits int32
	pdf := countingPDFServer(&hits)
	defer pdf.Close()

	fake := &byIDsFake{papers: map[string]arxiv.Paper{
		"2401.12345": {ID: "2401.12345v1", PDFURL: pdf.URL + "/2401.12345v1.pdf"},
	}}
	h := New(fake, s, dir, time.Millisecond)
	h.HTTPClient = pdf.Client()
	h.Force = true

	res, err := h.HarvestByIDs(ctx, []string{"2401.12345v1"})
	if err != nil {
		t.Fatalf("HarvestByIDs: %v", err)
	}
	if res.Downloaded != 1 || hits != 1 {
		t.Fatalf("downloaded=%d hits=%d, want 1/1 with --force", res.Downloaded, hits)
	}
	if status, _ := s.GetStatus(ctx, "2401.12345v1"); status != "downloaded" {
		t.Fatalf("status = %q, want downloaded", status)
	}
}

func TestHarvestReusesExistingKeyInsteadOfDuplicating(t *testing.T) {
	t.Parallel()

	s, _ := newTestStore(t)
	ctx := context.Background()
	seedCompleted(t, s, "2401.12345v1", "v1", "")

	var hits int32
	pdf := countingPDFServer(&hits)
	defer pdf.Close()

	// arXiv now answers with v2 for the versioned request, but the paper is
	// already recorded under the v1 key; the record must be upgraded in place.
	fake := &byIDsFake{papers: map[string]arxiv.Paper{
		"2401.12345": {ID: "2401.12345v2", PDFURL: pdf.URL + "/2401.12345v2.pdf"},
	}}
	h := New(fake, s, t.TempDir(), time.Millisecond)
	h.HTTPClient = pdf.Client()
	h.ExistingKeys = map[string]string{"2401.12345": "2401.12345v1"}

	res, err := h.HarvestByIDs(ctx, []string{"2401.12345v2"})
	if err != nil {
		t.Fatalf("HarvestByIDs: %v", err)
	}
	if res.Downloaded != 1 {
		t.Fatalf("downloaded = %d, want 1", res.Downloaded)
	}
	if status, _ := s.GetStatus(ctx, "2401.12345v2"); status != "" {
		t.Fatalf("duplicate key created for v2 (status %q)", status)
	}
	if status, _ := s.GetStatus(ctx, "2401.12345v1"); status != "downloaded" {
		t.Fatalf("existing key not upgraded: status %q", status)
	}
	if v, _ := s.GetMetaField(ctx, "2401.12345v1", "version"); v != "v2" {
		t.Fatalf("version = %q, want v2", v)
	}
}

func TestHarvestSelectionRecordsQueryProvenance(t *testing.T) {
	t.Parallel()

	s, _ := newTestStore(t)
	ctx := context.Background()

	var hits int32
	pdf := countingPDFServer(&hits)
	defer pdf.Close()

	h := New(&byIDsFake{}, s, t.TempDir(), time.Millisecond)
	h.HTTPClient = pdf.Client()

	res, err := h.HarvestSelection(ctx, []arxiv.Paper{{
		ID: "2401.77777v3", ResolvedID: "2401.77777v3",
		Title: "Queried", PDFURL: pdf.URL + "/2401.77777v3.pdf",
	}})
	if err != nil {
		t.Fatalf("HarvestSelection: %v", err)
	}
	if res.Total != 1 || res.Downloaded != 1 {
		t.Fatalf("total=%d downloaded=%d", res.Total, res.Downloaded)
	}
	if v, _ := s.GetMetaField(ctx, "2401.77777v3", "harvest_source"); v != "query" {
		t.Fatalf("harvest_source = %q, want query", v)
	}
	if v, _ := s.GetMetaField(ctx, "2401.77777v3", "version"); v != "v3" {
		t.Fatalf("version = %q, want v3", v)
	}
}

// A paper whose status key was lost or reset must still be treated as
// completed when meta records a successful embed, so re-harvesting cannot
// silently demote verified work (the catalogue applies the same rule).
func TestHarvestTreatsEmbedEvidenceAsCompleted(t *testing.T) {
	t.Parallel()

	s, _ := newTestStore(t)
	ctx := context.Background()
	seedCompleted(t, s, "2401.12345v1", "v1", "")
	if err := s.SetStatus(ctx, "2401.12345v1", "downloaded"); err != nil {
		t.Fatal(err)
	}

	var hits int32
	pdf := countingPDFServer(&hits)
	defer pdf.Close()

	fake := &byIDsFake{papers: map[string]arxiv.Paper{
		"2401.12345": {ID: "2401.12345v1", PDFURL: pdf.URL + "/2401.12345v1.pdf"},
	}}
	h := New(fake, s, t.TempDir(), time.Millisecond)
	h.HTTPClient = pdf.Client()

	res, err := h.HarvestByIDs(ctx, []string{"2401.12345v1"})
	if err != nil {
		t.Fatalf("HarvestByIDs: %v", err)
	}
	if res.Completed != 1 || res.Downloaded != 0 || hits != 0 {
		t.Fatalf("completed=%d downloaded=%d hits=%d, want 1/0/0", res.Completed, res.Downloaded, hits)
	}
	if status, _ := s.GetStatus(ctx, "2401.12345v1"); status != "downloaded" {
		t.Fatalf("status = %q, should be left exactly as found", status)
	}

	// A recorded embed failure is NOT completion evidence: that paper retries.
	if err := s.SetMetaFields(ctx, "2401.12345v1", map[string]any{"embed_error": "boom"}); err != nil {
		t.Fatal(err)
	}
	res, err = h.HarvestByIDs(ctx, []string{"2401.12345v1"})
	if err != nil {
		t.Fatalf("HarvestByIDs: %v", err)
	}
	if res.Completed != 0 || res.Downloaded != 1 {
		t.Fatalf("completed=%d downloaded=%d, want 0/1 after embed_error", res.Completed, res.Downloaded)
	}
}

// An unversioned request must not look like a version change, or every run
// would re-download and re-embed the same paper.
func TestHarvestUnversionedRequestDoesNotChurn(t *testing.T) {
	t.Parallel()

	s, _ := newTestStore(t)
	ctx := context.Background()
	seedCompleted(t, s, "2401.12345v1", "", "") // legacy row: no recorded version

	var hits int32
	pdf := countingPDFServer(&hits)
	defer pdf.Close()

	h := New(&byIDsFake{}, s, t.TempDir(), time.Millisecond)
	h.HTTPClient = pdf.Client()
	h.ExistingKeys = map[string]string{"2401.12345": "2401.12345v1"}

	res, err := h.HarvestSelection(ctx, []arxiv.Paper{{ID: "2401.12345", PDFURL: pdf.URL + "/x.pdf"}})
	if err != nil {
		t.Fatalf("HarvestSelection: %v", err)
	}
	if res.Completed != 1 || res.Downloaded != 0 || hits != 0 {
		t.Fatalf("completed=%d downloaded=%d hits=%d, want 1/0/0", res.Completed, res.Downloaded, hits)
	}
}
