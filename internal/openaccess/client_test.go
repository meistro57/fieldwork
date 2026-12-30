package openaccess

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func httpStatusLine(status int) string {
	if text := http.StatusText(status); text != "" {
		return strconv.Itoa(status) + " " + text
	}
	return strconv.Itoa(status)
}

func newMockClient(status int, body string, capture func(*http.Request)) *Client {
	client := NewClient(&http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if capture != nil {
			capture(req)
		}
		if err := req.Context().Err(); err != nil {
			return nil, err
		}
		return &http.Response{
			StatusCode: status,
			Status:     httpStatusLine(status),
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader(body)),
			Request:    req,
		}, nil
	})}, "resolver@example.org")
	client.BaseURL = "https://europepmc.test/rest"
	client.UserAgent = "fieldwork/test"
	return client
}

const foundBody = `{
	"hitCount": 1,
	"resultList": [
		{
			"id": "PMC1234567",
			"source": "PMC",
			"pmid": "12345678",
			"pmcid": "PMC1234567",
			"doi": "10.5555/AbC.1",
			"title": " A Test Paper ",
			"isOpenAccess": "Y",
			"fullTextUrlList": {
				"fullTextUrl": [
					{"availability":"Subscription Required","documentStyle":"pdf","site":"DOI","url":"https://doi.org/10.5555/abc.1"},
					{"availability":"Open access","documentStyle":"pdf","site":"EuropePMC","url":"https://europepmc.test/articles/PMC1234567/bin/paper.pdf"},
					{"availability":"Open access","documentStyle":"html","site":"EuropePMC","url":"https://europepmc.test/articles/PMC1234567"}
				]
			}
		}
	]
}`

func TestResolveFoundExactDOIsAndRequest(t *testing.T) {
	var gotReq *http.Request
	client := newMockClient(http.StatusOK, foundBody, func(req *http.Request) { gotReq = req })
	result, err := client.Resolve(context.Background(), "https://doi.org/10.5555/ABC.1")
	if err != nil {
		t.Fatal(err)
	}
	if result.State != StateFound || result.PDFURL != "https://europepmc.test/articles/PMC1234567/bin/paper.pdf" {
		t.Fatalf("result = %#v", result)
	}
	if result.DOI != "10.5555/abc.1" || result.Title != "A Test Paper" || result.PMCID != "PMC1234567" || result.PMID != "12345678" || !result.IsOpenAccess {
		t.Fatalf("metadata = %#v", result)
	}
	if gotReq == nil {
		t.Fatal("request was not made")
	}
	if gotReq.Method != http.MethodGet || gotReq.URL.Path != "/rest/search" {
		t.Fatalf("request = %s %s", gotReq.Method, gotReq.URL)
	}
	q := gotReq.URL.Query()
	if q.Get("query") != `DOI:"10.5555/abc.1"` || q.Get("format") != "json" || q.Get("resultType") != "core" || q.Get("email") != "resolver@example.org" {
		t.Fatalf("query = %v", q)
	}
	if gotReq.Header.Get("Accept") != "application/json" || gotReq.Header.Get("User-Agent") != "fieldwork/test" {
		t.Fatalf("headers = %#v", gotReq.Header)
	}
}

func TestResolveNotFoundIsDistinctFromUnknown(t *testing.T) {
	client := newMockClient(http.StatusOK, `{"hitCount":0,"resultList":[]}`, nil)
	result, err := client.Resolve(context.Background(), "10.1234/missing")
	if err != nil {
		t.Fatal(err)
	}
	if result.State != StateNotFound || result.PDFURL != "" {
		t.Fatalf("result = %#v", result)
	}
}

func TestResolveNotOpenAccess(t *testing.T) {
	body := `{"hitCount":1,"resultList":[{"doi":"10.1234/closed","title":"Closed","isOpenAccess":"N","fullTextUrlList":{"fullTextUrl":[{"availability":"Open access","documentStyle":"pdf","site":"EuropePMC","url":"https://europepmc.test/a.pdf"}]}}]}`
	client := newMockClient(http.StatusOK, body, nil)
	result, err := client.Resolve(context.Background(), "10.1234/closed")
	if err != nil {
		t.Fatal(err)
	}
	if result.State != StateNotOpenAccess || result.PDFURL != "" || result.IsOpenAccess {
		t.Fatalf("result = %#v", result)
	}
}

func TestResolveUpstreamAndPayloadProblemsAreUnknown(t *testing.T) {
	cases := map[string]string{
		"invalid json":        `{not-json`,
		"missing resultList":  `{"hitCount":0}`,
		"mismatched identity": `{"hitCount":1,"resultList":[{"doi":"10.1234/other","isOpenAccess":"Y"}]}`,
		"missing doi":         `{"hitCount":1,"resultList":[{"isOpenAccess":"Y"}]}`,
		"ambiguous identity":  `{"hitCount":2,"resultList":[{"doi":"10.1234/wanted"},{"doi":"10.1234/WANTED"}]}`,
		"oa without pdf":      `{"hitCount":1,"resultList":[{"doi":"10.1234/wanted","isOpenAccess":"Y"}]}`,
		"oa without safe url": `{"hitCount":1,"resultList":[{"doi":"10.1234/wanted","isOpenAccess":"Y","fullTextUrlList":{"fullTextUrl":[{"availability":"Open access","documentStyle":"pdf","site":"EuropePMC","url":"http://europepmc.test/a.pdf"}]}}]}`,
	}
	for name, body := range cases {
		client := newMockClient(http.StatusOK, body, nil)
		result, err := client.Resolve(context.Background(), "10.1234/wanted")
		if err != nil {
			t.Fatalf("%s: unexpected error %v", name, err)
		}
		if result.State != StateUnknown || result.PDFURL != "" {
			t.Fatalf("%s: result = %#v; want StateUnknown", name, result)
		}
	}

	for _, status := range []int{http.StatusInternalServerError, http.StatusBadRequest, http.StatusTooManyRequests, http.StatusFound} {
		client := newMockClient(status, foundBody, nil)
		result, err := client.Resolve(context.Background(), "10.1234/wanted")
		if err != nil {
			t.Fatalf("status %d: unexpected error %v", status, err)
		}
		if result.State != StateUnknown {
			t.Fatalf("status %d: result = %#v; want StateUnknown", status, result)
		}
	}
}

func TestResolveTransportFailureIsUnknown(t *testing.T) {
	client := NewClient(&http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("connection refused")
	})}, "resolver@example.org")
	client.BaseURL = "https://europepmc.test/rest"
	result, err := client.Resolve(context.Background(), "10.1234/wanted")
	if err != nil {
		t.Fatal(err)
	}
	if result.State != StateUnknown || !strings.Contains(result.Evidence, "connection refused") {
		t.Fatalf("result = %#v", result)
	}
}

func TestResolveRejectsFuzzyRecordAndPublisherLink(t *testing.T) {
	// A returned record with a different DOI must never be relabelled.
	fuzzy := `{"hitCount":1,"resultList":[{"doi":"10.1234/other","isOpenAccess":"Y","fullTextUrlList":{"fullTextUrl":[{"availability":"Open access","documentStyle":"pdf","site":"EuropePMC","url":"https://europepmc.test/other.pdf"}]}}]}`
	client := newMockClient(http.StatusOK, fuzzy, nil)
	result, err := client.Resolve(context.Background(), "10.1234/wanted")
	if err != nil {
		t.Fatal(err)
	}
	if result.State != StateUnknown || result.PDFURL != "" {
		t.Fatalf("fuzzy result = %#v; want StateUnknown", result)
	}

	// OA record whose only PDF link is a publisher DOI (not explicit OA).
	publisher := `{"hitCount":1,"resultList":[{"doi":"10.1234/wanted","isOpenAccess":"Y","fullTextUrlList":{"fullTextUrl":[{"availability":"Subscription Required","documentStyle":"pdf","site":"DOI","url":"https://doi.org/10.1234/wanted"}]}}]}`
	client = newMockClient(http.StatusOK, publisher, nil)
	result, err = client.Resolve(context.Background(), "10.1234/wanted")
	if err != nil {
		t.Fatal(err)
	}
	if result.State != StateUnknown || result.PDFURL != "" {
		t.Fatalf("publisher result = %#v; want StateUnknown", result)
	}
}

func TestResolveRequiresConfiguredClientAndValidDOI(t *testing.T) {
	var nilClient *Client
	if _, err := nilClient.Resolve(context.Background(), "10.1234/wanted"); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("nil client error = %v", err)
	}
	noHTTP := NewClient(nil, "resolver@example.org")
	if _, err := noHTTP.Resolve(context.Background(), "10.1234/wanted"); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("nil http error = %v", err)
	}
	for _, contact := range []string{"", "not-an-email", "user@localhost", "user@127.0.0.1"} {
		client := newMockClient(http.StatusOK, `{}`, nil)
		client.Contact = contact
		if _, err := client.Resolve(context.Background(), "10.1234/wanted"); !errors.Is(err, ErrNotConfigured) {
			t.Fatalf("contact %q error = %v; want ErrNotConfigured", contact, err)
		}
	}
	client := newMockClient(http.StatusOK, `{}`, nil)
	if _, err := client.Resolve(context.Background(), "not-a-doi"); !errors.Is(err, ErrInvalidDOI) {
		t.Fatalf("invalid DOI error = %v; want ErrInvalidDOI", err)
	}
	// Validator identifiers contain quotes; they must not reach the query.
	gotQuery := "<none>"
	client = newMockClient(http.StatusOK, `{"hitCount":0,"resultList":[]}`, func(req *http.Request) { gotQuery = req.URL.Query().Get("query") })
	if _, err := client.Resolve(context.Background(), `10.1234/a" OR x:y`); !errors.Is(err, ErrInvalidDOI) {
		t.Fatalf("quote DOI error = %v; want ErrInvalidDOI", err)
	}
	if gotQuery != "<none>" {
		t.Fatalf("rejected DOI reached the API as %q", gotQuery)
	}
}

func TestResolveCancelledContextIsUnknown(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	client := newMockClient(http.StatusOK, foundBody, nil)
	result, err := client.Resolve(ctx, "10.1234/wanted")
	if err != nil {
		t.Fatal(err)
	}
	if result.State != StateUnknown {
		t.Fatalf("result = %#v; want StateUnknown", result)
	}
}

func TestResolveRejectsOversizedBody(t *testing.T) {
	client := newMockClient(http.StatusOK, foundBody, nil)
	client.MaxBody = 16
	result, err := client.Resolve(context.Background(), "10.5555/abc.1")
	if err != nil {
		t.Fatal(err)
	}
	if result.State != StateUnknown {
		t.Fatalf("result = %#v; want StateUnknown", result)
	}
}

func TestResolveExactRecordWithOtherFuzzyRecords(t *testing.T) {
	body := `{"hitCount":2,"resultList":[
		{"doi":"10.1234/other","isOpenAccess":"Y","fullTextUrlList":{"fullTextUrl":[{"availability":"Open access","documentStyle":"pdf","site":"EuropePMC","url":"https://europepmc.test/other.pdf"}]}},
		{"doi":"10.1234/WANTED","isOpenAccess":"1","fullTextUrlList":{"fullTextUrl":[{"availability":"Free","documentStyle":"PDF","site":"PMC","url":"https://pmc.ncbi.nlm.nih.gov/articles/PMC1/paper.pdf"}]}}
	]}`
	client := newMockClient(http.StatusOK, body, nil)
	result, err := client.Resolve(context.Background(), "10.1234/wanted")
	if err != nil {
		t.Fatal(err)
	}
	if result.State != StateFound || result.PDFURL != "https://pmc.ncbi.nlm.nih.gov/articles/PMC1/paper.pdf" {
		t.Fatalf("result = %#v", result)
	}
}

func TestSelectPDFSkipsUnsafeLinkBeforeGoodOne(t *testing.T) {
	list := fullTextURLList{FullTextURL: []fullTextLink{
		{DocumentStyle: "pdf", Site: "EuropePMC", Availability: "Open access", URL: "https://127.0.0.1/paper.pdf"},
		{DocumentStyle: "pdf", Site: "EuropePMC", Availability: "Open access", URL: "https://user:pw@europepmc.test/paper.pdf"},
		{DocumentStyle: "pdf", Site: "EuropePMC", Availability: "Open access", URL: "http://europepmc.test/paper.pdf"},
		{DocumentStyle: "pdf", Site: "EuropePMC", Availability: "Open access", URL: "https://europepmc.test/ok.pdf"},
	}}
	if _, got, reason := selectPDF(list); got != "https://europepmc.test/ok.pdf" || reason != "" {
		t.Fatalf("selectPDF = %q, %q; want safe URL", got, reason)
	}
	// Only unsafe links: never promoted to a candidate.
	unsafeOnly := fullTextURLList{FullTextURL: []fullTextLink{
		{DocumentStyle: "pdf", Site: "EuropePMC", Availability: "Open access", URL: "https://127.0.0.1/paper.pdf"},
	}}
	if _, got, _ := selectPDF(unsafeOnly); got != "" {
		t.Fatalf("selectPDF(unsafeOnly) = %q; want no candidate", got)
	}
	// Publisher link marked Open access is still not OA evidence.
	publisher := fullTextURLList{FullTextURL: []fullTextLink{
		{DocumentStyle: "pdf", Site: "DOI", Availability: "Open access", URL: "https://doi.org/10.1234/wanted"},
	}}
	if _, got, reason := selectPDF(publisher); got != "" || reason == "" {
		t.Fatalf("selectPDF(publisher) = %q, %q; want rejection", got, reason)
	}
}

func TestValidatePDFURL(t *testing.T) {
	good := map[string]string{
		"https://europepmc.test/articles/PMC1/paper.pdf": "https://europepmc.test/articles/PMC1/paper.pdf",
		"https://pmc.ncbi.nlm.nih.gov/articles/PMC1/":    "https://pmc.ncbi.nlm.nih.gov/articles/PMC1/",
		"  https://example.org/a.pdf?x=1  ":              "https://example.org/a.pdf?x=1",
		"https://8.8.8.8/a.pdf":                          "https://8.8.8.8/a.pdf",
	}
	for input, want := range good {
		got, err := ValidatePDFURL(input)
		if err != nil || got != want {
			t.Fatalf("ValidatePDFURL(%q) = %q, %v; want %q", input, got, err, want)
		}
	}
	bad := []string{
		"",
		"http://europepmc.test/paper.pdf",
		"ftp://europepmc.test/paper.pdf",
		"file:///etc/passwd",
		"https://user:pass@europepmc.test/paper.pdf",
		"https://user@europepmc.test/paper.pdf",
		"https://@europepmc.test/paper.pdf",
		"https://localhost/paper.pdf",
		"https://foo.localhost/paper.pdf",
		"https://127.0.0.1/paper.pdf",
		"https://10.0.0.8/paper.pdf",
		"https://172.16.5.4/paper.pdf",
		"https://192.168.1.10/paper.pdf",
		"https://169.254.169.254/latest/meta-data/",
		"https://[::1]/paper.pdf",
		"https://[::]/paper.pdf",
		"https://[fe80::1]/paper.pdf",
		"https://[fc00::1]/paper.pdf",
		"https://[::ffff:127.0.0.1]/paper.pdf",
		"https://0.0.0.0/paper.pdf",
		"https:///paper.pdf",
		"https://intranet/paper.pdf",
		"https://example.org:0/paper.pdf",
		"https://example.org:99999/paper.pdf",
		"%%%",
	}
	for _, input := range bad {
		if got, err := ValidatePDFURL(input); !errors.Is(err, ErrUnsafeURL) {
			t.Fatalf("ValidatePDFURL(%q) = %q, %v; want ErrUnsafeURL", input, got, err)
		}
	}
}

// Europe PMC really returns the site label "Europe_PMC" (underscore). The
// earlier evidence test only accepted "europepmc"/"pmc"/"europe pmc", so every
// real OA record was reported as having no explicit OA evidence.
func TestResolveAcceptsRealEuropePMCSiteSpelling(t *testing.T) {
	body := `{
		"hitCount": 1,
		"resultList": [{
			"doi": "10.1371/journal.pone.0000217",
			"isOpenAccess": "Y",
			"fullTextUrlList": {"fullTextUrl": [
				{"availability":"Open access","documentStyle":"pdf","site":"Europe_PMC","url":"https://europepmc.org/articles/PMC1790863?pdf=render"}
			]}
		}]
	}`
	client := newMockClient(http.StatusOK, body, nil)
	result, err := client.Resolve(context.Background(), "10.1371/journal.pone.0000217")
	if err != nil {
		t.Fatal(err)
	}
	if result.State != StateFound {
		t.Fatalf("State = %q (%s); want %q", result.State, result.Evidence, StateFound)
	}
	if result.PDFURL == "" {
		t.Fatal("expected a PDF candidate URL")
	}
}

func TestNormalizeSiteFoldsSeparators(t *testing.T) {
	for _, in := range []string{"Europe_PMC", "Europe-PMC", "Europe PMC", "europe pmc"} {
		if got := normalizeSite(in); got != "europe pmc" {
			t.Fatalf("normalizeSite(%q) = %q", in, got)
		}
	}
}

// An empty resultList with a non-zero hitCount is a truncated or inconsistent
// payload, not proof that the DOI has no record.
func TestResolveEmptyPageWithNonZeroHitCountIsUnknown(t *testing.T) {
	body := `{"hitCount": 3, "resultList": []}`
	client := newMockClient(http.StatusOK, body, nil)
	result, err := client.Resolve(context.Background(), "10.1234/wanted")
	if err != nil {
		t.Fatal(err)
	}
	if result.State != StateUnknown {
		t.Fatalf("State = %q; want %q", result.State, StateUnknown)
	}
	if !strings.Contains(result.Evidence, "3 hits") {
		t.Fatalf("Evidence = %q; expected it to mention the hit count", result.Evidence)
	}
}
