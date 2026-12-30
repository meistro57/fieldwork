package crossref

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func mockClient(status int, body string, capture func(*http.Request)) *Client {
	return &Client{
		BaseURL:   "https://crossref.test/works",
		UserAgent: "fieldwork/test",
		HTTPClient: &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if capture != nil {
				capture(req)
			}
			if err := req.Context().Err(); err != nil {
				return nil, err
			}
			return &http.Response{
				StatusCode: status,
				Status:     statusLine(status),
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader(body)),
				Request:    req,
			}, nil
		})},
	}
}

// statusLine mirrors net/http's "404 Not Found" form. http.StatusText alone
// returns just the reason phrase, which a real transport never produces.
func statusLine(status int) string {
	if text := http.StatusText(status); text != "" {
		return strconv.Itoa(status) + " " + text
	}
	return strconv.Itoa(status)
}

func TestNormalizeDOI(t *testing.T) {
	cases := map[string]string{
		" 10.1234/ABC.1 ":                         "10.1234/abc.1",
		"DOI:10.1000/xyz":                         "10.1000/xyz",
		"https://doi.org/10.1145/3290605.3300233": "10.1145/3290605.3300233",
		"http://dx.doi.org/10.1145/ABC":           "10.1145/abc",
	}
	for input, want := range cases {
		got, err := NormalizeDOI(input)
		if err != nil || got != want {
			t.Fatalf("NormalizeDOI(%q) = %q, %v; want %q", input, got, err, want)
		}
	}
	for _, input := range []string{
		"",
		"not-a-doi",
		"10.12/short-prefix",
		"10.1234/",
		"10.1234/has space",
		"10.01234/leading-zero",
		"10.1234/quote\"suffix",
	} {
		if _, err := NormalizeDOI(input); !errors.Is(err, ErrInvalidDOI) {
			t.Fatalf("NormalizeDOI(%q) error = %v; want ErrInvalidDOI", input, err)
		}
	}
}

func TestFetchMapsMetadataAndRequest(t *testing.T) {
	const body = `{
		"status":"ok",
		"message":{
			"DOI":"10.5555/ABC.1",
			"title":[" A Test Paper "],
			"author":[
				{"given":" Ada ","family":" Lovelace "},
				{"name":" Example Consortium "}
			],
			"abstract":" An abstract. ",
			"published":{"date-parts":[[2024,3,14]]},
			"resource":{"primary":{"URL":"https://example.test/landing"}},
			"URL":"https://fallback.test/landing",
			"link":[
				{"URL":" https://example.test/paper.pdf ","content_type":"application/pdf","content_version":"vor","intended_application":"text-mining"},
				{"URL":""}
			]
		}
	}`
	var gotReq *http.Request
	client := mockClient(http.StatusOK, body, func(req *http.Request) { gotReq = req })
	work, err := client.Fetch(context.Background(), "https://doi.org/10.5555/ABC.1")
	if err != nil {
		t.Fatal(err)
	}
	if gotReq == nil {
		t.Fatal("request was not made")
	}
	if gotReq.Method != http.MethodGet || gotReq.URL.String() != "https://crossref.test/works/10.5555%2Fabc.1" {
		t.Fatalf("request = %s %s", gotReq.Method, gotReq.URL)
	}
	if gotReq.Header.Get("Accept") != "application/json" || gotReq.Header.Get("User-Agent") != "fieldwork/test" {
		t.Fatalf("headers = %#v", gotReq.Header)
	}
	if work.DOI != "10.5555/abc.1" || work.Title != "A Test Paper" || work.Abstract != "An abstract." {
		t.Fatalf("work = %#v", work)
	}
	if work.PublicationDate != "2024-03-14" || work.LandingURL != "https://example.test/landing" {
		t.Fatalf("work dates/link = %#v", work)
	}
	if len(work.Authors) != 2 || work.Authors[0].Given != "Ada" || work.Authors[1].Name != "Example Consortium" {
		t.Fatalf("authors = %#v", work.Authors)
	}
	if len(work.Links) != 1 || work.Links[0].URL != "https://example.test/paper.pdf" || work.Links[0].ContentType != "application/pdf" {
		t.Fatalf("links = %#v", work.Links)
	}
}

func TestFetchErrors(t *testing.T) {
	client := mockClient(http.StatusNotFound, `{"status":"failed"}`, nil)
	if _, err := client.Fetch(context.Background(), "10.1234/missing"); err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("status error = %v", err)
	}

	for _, body := range []string{
		`{not-json`,
		`{"status":"ok"}`,
		`{"status":"ok","message":{}}`,
		`{"status":"ok","message":{"DOI":"bad"}}`,
	} {
		client := mockClient(http.StatusOK, body, nil)
		if _, err := client.Fetch(context.Background(), "10.1234/wanted"); !errors.Is(err, ErrMalformedResponse) {
			t.Fatalf("body %q error = %v; want ErrMalformedResponse", body, err)
		}
	}
}

func TestFetchRejectsMismatchedDOI(t *testing.T) {
	// The response carries a different (but well-formed) DOI than the one
	// requested. Fetch must refuse it rather than relabel the record.
	body := `{"status":"ok","message":{"DOI":"10.1234/other","title":["Wrong paper"]}}`
	client := mockClient(http.StatusOK, body, nil)
	work, err := client.Fetch(context.Background(), "10.1234/wanted")
	if work != nil {
		t.Fatalf("work = %#v; want nil on DOI mismatch", work)
	}
	if !errors.Is(err, ErrMalformedResponse) {
		t.Fatalf("error = %v; want ErrMalformedResponse", err)
	}
	if !strings.Contains(err.Error(), "10.1234/wanted") || !strings.Contains(err.Error(), "10.1234/other") {
		t.Fatalf("error should name both DOIs, got %v", err)
	}
}

func TestFetchAcceptsCaseInsensitiveDOIMatch(t *testing.T) {
	// Crossref may echo the DOI with different letter case; that is the same
	// DOI and must not be rejected.
	body := `{"status":"ok","message":{"DOI":"10.5555/ABC.1","title":["A Test Paper"]}}`
	client := mockClient(http.StatusOK, body, nil)
	work, err := client.Fetch(context.Background(), "10.5555/abc.1")
	if err != nil {
		t.Fatal(err)
	}
	if work.DOI != "10.5555/abc.1" {
		t.Fatalf("DOI = %q", work.DOI)
	}
}

func TestFetchCancelledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	client := mockClient(http.StatusOK, `{}`, nil)
	if _, err := client.Fetch(ctx, "10.1234/ok"); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel error = %v", err)
	}
}

func TestFetchHTTPTestServer(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/works/10.1234/test" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"status":"ok","message":{"DOI":"10.1234/test","title":["Server title"]}}`))
	}))
	defer server.Close()
	client := &Client{BaseURL: server.URL + "/works", HTTPClient: server.Client()}
	work, err := client.Fetch(context.Background(), "10.1234/TEST")
	if err != nil {
		t.Fatal(err)
	}
	if work.Title != "Server title" {
		t.Fatalf("title = %q", work.Title)
	}
}

func TestPublicationDateValidation(t *testing.T) {
	cases := map[string]string{
		`{"date-parts":[[2024,3,14]]}`: "2024-03-14",
		`{"date-parts":[[2024,2,31]]}`: "2024-02",
		`{"date-parts":[[2024,2,29]]}`: "2024-02-29",
		`{"date-parts":[[2023,2,29]]}`: "2023-02",
		`{"date-parts":[[2024,13,1]]}`: "2024",
		`{"date-parts":[[2024]]}`:      "2024",
		`{"date-parts":[[]]}`:          "",
	}
	for raw, want := range cases {
		if got := publicationDate(json.RawMessage(raw)); got != want {
			t.Fatalf("publicationDate(%s) = %q; want %q", raw, got, want)
		}
	}
}

func TestNormalizeDOIRealWorldShapes(t *testing.T) {
	// Shapes that actually occur in the wild: SICI-style punctuation,
	// parentheses, and a long suffix.
	for _, in := range []string{
		"10.1111/phc3.70073",
		"https://doi.org/10.1111/phc3.70073",
		"10.1002/(SICI)1097-4571(199205)43:4<300::AID-ASI8>3.0.CO;2-0",
		"10.1007/s00442-024-05601-3",
	} {
		if _, err := NormalizeDOI(in); err != nil {
			t.Fatalf("NormalizeDOI(%q) = %v; want accept", in, err)
		}
	}
}
