package arxiv

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// feedEntry renders one Atom entry for the fixture feeds.
func feedEntry(id string) string {
	return `<entry>
  <id>http://arxiv.org/abs/` + id + `</id>
  <title>Paper ` + id + `</title>
  <summary>Abstract for ` + id + `</summary>
  <published>2024-02-01T00:00:00Z</published>
  <author><name>Ada Lovelace</name></author>
  <category term="quant-ph" />
  <link title="pdf" href="https://arxiv.org/pdf/` + id + `.pdf" type="application/pdf" />
</entry>`
}

func feedWithTotal(total int, entries ...string) string {
	return `<feed xmlns="http://www.w3.org/2005/Atom" xmlns:opensearch="http://a9.com/-/spec/opensearch/1.1/">
<opensearch:totalResults>` + fmt.Sprint(total) + `</opensearch:totalResults>
` + strings.Join(entries, "\n") + `
</feed>`
}

func TestSearchBuildsEscapedQueryAndParsesTotal(t *testing.T) {
	t.Parallel()

	var got struct {
		searchQuery string
		sortBy      string
		sortOrder   string
		start       string
		maxResults  string
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		got.searchQuery = q.Get("search_query")
		got.sortBy = q.Get("sortBy")
		got.sortOrder = q.Get("sortOrder")
		got.start = q.Get("start")
		got.maxResults = q.Get("max_results")
		w.Header().Set("Content-Type", "application/atom+xml")
		_, _ = fmt.Fprint(w, feedWithTotal(137, feedEntry("2401.12345v1")))
	}))
	defer server.Close()

	client := NewClient(nil, server.Client())
	client.BaseURL = server.URL
	client.RequestInterval = time.Millisecond

	res, err := client.Search(context.Background(), SearchOptions{
		Query:  `physical "reservoir" computing`,
		Limit:  10,
		SortBy: "submitted",
	})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}

	// Every term is quoted, the literal quote is dropped rather than closing
	// the phrase, and terms are ANDed.
	want := `all:"physical" AND all:"reservoir" AND all:"computing"`
	if got.searchQuery != want {
		t.Fatalf("search_query = %q, want %q", got.searchQuery, want)
	}
	if got.sortBy != "submittedDate" || got.sortOrder != "descending" {
		t.Fatalf("sort = %s/%s", got.sortBy, got.sortOrder)
	}
	if got.start != "0" || got.maxResults != "10" {
		t.Fatalf("window = start %s / max %s", got.start, got.maxResults)
	}
	if res.Total != 137 {
		t.Fatalf("total = %d, want 137", res.Total)
	}
	if len(res.Papers) != 1 || res.Papers[0].ID != "2401.12345v1" {
		t.Fatalf("papers = %#v", res.Papers)
	}
}

func TestSearchAppliesCategoryAndDateFilters(t *testing.T) {
	t.Parallel()

	var gotQuery string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.Query().Get("search_query")
		_, _ = fmt.Fprint(w, feedWithTotal(1, feedEntry("2401.00001v1")))
	}))
	defer server.Close()

	client := NewClient(nil, server.Client())
	client.BaseURL = server.URL
	client.RequestInterval = time.Millisecond

	_, err := client.Search(context.Background(), SearchOptions{
		Query:      "adaptive memory",
		Limit:      1,
		Categories: []string{"cond-mat.dis-nn"},
		From:       time.Date(2019, 3, 1, 0, 0, 0, 0, time.UTC),
		To:         time.Date(2020, 4, 5, 0, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}

	want := `all:"adaptive" AND all:"memory" AND cat:cond-mat.dis-nn AND submittedDate:[201903010000 TO 202004052359]`
	if gotQuery != want {
		t.Fatalf("search_query = %q, want %q", gotQuery, want)
	}
}

func TestSearchPaginatesAndDeduplicates(t *testing.T) {
	t.Parallel()

	var starts, windows []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		start, window := q.Get("start"), q.Get("max_results")
		starts = append(starts, start)
		windows = append(windows, window)

		var entries []string
		switch start {
		case "0":
			// 100 entries, but the last repeats the first, so only 99 are new.
			for i := 1; i <= 100; i++ {
				id := fmt.Sprintf("2401.%05dv1", i)
				if i == 100 {
					id = "2401.00001v1"
				}
				entries = append(entries, feedEntry(id))
			}
		case "100":
			entries = append(entries, feedEntry("2401.00002v1"), feedEntry("2401.00101v1"))
		default:
			// Nothing left beyond the known result set.
		}
		_, _ = fmt.Fprint(w, feedWithTotal(101, entries...))
	}))
	defer server.Close()

	client := NewClient(nil, server.Client())
	client.BaseURL = server.URL
	client.RequestInterval = time.Millisecond

	res, err := client.Search(context.Background(), SearchOptions{Query: "quantum", Limit: 101})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}

	if len(starts) < 2 {
		t.Fatalf("expected pagination, got starts %v", starts)
	}
	if windows[0] != "100" {
		t.Fatalf("first page window = %s, want 100", windows[0])
	}
	if len(res.Papers) > 101 {
		t.Fatalf("returned %d papers, over the limit", len(res.Papers))
	}
	seen := map[string]bool{}
	for _, p := range res.Papers {
		if seen[p.ID] {
			t.Fatalf("duplicate paper in result: %s", p.ID)
		}
		seen[p.ID] = true
	}
}

func TestSearchRejectsMalformedInput(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		opts SearchOptions
	}{
		{"empty query", SearchOptions{Query: "   ", Limit: 5}},
		{"quotes only", SearchOptions{Query: `""""`, Limit: 5}},
		{"zero limit", SearchOptions{Query: "quantum", Limit: 0}},
		{"negative start", SearchOptions{Query: "quantum", Limit: 5, Start: -1}},
		{"over max limit", SearchOptions{Query: "quantum", Limit: maxSearchResults + 1}},
		{"inverted range", SearchOptions{Query: "quantum", Limit: 5,
			From: time.Date(2020, 1, 2, 0, 0, 0, 0, time.UTC),
			To:   time.Date(2019, 1, 2, 0, 0, 0, 0, time.UTC)}},
		{"bad category", SearchOptions{Query: "quantum", Limit: 5, Categories: []string{"quant-ph OR all:x"}}},
		{"bad sort", SearchOptions{Query: "quantum", Limit: 5, SortBy: "citations"}},
	}

	client := NewClient(nil, nil)
	for _, tc := range cases {
		if _, err := client.Search(context.Background(), tc.opts); err == nil {
			t.Fatalf("%s: expected an error, got nil", tc.name)
		}
	}
}
