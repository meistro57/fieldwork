# FIELDWORK Research Library (static site)

Deterministic static catalog of verified ingested papers, generated from the
local `fieldwork` Qdrant collection.

## Regenerate

```bash
python3 scripts/gen_catalog.py   # emits site/papers.json
python3 scripts/gen_index.py     # emits site/index.html
```

`gen_catalog.py` reads the `fieldwork` collection read-only (no vectors, no
writes) and aggregates one record per `arxiv_id` with title, authors,
categories, submitted/ingested dates, abstract summary, official abs/PDF links,
embedding provenance, and per-lane point counts.

`index.html` is self-contained: it fetches `papers.json` client-side and provides
search (title/authors/categories/summary) and category filtering. No browser
Qdrant access, no fulltext, no secrets, no private paths.

## Provenance

- Source of truth: the `fieldwork` Qdrant collection (3072d Cosine,
  `google/gemini-embedding-2`).
- Each paper record carries `ingested_at`, `embedding_model`, and per-lane
  (`text_chunk`/`abstract`/`chart`) counts, so provenance is preserved without
  shipping vectors or fulltext.

## Integrity caveat — read before regenerating (2026-12-04)

The committed catalog and the live collection are **not** in sync on the current
host, and `gen_catalog.py` cannot tell you so.

- Published: 58 papers. Live `fieldwork` collection at `127.0.0.1:6333`:
  13 distinct `arxiv_id`s / 1088 points.
- Regenerating on this host would therefore **replace 58 entries with 13 and
  drop 57 published records**. `scripts/publish_site.sh` would commit that
  automatically, because a changed catalog is what it is designed to publish.
- Checking the catalog against Redis now: 55 of the 58 published IDs have no
  `fieldwork:paper:<id>:status` key here at all; 2 are `failed`
  (`2612.02583v1`, `2612.02594v1`, both `parse_error: pdf missing`) yet appear
  in the published file as `verified`.

Why this is not caught: `verified`, `verified_status` and `embedded_at` are
copies of the Redis values made **at generation time**. `validate_catalog()`
reads those copies, so a published file that claims `done` validates forever
regardless of what is true later. The check confirms the file is internally
consistent, not that the library still exists.

Two consequences worth keeping straight:

1. A committed `papers.json` is a **record of what was verified when it was
   generated**, not a live claim about the collection. Re-publishing from a
   different or reset collection is what turns that record into a false claim.
2. Until the 58 are reconciled against a live source, treat
   `scripts/publish_site.sh` on this host as unsafe without first diffing the
   regenerated catalog against the committed one.
