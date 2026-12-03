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
