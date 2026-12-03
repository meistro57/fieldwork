# FIELDWORK

<img width="751" height="751" alt="image" src="https://github.com/user-attachments/assets/0d15acdb-e542-4470-b842-afb4e79f9255" />

FIELDWORK is a Go CLI and Python Marker sidecar for harvesting and parsing arXiv physics papers.

## Current Milestone Status
- Milestone 0 scaffold: complete
- Milestone 1 harvest phase: complete (`RSS -> PDF cache -> Redis status/meta`)
- Milestone 2 parsing: complete (`marker-pdf 1.x -> /parse -> data/parsed/{id}.json`)
- Milestones 3+: not implemented yet (`query` is still a stub)

See `ROADMAP.md` for milestone tracker and acceptance criteria.

## Prerequisites
- Go toolchain version compatible with `go.mod`
- Docker + Docker Compose
- Network access to `rss.arxiv.org` and `arxiv.org`
- Optional: NVIDIA GPU + `nvidia-container-toolkit` (CPU works, just slower)

## Quickstart
```bash
cp .env.example .env
make build

# Already running Qdrant (6333) and Redis (6379)? Start only Marker:
make service
# Need everything? Marker + Qdrant + Redis:
make service-infra

make logs          # wait for "marker models ready" (first run downloads several GB)
./bin/fieldwork status
./bin/fieldwork dig --phase full --limit 3
```

## Main Commands
```bash
./bin/fieldwork dig --phase harvest --limit 5   # download only
./bin/fieldwork dig --phase parse               # parse papers with status "downloaded"
./bin/fieldwork dig --phase parse --force       # re-parse parsed + failed papers too
./bin/fieldwork dig --phase full --limit 5      # harvest, then parse
./bin/fieldwork status
./bin/fieldwork query "non-adiabatic transitions"   # stub
```

## Make Targets
- `make build`
- `make service` — Marker container only (host port `MARKER_HOST_PORT`, default 8010)
- `make service-gpu` — Marker with NVIDIA GPU (`docker-compose.gpu.yml`)
- `make service-infra` — Marker + Qdrant + Redis (`infra` compose profile)
- `make logs` — follow Marker logs
- `make dig ARGS="--phase full --limit 5"`
- `make parse ARGS="--force"`
- `make query QUERY="text"`
- `make status`
- `make test`
- `make clean`

## CLI Behavior
- `fieldwork dig`
  - `--phase harvest`: RSS harvest + PDF download only.
  - `--phase parse`: parse papers in Redis status `downloaded` via the Marker service.
  - `--phase full` (default): harvest, then parse.
  - `--force`: parse also re-runs papers with status `parsed` or `failed`.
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

## Harvest + Parse Notes
- RSS fetch uses `https://rss.arxiv.org/rss/{category}` per category.
- Items are merged across categories, deduplicated by arXiv ID, and trimmed to `--limit`.
- PDFs are cached in `PDF_CACHE_DIR` (default `./data/pdfs`); existing PDFs are skipped.
- `./data` is mounted into the Marker container at `/data`, so set `MARKER_PDF_ROOT=/data/pdfs`.
- Parse results are written atomically to `PARSED_DIR/{arxiv_id}.json` (default `./data/parsed`).
- Redis keys:
  - `fieldwork:paper:{arxiv_id}:status` — `downloaded | parsed | failed`
  - `fieldwork:paper:{arxiv_id}:meta` — harvest fields plus `parsed_path`, `parsed_at`,
    `parse_chars`, `parse_charts`, `parse_pages`, `parse_error`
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
Use `.env.example` as the base runtime config. Parse-related:

| Variable | Default | Purpose |
|---|---|---|
| `MARKER_SERVICE_URL` | `http://localhost:8010` | Where the CLI calls Marker |
| `MARKER_HOST_PORT` | `8010` | Host port compose publishes Marker on |
| `MARKER_SERVICE_TIMEOUT_SECONDS` | `600` | Per-paper parse timeout |
| `MARKER_PDF_ROOT` | (unset) | PDF dir as the Marker container sees it (`/data/pdfs`) |
| `PDF_CACHE_DIR` | `./data/pdfs` | PDF dir on the host |
| `PARSED_DIR` | `./data/parsed` | Parse result JSON output |
