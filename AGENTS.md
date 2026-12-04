# AGENTS Guide for FIELDWORK

## Repository State
Version 0.5.0 lives in `internal/version` (single source for the CLI
`--version`/`status` output and every outbound `User-Agent`); bump it there and
add a matching `CHANGELOG.md` release heading.
Milestones 0–4 are complete: harvest → parse (Marker) → embed (OpenRouter `google/gemini-embedding-2`) → Qdrant. Next: M5 resumable queue/progress, M6 query.

Observed top-level files/directories:
- `cmd/fieldwork/` Cobra CLI (`dig`, `query`, `status`)
- `config/config.go` env loading + validation (includes optional `MARKER_PDF_ROOT`)
- `internal/arxiv/` Legacy Atom API client + parser (kept, not wired by default)
- `internal/semanticscholar/` Semantic Scholar Graph API JSON client
- `internal/rss/` arXiv RSS feed XML client
- `internal/harvester/` PDF harvest workflow
- `internal/marker/` Go client for Marker service parse endpoint
- `internal/parsed/` atomic JSON persistence of parse results (`Save`, `Load`, `Path`)
- `internal/store/` Redis store helpers (status/meta/dig keys)
- `internal/chunker/` section-aware markdown chunking
- `internal/embedder/` OpenRouter embeddings client (text + multimodal)
- `internal/qdrant/` Qdrant REST client (collection bootstrap, upsert, delete-by-paper, count)
- `internal/ingest/` per-paper chunk → embed → upsert orchestration
- `python/marker_service/` FastAPI parse service
- `.env.example`, `Makefile`, `docker-compose.yml`, `README.md`, `ROADMAP.md`

## Verified Commands
- Env file: `make env` (`scripts/sync-env.sh`: creates/updates `.env` from `.env.example`, keeps values, drops retired GEMINI_* keys, backs up to `.env.bak.*`)
- Build: `make build`
- Start Marker only: `make service` (host port 8010; Qdrant/Redis assumed already running)
- Start Marker + Qdrant + Redis: `make service-infra`
- Marker with GPU: `make service-gpu`
- Parse only: `make parse ARGS="--force"`
- Embed only: `make embed ARGS="--workers 4"`
- Qdrant integration test: `make test-qdrant` (needs live Qdrant)
- Status check: `make status`
- Collection check: `make verify ARGS='--query "..."'` (retrieval ranks per named vector + chart image test; needs OpenRouter key)
- Harvest run: `make dig ARGS="--phase harvest --limit 5"`
- Full run (harvest + parse): `make dig ARGS="--phase full --limit 5"`
- Query stub: `make query QUERY="text"`
- Clean binary: `make clean`
- Go tests: `go test ./...`
- Python syntax check: `python3 -m compileall python/marker_service`

## CLI Behavior (Current)
- `fieldwork dig`
  - Selectors (mutually exclusive `--arxiv-id` / `--query`; neither = RSS feed):
    `--arxiv-id` resolves explicit IDs through the arXiv API, `--query` runs a
    keyword search with `--category`/`--since`/`--until`/`--sort`/`--sort-order`
    refinements, `--dry-run` previews either with one metadata request and no
    writes. With a selector, parse/embed only see the selected papers.
  - Repeat runs are idempotent: papers already parsed/embedded at the requested
    version are counted `completed` and untouched (`--force` overrides); a
    recorded `embedded_at` without `embed_error` counts as completion even if
    the status key was lost. Version upgrades upgrade the existing key in place
    after copying the old version into `superseded_*` meta plus on-disk copies
    of the parse artifact and PDF.
  - `--phase harvest` executes Milestone 1 pipeline.
  - `--phase parse` parses papers in status `downloaded` (plus `parsed`/`failed` with `--force`).
  - `--phase embed` embeds papers in status `parsed` (plus `done` with `--force`) → status `done`.
  - `--phase full` executes harvest, parse, embed (embed skipped if `OPENROUTER_API_KEY` unset).
  - Successful parses are saved to `PARSED_DIR/{id}.json`, meta gets `parsed_path` etc., status -> `parsed`.
  - Failures set status `failed` and meta `parse_error`.
- `fieldwork verify [--charts N] [--query q]` checks inventory, cross-vector retrieval, and that chart vectors really contain the image.
- `fieldwork query <text>` is still a stub.
- `fieldwork status` prints env values and service checks.

Status checks implemented:
- Marker: `GET {MARKER_SERVICE_URL}/health`
- Qdrant: `GET {QDRANT_URL}/collections`
- Redis: `PING` using `redis://` URL

Gotcha: `fieldwork status` exits non-zero if any service is unhealthy.

## Milestone 1 Implementation Details
### Semantic Scholar client (`internal/semanticscholar/client.go`)
- Uses `https://api.semanticscholar.org/graph/v1/paper/search`.
- Queries physics-focused terms (`quantum physics OR quantum mechanics OR condensed matter OR high energy physics`) and requests fields `title,abstract,authors,year,externalIds,openAccessPdf,publicationDate,fieldsOfStudy`.
- Requests are sorted by `publicationDate` descending.
- Maps JSON results to `arxiv.Paper{ID, Title, Authors, Abstract, Categories, SubmittedAt, PDFURL}`.
- Uses `externalIds.ArXiv` as paper ID and falls back to `https://arxiv.org/pdf/{id}` when `openAccessPdf` is missing.
- Enforces 1 second request spacing and retries on `429` with exponential backoff + `Retry-After` support.

### arXiv client (`internal/arxiv/client.go`)
- Still available for compatibility and tests, but not wired into `dig` by default.

### RSS client (`internal/rss/client.go`)
- Uses `https://rss.arxiv.org/rss/{category}` for each configured category.
- Parses RSS item fields (`title`, `link`, `description`, `dc:creator`, `pubDate`, `category`, `guid`).
- Extracts IDs from GUID values formatted as `oai:arXiv.org:{id}` and constructs PDF URL as `https://arxiv.org/pdf/{id}`.
- Merges category feeds, deduplicates by arXiv ID, trims to `limit`, and enforces 1-second spacing between category fetches.
- Sets `User-Agent: fieldwork/1.0 (https://github.com/meistro57/fieldwork)`.

### Harvester (`internal/harvester/harvester.go`)
- Fetches latest papers via a `PaperSource` interface (`FetchLatest`) so different providers can be injected.
- Ensures cache dir exists (`PDF_CACHE_DIR`).
- Downloads PDFs with configured rate limit (`ARXIV_RATE_LIMIT_SECONDS`).
- Skips already-existing PDFs.
- Writes metadata and status to Redis per paper.
- Writes dig run keys:
  - `fieldwork:dig:current`
  - `fieldwork:dig:stats`

### Redis store (`internal/store/redis.go`)
- Connection via `redis.ParseURL` + startup ping health check.
- Helpers implemented:
  - `SetStatus`, `GetStatus`, `ListByStatus`
  - `SetMeta`, `GetMeta`
  - `SetDigCurrent`, `SetDigStats`

## Milestone 2 Foundation Details
### Marker service (`python/marker_service/main.py`)
- Uses marker-pdf 1.x: `PdfConverter(artifact_dict=create_model_dict())` + `text_from_rendered`. (`convert_single_pdf` does NOT exist in 1.x.)
- `MarkerEngine` loads models once (background preload at startup) and serializes conversions.
- `GET /health` returns `{status, marker_version, marker_state, marker_error, load_seconds}`; 503 when state is `error`.
- `POST /parse` returns `markdown`, `title`, `sections`, `charts`, `latex_blocks`, `page_count`, `parse_seconds`.
  - 404 missing file, 422 empty markdown, 503 marker unavailable, 500 conversion error. Never a silent empty 200.
- Charts come from Marker's `images` dict ({filename: PIL.Image}) located via `![](filename)` refs in markdown.

### Go marker client (`internal/marker/client.go`)
- `Parse(pdfPath string) (*ParseResult, error)`
- Uses `MARKER_SERVICE_URL`
- Timeout configurable from `MARKER_SERVICE_TIMEOUT_SECONDS` (default 120)
- Retries: 2 attempts with 5s backoff (configurable fields on client)

### Dig full-phase behavior (`cmd/fieldwork/dig.go`)
- Uses arXiv RSS feeds as the default paper source.
- Runs harvest first.
- Lists papers in Redis with status `downloaded`.
- Calls marker parse endpoint for each cached PDF path.
- Updates status `parsed` or `failed` and writes updated dig stats.

## Redis Key Contract (In Use)
- `fieldwork:paper:{arxiv_id}:status` -> `downloaded|parsed|done|failed`
- `fieldwork:paper:{arxiv_id}:meta` -> hash (`title`, `authors`, `categories`, `submitted_at`, `pdf_url`, `abstract`, parse_* and embed fields)
- `fieldwork:dig:current` -> current dig timestamp
- `fieldwork:dig:stats` -> hash (`total`, `downloaded`, `parsed`, `embedded`, `done`, `failed`)

## Testing Coverage (Current)
- `internal/arxiv/client_test.go`
  - Query construction and Atom parsing
  - non-2xx handling
- `internal/store/redis_test.go`
  - status/meta/dig key helpers using miniredis
- `internal/harvester/harvester_test.go`
  - end-to-end harvest of one paper via httptest + miniredis
- `internal/parsed/parsed_test.go`
  - save/load round trip, old-style ID flattening, empty input rejection
- `internal/marker/client_test.go`
  - parse success
  - retry-once behavior
  - non-2xx error propagation

## Non-Obvious Gotchas
- Harvest requires live network access to arXiv RSS feeds (default) unless tests/mocks are used.
- arXiv IDs include version suffixes (example: `2401.12345v1`), and that exact ID is used for PDF filename and Redis key segment.
- `--force` now affects harvest too: it re-downloads and re-runs papers already parsed/embedded at the same version.
- Parsing depends on the marker service; the first parse after startup waits for model load (several GB download on first ever run, cached in `marker_models` volume).
- Compose publishes Marker on host port 8010 by default because 8000 is commonly taken.
- If Marker runs in a container with a different mount path, set `MARKER_PDF_ROOT` so parse requests use container-visible PDF paths.

## Research Library (GitHub Pages)
- `site/` is a static render of `site/papers.json`; `https://meistro57.github.io/fieldwork/` deploys it on push to `main`.
- Regenerate with `make site` (needs live Qdrant + Redis); validate offline with `make site-check` (`gen_catalog.py --check`: schema, verified gate, URL provenance, lane sums, ordering, canonical serialization).
- Publish with `scripts/publish_site.sh` (flock-coalesced, skips unchanged commits, `--commit`/`--push` opt-in).
- The gate: a paper publishes only when status is `done` or `embedded_at` exists with no `embed_error`.

## Auditing the Collection
- Audit payloads through the Qdrant API (`fieldwork verify`, or `scroll`/`count` with filters), never by parsing snapshot `.tar` segment bytes: Qdrant's on-disk payload storage is its own binary format and can contain superseded point versions, so raw field counts are meaningless.
- Live checks that should always return 0: text_chunk with empty `chunk_index`/`chunk_text`/`token_count`; non-text_chunk points with `chunk_index`; any point with empty `submitted_at`.
- This host may run more than one Qdrant (e.g. 6333 and 16333). Confirm `QDRANT_URL` before concluding data is missing.

## Ingestion Details
- Embedding model `google/gemini-embedding-2` via OpenRouter `POST {OPENROUTER_BASE_URL}/embeddings`.
- No task_type for Gemini Embedding 2: use `embedder.FormatDocument(title, text)` for stored content and `embedder.FormatQuery(q)` at query time. Mixing formats degrades retrieval.
- Charts: one multimodal input `{content:[{type:text}, {type:image_url, image_url:{url:"data:image/png;base64,..."}}]}` → one joint vector.
- Qdrant collection has named vectors `text`, `abstract`, `chart`; each point fills exactly one. Query with `using: "text"` etc.
- Point IDs = UUIDv5-style hash of (arxiv_id, type, index). Ingest order: embed all → Upsert all → DeletePaperExcept(new IDs) → Count check, with one repair pass on mismatch (re-upsert missing via ExistingIDs, re-prune). Never delete before a full successful upsert. `DeletePaperExcept` refuses an empty keep list; use `DeletePaper` to clear a paper deliberately.
- Chunker drops front matter: sections before the first body heading when ≤25% of doc OR (≤6,000 chars and ≤2 prose paragraphs); otherwise kept with a `FrontMatterNote` (never drop prose-heavy regions blind). Use `chunker.SplitReport` to see what was removed; the Abstract section, metadata paragraphs in leading sections, and metadata-looking chunks (`chunker.IsMetadata`; never tables or LaTeX). Re-embed with `--force` after chunker changes.
- Before chunking, `ingest.StripAbstractDuplicate` drops body paragraphs (first max(30%, 8000 chars)) that repeat the stored abstract (≥85% content-word containment).
- Chunk validation (`ingest.ValidateChunks`) runs before embedding: contiguous 0..n-1, ≥15% coverage for docs >2000 chars; failure → status `failed`, meta `chunk_error`.
- Embed phase backfills missing abstracts via arXiv API `id_list` (`arxiv.Client.FetchByIDs`) before embedding.
- Changing `EMBEDDING_DIMENSIONS` after the collection exists fails fast; use a new `QDRANT_COLLECTION` or delete the old one.

## Next Build Order
Follow roadmap sequence:
1. M5 resumable dig behavior (queue, progress)
2. M6 `query` command (FormatQuery → search `text`/`abstract`/`chart` → fuse results)
