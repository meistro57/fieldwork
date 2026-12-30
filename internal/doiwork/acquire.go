// Package doiwork orchestrates the single-paper DOI acquisition pipeline:
// Crossref metadata, Europe PMC open-access resolution, and confirmed-OA PDF
// download. It performs no I/O itself; all providers are injected.
package doiwork

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"fieldwork/internal/crossref"
	"fieldwork/internal/openaccess"
	"fieldwork/internal/paperid"
)

// Status is the terminal outcome of one paper's acquisition.
type Status string

const (
	// StatusComplete means confirmed OA and a validated PDF was downloaded.
	StatusComplete Status = "complete"
	// StatusNotOpenAccess means metadata resolved but the paper is not
	// confirmed open access; no PDF was requested.
	StatusNotOpenAccess Status = "not_open_access"
	// StatusFailed means acquisition was attempted but a later step failed.
	// The Result still carries the metadata and OA evidence gathered so far
	// so a manifest can record partial provenance.
	StatusFailed Status = "failed"
)

var (
	// ErrNilProvider is returned when an injected provider is missing.
	ErrNilProvider = errors.New("doiwork: nil provider")
)

// MetadataFetcher fetches Crossref metadata for a normalized DOI.
type MetadataFetcher interface {
	Fetch(ctx context.Context, rawDOI string) (*crossref.Work, error)
}

// OAResolver resolves open-access evidence for a normalized DOI.
type OAResolver interface {
	Resolve(ctx context.Context, rawDOI string) (*openaccess.Result, error)
}

// PDFDownloader downloads a confirmed open-access PDF.
type PDFDownloader interface {
	Download(ctx context.Context, result *openaccess.Result) ([]byte, error)
}

// Acquire is the pure orchestration over injected providers.
type Acquire struct {
	Metadata MetadataFetcher
	OA       OAResolver
	PDF      PDFDownloader
}

// Result is the typed outcome for one paper. PDF and SHA256 are set only
// when Status is StatusComplete.
type Result struct {
	DOI      string
	PaperID  string
	Metadata *crossref.Work
	OA       *openaccess.Result
	Status   Status
	PDF      []byte
	SHA256   string
}

// Validate checks the injected providers.
func (a *Acquire) Validate() error {
	if a == nil || a.Metadata == nil || a.OA == nil || a.PDF == nil {
		return ErrNilProvider
	}
	return nil
}

// Run acquires one paper. It returns typed metadata and OA evidence even
// when the paper is skipped as not open access. Errors from providers are
// propagated unchanged.
func (a *Acquire) Run(ctx context.Context, rawDOI string) (*Result, error) {
	if err := a.Validate(); err != nil {
		return nil, err
	}
	if ctx == nil {
		return nil, errors.New("doiwork: nil context")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	id, err := paperid.ParseDOI(rawDOI)
	if err != nil {
		return nil, err
	}
	doi := strings.TrimPrefix(id.Key, "doi:")

	work, err := a.Metadata.Fetch(ctx, doi)
	if err != nil {
		return nil, fmt.Errorf("doiwork: metadata: %w", err)
	}
	if work == nil {
		return nil, errors.New("doiwork: metadata: empty result")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	oa, err := a.OA.Resolve(ctx, doi)
	if err != nil {
		return nil, fmt.Errorf("doiwork: open access: %w", err)
	}
	if oa == nil {
		return nil, errors.New("doiwork: open access: empty result")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	res := &Result{
		DOI:      doi,
		PaperID:  id.Key,
		Metadata: work,
		OA:       oa,
	}
	if !confirmed(oa) {
		res.Status = StatusNotOpenAccess
		return res, nil
	}

	pdf, err := a.PDF.Download(ctx, oa)
	if err != nil {
		res.Status = StatusFailed
		return res, fmt.Errorf("doiwork: pdf: %w", err)
	}
	if err := ctx.Err(); err != nil {
		res.Status = StatusFailed
		return res, err
	}
	if len(pdf) == 0 {
		res.Status = StatusFailed
		return res, errors.New("doiwork: pdf: empty download")
	}
	sum := sha256.Sum256(pdf)
	res.Status = StatusComplete
	res.PDF = pdf
	res.SHA256 = hex.EncodeToString(sum[:])
	return res, nil
}

func confirmed(oa *openaccess.Result) bool {
	return oa.State == openaccess.StateFound &&
		oa.IsOpenAccess &&
		strings.TrimSpace(oa.Evidence) != "" &&
		strings.TrimSpace(oa.PDFURL) != ""
}
