package arxiv

import (
	"context"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	// maxSearchPageSize bounds a single request; arXiv rejects oversized
	// page sizes and throttles aggressive callers.
	maxSearchPageSize = 100
	// maxSearchResults bounds how deep pagination may walk for one search.
	maxSearchResults = 2000
)

// SearchOptions describes a keyword search. Query is required; every other
// field is an optional refinement. Terms are ANDed: a paper must match all of
// them, which is what a reader means by "physical reservoir computing".
type SearchOptions struct {
	Query      string
	Limit      int
	Start      int
	Categories []string
	From       time.Time
	To         time.Time
	SortBy     string
	SortOrder  string
}

// SearchResult carries the matched papers plus what was asked of arXiv, so
// callers can log the exact selector that produced the selection.
type SearchResult struct {
	Papers []Paper
	Total  int
	Query  string
}

var categoryPattern = regexp.MustCompile(`^[A-Za-z0-9*][A-Za-z0-9.\-]*$`)

// Search runs a keyword search over arXiv's title/abstract/full-text index,
// paginating in bounded pages and deduplicating across pages. It never fetches
// more than Limit papers and never more than maxSearchResults.
func (c *Client) Search(ctx context.Context, opts SearchOptions) (*SearchResult, error) {
	searchQuery, sortBy, sortOrder, err := buildSearch(opts)
	if err != nil {
		return nil, err
	}

	remaining := opts.Limit
	start := opts.Start
	result := &SearchResult{Query: searchQuery}
	seen := make(map[string]bool, opts.Limit)

	for remaining > 0 {
		page := remaining
		if page > maxSearchPageSize {
			page = maxSearchPageSize
		}

		params := url.Values{}
		params.Set("search_query", searchQuery)
		params.Set("start", strconv.Itoa(start))
		params.Set("max_results", strconv.Itoa(page))
		params.Set("sortBy", sortBy)
		params.Set("sortOrder", sortOrder)

		papers, total, err := c.queryWithTotal(ctx, params)
		if err != nil {
			return result, err
		}
		if total > 0 {
			result.Total = total
		}

		fresh := 0
		for _, p := range papers {
			key := strings.ToLower(strings.TrimSpace(p.ID))
			if key == "" || seen[key] {
				continue
			}
			seen[key] = true
			result.Papers = append(result.Papers, p)
			fresh++
		}

		// A short page means arXiv has nothing left to give.
		if len(papers) < page {
			break
		}
		start += len(papers)
		remaining -= fresh
		if remaining <= 0 {
			break
		}
		if result.Total > 0 && start >= result.Total {
			break
		}
	}

	return result, nil
}

// buildSearch converts SearchOptions into the search_query and sort parameters
// arXiv expects, rejecting input that cannot be expressed safely.
func buildSearch(opts SearchOptions) (string, string, string, error) {
	if opts.Limit <= 0 {
		return "", "", "", fmt.Errorf("search limit must be greater than zero")
	}
	if opts.Limit > maxSearchResults {
		return "", "", "", fmt.Errorf("search limit %d exceeds the maximum of %d", opts.Limit, maxSearchResults)
	}
	if opts.Start < 0 {
		return "", "", "", fmt.Errorf("search start must not be negative")
	}
	if opts.Start+opts.Limit > maxSearchResults {
		return "", "", "", fmt.Errorf("search window %d+%d exceeds the maximum of %d", opts.Start, opts.Limit, maxSearchResults)
	}
	if !opts.From.IsZero() && !opts.To.IsZero() && opts.To.Before(opts.From) {
		return "", "", "", fmt.Errorf("search date range is inverted: from %s is after to %s",
			opts.From.Format("2006-01-02"), opts.To.Format("2006-01-02"))
	}

	clauses := make([]string, 0, len(strings.Fields(opts.Query))+len(opts.Categories)+1)
	for _, term := range strings.Fields(opts.Query) {
		clean := sanitizeSearchTerm(term)
		if clean == "" {
			continue
		}
		clauses = append(clauses, `all:"`+clean+`"`)
	}
	if len(clauses) == 0 {
		return "", "", "", fmt.Errorf("search query %q has no searchable terms", opts.Query)
	}

	for _, raw := range opts.Categories {
		category := strings.TrimSpace(raw)
		if category == "" {
			return "", "", "", fmt.Errorf("search category cannot be empty")
		}
		if !categoryPattern.MatchString(category) {
			return "", "", "", fmt.Errorf("invalid arXiv category %q", raw)
		}
		clauses = append(clauses, "cat:"+category)
	}

	if !opts.From.IsZero() || !opts.To.IsZero() {
		from := "000000000000"
		if !opts.From.IsZero() {
			from = opts.From.UTC().Format("20060102") + "0000"
		}
		to := "999912312359"
		if !opts.To.IsZero() {
			to = opts.To.UTC().Format("20060102") + "2359"
		}
		clauses = append(clauses, "submittedDate:["+from+" TO "+to+"]")
	}

	sortBy, sortOrder, err := normalizeSort(opts.SortBy, opts.SortOrder)
	if err != nil {
		return "", "", "", err
	}

	return strings.Join(clauses, " AND "), sortBy, sortOrder, nil
}

// sanitizeSearchTerm makes a single token safe to place inside an arXiv
// quoted phrase: a literal double quote or backslash would terminate or escape
// the phrase and change the query's meaning, so both are dropped.
func sanitizeSearchTerm(term string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(term) {
		switch {
		case r == '"' || r == '\\':
			continue
		case r < 0x20:
			continue
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func normalizeSort(sortBy, sortOrder string) (string, string, error) {
	order := strings.ToLower(strings.TrimSpace(sortOrder))
	switch strings.ToLower(strings.TrimSpace(sortBy)) {
	case "", "relevance":
		if order != "" && order != "descending" {
			return "", "", fmt.Errorf("sort order %q is not supported for relevance sorting", sortOrder)
		}
		return "relevance", "descending", nil
	case "submitted", "submitteddate":
		if order == "" {
			order = "descending"
		}
		return "submittedDate", order, nil
	case "updated", "lastupdateddate":
		if order == "" {
			order = "descending"
		}
		return "lastUpdatedDate", order, nil
	default:
		return "", "", fmt.Errorf("unsupported sort %q (allowed: relevance, submitted, updated)", sortBy)
	}
}
