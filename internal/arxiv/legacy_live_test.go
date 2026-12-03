package arxiv

import (
	"context"
	"os"
	"testing"
)

// Live check against export.arxiv.org that a legacy (category-prefixed) ID
// round-trips through FetchByIDs -> extractArxivID with its prefix intact,
// rather than being truncated to the numeric suffix. Skipped unless ARXIV_LIVE=1.
func TestFetchByIDsLegacyLive(t *testing.T) {
	if os.Getenv("ARXIV_LIVE") == "" {
		t.Skip("set ARXIV_LIVE=1")
	}
	papers, err := NewClient(nil, nil).FetchByIDs(context.Background(), []string{"hep-th/0002034"})
	if err != nil {
		t.Fatal(err)
	}
	if len(papers) != 1 {
		t.Fatalf("got %d papers, want 1", len(papers))
	}
	got := papers[0].ID
	if got != "hep-th/0002034v2" {
		t.Fatalf("legacy ID round-trip = %q, want %q (prefix dropped?)", got, "hep-th/0002034v2")
	}
	t.Logf("legacy round-trip OK: %s  %q", got, papers[0].Title)
}
