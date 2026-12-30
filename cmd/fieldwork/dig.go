package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"fieldwork/config"
	"fieldwork/internal/arxiv"
	"fieldwork/internal/chunker"
	"fieldwork/internal/embedder"
	"fieldwork/internal/harvester"
	"fieldwork/internal/ingest"
	"fieldwork/internal/marker"
	"fieldwork/internal/parsed"
	"fieldwork/internal/qdrant"
	"fieldwork/internal/rss"
	"fieldwork/internal/store"

	"github.com/spf13/cobra"
)

func newDigCommand(cfg *config.Config) *cobra.Command {
	var (
		phase        string
		category     string
		arxivIDFlags []string
		doiFlags     []string
		query        string
		sortBy       string
		sortOrder    string
		since        string
		until        string
		limit        int
		force        bool
		dryRun       bool
		workers      int
	)

	cmd := &cobra.Command{
		Use:   "dig",
		Short: "Run the FIELDWORK ingestion pipeline",
		Long: `Run the FIELDWORK ingestion pipeline.

Phases:
  harvest  fetch papers, download PDFs, record status in Redis
  parse    send papers to the Marker service and save results to PARSED_DIR
  embed    chunk parsed papers, embed via OpenRouter, upsert into Qdrant
  full     harvest, then parse, then embed (embed is skipped if OPENROUTER_API_KEY is unset)

Selection (harvest phase; parse/embed are restricted to the same selection):
  (none)               latest papers from the configured arXiv RSS feeds
  --arxiv-id a,b,c     explicit arXiv IDs (versioned, unversioned, or legacy)
  --query "terms"      arXiv keyword search over title/abstract/full text
  --doi a,b            explicit DOIs (dry-run metadata/OA preview only)

Without a selector the pipeline processes the normal RSS backlog. With one, it
only ever touches the selected papers. --dry-run previews a selection with a
single metadata request and does no downloading, parsing or embedding.

Status flow: downloaded -> parsed -> done (failed = parse/chunk failure).

Without --force, each phase only takes papers in its input status, and a
harvest skips papers already parsed or embedded at the requested version, so a
repeated run costs nothing.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			arxivIDs := strings.Join(arxivIDFlags, ",")
			dois := strings.Join(doiFlags, ",")
			if category != "" && arxivIDs != "" {
				return fmt.Errorf("--category and --arxiv-id are mutually exclusive (targeted ingestion uses explicit IDs, not a category filter)")
			}
			if arxivIDs != "" && query != "" {
				return fmt.Errorf("--arxiv-id and --query are mutually exclusive selectors; pass one of them")
			}
			if dois != "" && (arxivIDs != "" || query != "") {
				return fmt.Errorf("--doi is mutually exclusive with --arxiv-id and --query")
			}
			if dois != "" && category != "" {
				return fmt.Errorf("--doi and --category are mutually exclusive")
			}
			if dois != "" && !dryRun {
				return fmt.Errorf("--doi requires --dry-run in this installment")
			}
			if query == "" {
				for name, value := range map[string]string{"--sort": sortBy, "--sort-order": sortOrder, "--since": since, "--until": until} {
					if value != "" {
						return fmt.Errorf("%s only applies to a --query search", name)
					}
				}
			}
			if dryRun && query == "" && arxivIDs == "" && dois == "" {
				return fmt.Errorf("--dry-run needs --query, --arxiv-id or --doi so there is a selection to preview")
			}

			switch phase {
			case "harvest", "parse", "embed", "full":
			default:
				return fmt.Errorf("unsupported phase %q (allowed: harvest, parse, embed, full)", phase)
			}

			ctx := cmd.Context()
			out := cmd.OutOrStdout()

			if dois != "" {
				return runDOIDryRun(ctx, out, dois, phase)
			}

			ids, err := splitIDs(arxivIDs)
			if err != nil {
				return err
			}
			from, to, err := parseSearchDates(since, until)
			if err != nil {
				return err
			}

			redisStore, err := store.NewRedisStore(cfg.RedisURL)
			if err != nil {
				return err
			}
			defer redisStore.Close()

			// Resolve the selector into papers before anything is written, so a
			// failed search or an unknown ID cannot leave a half-run behind.
			var selected []arxiv.Paper
			if query != "" || dryRun {
				selected, err = resolveSelection(ctx, ids, query, searchOptions{
					category: category, sortBy: sortBy, sortOrder: sortOrder,
					from: from, to: to, limit: limit,
				}, out)
				if err != nil {
					return err
				}
				if len(selected) == 0 {
					return fmt.Errorf("selection matched no papers; nothing to do")
				}
			}

			existing, err := canonicalKeyIndex(ctx, redisStore)
			if err != nil {
				return err
			}
			selected = reuseStoredKeys(selected, existing)

			target := idSet(ids)
			if len(selected) > 0 {
				target = selectionTarget(selected)
			}

			if dryRun {
				return runDryRun(ctx, out, cfg, redisStore, selected, phase, workers, existing)
			}

			stats := map[string]any{}
			defer func() { _ = redisStore.SetDigStats(context.Background(), stats) }()

			if phase == "harvest" || phase == "full" {
				switch {
				case len(selected) > 0:
					if err := runHarvestSelection(ctx, out, cfg, redisStore, selected, force, existing, stats); err != nil {
						return err
					}
				case len(ids) > 0:
					if err := runHarvestByIDs(ctx, out, cfg, redisStore, ids, force, existing, stats); err != nil {
						return err
					}
				default:
					if err := runHarvest(ctx, out, cfg, redisStore, category, limit, force, existing, stats); err != nil {
						return err
					}
				}
			}
			if phase == "parse" || phase == "full" {
				if err := runParse(ctx, out, cfg, redisStore, force, target, stats); err != nil {
					return err
				}
			}
			if phase == "embed" || phase == "full" {
				if phase == "full" && cfg.OpenRouterAPIKey == "" {
					fmt.Fprintln(out, "embed: skipped (OPENROUTER_API_KEY not set)")
					return nil
				}
				if workers <= 0 {
					workers = cfg.PipelineWorkers
				}
				if err := runEmbed(ctx, out, cfg, redisStore, force, workers, target, stats); err != nil {
					return err
				}
			}
			return nil
		},
	}

	cmd.Flags().StringVar(&phase, "phase", "full", "pipeline phase: harvest | parse | embed | full")
	cmd.Flags().StringVar(&category, "category", "", "override arXiv category filter (harvest; RSS feed override, or search filter with --query; ignored with --arxiv-id)")
	cmd.Flags().StringArrayVar(&arxivIDFlags, "arxiv-id", nil, "arXiv ID for targeted ingestion, comma-separated and/or repeated (e.g. 2401.12345,hep-th/0002034v2); mutually exclusive with --category and --query")
	cmd.Flags().StringArrayVar(&doiFlags, "doi", nil, "DOI for a dry-run metadata/OA preview, comma-separated and/or repeated; mutually exclusive with --arxiv-id, --query and --category; requires --dry-run")
	cmd.Flags().StringVar(&query, "query", "", "arXiv keyword search selector (all terms must match); mutually exclusive with --arxiv-id")
	cmd.Flags().StringVar(&sortBy, "sort", "", "search ordering: relevance (default) | submitted | updated")
	cmd.Flags().StringVar(&sortOrder, "sort-order", "", "search sort direction: ascending | descending (default descending)")
	cmd.Flags().StringVar(&since, "since", "", "search lower bound on submission date (YYYY-MM-DD)")
	cmd.Flags().StringVar(&until, "until", "", "search upper bound on submission date (YYYY-MM-DD)")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "preview a --query/--arxiv-id selection: no download, parse or embed")
	cmd.Flags().IntVar(&limit, "limit", cfg.ArxivPaperLimit, "maximum papers to harvest or select by search")
	cmd.Flags().BoolVar(&force, "force", false, "re-run papers already past this phase (harvest included)")
	cmd.Flags().IntVar(&workers, "workers", 0, "concurrent papers during embed (default PIPELINE_WORKERS)")

	return cmd
}

// ------------------------------------------------------------------ harvest

// harvestResultLine keeps the three harvest paths reporting the same fields.
func harvestResultLine(label string, r *harvester.Result) string {
	return fmt.Sprintf("%s: total=%d downloaded=%d skipped=%d completed=%d failed=%d",
		label, r.Total, r.Downloaded, r.Skipped, r.Completed, r.Failed)
}

func recordHarvestStats(stats map[string]any, r *harvester.Result) {
	stats["total"], stats["downloaded"] = r.Total, r.Downloaded
	stats["skipped"], stats["completed"] = r.Skipped, r.Completed
	addInt(stats, "failed", r.Failed)
}

func runHarvest(ctx context.Context, out io.Writer, cfg *config.Config, s *store.RedisStore, category string, limit int, force bool, existing map[string]string, stats map[string]any) error {
	categories := cfg.ArxivCategories
	if category != "" {
		categories = []string{category}
	}
	h := harvester.New(rss.NewClient(nil), s, cfg.PDFCacheDir, time.Duration(cfg.ArxivRateLimitSeconds)*time.Second)
	h.Force = force
	h.ExistingKeys = existing
	r, err := h.Harvest(ctx, categories, limit)
	if err != nil {
		return err
	}
	fmt.Fprintln(out, harvestResultLine("harvest complete", r))
	recordHarvestStats(stats, r)
	return nil
}

// runHarvestSelection downloads PDFs for an already-resolved selection (a
// keyword search). No discovery request is made here.
func runHarvestSelection(ctx context.Context, out io.Writer, cfg *config.Config, s *store.RedisStore, papers []arxiv.Paper, force bool, existing map[string]string, stats map[string]any) error {
	h := harvester.New(arxiv.NewClient(nil, nil), s, cfg.PDFCacheDir, time.Duration(cfg.ArxivRateLimitSeconds)*time.Second)
	h.Force = force
	h.ExistingKeys = existing
	r, err := h.HarvestSelection(ctx, papers)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "%s\n", harvestResultLine(fmt.Sprintf("harvest (query selection=%d)", len(papers)), r))
	recordHarvestStats(stats, r)
	return nil
}

// runHarvestByIDs performs targeted ingestion: fetch exactly the requested
// arXiv IDs (via the arXiv API) and download their PDFs, leaving RSS/category
// feeds untouched. This is the only harvest path that runs when --arxiv-id is
// supplied, so the downstream parse/embed phases only ever see these papers.
func runHarvestByIDs(ctx context.Context, out io.Writer, cfg *config.Config, s *store.RedisStore, ids []string, force bool, existing map[string]string, stats map[string]any) error {
	h := harvester.New(arxiv.NewClient(nil, nil), s, cfg.PDFCacheDir, time.Duration(cfg.ArxivRateLimitSeconds)*time.Second)
	h.Force = force
	h.ExistingKeys = existing
	r, err := h.HarvestByIDs(ctx, ids)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "%s\n", harvestResultLine(fmt.Sprintf("harvest (targeted ids=%d)", len(ids)), r))
	recordHarvestStats(stats, r)
	return nil
}

// -------------------------------------------------------------------- parse

func runParse(ctx context.Context, out io.Writer, cfg *config.Config, s *store.RedisStore, force bool, target map[string]bool, stats map[string]any) error {
	statuses := []string{"downloaded"}
	if force {
		statuses = append(statuses, "parsed", "failed")
	}
	ids, err := idsWithStatus(ctx, s, statuses...)
	if err != nil {
		return err
	}
	ids = filterIDs(ids, target)
	if len(ids) == 0 {
		fmt.Fprintln(out, "parse: nothing to do (no papers with status downloaded; --force re-parses)")
		return nil
	}
	fmt.Fprintf(out, "parse: %d paper(s) queued (force=%t, marker=%s)\n", len(ids), force, cfg.MarkerServiceURL)

	client := marker.NewClient(cfg.MarkerServiceURL, time.Duration(cfg.MarkerServiceTimeoutSeconds)*time.Second)
	// Marker may run in a container that sees the PDF cache at a different
	// path (MARKER_PDF_ROOT); the host still checks PDFCacheDir.
	markerRoot := cfg.PDFCacheDir
	if cfg.MarkerPDFRoot != "" {
		markerRoot = cfg.MarkerPDFRoot
	}

	ok, failed := 0, 0
	for i, id := range ids {
		prefix := fmt.Sprintf("  [%d/%d] %s", i+1, len(ids), id)
		fail := func(reason string) {
			failed++
			setFailed(ctx, s, id, "parse_error", reason)
			fmt.Fprintf(out, "%s  FAILED  %s\n", prefix, reason)
		}

		if _, err := os.Stat(filepath.Join(cfg.PDFCacheDir, arxiv.FileName(id)+".pdf")); err != nil {
			fail("pdf missing from " + cfg.PDFCacheDir)
			continue
		}
		started := time.Now()
		result, err := client.Parse(ctx, filepath.ToSlash(filepath.Join(markerRoot, arxiv.FileName(id)+".pdf")))
		if err != nil {
			fail(err.Error())
			continue
		}
		path, err := parsed.Save(cfg.ParsedDir, id, result)
		if err != nil {
			fail("save parse result: " + err.Error())
			continue
		}
		_ = s.SetMetaFields(ctx, id, map[string]any{
			"parsed_path":  path,
			"parsed_at":    time.Now().UTC().Format(time.RFC3339),
			"parse_chars":  len(result.Markdown),
			"parse_charts": len(result.Charts),
			"parse_pages":  result.PageCount,
			"parse_error":  "",
		})
		if err := s.SetStatus(ctx, id, "parsed"); err != nil {
			fail("set status: " + err.Error())
			continue
		}
		ok++
		fmt.Fprintf(out, "%s  ok  %d chars, %d sections, %d charts, %d latex  (%s)\n",
			prefix, len(result.Markdown), len(result.Sections), len(result.Charts), len(result.LatexBlocks),
			time.Since(started).Round(time.Second))
	}
	stats["parsed"] = ok
	addInt(stats, "failed", failed)
	fmt.Fprintf(out, "parse complete: parsed=%d failed=%d (results in %s)\n", ok, failed, cfg.ParsedDir)
	return nil
}

// -------------------------------------------------------------------- embed

func runEmbed(ctx context.Context, out io.Writer, cfg *config.Config, s *store.RedisStore, force bool, workers int, target map[string]bool, stats map[string]any) error {
	if cfg.OpenRouterAPIKey == "" {
		return fmt.Errorf("embed needs OPENROUTER_API_KEY (get one at https://openrouter.ai/keys)")
	}
	statuses := []string{"parsed"}
	if force {
		statuses = append(statuses, "done")
	}
	ids, err := idsWithStatus(ctx, s, statuses...)
	if err != nil {
		return err
	}
	ids = filterIDs(ids, target)
	if len(ids) == 0 {
		fmt.Fprintln(out, "embed: nothing to do (no papers with status parsed; --force re-embeds done papers)")
		return nil
	}

	if n, err := backfillAbstracts(ctx, s, arxiv.NewClient(nil, nil), ids); err != nil {
		fmt.Fprintf(out, "embed: abstract backfill from arXiv failed (continuing): %v\n", err)
	} else if n > 0 {
		fmt.Fprintf(out, "embed: backfilled %d missing abstract(s) from the arXiv API\n", n)
	}

	qc := qdrant.New(cfg.QdrantURL, cfg.QdrantAPIKey, cfg.QdrantCollection)
	created, err := qc.EnsureCollection(ctx, cfg.EmbeddingDimensions)
	if err != nil {
		return err
	}
	if created {
		fmt.Fprintf(out, "embed: created Qdrant collection %q (text/abstract/chart, %d dims, cosine)\n", cfg.QdrantCollection, cfg.EmbeddingDimensions)
	}
	before, _ := qc.Count(ctx, "")
	fmt.Fprintf(out, "embed: writing to %s collection %q (%d points before this run)\n", cfg.QdrantURL, cfg.QdrantCollection, before)

	emb := embedder.New(cfg.OpenRouterBaseURL, cfg.OpenRouterAPIKey, cfg.EmbeddingModel, cfg.EmbeddingDimensions, cfg.EmbedBatchSize)
	chunkOpts := chunker.DefaultOptions()
	chunkOpts.MaxTokens, chunkOpts.OverlapTokens = cfg.ChunkTokens, cfg.ChunkOverlapTokens
	ing := &ingest.Ingester{
		Embedder: emb,
		Store:    qc,
		Model:    cfg.EmbeddingModel,
		Opts:     ingest.Options{Chunk: chunkOpts, MaxCharts: cfg.MaxChartsPerPaper, MinChartB64: 2000},
	}

	if workers > len(ids) {
		workers = len(ids)
	}
	fmt.Fprintf(out, "embed: %d paper(s) queued (force=%t, model=%s, workers=%d, collection=%s)\n",
		len(ids), force, cfg.EmbeddingModel, workers, cfg.QdrantCollection)

	var (
		mu                sync.Mutex
		done, failed, pts int
		jobs              = make(chan string)
		wg                sync.WaitGroup
		started           = time.Now()
	)
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for id := range jobs {
				line, n, err := embedOne(ctx, cfg, s, ing, id)
				mu.Lock()
				prefix := fmt.Sprintf("  [%d/%d] %s", done+failed+1, len(ids), id)
				if err != nil {
					failed++
					fmt.Fprintf(out, "%s  FAILED  %v\n", prefix, err)
				} else {
					done++
					pts += n
					fmt.Fprintf(out, "%s  ok  %s\n", prefix, line)
				}
				mu.Unlock()
			}
		}()
	}
feed:
	for _, id := range ids {
		select {
		case jobs <- id:
		case <-ctx.Done():
			break feed
		}
	}
	close(jobs)
	wg.Wait()

	reqs, tokens, cost := emb.Usage.Snapshot()
	after, _ := qc.Count(context.Background(), "")
	fmt.Fprintf(out, "embed: %s collection %q now holds %d points\n", cfg.QdrantURL, cfg.QdrantCollection, after)
	stats["embedded"], stats["done"] = done, done
	addInt(stats, "failed", failed)
	fmt.Fprintf(out, "embed complete: done=%d failed=%d points=%d  |  %d requests, %d tokens, $%.4f  (%s)\n",
		done, failed, pts, reqs, tokens, cost, time.Since(started).Round(time.Second))
	return ctx.Err()
}

// embedOne ingests one paper and records the outcome in Redis. On failure the
// status stays "parsed" so the next run retries it; the reason goes to
// meta embed_error.
func embedOne(ctx context.Context, cfg *config.Config, s *store.RedisStore, ing *ingest.Ingester, id string) (string, int, error) {
	fail := func(err error) (string, int, error) {
		_ = s.SetMetaFields(ctx, id, map[string]any{"embed_error": truncate(err.Error(), 500)})
		return "", 0, err
	}

	path, _ := s.GetMetaField(ctx, id, "parsed_path")
	dir := cfg.ParsedDir
	if path != "" {
		dir = filepath.Dir(path)
	}
	doc, err := parsed.Load(dir, id)
	if err != nil {
		return fail(fmt.Errorf("load parse result: %w (re-run --phase parse --force)", err))
	}
	meta, err := s.GetMeta(ctx, id)
	if err != nil {
		return fail(fmt.Errorf("read meta: %w", err))
	}

	res, err := ing.Paper(ctx, meta, doc)
	if err != nil {
		var ce *ingest.ChunkError
		if errors.As(err, &ce) {
			// deterministic: retrying won't help, so fail like a bad parse
			setFailed(ctx, s, id, "chunk_error", ce.Reason)
			return "", 0, err
		}
		return fail(err)
	}

	_ = s.SetMetaFields(ctx, id, map[string]any{
		"embedded_at":          time.Now().UTC().Format(time.RFC3339),
		"embedding_model":      cfg.EmbeddingModel,
		"points_text":          res.TextPoints,
		"points_abstract":      res.AbstractPoints,
		"points_chart":         res.ChartPoints,
		"embed_error":          "",
		"chunk_error":          "",
		"front_matter_dropped": res.Chunking.FrontMatterDropped,
		"front_matter_chars":   res.Chunking.FrontMatterChars,
		"front_matter_note":    res.Chunking.FrontMatterNote,
		"metadata_paragraphs":  res.Chunking.MetadataParagraphs,
		"metadata_chunks":      res.Chunking.MetadataChunks,
		"abstract_copy_chars":  res.AbstractCopyChars,
	})
	if err := s.SetStatus(ctx, id, "done"); err != nil {
		return fail(fmt.Errorf("set status: %w", err))
	}
	line := fmt.Sprintf("%d text, %d abstract, %d charts", res.TextPoints, res.AbstractPoints, res.ChartPoints)
	if res.ChartsSkipped > 0 {
		line += fmt.Sprintf(" (%d small/extra images skipped)", res.ChartsSkipped)
	}
	var removed []string
	if res.Chunking.FrontMatterDropped {
		removed = append(removed, fmt.Sprintf("front matter %d chars", res.Chunking.FrontMatterChars))
	}
	if res.AbstractCopyChars > 0 {
		removed = append(removed, fmt.Sprintf("abstract copy %d chars", res.AbstractCopyChars))
	}
	if n := res.Chunking.MetadataParagraphs + res.Chunking.MetadataChunks; n > 0 {
		removed = append(removed, fmt.Sprintf("%d metadata block(s)", n))
	}
	if len(removed) > 0 {
		line += "  [removed: " + strings.Join(removed, ", ") + "]"
	}
	if res.Chunking.FrontMatterNote != "" {
		line += "  [NOTE " + res.Chunking.FrontMatterNote + "]"
	}
	return line + fmt.Sprintf("  (%s)", res.Duration.Round(100*time.Millisecond)), res.Total(), nil
}

// abstractFetcher is satisfied by *arxiv.Client.
type abstractFetcher interface {
	FetchByIDs(ctx context.Context, ids []string) ([]arxiv.Paper, error)
}

// backfillAbstracts fetches abstracts from the arXiv API for papers whose
// Redis meta has none (e.g. harvested before abstracts were stored), in one
// batched request. Returns how many were filled.
func backfillAbstracts(ctx context.Context, s *store.RedisStore, f abstractFetcher, ids []string) (int, error) {
	var missing []string
	for _, id := range ids {
		if v, _ := s.GetMetaField(ctx, id, "abstract"); strings.TrimSpace(v) == "" {
			missing = append(missing, id)
		}
	}
	if len(missing) == 0 {
		return 0, nil
	}
	papers, err := f.FetchByIDs(ctx, missing)
	if err != nil {
		return 0, err
	}
	byID := map[string]arxiv.Paper{}
	for _, p := range papers {
		byID[p.ID] = p
		byID[stripVersion(p.ID)] = p
	}
	filled := 0
	for _, id := range missing {
		p, ok := byID[id]
		if !ok {
			p, ok = byID[stripVersion(id)]
		}
		if !ok || strings.TrimSpace(p.Abstract) == "" {
			continue
		}
		fields := map[string]any{"abstract": p.Abstract}
		if t, _ := s.GetMetaField(ctx, id, "title"); strings.TrimSpace(t) == "" && p.Title != "" {
			fields["title"] = p.Title
		}
		if err := s.SetMetaFields(ctx, id, fields); err == nil {
			filled++
		}
	}
	return filled, nil
}

func stripVersion(id string) string {
	if i := strings.LastIndex(id, "v"); i > 0 && i < len(id)-1 && strings.Trim(id[i+1:], "0123456789") == "" {
		return id[:i]
	}
	return id
}

// ------------------------------------------------------------------ helpers

// splitIDs parses a comma-separated --arxiv-id value into cleaned, ordered
// IDs. Returns an error if any element is empty or whitespace-only.
func splitIDs(raw string) ([]string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, nil
	}
	parts := strings.Split(trimmed, ",")
	ids := make([]string, 0, len(parts))
	for _, p := range parts {
		id := strings.TrimSpace(p)
		if id == "" {
			return nil, fmt.Errorf("--arxiv-id contains an empty element: %q", raw)
		}
		ids = append(ids, id)
	}
	return ids, nil
}

// idSet builds a presence map for a set of IDs (nil when there is no target).
func idSet(ids []string) map[string]bool {
	if len(ids) == 0 {
		return nil
	}
	// Normalise to lowercase so a later parse/embed --arxiv-id run matches
	// regardless of the casing used at harvest time (canonicalID in the
	// harvester is also case-insensitive). Version suffixes are intentionally
	// NOT stripped here: both sides carry the same stored spelling.
	m := make(map[string]bool, len(ids))
	for _, id := range ids {
		m[strings.ToLower(strings.TrimSpace(id))] = true
	}
	return m
}

// filterIDs restricts ids to the target set (nil target = no restriction) so
// that targeted ingestion never reaches the broader queued corpus. The exact
// spelling is tried first, then the version-stripped spelling, so a paper
// stored under a different version suffix is still recognised.
func filterIDs(ids []string, target map[string]bool) []string {
	if target == nil {
		return ids
	}
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		lower := strings.ToLower(strings.TrimSpace(id))
		if target[lower] || target[stripVersion(lower)] {
			out = append(out, id)
		}
	}
	return out
}

func idsWithStatus(ctx context.Context, s *store.RedisStore, statuses ...string) ([]string, error) {
	seen := map[string]bool{}
	var ids []string
	for _, st := range statuses {
		list, err := s.ListByStatus(ctx, st)
		if err != nil {
			return nil, fmt.Errorf("list %s papers from redis: %w", st, err)
		}
		for _, id := range list {
			id = strings.TrimSpace(id)
			if id != "" && !seen[id] {
				seen[id] = true
				ids = append(ids, id)
			}
		}
	}
	sort.Strings(ids)
	return ids, nil
}

func setFailed(ctx context.Context, s *store.RedisStore, id, field, reason string) {
	_ = s.SetStatus(ctx, id, "failed")
	_ = s.SetMetaFields(ctx, id, map[string]any{field: truncate(reason, 500)})
}

func addInt(m map[string]any, key string, n int) {
	cur, _ := m[key].(int)
	m[key] = cur + n
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}
