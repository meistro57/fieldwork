package main

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"fieldwork/internal/crossref"
	"fieldwork/internal/openaccess"
)

type fakeDOIMetadata struct {
	works map[string]*crossref.Work
	errs  map[string]error
	asked []string
}

func (f *fakeDOIMetadata) Fetch(_ context.Context, doi string) (*crossref.Work, error) {
	f.asked = append(f.asked, doi)
	if err := f.errs[doi]; err != nil {
		return nil, err
	}
	if w, ok := f.works[doi]; ok {
		return w, nil
	}
	return nil, errors.New("not found")
}

type fakeDOIAccess struct {
	results map[string]*openaccess.Result
	errs    map[string]error
	asked   []string
}

func (f *fakeDOIAccess) Resolve(_ context.Context, doi string) (*openaccess.Result, error) {
	f.asked = append(f.asked, doi)
	if err := f.errs[doi]; err != nil {
		return nil, err
	}
	if r, ok := f.results[doi]; ok {
		return r, nil
	}
	return &openaccess.Result{State: openaccess.StateNotFound, DOI: doi, Evidence: "no record for this DOI"}, nil
}

func TestDigDOIRejectsWithoutDryRunAndConflicts(t *testing.T) {
	t.Parallel()
	cfg := testConfig()
	cfg.RedisURL = "redis://127.0.0.1:1"
	cases := [][]string{
		{"--doi", "10.5555/abc.1"},
		{"--doi", "10.5555/abc.1", "--arxiv-id", "2401.12345", "--dry-run"},
		{"--doi", "10.5555/abc.1", "--query", "reservoir", "--dry-run"},
		{"--doi", "10.5555/abc.1", "--category", "quant-ph", "--dry-run"},
	}
	for _, args := range cases {
		cmd := newDigCommand(cfg)
		cmd.SetArgs(args)
		cmd.SetOut(&bytes.Buffer{})
		cmd.SetErr(&bytes.Buffer{})
		if err := cmd.Execute(); err == nil {
			t.Fatalf("%v: expected an error", args)
		}
	}
	flag := newDigCommand(cfg).Flags().Lookup("doi")
	if flag == nil {
		t.Fatal("doi flag missing")
	}
}

func TestParseDOIItemsDedupsAndReportsInvalid(t *testing.T) {
	t.Parallel()
	items, err := parseDOIItems(" https://doi.org/10.5555/ABC.1, 10.5555/abc.1, nope, doi:10.5555/def.2 ")
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 3 {
		t.Fatalf("items = %#v, want 3 (one duplicate dropped)", items)
	}
	if items[0].doi != "10.5555/abc.1" || items[1].err == nil || items[2].doi != "10.5555/def.2" {
		t.Fatalf("unexpected items: %#v", items)
	}
	if _, err := parseDOIItems("10.5555/abc.1,,10.5555/def.2"); err == nil {
		t.Fatal("expected empty element error")
	}
}

func TestDOIPreviewOutputsMetadataAndOAEvidence(t *testing.T) {
	t.Parallel()
	meta := &fakeDOIMetadata{works: map[string]*crossref.Work{
		"10.5555/abc.1": {DOI: "10.5555/abc.1", Title: "A DOI Paper"},
	}}
	oa := &fakeDOIAccess{results: map[string]*openaccess.Result{
		"10.5555/abc.1": {
			State:    openaccess.StateFound,
			DOI:      "10.5555/abc.1",
			Evidence: "Europe PMC lists an open-access PDF at PMC",
			PDFURL:   "https://europepmc.test/pdf/1",
		},
	}}
	var out bytes.Buffer
	in := "https://doi.org/10.5555/ABC.1, 10.5555/abc.1, bad-doi"
	if err := previewDOIs(context.Background(), &out, in, "harvest", doiPreviewClients{Metadata: meta, Access: oa}); err != nil {
		t.Fatal(err)
	}
	text := out.String()
	for _, want := range []string{
		"dry run: DOI preview, phase=harvest",
		"identity=doi:10.5555/abc.1",
		"title: A DOI Paper",
		"source: https://doi.org/10.5555/abc.1",
		"oa: found",
		"oa evidence: Europe PMC lists an open-access PDF at PMC",
		"oa pdf candidate: https://europepmc.test/pdf/1 (not fetched)",
		`INVALID "bad-doi"`,
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("output missing %q:\n%s", want, text)
		}
	}
	if len(meta.asked) != 1 || meta.asked[0] != "10.5555/abc.1" {
		t.Fatalf("metadata asked = %v, want one canonical deduped lookup", meta.asked)
	}
	if len(oa.asked) != 1 || oa.asked[0] != "10.5555/abc.1" {
		t.Fatalf("OA asked = %v", oa.asked)
	}
	if strings.Contains(text, "arxiv") || strings.Contains(text, "arXiv") {
		t.Fatalf("preview must not invent an arXiv ID:\n%s", text)
	}
}

func TestDOIPreviewPerItemErrorsAndMissingContact(t *testing.T) {
	t.Parallel()
	meta := &fakeDOIMetadata{
		works: map[string]*crossref.Work{
			"10.5555/ok.1": {DOI: "10.5555/ok.1", Title: "OK"},
		},
		errs: map[string]error{"10.5555/gone.1": errors.New("crossref: 404")},
	}
	oa := &fakeDOIAccess{results: map[string]*openaccess.Result{
		"10.5555/ok.1": {State: openaccess.StateNotOpenAccess, DOI: "10.5555/ok.1", Evidence: "Europe PMC does not flag this record as open access"},
	}}
	var out bytes.Buffer
	in := "10.5555/gone.1, 10.5555/ok.1"
	if err := previewDOIs(context.Background(), &out, in, "parse", doiPreviewClients{Metadata: meta, Access: oa}); err != nil {
		t.Fatal(err)
	}
	text := out.String()
	for _, want := range []string{
		"identity=doi:10.5555/gone.1 ERROR metadata: crossref: 404",
		"identity=doi:10.5555/ok.1",
		"oa: not_open_access",
		"oa evidence: Europe PMC does not flag this record as open access",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("output missing %q:\n%s", want, text)
		}
	}

	// A resolver without a configured contact yields an explicit warning rather
	// than pretending the article is not open access.
	resolver := openaccess.NewClient(nil, "")
	var buf bytes.Buffer
	metaOK := &fakeDOIMetadata{works: map[string]*crossref.Work{
		"10.5555/ok.1": {DOI: "10.5555/ok.1", Title: "OK"},
	}}
	if err := previewDOIs(context.Background(), &buf, "10.5555/ok.1", "embed", doiPreviewClients{Metadata: metaOK, Access: resolver}); err != nil {
		t.Fatal(err)
	}
	got := buf.String()
	if !strings.Contains(got, "oa: unknown") || !strings.Contains(got, "OA resolver contact not configured") {
		t.Fatalf("missing contact warning:\n%s", got)
	}
	if strings.Contains(got, "not_open_access") {
		t.Fatalf("unconfigured resolver must not claim not open access:\n%s", got)
	}
}
