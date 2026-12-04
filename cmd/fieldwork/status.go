package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"fieldwork/config"
	"fieldwork/internal/qdrant"
	"fieldwork/internal/version"

	redis "github.com/redis/go-redis/v9"
	"github.com/spf13/cobra"
)

type healthResult struct {
	Name    string
	Status  string
	Details string
}

func newStatusCommand(cfg *config.Config) *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Show FIELDWORK environment and service health",
		RunE: func(cmd *cobra.Command, args []string) error {
			out := cmd.OutOrStdout()

			fmt.Fprintf(out, "FIELDWORK status (version %s)\n", version.Version)
			fmt.Fprintln(out, "")
			fmt.Fprintln(out, "Environment")
			fmt.Fprintf(out, "  ARXIV_CATEGORIES: %s\n", strings.Join(cfg.ArxivCategories, ","))
			fmt.Fprintf(out, "  ARXIV_PAPER_LIMIT: %d\n", cfg.ArxivPaperLimit)
			fmt.Fprintf(out, "  MARKER_SERVICE_URL: %s\n", cfg.MarkerServiceURL)
			fmt.Fprintf(out, "  QDRANT_URL: %s\n", cfg.QdrantURL)
			fmt.Fprintf(out, "  REDIS_URL: %s\n", cfg.RedisURL)
			fmt.Fprintf(out, "  PDF_CACHE_DIR: %s\n", cfg.PDFCacheDir)
			fmt.Fprintf(out, "  PARSED_DIR: %s\n", cfg.ParsedDir)
			fmt.Fprintf(out, "  MARKER_PDF_ROOT: %s\n", valueOrUnset(cfg.MarkerPDFRoot))
			fmt.Fprintf(out, "  OPENROUTER_API_KEY: %s\n", keyStatus(cfg.OpenRouterAPIKey))
			fmt.Fprintf(out, "  EMBEDDING_MODEL: %s (%d dims)\n", cfg.EmbeddingModel, cfg.EmbeddingDimensions)
			fmt.Fprintf(out, "  QDRANT_COLLECTION: %s\n", cfg.QdrantCollection)
			fmt.Fprintln(out, "")
			fmt.Fprintln(out, "Service health")

			results := []healthResult{
				healthMarker(strings.TrimRight(cfg.MarkerServiceURL, "/") + "/health"),
				healthQdrant(cfg),
				healthRedis(cfg.RedisURL),
			}

			allHealthy := true
			for _, r := range results {
				fmt.Fprintf(out, "  %-8s %-7s %s\n", r.Name, r.Status, r.Details)
				if r.Status != "healthy" {
					allHealthy = false
				}
			}

			if allHealthy {
				fmt.Fprintln(out, "")
				fmt.Fprintln(out, "status: healthy")
				return nil
			}

			fmt.Fprintln(out, "")
			fmt.Fprintln(out, "status: degraded")
			return fmt.Errorf("one or more services are unhealthy")
		},
	}
}

func keyStatus(key string) string {
	if strings.TrimSpace(key) == "" {
		return "missing"
	}
	return "set"
}

func healthHTTP(name, url string, timeout time.Duration) healthResult {
	client := &http.Client{Timeout: timeout}
	resp, err := client.Get(url)
	if err != nil {
		return healthResult{Name: name, Status: "down", Details: err.Error()}
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return healthResult{Name: name, Status: "healthy", Details: fmt.Sprintf("%s", resp.Status)}
	}

	return healthResult{Name: name, Status: "down", Details: fmt.Sprintf("%s", resp.Status)}
}

func valueOrUnset(v string) string {
	if strings.TrimSpace(v) == "" {
		return "(unset)"
	}
	return v
}

// healthMarker reads the marker service's readiness, not just its HTTP status:
// a running container whose Marker models failed to load must not look healthy.
func healthMarker(url string) healthResult {
	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Get(url)
	if err != nil {
		return healthResult{Name: "marker", Status: "down", Details: err.Error()}
	}
	defer resp.Body.Close()

	var body struct {
		MarkerVersion string  `json:"marker_version"`
		MarkerState   string  `json:"marker_state"`
		MarkerError   string  `json:"marker_error"`
		LoadSeconds   float64 `json:"load_seconds"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&body)

	switch {
	case resp.StatusCode < 200 || resp.StatusCode >= 300:
		return healthResult{Name: "marker", Status: "down", Details: fmt.Sprintf("%s %s", resp.Status, body.MarkerError)}
	case body.MarkerState == "":
		// Old service build without readiness reporting.
		return healthResult{Name: "marker", Status: "healthy", Details: fmt.Sprintf("%s (v%s, readiness unknown: rebuild the marker image)", resp.Status, body.MarkerVersion)}
	case body.MarkerState == "ready":
		return healthResult{Name: "marker", Status: "healthy", Details: fmt.Sprintf("models ready (v%s, loaded in %.0fs)", body.MarkerVersion, body.LoadSeconds)}
	default:
		// loading/idle: service is up; models load on first use. Not a failure.
		return healthResult{Name: "marker", Status: "healthy", Details: fmt.Sprintf("up, models %s (v%s)", body.MarkerState, body.MarkerVersion)}
	}
}

// healthQdrant checks reachability and reports the fieldwork collection's
// point count (or that it will be created on first embed).
func healthQdrant(cfg *config.Config) healthResult {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	qc := qdrant.New(cfg.QdrantURL, cfg.QdrantAPIKey, cfg.QdrantCollection)
	n, err := qc.Count(ctx, "")
	if err == nil {
		return healthResult{Name: "qdrant", Status: "healthy", Details: fmt.Sprintf("%s collection %q: %d points", cfg.QdrantURL, cfg.QdrantCollection, n)}
	}
	r := healthHTTP("qdrant", strings.TrimRight(cfg.QdrantURL, "/")+"/collections", 10*time.Second)
	if r.Status == "healthy" {
		r.Details = fmt.Sprintf("%s up; collection %q not found here (first embed creates it; if you expected data, check QDRANT_URL)", cfg.QdrantURL, cfg.QdrantCollection)
	}
	return r
}

func healthRedis(redisURL string) healthResult {
	client := redis.NewClient(&redis.Options{Addr: strings.TrimPrefix(redisURL, "redis://")})
	defer client.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := client.Ping(ctx).Err(); err != nil {
		return healthResult{Name: "redis", Status: "down", Details: err.Error()}
	}

	return healthResult{Name: "redis", Status: "healthy", Details: "PONG"}
}
