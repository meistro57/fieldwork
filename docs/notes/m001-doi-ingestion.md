# M001 — non-arXiv DOI ingestion: coordination note

**Status: BLOCKED on candidate generation (2026-12-30).** This branch and PR
contain a design/blocker note only. No implementation is proposed here and no
code on this branch is claimed to satisfy M001.

## What this is

Coordination record for the M001 slice of Fieldwork: explicit DOI acquisition
(`--doi`) with a Crossref metadata adapter, a lawful open-access PDF resolver,
and a DOI identity namespace that preserves existing arXiv keys and point UUIDs.

The isolated implementation candidate was delegated to the G098 Crush
controller (job `ff51d5e7-5c30-4650-8d85-73bb9d8b9b76`, repo
`meistro57/fieldwork` pinned at `a4f7b6e3969b878cf1b05245b54c11fc5f9a6488`).

## Observed blocker

The Crush job **failed** before producing a candidate:

- `job.dispatch failed` at `2026-12-30T14:24:34.064Z`
  (`08:24:34 CST`), ~3m20s after dispatch (77 provider requests, ~141k tokens).
- Error: `CrushExecutorError: Crush run ended with error: bad request:
  {"error": "messages must be a list of 1..200 messages"}`
  — a provider request-protocol failure inside the sandbox, not a code or test
  failure.
- Ledger facts: job state `failed`; `results` table 0 rows for the job;
  `retained_workspaces` 0 rows; `workspaces/` directory empty.
- Because the controller cleaned up the worktree, there is **no diff, export,
  or candidate** to review or test. The durable ledger and audit log are the
  only surviving record of the attempt.

Consequence: M001 has no candidate at this time. Per the task boundary, the
isolated workspace is not accessed directly and no implementation was written
to replace the failed job.

## Confirmed design (read from pinned `a4f7b6e`, not yet implemented)

Verified against `AGENTS.md`, `cmd/fieldwork/dig.go`, `internal/harvester`,
`internal/arxiv`, `internal/qdrant`, `internal/ingest`:

- **Identity.** Redis keys are `fieldwork:paper:{arxiv_id}:{status,meta}`;
  Qdrant point IDs are `qdrant.PointID(id, "text"|"abstract"|"chart", index)`
  (a v5 UUID from its parts). Any DOI identity must be an explicit, stable
  namespace embedded in `id` (e.g. `doi:10.1103/PhysRevLett.123.456789`),
  distinct from arXiv spellings, so existing arXiv keys/UUIDs are untouched and
  never overwritten. Never synthesise an arXiv ID for a DOI-only paper.
- **Selector.** `dig` already has mutually exclusive `--arxiv-id` / `--query`
  selectors and `--dry-run` preview (`cmd/fieldwork/dig.go`). `--doi` should
  join that mutual-exclusion set and follow the same `--dry-run` contract
  (metadata only, no writes).
- **Source shape.** `harvester.PaperSource` is `FetchLatest(ctx, categories,
  limit)`. Targeted acquisition already uses `PapersByIDsFetcher`
  (`FetchByIDs(ctx, ids)`), so a DOI adapter naturally provides an
  explicit-ID fetch path rather than fake an RSS/`FetchLatest` list.
- **Per-item failure.** M001 requires failing per item, not the whole batch,
  for mixed/bad identifiers — matching the existing harvest result counters
  (`Total/Downloaded/Skipped/Completed/Failed`).
- **Provenance.** `arxiv.Paper` has no DOI/source-URL fields today; a candidate
  must add source DOI + resolved PDF URL provenance and validate the resolved
  content is actually a PDF before caching.
- **Lawful OA only.** Crossref gives metadata; the PDF resolver must use PMC,
  publisher open-access, or another explicitly open licence. No paywall
  bypass. Injectable HTTP for deterministic fixture tests; no live services,
  no corpus mutation, no secret use, no re-embedding.

## What remains

1. **Controller/Eli:** re-run or re-authorize the Crush job (the failure is a
   provider protocol error — needs a fresh job, not a patch to this note).
2. **Grommet (review):** when a candidate is exported/produced, independently
   inspect the diff, run the reviewer test commands in this environment, and
   then push it to a feature branch for review.
3. **Not in scope here:** the catalog/collection integrity mismatch noted at
   `a4f7b6e` and chart caption gaps are tracked separately as follow-ups.

## Attribution

- Task: Mark (via Eli) — Fieldwork M001 coordination, event `1798640669697-0`.
- Candidate author: G098 Crush controller job
  `ff51d5e7-5c30-4650-8d85-73bb9d8b9b76` (failed).
- This note: Grommet, from a read-only inspection of the controller ledger and
  a pinned clone of `meistro57/fieldwork@a4f7b6e`.
