# FIELDWORK

<img width="751" height="751" alt="image" src="https://github.com/user-attachments/assets/0d15acdb-e542-4470-b842-afb4e79f9255" />

FIELDWORK is a Go CLI and Python Marker sidecar that harvests arXiv physics papers, parses them, and ingests them into Qdrant as multimodal embeddings.

## Current Milestone Status
- Milestone 0 scaffold: complete
- Milestone 1 harvest phase: complete (`RSS -> PDF cache -> Redis status/meta`)
- Milestone 2 parsing: complete (`marker-pdf 1.x -> /parse -> data/parsed/{id}.json`)
- Milestones 3–4 ingestion: implemented (`chunk -> OpenRouter google/gemini-embedding-2 -> Qdrant named vectors`)
- Milestones 5+: not implemented yet (`query` is still a stub)

See `ROADMAP.md` for milestone tracker and acceptance criteria.

## Prerequisites
- Go toolchain version compatible with `go.mod`
- Docker + Docker Compose
- Network access to `rss.arxiv.org`, `arxiv.org` and `openrouter.ai`
- An OpenRouter API key (`OPENROUTER_API_KEY`) for the embed phase
- Optional: NVIDIA GPU + `nvidia-container-toolkit` (CPU works, just slower)

## Quickstart
```bash
make env           # creates .env (or updates it, keeping your values); then set OPENROUTER_API_KEY
make build

# Already running Qdrant and Redis? Start only Marker.
# QDRANT_URL / REDIS_URL in .env default to localhost:6333 / :6379. If your
# populated Qdrant listens elsewhere (e.g. 16333), set QDRANT_URL first:
# fieldwork writes to whatever QDRANT_URL points at, and `status`, `dig` and
# `verify` all print that endpoint and its point count.
make service
# Need everything? Marker + Qdrant + Redis:
make service-infra

make logs          # wait for "marker models ready" (first run downloads several GB)
./bin/fieldwork status
./bin/fieldwork dig --phase full --limit 3   # harvest + parse + embed
```

## Main Commands
```bash
./bin/fieldwork dig --phase harvest --limit 5   # download only
./bin/fieldwork dig --phase parse               # parse papers with status "downloaded"
./bin/fieldwork dig --phase parse --force       # re-parse parsed + failed papers too
./bin/fieldwork dig --phase embed               # embed papers with status "parsed" into Qdrant
./bin/fieldwork dig --phase embed --force       # re-embed "done" papers too
./bin/fieldwork dig --phase full --limit 5      # harvest, parse, embed
./bin/fieldwork status
./bin/fieldwork verify --query "entanglement in spin chains"   # check retrieval + chart images
./bin/fieldwork query "non-adiabatic transitions"   # stub
```

## Make Targets
- `make env` — create `.env` from `.env.example`, or update an existing one in place (values kept, backup saved)
- `make build`
- `make service` — Marker container only (host port `MARKER_HOST_PORT`, default 8010)
- `make service-gpu` — Marker with NVIDIA GPU (`docker-compose.gpu.yml`)
- `make service-infra` — Marker + Qdrant + Redis (`infra` compose profile)
- `make logs` — follow Marker logs
- `make dig ARGS="--phase full --limit 5"`
- `make parse ARGS="--force"`
- `make embed ARGS="--workers 4"`
- `make verify ARGS='--query "..."'` — retrieval and chart-image checks on the live collection
- `make test-qdrant` — integration test against a live Qdrant (throwaway collection)
- `make query QUERY="text"`
- `make status`
- `make test`
- `make clean`

## CLI Behavior
- `fieldwork dig`
  - `--phase harvest`: RSS harvest + PDF download only.
  - `--phase parse`: parse papers in Redis status `downloaded` via the Marker service.
  - `--phase embed`: chunk + embed papers in status `parsed`, upsert into Qdrant, status -> `done`.
  - `--phase full` (default): harvest, parse, embed (embed skipped with a notice if no OpenRouter key).
  - `--force`: parse re-runs `parsed`/`failed` papers; embed re-runs `done` papers.
  - `--workers N`: papers embedded concurrently (default `PIPELINE_WORKERS`).
  - `--category`: overrides configured category list for the harvest.
  - `--limit`: overrides configured paper limit for the harvest.
  - Prints one line per paper with chars / sections / charts / latex counts and time taken.
- `fieldwork query <text>`: stub; prints selected flags.
- `fieldwork status`: prints env summary + service checks for Marker, Qdrant, Redis.
  - Marker check reads model readiness (`ready`, `loading`, `idle`, `error`), not just HTTP 200.
  - Exits non-zero if any dependency is unhealthy.

## Paper Sources
- Default pipeline source: arXiv RSS feeds via `internal/rss`.
- `internal/semanticscholar` client exists for Graph API ingestion experiments but is not the default `dig` source.
- `internal/arxiv` Atom client remains for compatibility/tests.

## Marker Service
FastAPI sidecar wrapping marker-pdf 1.x (`PdfConverter` + `create_model_dict`).

- `GET /health` → `{status, marker_version, marker_state, marker_error, load_seconds}`
  - Models load once in a background thread at startup (`MARKER_PRELOAD=1`).
  - Returns 503 if Marker failed to import or load.
- `POST /parse` with body `{ "pdf_path": "/data/pdfs/file.pdf" }`
  - 200 → `markdown`, `title`, `sections`, `charts`, `latex_blocks`, `page_count`, `parse_seconds`
  - 404 missing file · 422 Marker produced no text · 503 Marker unavailable · 500 conversion error
  - Never returns a silent empty payload, so failures land in Redis as `failed`.
- Charts come from Marker's extracted images: base64 PNG, the image filename, ±200 chars of
  surrounding markdown, and the following `Figure N` / `Table N` line as caption.
- Conversions are serialized (one at a time) to keep GPU/CPU memory predictable.
- Model weights are cached in the `marker_models` volume and survive rebuilds.

Python dependency note:
- `marker-pdf==1.10.0` requires `Pillow>=10.1.0,<11.0.0`; repo pins `Pillow==10.4.0`.

## Ingestion (Embed Phase)
Each parsed paper becomes three kinds of Qdrant points in collection `QDRANT_COLLECTION`
(created on first embed with named vectors `text`, `abstract`, `chart`, 3072 dims, cosine,
plus keyword indexes on `arxiv_id`, `point_type`, `categories` and a datetime index on `submitted_at`):

| Point type | Named vector | Embedded content |
|---|---|---|
| `text_chunk` | `text` | Section-aware chunks, ~512 tokens with 64 overlap; front matter (title/authors/affiliations), Abstract, References and Acknowledgments skipped |
| `abstract` | `abstract` | RSS abstract (preamble stripped); missing ones are backfilled from the arXiv API by ID; last resort the parsed Abstract section |
| `chart` | `chart` | Figure image + caption + surrounding text, as one joint multimodal embedding |

- Model: `google/gemini-embedding-2` through OpenRouter's `/embeddings` endpoint.
- Gemini Embedding 2 has no task-type parameter; documents are sent as
  `title: {paper title} | text: {content}` and queries should be sent as
  `task: search result | query: {question}` (`embedder.FormatQuery`).
- Vectors are L2-normalized client-side (required if `EMBEDDING_DIMENSIONS` < 3072).
- Point IDs are deterministic UUIDs (`arxiv_id` + type + index). Replacement order: embed
  everything, upsert every new point, and only after all batches succeed delete this paper's
  points that aren't in the new set; then confirm the count. A failed embed or a failed upsert
  batch never leaves a paper with fewer points than before, and a re-ingest never leaves stale chunks.
- Images under ~1.5 KB (logos, glyphs) are skipped; at most `MAX_CHARTS_PER_PAPER` per paper.
- Embed failures leave status `parsed` (retried next run) with the reason in meta `embed_error`.
- Chunk validation runs before anything is written: indices must be 0..n-1 contiguous, and a
  document over 2,000 chars must produce chunks covering at least 15% of it. A paper that fails
  is set to `failed` with meta `chunk_error` (retrying would give the same result).
- Before writing, embed prints the Qdrant URL, collection, and point count; after, the new count.
- The run ends with request count, tokens and OpenRouter cost.

## Verifying the Collection
`fieldwork verify` checks that ingestion actually works, using the live collection:

1. **Inventory and payload audit**: points per type, papers lacking an abstract point, and an
   audit of every point read back through the API: exact chunk fields per point type,
   `submitted_at` present, chunk indices 0..n-1 contiguous per paper.
2. **Self-match sanity and retrieval probes**: each paper's title and abstract are searched
   against each named vector (`title -> abstract`, `title -> text`, `abstract -> text`,
   `title -> chart`), with top-1 / top-3 / MRR and the score gap to the next paper. These are
   self-matches (the query comes from the paper it should find), so they check wiring, not
   ranking quality. Two probes add signal: a **negative control** (nonsense queries must score
   below every real title) and a **cross-paper probe** (each abstract searched with its own
   paper filtered out, showing which other paper it lands on).
3. **Chart images**: for sample charts (`--charts N`), re-embeds text only, image only, and
   text+image and compares each with the stored vector (`s~txt`, `s~img`, `s~jnt`). The
   **margin** is image-only vs its own stored chart minus image-only vs the other sampled charts'
   stored vectors (positive = the image identifies its chart); **rank** is where the image alone
   ranks its own chart among all charts. If `s~txt` is ~1.0, images are being ignored.
4. `--query "..."` also prints the top hits per vector for a free-text question.

Costs a few cents. Needs `OPENROUTER_API_KEY`; Redis is optional.

## Harvest + Parse Notes
- RSS fetch uses `https://rss.arxiv.org/rss/{category}` per category.
- Items are merged across categories, deduplicated by arXiv ID, and trimmed to `--limit`.
- PDFs are cached in `PDF_CACHE_DIR` (default `./data/pdfs`); existing PDFs are skipped.
- `./data` is mounted into the Marker container at `/data`, so set `MARKER_PDF_ROOT=/data/pdfs`.
- Parse results are written atomically to `PARSED_DIR/{arxiv_id}.json` (default `./data/parsed`).
- Redis keys:
  - `fieldwork:paper:{arxiv_id}:status` — `downloaded | parsed | done | failed`
  - `fieldwork:paper:{arxiv_id}:meta` — harvest fields (incl. `abstract`) plus `parsed_path`, `parsed_at`,
    `parse_chars`, `parse_charts`, `parse_pages`, `parse_error`, `embedded_at`, `embedding_model`,
    `points_text`, `points_abstract`, `points_chart`, `embed_error`
  - `fieldwork:dig:current`
  - `fieldwork:dig:stats`

## Testing
```bash
make test
```

## CI
GitHub Actions workflow: `.github/workflows/ci.yml`
- Runs `go test ./...` on push to `main` and pull requests.
- Runs `python -m compileall python/marker_service` for marker service syntax validation.

## Environment Variables
Use `.env.example` as the base runtime config. Parse and embed settings:

| Variable | Default | Purpose |
|---|---|---|
| `MARKER_SERVICE_URL` | `http://localhost:8010` | Where the CLI calls Marker |
| `MARKER_HOST_PORT` | `8010` | Host port compose publishes Marker on |
| `MARKER_SERVICE_TIMEOUT_SECONDS` | `3600` | Per-paper parse timeout (outer leash; see `.env.example`). Code fallback is 600 if unset. Override per-run with `--marker-timeout`. |
| `MARKER_PDF_ROOT` | (unset) | PDF dir as the Marker container sees it (`/data/pdfs`) |
| `PDF_CACHE_DIR` | `./data/pdfs` | PDF dir on the host |
| `PARSED_DIR` | `./data/parsed` | Parse result JSON output |
| `OPENROUTER_API_KEY` | (unset) | Required for the embed phase |
| `OPENROUTER_BASE_URL` | `https://openrouter.ai/api/v1` | OpenRouter API base |
| `EMBEDDING_MODEL` | `google/gemini-embedding-2` | OpenRouter embedding model slug |
| `EMBEDDING_DIMENSIONS` | `3072` | Vector size (MRL: 768/1536/3072); must match the collection |
| `EMBED_BATCH_SIZE` | `16` | Text inputs per embeddings request |
| `CHUNK_TOKENS` / `CHUNK_OVERLAP_TOKENS` | `512` / `64` | Chunk window (estimated tokens) |
| `MAX_CHARTS_PER_PAPER` | `40` | Cap on chart points per paper |
| `PIPELINE_WORKERS` | `3` | Papers embedded concurrently |
| `QDRANT_COLLECTION` | `fieldwork` | Target collection |
| `QDRANT_API_KEY` | (unset) | Sent as `api-key` header when set |
