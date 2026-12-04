package main

import (
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	"fieldwork/config"
	"fieldwork/internal/arxiv"
	"fieldwork/internal/store"
)

// searchOptions carries the flags that only apply to a keyword search.
type searchOptions struct {
	category  string
	sortBy    string
	sortOrder string
	from      time.Time
	to        time.Time
	limit     int
}

// resolveSelection turns the CLI selector into concrete papers, using a single
// metadata request. No PDF is fetched and nothing is written to Redis.
func resolveSelection(ctx context.Context, ids []string, query string, opts searchOptions, out io.Writer) ([]arxiv.Paper, error) {
	if query == "" {
		return resolveIDSelection(ctx, ids, out)
	}
	if opts.limit <= 0 {
		return nil, fmt.Errorf("--limit must be greater than zero for a search")
	}

	var categories []string
	if strings.TrimSpace(opts.category) != "" {
		categories = []string{strings.TrimSpace(opts.category)}
	}

	client := arxiv.NewClient(nil, nil)
	res, err := client.Search(ctx, arxiv.SearchOptions{
		Query:      query,
		Limit:      opts.limit,
		Categories: categories,
		From:       opts.from,
		To:         opts.to,
		SortBy:     opts.sortBy,
		SortOrder:  opts.sortOrder,
	})
	if err != nil {
		return nil, fmt.Errorf("search arXiv: %w", err)
	}

	sortLabel := strings.TrimSpace(opts.sortBy)
	if sortLabel == "" {
		sortLabel = "relevance"
	}
	total := "unknown"
	if res.Total > 0 {
		total = fmt.Sprintf("%d", res.Total)
	}
	fmt.Fprintf(out, "search %q: selected %d of %s match(es) (limit=%d, sort=%s)\n",
		query, len(res.Papers), total, opts.limit, sortLabel)
	return res.Papers, nil
}

// resolveIDSelection looks up explicit arXiv IDs and keeps the requested
// spelling as the paper's key so parse/embed look in the place harvest wrote,
// while remembering the version arXiv actually resolved.
func resolveIDSelection(ctx context.Context, ids []string, out io.Writer) ([]arxiv.Paper, error) {
	requested := uniqueIDs(ids)
	if len(requested) == 0 {
		return nil, fmt.Errorf("no arXiv IDs provided")
	}

	client := arxiv.NewClient(nil, nil)
	papers, err := client.FetchByIDs(ctx, requested)
	if err != nil {
		return nil, fmt.Errorf("resolve arXiv IDs: %w", err)
	}

	resolved := make(map[string]arxiv.Paper, len(papers))
	for _, p := range papers {
		resolved[canonicalID(p.ID)] = p
	}

	selected := make([]arxiv.Paper, 0, len(requested))
	var missing []string
	for _, id := range requested {
		p, ok := resolved[canonicalID(id)]
		if !ok {
			missing = append(missing, id)
			continue
		}
		p.ResolvedID = p.ID
		p.ID = id
		selected = append(selected, p)
	}

	if len(missing) > 0 {
		fmt.Fprintf(out, "warning: arXiv returned no record for %d ID(s): %s\n", len(missing), strings.Join(missing, ", "))
	}
	fmt.Fprintf(out, "resolved %d of %d requested ID(s)\n", len(selected), len(requested))
	return selected, nil
}

// canonicalKeyIndex maps a version-stripped ID to the Redis key that holds it,
// so a paper is never duplicated under a second spelling. Completed papers win
// over less advanced ones when both spellings exist.
func canonicalKeyIndex(ctx context.Context, s *store.RedisStore) (map[string]string, error) {
	index := map[string]string{}
	for _, status := range []string{"done", "parsed", "downloaded", "failed"} {
		ids, err := s.ListByStatus(ctx, status)
		if err != nil {
			return nil, fmt.Errorf("index %s papers from redis: %w", status, err)
		}
		for _, id := range ids {
			key := canonicalID(id)
			if key == "" {
				continue
			}
			if _, seen := index[key]; !seen {
				index[key] = id
			}
		}
	}
	return index, nil
}

// reuseStoredKeys rewrites each selected paper's ID to the key it already has
// in Redis, so a version upgrade upgrades the existing record instead of
// creating a second one for the same paper.
func reuseStoredKeys(papers []arxiv.Paper, existing map[string]string) []arxiv.Paper {
	if len(existing) == 0 {
		return papers
	}
	out := make([]arxiv.Paper, 0, len(papers))
	seen := make(map[string]bool, len(papers))
	for _, p := range papers {
		if key, ok := existing[canonicalID(p.ID)]; ok && key != p.ID {
			if p.ResolvedID == "" || p.ResolvedID == p.ID {
				p.ResolvedID = p.ID
			}
			p.ID = key
		}
		lower := strings.ToLower(strings.TrimSpace(p.ID))
		if lower == "" || seen[lower] {
			continue
		}
		seen[lower] = true
		out = append(out, p)
	}
	return out
}

// selectionTarget builds the ID set used to restrict parse/embed to the
// selection. Both the exact and version-stripped spellings are included so a
// paper stored under a different version suffix is still matched.
func selectionTarget(papers []arxiv.Paper) map[string]bool {
	target := make(map[string]bool, len(papers)*2)
	for _, p := range papers {
		for _, id := range []string{p.ID, p.ResolvedID} {
			id = strings.ToLower(strings.TrimSpace(id))
			if id == "" {
				continue
			}
			target[id] = true
			target[stripVersion(id)] = true
		}
	}
	return target
}

// runDryRun previews a selection: what is already complete, what work each
// phase would do, and a bounded estimate of the embedding workload. It makes no
// paid API call and writes nothing.
func runDryRun(ctx context.Context, out io.Writer, cfg *config.Config, s *store.RedisStore, papers []arxiv.Paper, phase string, workers int, existing map[string]string) error {
	if workers <= 0 {
		workers = cfg.PipelineWorkers
	}
	fmt.Fprintf(out, "dry run: %d selected paper(s), phase=%s (no download, parse or embed)\n", len(papers), phase)

	var (
		complete, toEmbed, previouslyFailed int
		textInputs, abstractInputs          int
		parsedKnown                         int
	)
	chunkTokens := cfg.ChunkTokens
	if chunkTokens <= 0 {
		chunkTokens = 512
	}

	for i, p := range papers {
		key := p.ID
		if stored, ok := existing[canonicalID(key)]; ok {
			key = stored
		}
		status, err := s.GetStatus(ctx, key)
		if err != nil {
			return fmt.Errorf("read status for %s: %w", key, err)
		}
		// Same completion rule the harvester and the published catalogue use:
		// a recorded successful embed counts even if the status key was lost.
		if status != "done" {
			if embeddedAt, _ := s.GetMetaField(ctx, key, "embedded_at"); embeddedAt != "" {
				if embedErr, _ := s.GetMetaField(ctx, key, "embed_error"); embedErr == "" {
					status = "done"
				}
			}
		}
		switch status {
		case "done":
			complete++
		case "failed":
			previouslyFailed++
			toEmbed++
			abstractInputs++
		case "parsed":
			toEmbed++
			abstractInputs++
			if chars := metaInt(ctx, s, key, "parse_chars"); chars > 0 {
				parsedKnown++
				textInputs += estimateChunks(chars, chunkTokens)
			}
		default:
			toEmbed++
			abstractInputs++
		}
		fmt.Fprintf(out, "  [%d/%d] %-32s %-10s %s\n", i+1, len(papers), key, statusLabel(status), truncate(p.Title, 72))
	}

	fmt.Fprintf(out, "planned: %d to embed, %d already complete (skipped), %d previously failed\n", toEmbed, complete, previouslyFailed)
	if phase == "harvest" {
		fmt.Fprintln(out, "embedding: none (phase=harvest)")
		return nil
	}
	batch := cfg.EmbedBatchSize
	if batch <= 0 {
		batch = 16
	}
	charts := toEmbed * cfg.MaxChartsPerPaper
	inputs := textInputs + abstractInputs + charts
	fmt.Fprintf(out, "estimated embedding workload: ~%d text chunk(s) (from %d parsed paper(s)), %d abstract point(s), up to %d chart point(s)\n",
		textInputs, parsedKnown, abstractInputs, charts)
	fmt.Fprintf(out, "estimated embedding requests: ~%d (batch=%d, workers=%d); text/chart counts settle once parsing is done\n",
		ceilDiv(inputs, batch), batch, workers)
	return nil
}

func statusLabel(status string) string {
	if status == "" {
		return "new"
	}
	return status
}

func estimateChunks(parseChars, chunkTokens int) int {
	if parseChars <= 0 {
		return 0
	}
	// A conservative proxy: ~4 characters per token, and at least one chunk.
	tokens := parseChars / 4
	if tokens < 1 {
		tokens = 1
	}
	return ceilDiv(tokens, chunkTokens)
}

func ceilDiv(a, b int) int {
	if b <= 0 || a <= 0 {
		return 0
	}
	return (a + b - 1) / b
}

func metaInt(ctx context.Context, s *store.RedisStore, id, field string) int {
	raw, _ := s.GetMetaField(ctx, id, field)
	n := 0
	for _, r := range strings.TrimSpace(raw) {
		if r < '0' || r > '9' {
			return 0
		}
		n = n*10 + int(r-'0')
	}
	return n
}

// parseSearchDates reads the optional YYYY-MM-DD bounds of a search.
func parseSearchDates(since, until string) (time.Time, time.Time, error) {
	parse := func(name, value string) (time.Time, error) {
		value = strings.TrimSpace(value)
		if value == "" {
			return time.Time{}, nil
		}
		t, err := time.Parse("2006-01-02", value)
		if err != nil {
			return time.Time{}, fmt.Errorf("%s must be a date in YYYY-MM-DD form, got %q", name, value)
		}
		return t, nil
	}
	from, err := parse("--since", since)
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	to, err := parse("--until", until)
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	if !from.IsZero() && !to.IsZero() && to.Before(from) {
		return time.Time{}, time.Time{}, fmt.Errorf("--until (%s) is before --since (%s)", until, since)
	}
	return from, to, nil
}

// canonicalID lowercases an arXiv ID and strips its version suffix so the same
// paper matches regardless of spelling.
func canonicalID(id string) string {
	return strings.ToLower(stripVersion(strings.ToLower(strings.TrimSpace(id))))
}

// uniqueIDs trims, drops empties, and removes canonical duplicates (first
// occurrence wins) from an ID list.
func uniqueIDs(ids []string) []string {
	seen := make(map[string]bool, len(ids))
	out := make([]string, 0, len(ids))
	for _, raw := range ids {
		id := strings.TrimSpace(raw)
		if id == "" {
			continue
		}
		key := canonicalID(id)
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, id)
	}
	return out
}
