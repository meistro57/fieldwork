package doiwork

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"testing"

	"fieldwork/internal/crossref"
	"fieldwork/internal/openaccess"
)

type fakeMetadata struct {
	work *crossref.Work
	err  error
	doi  string
	n    int
}

func (f *fakeMetadata) Fetch(_ context.Context, doi string) (*crossref.Work, error) {
	f.n++
	f.doi = doi
	return f.work, f.err
}

type fakeOA struct {
	result *openaccess.Result
	err    error
	doi    string
	n      int
}

func (f *fakeOA) Resolve(_ context.Context, doi string) (*openaccess.Result, error) {
	f.n++
	f.doi = doi
	return f.result, f.err
}

type fakePDF struct {
	data   []byte
	err    error
	calls  int
	result *openaccess.Result
}

func (f *fakePDF) Download(_ context.Context, result *openaccess.Result) ([]byte, error) {
	f.calls++
	f.result = result
	return f.data, f.err
}

func foundOA() *openaccess.Result {
	return &openaccess.Result{
		State:        openaccess.StateFound,
		DOI:          "10.1000/abc",
		IsOpenAccess: true,
		PDFURL:       "https://europepmc.org/articles/PMC1/pdf",
		Evidence:     "open access link on europepmc",
	}
}

func newAcquire(pdf []byte) (*Acquire, *fakeMetadata, *fakeOA, *fakePDF) {
	meta := &fakeMetadata{work: &crossref.Work{DOI: "10.1000/abc", Title: "T"}}
	oa := &fakeOA{result: foundOA()}
	down := &fakePDF{data: pdf}
	return &Acquire{Metadata: meta, OA: oa, PDF: down}, meta, oa, down
}

func TestAcquireSuccess(t *testing.T) {
	pdf := []byte("%PDF-1.7 test")
	a, meta, oa, down := newAcquire(pdf)

	got, err := a.Run(context.Background(), "https://doi.org/10.1000/ABC")
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if meta.doi != "10.1000/abc" || oa.doi != "10.1000/abc" {
		t.Fatalf("providers got DOIs %q and %q", meta.doi, oa.doi)
	}
	if got.DOI != "10.1000/abc" || got.PaperID != "doi:10.1000/abc" {
		t.Fatalf("identity = %q / %q", got.DOI, got.PaperID)
	}
	if got.Status != StatusComplete {
		t.Fatalf("status = %q", got.Status)
	}
	if got.Metadata == nil || got.OA != oa.result {
		t.Fatal("missing metadata or OA evidence")
	}
	if down.calls != 1 || down.result != oa.result {
		t.Fatalf("download calls = %d", down.calls)
	}
	if string(got.PDF) != string(pdf) {
		t.Fatalf("PDF = %q", got.PDF)
	}
	sum := sha256.Sum256(pdf)
	if got.SHA256 != hex.EncodeToString(sum[:]) {
		t.Fatalf("SHA256 = %q", got.SHA256)
	}
}

func TestAcquireNonOASkip(t *testing.T) {
	cases := []struct {
		name string
		oa   *openaccess.Result
	}{
		{"not open access state", &openaccess.Result{State: openaccess.StateNotOpenAccess, DOI: "10.1000/abc"}},
		{"found without flag", &openaccess.Result{State: openaccess.StateFound, DOI: "10.1000/abc", PDFURL: "https://europepmc.org/x", Evidence: "e"}},
		{"found without evidence", &openaccess.Result{State: openaccess.StateFound, DOI: "10.1000/abc", IsOpenAccess: true, PDFURL: "https://europepmc.org/x"}},
		{"unknown", &openaccess.Result{State: openaccess.StateUnknown, DOI: "10.1000/abc"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a, meta, oa, down := newAcquire([]byte("%PDF-1.7"))
			oa.result = tc.oa

			got, err := a.Run(context.Background(), "doi:10.1000/ABC")
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			if down.calls != 0 {
				t.Fatalf("download called %d times", down.calls)
			}
			if meta.n != 1 || oa.n != 1 {
				t.Fatalf("provider calls = %d/%d", meta.n, oa.n)
			}
			if got.Status != StatusNotOpenAccess {
				t.Fatalf("status = %q", got.Status)
			}
			if got.PDF != nil || got.SHA256 != "" {
				t.Fatal("skip must not carry PDF or hash")
			}
			if got.Metadata == nil || got.OA != tc.oa {
				t.Fatal("skip must still return metadata and OA evidence")
			}
		})
	}
}

func TestAcquireMetadataError(t *testing.T) {
	boom := errors.New("boom")
	a, meta, oa, down := newAcquire([]byte("%PDF-1.7"))
	meta.err = boom

	got, err := a.Run(context.Background(), "10.1000/abc")
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want metadata error", err)
	}
	if got != nil {
		t.Fatalf("result = %+v, want nil", got)
	}
	if oa.n != 0 || down.calls != 0 {
		t.Fatalf("downstream called: oa=%d pdf=%d", oa.n, down.calls)
	}
}

func TestAcquireCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	a, meta, oa, down := newAcquire([]byte("%PDF-1.7"))
	got, err := a.Run(ctx, "10.1000/abc")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if got != nil {
		t.Fatalf("result = %+v, want nil", got)
	}
	if meta.n != 0 || oa.n != 0 || down.calls != 0 {
		t.Fatalf("providers called after cancel: meta=%d oa=%d pdf=%d", meta.n, oa.n, down.calls)
	}
}

func TestAcquireDownloadFailureKeepsPartialEvidence(t *testing.T) {
	boom := errors.New("pdf boom")
	a, _, oa, down := newAcquire(nil)
	down.err = boom

	got, err := a.Run(context.Background(), "10.1000/abc")
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want wrapped pdf error", err)
	}
	if got == nil {
		t.Fatal("failure result = nil, want partial result carrying metadata and OA evidence")
	}
	if got.Status != StatusFailed {
		t.Fatalf("status = %q, want %q", got.Status, StatusFailed)
	}
	if got.Metadata == nil || got.OA != oa.result {
		t.Fatal("partial result must keep metadata and OA evidence")
	}
	if got.PDF != nil || got.SHA256 != "" {
		t.Fatal("failed download must not carry PDF bytes or hash")
	}
}

func TestAcquireMalformedDOIStopsBeforeProviders(t *testing.T) {
	a, meta, oa, down := newAcquire([]byte("%PDF-1.7"))
	got, err := a.Run(context.Background(), "not a doi")
	if err == nil {
		t.Fatal("malformed DOI returned nil error")
	}
	if got != nil {
		t.Fatalf("result = %+v, want nil", got)
	}
	if meta.n != 0 || oa.n != 0 || down.calls != 0 {
		t.Fatalf("providers called for malformed DOI: meta=%d oa=%d pdf=%d", meta.n, oa.n, down.calls)
	}
}

func TestAcquireNilProvider(t *testing.T) {
	a := &Acquire{}
	got, err := a.Run(context.Background(), "10.1000/abc")
	if !errors.Is(err, ErrNilProvider) {
		t.Fatalf("err = %v, want ErrNilProvider", err)
	}
	if got != nil {
		t.Fatalf("result = %+v, want nil", got)
	}
}
