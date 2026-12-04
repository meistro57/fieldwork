package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/joho/godotenv"
)

type Config struct {
	ArxivCategories               []string
	ArxivPaperLimit               int
	ArxivRateLimitSeconds         int
	OpenRouterAPIKey              string
	OpenRouterBaseURL             string
	EmbeddingModel                string
	EmbeddingDimensions           int
	EmbedBatchSize                int
	ChunkTokens                   int
	ChunkOverlapTokens            int
	MaxChartsPerPaper             int
	MarkerServiceURL              string
	MarkerServiceTimeoutSeconds   int
	QdrantURL                     string
	QdrantCollection              string
	QdrantAPIKey                  string
	RedisURL                      string
	RedisCacheTTLHours            int
	RedisCacheSimilarityThreshold float64
	PipelineWorkers               int
	PDFCacheDir                   string
	MarkerPDFRoot                 string
	ParsedDir                     string
	LogLevel                      string
}

func Load() (*Config, error) {
	_ = godotenv.Load()

	cfg := &Config{
		ArxivCategories:       getCSV("ARXIV_CATEGORIES", "quant-ph,gr-qc,hep-th,hep-ph,math-ph,cond-mat"),
		ArxivPaperLimit:       getInt("ARXIV_PAPER_LIMIT", 50),
		ArxivRateLimitSeconds: getInt("ARXIV_RATE_LIMIT_SECONDS", 3),
		OpenRouterAPIKey:      strings.TrimSpace(os.Getenv("OPENROUTER_API_KEY")),
		OpenRouterBaseURL:     getString("OPENROUTER_BASE_URL", "https://openrouter.ai/api/v1"),
		EmbeddingModel:        getString("EMBEDDING_MODEL", "google/gemini-embedding-2"),
		EmbeddingDimensions:   getInt("EMBEDDING_DIMENSIONS", 3072),
		EmbedBatchSize:        getInt("EMBED_BATCH_SIZE", 16),
		ChunkTokens:           getInt("CHUNK_TOKENS", 512),
		ChunkOverlapTokens:    getInt("CHUNK_OVERLAP_TOKENS", 64),
		MaxChartsPerPaper:     getInt("MAX_CHARTS_PER_PAPER", 40),
		MarkerServiceURL:      getString("MARKER_SERVICE_URL", "http://localhost:8000"),
		// 600 is the last-resort fallback for when the env var is absent, NOT a
		// recommended operating point. Chart-heavy papers parse for 1232-1432s, so
		// deployments set MARKER_SERVICE_TIMEOUT_SECONDS well above this (3600 is the
		// documented value in .env.example). Do not "align" this to the deployed value:
		// the fallback and the operating value answer different questions.
		MarkerServiceTimeoutSeconds:   getInt("MARKER_SERVICE_TIMEOUT_SECONDS", 600),
		QdrantURL:                     getString("QDRANT_URL", "http://localhost:6333"),
		QdrantCollection:              getString("QDRANT_COLLECTION", "fieldwork"),
		QdrantAPIKey:                  strings.TrimSpace(os.Getenv("QDRANT_API_KEY")),
		RedisURL:                      getString("REDIS_URL", "redis://localhost:6379"),
		RedisCacheTTLHours:            getInt("REDIS_CACHE_TTL_HOURS", 24),
		RedisCacheSimilarityThreshold: getFloat("REDIS_CACHE_SIMILARITY_THRESHOLD", 0.92),
		PipelineWorkers:               getInt("PIPELINE_WORKERS", 3),
		PDFCacheDir:                   getString("PDF_CACHE_DIR", "./data/pdfs"),
		MarkerPDFRoot:                 getString("MARKER_PDF_ROOT", ""),
		ParsedDir:                     getString("PARSED_DIR", "./data/parsed"),
		LogLevel:                      getString("LOG_LEVEL", "info"),
	}

	if err := cfg.Validate(); err != nil {
		return nil, err
	}

	return cfg, nil
}

func (c *Config) Validate() error {
	var errs []string

	if len(c.ArxivCategories) == 0 {
		errs = append(errs, "ARXIV_CATEGORIES must include at least one category")
	}
	if c.ArxivPaperLimit <= 0 {
		errs = append(errs, "ARXIV_PAPER_LIMIT must be > 0")
	}
	if c.ArxivRateLimitSeconds <= 0 {
		errs = append(errs, "ARXIV_RATE_LIMIT_SECONDS must be > 0")
	}
	if c.EmbeddingDimensions <= 0 || c.EmbeddingDimensions > 3072 {
		errs = append(errs, "EMBEDDING_DIMENSIONS must be between 1 and 3072")
	}
	if strings.TrimSpace(c.EmbeddingModel) == "" {
		errs = append(errs, "EMBEDDING_MODEL cannot be empty")
	}
	if c.EmbedBatchSize <= 0 {
		errs = append(errs, "EMBED_BATCH_SIZE must be > 0")
	}
	if c.ChunkTokens < 64 {
		errs = append(errs, "CHUNK_TOKENS must be >= 64")
	}
	if c.ChunkOverlapTokens < 0 || c.ChunkOverlapTokens >= c.ChunkTokens {
		errs = append(errs, "CHUNK_OVERLAP_TOKENS must be >= 0 and < CHUNK_TOKENS")
	}
	if c.MaxChartsPerPaper < 0 {
		errs = append(errs, "MAX_CHARTS_PER_PAPER must be >= 0")
	}
	if strings.TrimSpace(c.MarkerServiceURL) == "" {
		errs = append(errs, "MARKER_SERVICE_URL cannot be empty")
	}
	if c.MarkerServiceTimeoutSeconds <= 0 {
		errs = append(errs, "MARKER_SERVICE_TIMEOUT_SECONDS must be > 0")
	}
	if strings.TrimSpace(c.QdrantURL) == "" {
		errs = append(errs, "QDRANT_URL cannot be empty")
	}
	if strings.TrimSpace(c.QdrantCollection) == "" {
		errs = append(errs, "QDRANT_COLLECTION cannot be empty")
	}
	if strings.TrimSpace(c.RedisURL) == "" {
		errs = append(errs, "REDIS_URL cannot be empty")
	}
	if c.RedisCacheTTLHours <= 0 {
		errs = append(errs, "REDIS_CACHE_TTL_HOURS must be > 0")
	}
	if c.RedisCacheSimilarityThreshold <= 0 || c.RedisCacheSimilarityThreshold > 1 {
		errs = append(errs, "REDIS_CACHE_SIMILARITY_THRESHOLD must be > 0 and <= 1")
	}
	if c.PipelineWorkers <= 0 {
		errs = append(errs, "PIPELINE_WORKERS must be > 0")
	}
	if strings.TrimSpace(c.PDFCacheDir) == "" {
		errs = append(errs, "PDF_CACHE_DIR cannot be empty")
	}
	if strings.TrimSpace(c.ParsedDir) == "" {
		errs = append(errs, "PARSED_DIR cannot be empty")
	}
	if strings.TrimSpace(c.LogLevel) == "" {
		errs = append(errs, "LOG_LEVEL cannot be empty")
	}

	if len(errs) > 0 {
		return fmt.Errorf("invalid configuration:\n- %s", strings.Join(errs, "\n- "))
	}

	return nil
}

func getString(key, fallback string) string {
	value := strings.TrimSpace(os.Getenv(key))
	if value == "" {
		return fallback
	}
	return value
}

func getInt(key string, fallback int) int {
	value := strings.TrimSpace(os.Getenv(key))
	if value == "" {
		return fallback
	}
	parsed, err := strconv.Atoi(value)
	if err != nil {
		return fallback
	}
	return parsed
}

func getFloat(key string, fallback float64) float64 {
	value := strings.TrimSpace(os.Getenv(key))
	if value == "" {
		return fallback
	}
	parsed, err := strconv.ParseFloat(value, 64)
	if err != nil {
		return fallback
	}
	return parsed
}

func getCSV(key, fallback string) []string {
	raw := getString(key, fallback)
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		clean := strings.TrimSpace(p)
		if clean != "" {
			out = append(out, clean)
		}
	}
	return out
}
