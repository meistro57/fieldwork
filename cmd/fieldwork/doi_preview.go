package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"fieldwork/internal/crossref"
	"fieldwork/internal/openaccess"
	"fieldwork/internal/paperid"
)

type doiMetadataLookup interface {
	Fetch(context.Context, string) (*crossref.Work, error)
}

type doiAccessLookup interface {
	Resolve(context.Context, string) (*openaccess.Result, error)
}

type doiPreviewClients struct {
	Metadata doiMetadataLookup
	Access   doiAccessLookup
}

var errOAContactNotConfigured = errors.New("Europe PMC OA lookup skipped: OA resolver contact not configured (set OA_CONTACT to an external e-mail address)")

func runDOIDryRun(ctx context.Context, out io.Writer, rawDOIs, phase string) error {
	// The OA contact is a CLI/install concern only; no config surface exists yet.
	oaClient := openaccess.NewClient(&http.Client{}, "")
	return previewDOIs(ctx, out, rawDOIs, phase, doiPreviewClients{
		Metadata: crossref.NewClient(nil),
		Access:   oaClient,
	})
}

// previewDOIs resolves each DOI with metadata and optional OA lookups. Invalid
// or duplicate inputs are reported per item; the preview writes nothing.
func previewDOIs(ctx context.Context, out io.Writer, rawDOIs, phase string, clients doiPreviewClients) error {
	items, err := parseDOIItems(rawDOIs)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "dry run: DOI preview, phase=%s (no download, parse or embed)\n", phase)

	var oaErr error
	for i, item := range items {
		if item.err != nil {
			fmt.Fprintf(out, "  [%d/%d] INVALID %q: %v\n", i+1, len(items), item.raw, item.err)
			continue
		}
		ident, _ := paperid.ParseDOI(item.doi)
		canonical := strings.TrimPrefix(ident.Key, "doi:")
		if clients.Metadata == nil {
			fmt.Fprintf(out, "  [%d/%d] identity=%s ERROR metadata: client not configured\n", i+1, len(items), ident.Key)
			continue
		}
		work, err := clients.Metadata.Fetch(ctx, canonical)
		if err != nil {
			fmt.Fprintf(out, "  [%d/%d] identity=%s ERROR metadata: %v\n", i+1, len(items), ident.Key, err)
			continue
		}
		fmt.Fprintf(out, "  [%d/%d] identity=%s\n", i+1, len(items), ident.Key)
		title := strings.TrimSpace(work.Title)
		if title == "" {
			title = "(no title)"
		}
		fmt.Fprintf(out, "    title: %s\n", title)
		fmt.Fprintf(out, "    source: https://doi.org/%s\n", canonical)

		if clients.Access == nil {
			fmt.Fprintln(out, "    oa: unknown (OA resolver not configured)")
			continue
		}
		res, err := clients.Access.Resolve(ctx, canonical)
		if err != nil {
			if errors.Is(err, openaccess.ErrNotConfigured) {
				oaErr = errOAContactNotConfigured
				fmt.Fprintf(out, "    oa: unknown (%v)\n", oaErr)
				continue
			}
			fmt.Fprintf(out, "    oa: unknown (error: %v)\n", err)
			continue
		}
		if res == nil {
			fmt.Fprintln(out, "    oa: unknown (no result)")
			continue
		}
		fmt.Fprintf(out, "    oa: %s\n", res.State)
		if ev := strings.TrimSpace(res.Evidence); ev != "" {
			fmt.Fprintf(out, "    oa evidence: %s\n", ev)
		}
		if res.PDFURL != "" {
			fmt.Fprintf(out, "    oa pdf candidate: %s (not fetched)\n", res.PDFURL)
		}
	}
	if oaErr != nil {
		fmt.Fprintf(out, "warning: %v\n", oaErr)
	}
	return nil
}

type doiInputItem struct {
	raw string
	doi string
	err error
}

// parseDOIItems splits comma-separated DOIs, validates each with the shared
// normalizer and deduplicates canonically while preserving first-seen order.
func parseDOIItems(raw string) ([]doiInputItem, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, fmt.Errorf("no DOIs provided")
	}
	parts := strings.Split(trimmed, ",")
	items := make([]doiInputItem, 0, len(parts))
	seen := map[string]bool{}
	for _, part := range parts {
		value := strings.TrimSpace(part)
		if value == "" {
			return nil, fmt.Errorf("--doi contains an empty element: %q", raw)
		}
		item := doiInputItem{raw: value}
		doi, err := crossref.NormalizeDOI(value)
		if err != nil {
			item.err = err
			items = append(items, item)
			continue
		}
		item.doi = doi
		if seen[doi] {
			continue
		}
		seen[doi] = true
		items = append(items, item)
	}
	return items, nil
}
