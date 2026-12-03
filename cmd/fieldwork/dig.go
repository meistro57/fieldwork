package main

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"fieldwork/config"
	"fieldwork/internal/harvester"
	"fieldwork/internal/marker"
	"fieldwork/internal/parsed"
	"fieldwork/internal/rss"
	"fieldwork/internal/store"

	"github.com/spf13/cobra"
)

func newDigCommand(cfg *config.Config) *cobra.Command {
	var (
		phase    string
		category string
		limit    int
		force    bool
	)

	cmd := &cobra.Command{
		Use:   "dig",
		Short: "Run the FIELDWORK ingestion pipeline",
		Long: `Run the FIELDWORK ingestion pipeline.

Phases:
  harvest  fetch arXiv RSS, download PDFs, record status in Redis
  parse    send papers to the Marker service and save results to PARSED_DIR
  full     harvest, then parse

Without --force, parse only touches papers with status "downloaded".
With --force, parse also re-runs papers already "parsed" or "failed".`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if phase != "harvest" && phase != "parse" && phase != "full" {
				return fmt.Errorf("unsupported phase %q (allowed: harvest, parse, full)", phase)
			}
			out := cmd.OutOrStdout()
			ctx := cmd.Context()

			redisStore, err := store.NewRedisStore(cfg.RedisURL)
			if err != nil {
				return err
			}
			defer redisStore.Close()

			stats := map[string]any{"embedded": 0, "done": 0}
			failedTotal := 0

			if phase == "harvest" || phase == "full" {
				selectedCategories := cfg.ArxivCategories
				if category != "" {
					selectedCategories = []string{category}
				}

				h := harvester.New(
					rss.NewClient(nil),
					redisStore,
					cfg.PDFCacheDir,
					time.Duration(cfg.ArxivRateLimitSeconds)*time.Second,
				)
				harvestResult, err := h.Harvest(ctx, selectedCategories, limit)
				if err != nil {
					return err
				}
				fmt.Fprintf(out, "harvest complete: total=%d downloaded=%d skipped=%d failed=%d\n",
					harvestResult.Total, harvestResult.Downloaded, harvestResult.Skipped, harvestResult.Failed)

				stats["total"] = harvestResult.Total
				stats["downloaded"] = harvestResult.Downloaded
				failedTotal += harvestResult.Failed

				if phase == "harvest" {
					stats["failed"] = failedTotal
					_ = redisStore.SetDigStats(ctx, stats)
					return nil
				}
			}

			// ---- parse
			statuses := []string{"downloaded"}
			if force {
				statuses = append(statuses, "parsed", "failed")
			}
			var ids []string
			seen := map[string]bool{}
			for _, st := range statuses {
				list, err := redisStore.ListByStatus(ctx, st)
				if err != nil {
					return fmt.Errorf("list %s papers from redis: %w", st, err)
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

			if len(ids) == 0 {
				fmt.Fprintln(out, "parse: nothing to do (no papers with status downloaded; use --force to re-parse)")
				return nil
			}
			fmt.Fprintf(out, "parse: %d paper(s) queued (force=%t, marker=%s)\n", len(ids), force, cfg.MarkerServiceURL)

			markerClient := marker.NewClient(cfg.MarkerServiceURL, time.Duration(cfg.MarkerServiceTimeoutSeconds)*time.Second)

			// Marker may run in a container that sees the PDF cache at a
			// different path (MARKER_PDF_ROOT); the host still checks PDFCacheDir.
			markerRoot := cfg.PDFCacheDir
			if cfg.MarkerPDFRoot != "" {
				markerRoot = cfg.MarkerPDFRoot
			}

			parsedCount, parseFailed := 0, 0
			for i, id := range ids {
				prefix := fmt.Sprintf("  [%d/%d] %s", i+1, len(ids), id)

				if _, err := os.Stat(filepath.Join(cfg.PDFCacheDir, id+".pdf")); err != nil {
					parseFailed++
					markFailed(cmd, redisStore, id, "pdf missing from cache: "+err.Error())
					fmt.Fprintf(out, "%s  FAILED  pdf missing from %s\n", prefix, cfg.PDFCacheDir)
					continue
				}

				started := time.Now()
				result, err := markerClient.Parse(ctx, filepath.ToSlash(filepath.Join(markerRoot, id+".pdf")))
				if err != nil {
					parseFailed++
					markFailed(cmd, redisStore, id, err.Error())
					fmt.Fprintf(out, "%s  FAILED  %v\n", prefix, err)
					continue
				}

				path, err := parsed.Save(cfg.ParsedDir, id, result)
				if err != nil {
					parseFailed++
					markFailed(cmd, redisStore, id, "save parse result: "+err.Error())
					fmt.Fprintf(out, "%s  FAILED  %v\n", prefix, err)
					continue
				}

				_ = redisStore.SetMetaFields(ctx, id, map[string]any{
					"parsed_path":  path,
					"parsed_at":    time.Now().UTC().Format(time.RFC3339),
					"parse_chars":  len(result.Markdown),
					"parse_charts": len(result.Charts),
					"parse_pages":  result.PageCount,
					"parse_error":  "",
				})
				if err := redisStore.SetStatus(ctx, id, "parsed"); err != nil {
					parseFailed++
					fmt.Fprintf(out, "%s  FAILED  set status: %v\n", prefix, err)
					continue
				}
				parsedCount++
				fmt.Fprintf(out, "%s  ok  %d chars, %d sections, %d charts, %d latex  (%s)\n",
					prefix, len(result.Markdown), len(result.Sections), len(result.Charts), len(result.LatexBlocks),
					time.Since(started).Round(time.Second))
			}

			stats["parsed"] = parsedCount
			stats["failed"] = failedTotal + parseFailed
			_ = redisStore.SetDigStats(ctx, stats)

			fmt.Fprintf(out, "parse complete: parsed=%d failed=%d (results in %s)\n", parsedCount, parseFailed, cfg.ParsedDir)
			return nil
		},
	}

	cmd.Flags().StringVar(&phase, "phase", "full", "pipeline phase to run: harvest | parse | full")
	cmd.Flags().StringVar(&category, "category", "", "override arXiv category filter (harvest)")
	cmd.Flags().IntVar(&limit, "limit", cfg.ArxivPaperLimit, "maximum papers to harvest")
	cmd.Flags().BoolVar(&force, "force", false, "re-parse papers already parsed or failed")

	return cmd
}

func markFailed(cmd *cobra.Command, s *store.RedisStore, id, reason string) {
	ctx := cmd.Context()
	if len(reason) > 500 {
		reason = reason[:500]
	}
	_ = s.SetStatus(ctx, id, "failed")
	_ = s.SetMetaFields(ctx, id, map[string]any{"parse_error": reason})
}
