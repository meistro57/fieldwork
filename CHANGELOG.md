# Changelog

All notable changes to this project are documented in this file.

## [Unreleased]

## [0.5.0] - 2026-12-04

Release notes: harvest, parse and embed are complete, targeted arXiv
acquisition (exact IDs and keyword search) is in, and the verified collection is
published as a static research library.

### Added (targeted acquisition)

- `dig --query "terms"` searches arXiv by keyword: every term is quoted and escaped, terms are ANDed, and `--category`, `--since`, `--until`, `--sort relevance|submitted|updated` and `--sort-order` refine the search. Pagination is bounded (100 per request, 2000 results) and paced by the client's request interval with 429 backoff.
- `internal/arxiv.Client.Search` returns the matched papers plus arXiv's reported total, so a selection can be previewed with a real match count.
- `dig --dry-run` previews a `--query`/`--arxiv-id` selection with one metadata request: per-paper status, selected/already-complete/failed counts, and an estimated embedding workload. It downloads nothing, writes nothing and makes no paid call.
- Targeted harvest records `requested_id`, `resolved_id`, `version` and `harvest_source` (`targeted` | `query` | `latest`) in Redis meta, so provenance survives the run.
- `scripts/gen_catalog.py --check` validates the published catalog offline (schema, verified gate, URL provenance, lane sums, ordering, canonical serialization); wired into CI and `make test`.
- `make site` / `make site-check` and `scripts/publish_site.sh`: bounded, coalesced publication (lock file, skip unchanged commit, last-good retention).
- Research library: per-paper permalinks (`#p-<id>`), year in the search index, and a "Publisher source" link for non-arXiv entries.

### Fixed (idempotency)

- Harvesting a paper that was already parsed or embedded no longer resets its status to `downloaded`, which previously forced a re-parse and a paid re-embed of unchanged work. A repeat at the same version is now counted `completed` and left untouched; `--force` re-runs it.
- A recorded successful embed (`embedded_at` with no `embed_error`) counts as completion even if the status key was lost or reset, matching the rule the catalogue uses to publish.
- A newer version no longer discards the previous one: before upgrading, the previous version's abstract, parsed/embedded timestamps, point counts, embedding model and resolved ID move into `superseded_*` meta, and the old parse artifact and PDF are copied aside.
- A paper keeps the Redis key it already has (matched by version-stripped ID), so a different spelling cannot create a duplicate record for the same paper.

### Added (ingestion)

- Chunk validation gate before embedding (contiguous 0..n-1 indices, minimum coverage); failures set status `failed` with `chunk_error` (#6).
- Regression tests: exact payload field set per point type, single named vector per point, contiguous chunk indices, `submitted_at` round trip through a live Qdrant (#3, #4, #5, #7).
- `verify` payload audit over live points via the API; `status`/`dig`/`verify` print the Qdrant URL and point counts; README documents `QDRANT_URL` when Qdrant isn't on 6333 (#2).
- `fieldwork verify` / `make verify`: inventory, paper-level retrieval ranks for title→abstract, title→text, abstract→text, title→chart, and a chart-image test (stored vs text-only / image-only / joint re-embeddings, plus image-only search) with a verdict; optional `--query`.
- Embed phase backfills missing abstracts from the arXiv API (`arxiv.Client.FetchByIDs`, batched `id_list`); fixes papers harvested before abstracts were stored getting no abstract point.
- Qdrant client: `Search` (named-vector query), `ScrollAll`, `Vectors`.
- `make env` / `scripts/sync-env.sh`: creates `.env` from the template or updates an existing one in place, keeping current values and custom keys, dropping retired `GEMINI_*` keys, with a timestamped backup. `.env.example` reorganized into commented sections.
- `dig --phase embed`: chunks parsed papers, embeds them with `google/gemini-embedding-2` via OpenRouter, and upserts into Qdrant; `full` now runs harvest, parse, embed.
- `internal/chunker`: section-aware chunking (~512 tokens, 64 overlap), skips References/Acknowledgments, captures LaTeX per chunk.
- `internal/embedder`: OpenRouter `/embeddings` client with batching, 429/5xx retries honouring `Retry-After`, dimension checks, L2 normalization, usage/cost tracking, multimodal (text + image) inputs, and Gemini Embedding 2 query/document formatting.
- `internal/qdrant`: REST client that bootstraps the collection with `text`/`abstract`/`chart` named vectors and payload indexes, verifies dims on existing collections, upserts in batches, deletes by paper.
- `internal/ingest`: per-paper orchestration with deterministic point IDs and embed-then-swap replacement; integration test against live Qdrant (`make test-qdrant`).
- Concurrent embed workers (`--workers`, `PIPELINE_WORKERS`); status `done`; meta `embedded_at`, `points_*`, `embed_error`.
- Harvester now stores the paper abstract in Redis meta.
- `fieldwork status` shows OpenRouter key, embedding model, and collection point count.

### Changed (ingestion)

- Replaced `GEMINI_API_KEY` / `GEMINI_EMBEDDING_MODEL` / `GEMINI_EMBEDDING_DIMENSIONS` with `OPENROUTER_API_KEY`, `OPENROUTER_BASE_URL`, `EMBEDDING_MODEL`, `EMBEDDING_DIMENSIONS`, plus `EMBED_BATCH_SIZE`, `CHUNK_TOKENS`, `CHUNK_OVERLAP_TOKENS`, `MAX_CHARTS_PER_PAPER`, `QDRANT_API_KEY`.
- `go mod tidy`: dropped unused dependencies (genai SDK, Qdrant gRPC client, bubbletea, etc.).

### Fixed

- Front-matter boundary on short papers (#13): the drop decision is now shape-based (drop if ≤25% of the document, or ≤6,000 chars with ≤2 prose paragraphs); prose-heavy regions before a late heading are kept and reported instead of dropped. The abstract-copy window is now max(30%, 8,000 chars), so long author lists can't push the abstract out of range. Both leak cases were reproduced as failing tests first.
- `dig --phase embed` prints what was removed per paper (front matter, abstract copy, metadata blocks, or a NOTE when front matter was kept); Redis meta stores `front_matter_*`, `metadata_*`, `abstract_copy_chars` (#13).
- Abstract copies in body text are removed before chunking (`ingest.StripAbstractDuplicate`): papers without an "Abstract" heading kept their abstract as prose, which became a cross-paper hub (2612.02613 drew 4 of 10 cross-paper probes). Paragraphs in the first 30% whose content words are ≥85% contained in the stored abstract are dropped; calibrated on real papers (abstract copies 1.00, body 0.15, abstract-restating intro 0.67) (#12).
- Front matter no longer becomes text chunks (#12): sections before the first body heading (Introduction/Background/numbered "1"/"I") are skipped when they're under 25% of the document; the Abstract section is skipped (it has its own vector); author, affiliation and contact paragraphs are stripped from leading sections even without a body heading (PRL-style papers); metadata-looking chunks are dropped. Tables and anything with LaTeX are never treated as metadata. Classifier tested on real front matter from the collection.
- Post-write count mismatch now self-heals once without re-embedding: missing points are re-upserted (found via `ExistingIDs`), extra points re-pruned; only a mismatch that survives the repair pass fails (#11).
- `qdrant.DeletePaperExcept` refuses an empty keep list instead of deleting every point for the paper (#11).
- Re-ingest no longer deletes a paper's points before writing the new ones: upsert all, then prune points not in the new set, then confirm the count. A mid-upsert failure leaves existing points intact (#8).
- `verify` chart section: own-vs-foreign margin on matching pair types, explicit column definitions, margin-based verdict (#9).
- `verify` retrieval section relabelled as self-match sanity; adds score gap to the next paper, a nonsense-query negative control, and a cross-paper probe (#10).
- Added `six` to marker service requirements; marker-pdf 1.10 imports it without declaring it, so models never loaded.
- Marker service now uses the marker-pdf 1.x API (`PdfConverter`, `create_model_dict`, `text_from_rendered`). The old `convert_single_pdf` lookup no longer exists in 1.x, so every parse silently returned empty markdown and was marked `parsed`.
- `/parse` returns 503 when Marker cannot load and 422 when it produces no text, instead of an empty 200 payload.
- `--force` is now implemented: `dig --phase parse --force` re-parses papers already `parsed` or `failed`.
- Removed tracked build artifacts (`bin/fieldwork`, `__pycache__/*.pyc`).

### Added

- `internal/parsed`: parse results persisted atomically to `PARSED_DIR/{id}.json`; Redis meta gains `parsed_path`, `parsed_at`, `parse_chars`, `parse_charts`, `parse_pages`, `parse_error`.
- `dig --phase parse` to parse without harvesting; per-paper progress output.
- `/health` reports Marker model readiness (`marker_state`, `marker_error`, `load_seconds`); models preload in a background thread; `fieldwork status` reads it.
- Charts built from Marker's extracted images (base64 PNG, filename, context windows, `Figure N` caption).
- `docker-compose.gpu.yml` and `make service-gpu` for NVIDIA GPU parsing; `marker_models` volume caches model weights.
- `make service-infra`, `make logs`, `make parse`, `make test`.

### Changed

- Qdrant and Redis moved behind the `infra` compose profile; `make service` starts Marker only, avoiding port clashes with existing instances.
- Marker published on host port `MARKER_HOST_PORT` (default 8010); `.env.example` now sets `MARKER_SERVICE_URL=http://localhost:8010` and `MARKER_PDF_ROOT=/data/pdfs`.
- Default `MARKER_SERVICE_TIMEOUT_SECONDS` raised from 120 to 600 for CPU parsing.

- Added GitHub Actions CI workflow at `.github/workflows/ci.yml` for Go tests and marker service Python syntax validation.
- Added `.gitignore` entries for local environment artifacts (`.env`, `venv/`, `bin/fieldwork`).
- Added `CHANGELOG.md` for tracking notable project changes.

### Changed

- Updated `README.md` to reflect current RSS-first harvest flow, current CLI behavior, and `MARKER_PDF_ROOT` parse-path mapping.
- Updated `ROADMAP.md` architecture and milestone details to match implemented RSS source + Redis key flow.
- Refreshed AGENTS guidance to include current environment variable and full-phase parse path behavior.

## [2026-05-08]

### Fixed

- Resolved Marker service dependency conflict by pinning `Pillow==10.4.0` to satisfy `marker-pdf==1.10.0` requirements.

### Docs

- Updated `README.md` with Marker/Pillow compatibility notes for `make service` builds.

## [2026-05-07]

### Added

- Implemented harvest and parse pipeline foundations.
- Initial project scaffolding and first commit.
