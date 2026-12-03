package arxiv

import (
	"context"
	"os"
	"testing"
)

// Live check against export.arxiv.org; skipped unless ARXIV_LIVE=1.
func TestFetchByIDsLive(t *testing.T) {
	if os.Getenv("ARXIV_LIVE") == "" {
		t.Skip("set ARXIV_LIVE=1")
	}
	ids := []string{"2605.05261v1", "2605.05239v1", "2612.02594v1", "2612.02612v1", "2612.02613v1", "2612.02583v1"}
	papers, err := NewClient(nil, nil).FetchByIDs(context.Background(), ids)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range papers {
		t.Logf("%s  abstract=%d chars  %.60s", p.ID, len(p.Abstract), p.Title)
	}
	if len(papers) != len(ids) {
		t.Fatalf("got %d papers for %d ids", len(papers), len(ids))
	}
}
