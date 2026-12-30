# paperid integration contract

`internal/paperid` is the isolated, pure identity boundary for DOI papers. It
performs no I/O and changes no existing storage, CLI, ingestion, Qdrant, or
Redis behavior.

## Exports

- `ParseDOI(raw) (ID, error)` normalizes case/wrappers and returns
  `Kind: KindDOI`, `Key: "doi:"+lowercaseDOI`,
  `FileName: "doi%3A"+percent-encoded-rest`.
- `ParseArxiv(raw) (ID, error)` validates an arXiv ID and returns
  `Kind: KindArxiv`, `Key: "arxiv:"+originalID` (slash and version suffix
  preserved), `FileName: "arxiv%3A"+percent-encoded-rest`. New-style IDs must
  be versioned (`2401.12345v1`); a legacy archive ID may omit the version
  (`gr-qc/0002034`), matching `internal/arxiv.FileName` and
  `scripts/gen_catalog.py`. `v0` is rejected.
- `Parse(raw) (ID, error)` shape-classifies untyped input and rejects
  ambiguous or malformed values.
- `ParseAs(kind, raw)` / `ParseAt(kind, raw)` validate provider-tagged input
  without guessing.
- `FileNameFor(key)` returns the same filename fragment for a namespaced
  canonical key.

## Error contract

- `ErrMalformed`: empty/control/traversal input or invalid DOI/arXiv syntax.
- `ErrAmbiguous`: unqualified or kind-conflicting identifiers, and inputs
  matching neither kind.
- `ErrUnknownKind`: unset `Kind`.
- Wrapped with `%w`, so callers should use `errors.Is`.

## Stability guarantees

- DOI aliases (case, leading/trailing ASCII spaces, `doi:`, `doi.org`,
  `dx.doi.org`, http/https) collapse to one `Key` and `FileName`.
- A DOI key/filename can never equal an arXiv key/filename or a legacy arXiv
  filename (`2401.12345v1`, `hep-th_0002034v2`): namespaces are explicit and
  encoded filenames are flat and path-safe. DOI suffixes that are only dots,
  or begin/end with one, are rejected (a trailing dot is silently stripped by
  Windows; `.`/`..` are path segments).
- Existing versioned arXiv strings and `qdrant.PointID` inputs are unchanged.
  Callers migrating DOI papers must pass the new canonical key where they
  currently pass an arXiv ID and must not rewrite existing arXiv point IDs or
  legacy filenames.

## Reviewer command (run where Go toolchain is available)

```sh
gofmt -l internal/paperid && go build ./... && go test ./internal/paperid ./internal/arxiv ./internal/qdrant
```
