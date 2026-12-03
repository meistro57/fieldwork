package harvester

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"fieldwork/internal/arxiv"
	"fieldwork/internal/store"

	"github.com/alicebob/miniredis/v2"
)

// byIDsFake implements both PaperSource and PapersByIDsFetcher so it can drive
// HarvestByIDs (and would error if handed to Harvest, which is not tested here).
type byIDsFake struct {
	papers map[string]arxiv.Paper
	asked  []string
}

func (f *byIDsFake) FetchLatest(_ context.Context, _ []string, _ int) ([]arxiv.Paper, error) {
	return nil, fmt.Errorf("ByIDs fake does not support FetchLatest")
}

func (f *byIDsFake) FetchByIDs(_ context.Context, ids []string) ([]arxiv.Paper, error) {
	f.asked = append(f.asked, ids...)
	// Match canonically so versioned/unversioned requests both resolve, mirroring
	// the arXiv API which returns a paper for either spelling.
	out := make([]arxiv.Paper, 0, len(ids))
	for _, id := range ids {
		for key, p := range f.papers {
			if canonicalID(key) == canonicalID(id) {
				out = append(out, p)
				break
			}
		}
	}
	return out, nil
}

// pdfServer serves a single PDF for any arXiv-style path.
func pdfServer(id string) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/pdf")
		_, _ = w.Write([]byte("%PDF-1.4 targeted-" + id))
	}))
}

func TestHarvestByIDsDownloadsOnlyRequested(t *testing.T) {
	t.Parallel()

	mr := miniredis.RunT(t)
	s, err := store.NewRedisStore("redis://" + mr.Addr())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	pdf := pdfServer("2401.12345")
	defer pdf.Close()

	fake := &byIDsFake{papers: map[string]arxiv.Paper{
		"2401.12345": {
			ID:      "2401.12345v1", // version suffix differs from request
			Title:   "Targeted Paper",
			Authors: []string{"A. Author"},
			PDFURL:  pdf.URL + "/2401.12345.pdf",
		},
		"hep-th/0002034": {
			ID:     "hep-th/0002034v2",
			Title:  "Legacy Paper",
			PDFURL: pdf.URL + "/hep-th-0002034.pdf",
		},
	}}

	tempDir := t.TempDir()
	h := New(fake, s, tempDir, time.Millisecond)
	h.HTTPClient = pdf.Client()

	res, err := h.HarvestByIDs(context.Background(), []string{" 2401.12345 ", "hep-th/0002034v2", "2401.12345", "missing.id"})
	if err != nil {
		t.Fatalf("HarvestByIDs error: %v", err)
	}

	// total = number of requested IDs after dedup: 2401.12345, hep-th/0002034v2, missing.id = 3
	if res.Total != 3 {
		t.Fatalf("total: got %d want 3", res.Total)
	}
	// downloaded = the two matched papers; missing.id not found -> failed
	if res.Downloaded != 2 {
		t.Fatalf("downloaded: got %d want 2", res.Downloaded)
	}
	if res.Failed != 1 {
		t.Fatalf("failed: got %d want 1 (missing.id)", res.Failed)
	}

	// The requested spelling (not the versioned one) must be used for the PDF
	// path, because that is what parse/embed look up.
	for _, want := range []string{"2401.12345.pdf", "hep-th_0002034v2.pdf"} {
		if _, err := os.Stat(filepath.Join(tempDir, want)); err != nil {
			t.Fatalf("expected PDF %s: %v", want, err)
		}
	}

	// Status must be set to downloaded only for matched papers, not missing.
	if st, _ := s.GetStatus(context.Background(), "2401.12345"); st != "downloaded" {
		t.Fatalf("status 2401.12345 = %q want downloaded", st)
	}
	if st, _ := s.GetStatus(context.Background(), "hep-th/0002034v2"); st != "downloaded" {
		t.Fatalf("status hep-th/0002034v2 = %q want downloaded", st)
	}
	if st, _ := s.GetStatus(context.Background(), "missing.id"); st != "" {
		t.Fatalf("missing.id unexpectedly has status %q", st)
	}
}

func TestHarvestByIDsNoIDs(t *testing.T) {
	t.Parallel()
	mr := miniredis.RunT(t)
	s, _ := store.NewRedisStore("redis://" + mr.Addr())
	defer s.Close()
	h := New(&byIDsFake{}, s, t.TempDir(), time.Millisecond)

	if _, err := h.HarvestByIDs(context.Background(), []string{"", "  "}); err == nil {
		t.Fatal("expected error for empty IDs, got nil")
	}
}

func TestHarvestByIDsRequiresFetcher(t *testing.T) {
	t.Parallel()
	mr := miniredis.RunT(t)
	s, _ := store.NewRedisStore("redis://" + mr.Addr())
	defer s.Close()

	// A client that only implements PaperSource (not PapersByIDsFetcher).
	type latestOnly struct{ PaperSource }
	// latestOnly embeds nil PaperSource; provide a concrete FetchLatest.
	h := New(&latestOnly{}, s, t.TempDir(), time.Millisecond)
	if _, err := h.HarvestByIDs(context.Background(), []string{"2401.12345"}); err == nil {
		t.Fatal("expected error when client lacks FetchByIDs, got nil")
	}
}

func TestCanonicalID(t *testing.T) {
	for in, want := range map[string]string{
		"2401.12345":       "2401.12345",
		"2401.12345v2":     "2401.12345",
		"hep-th/0002034":   "hep-th/0002034",
		"HEP-TH/0002034v2": "hep-th/0002034",
		" 2401.12345 ":     "2401.12345",
	} {
		if got := canonicalID(in); got != want {
			t.Fatalf("canonicalID(%q) = %q want %q", in, got, want)
		}
	}
}

// N1: two spellings of the same paper differing only by version suffix must
// dedup to one request, not double-count as a failure.
func TestNormalizeIDsDedupsVersionVariants(t *testing.T) {
	got := normalizeIDs([]string{"2401.12345", "2401.12345v3", "hep-th/0002034", "HEP-TH/0002034v2"})
	want := []string{"2401.12345", "hep-th/0002034"}
	if len(got) != len(want) {
		t.Fatalf("normalizeIDs = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("normalizeIDs = %v, want %v", got, want)
		}
	}
}
