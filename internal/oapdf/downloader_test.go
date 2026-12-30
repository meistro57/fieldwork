package oapdf

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"testing"

	"fieldwork/internal/openaccess"
)

const minimalPDF = "%PDF-1.4\n1 0 obj\n<<>>\nendobj\ntrailer\n<<>>\n%%EOF\n"

const publicIP = "93.184.216.34"

func confirmed(url string) *openaccess.Result {
	return &openaccess.Result{
		State:        openaccess.StateFound,
		DOI:          "10.1234/abc",
		Evidence:     "Europe PMC marks isOpenAccess=Y and lists an open access PDF",
		IsOpenAccess: true,
		PDFURL:       url,
	}
}

func fixedResolver(ips ...string) Resolver {
	return ResolveFunc(func(ctx context.Context, host string) ([]net.IPAddr, error) {
		out := make([]net.IPAddr, 0, len(ips))
		for _, s := range ips {
			out = append(out, net.IPAddr{IP: net.ParseIP(s)})
		}
		return out, nil
	})
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func reply(req *http.Request, status int, body string) *http.Response {
	return &http.Response{
		StatusCode:    status,
		Status:        http.StatusText(status),
		Header:        make(http.Header),
		Body:          io.NopCloser(strings.NewReader(body)),
		ContentLength: int64(len(body)),
		Request:       req,
	}
}

func mockTransport(status int, body string, capture func(*http.Request)) http.RoundTripper {
	return roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if capture != nil {
			capture(req)
		}
		return reply(req, status, body), nil
	})
}

func newTestDownloader(transport http.RoundTripper) *Downloader {
	d := New()
	d.Transport = transport
	d.Resolver = fixedResolver(publicIP)
	return d
}

func TestDownloadRejectsUnconfirmedResults(t *testing.T) {
	cases := map[string]*openaccess.Result{
		"nil":         nil,
		"unknown":     {State: openaccess.StateUnknown, IsOpenAccess: true, Evidence: "x", PDFURL: "https://europepmc.org/a.pdf"},
		"not-found":   {State: openaccess.StateNotFound, IsOpenAccess: true, Evidence: "x", PDFURL: "https://europepmc.org/a.pdf"},
		"not-oa":      {State: openaccess.StateFound, IsOpenAccess: false, Evidence: "x", PDFURL: "https://europepmc.org/a.pdf"},
		"empty-url":   {State: openaccess.StateFound, IsOpenAccess: true, Evidence: "x"},
		"no-evidence": {State: openaccess.StateFound, IsOpenAccess: true, PDFURL: "https://europepmc.org/a.pdf"},
	}
	for name, result := range cases {
		called := false
		d := newTestDownloader(roundTripFunc(func(req *http.Request) (*http.Response, error) {
			called = true
			return reply(req, http.StatusOK, minimalPDF), nil
		}))
		if _, err := d.Download(context.Background(), result); !errors.Is(err, ErrNotConfirmed) {
			t.Fatalf("%s: err = %v, want ErrNotConfirmed", name, err)
		}
		if called {
			t.Fatalf("%s: transport was called for an unconfirmed result", name)
		}
	}
}

func TestDownloadAllowsTrustedHosts(t *testing.T) {
	var got *http.Request
	d := newTestDownloader(mockTransport(http.StatusOK, minimalPDF, func(r *http.Request) { got = r }))
	urls := []string{
		"https://europepmc.org/articles/PMC1/bin/a.pdf",
		"https://www.europepmc.org/articles/PMC1/bin/a.pdf",
		"https://pmc.ncbi.nlm.nih.gov/articles/PMC1/paper.pdf",
		"https://www.ncbi.nlm.nih.gov/pmc/articles/PMC1/paper.pdf",
		"https://EUROPEPMC.ORG:443/a.pdf",
		"https://europepmc.org./a.pdf",
		"https://www.ebi.ac.uk/europepmc/webservices/rest/PMC1/fullTextXML",
	}
	for _, raw := range urls {
		data, err := d.Download(context.Background(), confirmed(raw))
		if err != nil {
			t.Fatalf("%s: unexpected error %v", raw, err)
		}
		if string(data) != minimalPDF {
			t.Fatalf("%s: body mismatch", raw)
		}
	}
	if got == nil || got.Header.Get("Accept") != "application/pdf" || !strings.HasPrefix(got.Header.Get("User-Agent"), "fieldwork/") {
		t.Fatalf("request = %#v", got)
	}
}

func TestDownloadRejectsUnsafeURLs(t *testing.T) {
	cases := map[string]string{
		"http":             "http://europepmc.org/a.pdf",
		"ftp":              "ftp://europepmc.org/a.pdf",
		"userinfo":         "https://user:pass@europepmc.org/a.pdf",
		"username-only":    "https://user@europepmc.org/a.pdf",
		"port":             "https://europepmc.org:8443/a.pdf",
		"port-80":          "https://europepmc.org:80/a.pdf",
		"other-host":       "https://evil.example/a.pdf",
		"publisher":        "https://doi.org/10.1234/abc",
		"suffix-attack":    "https://europepmc.org.evil.example/a.pdf",
		"prefix-attack":    "https://evileuropepmc.org/a.pdf",
		"subdomain":        "https://x.europepmc.org/a.pdf",
		"loopback-literal": "https://127.0.0.1/a.pdf",
		"private-literal":  "https://10.0.0.1/a.pdf",
		"linklocal":        "https://169.254.169.254/latest/meta-data/",
		"ipv6-loopback":    "https://[::1]/a.pdf",
		"ipv6-private":     "https://[fc00::1]/a.pdf",
		"garbage":          "https://europepmc.org/%zz",
	}
	for name, raw := range cases {
		called := false
		d := newTestDownloader(roundTripFunc(func(req *http.Request) (*http.Response, error) {
			called = true
			return reply(req, http.StatusOK, minimalPDF), nil
		}))
		if _, err := d.Download(context.Background(), confirmed(raw)); !errors.Is(err, ErrURLNotAllowed) && !errors.Is(err, ErrUnsafeAddress) {
			t.Fatalf("%s: err = %v, want ErrURLNotAllowed/ErrUnsafeAddress", name, err)
		}
		if called {
			t.Fatalf("%s: transport called for an unsafe URL", name)
		}
	}
}

func TestDownloadFollowsAllowedRedirectsOnly(t *testing.T) {
	initial := "https://europepmc.org/articles/PMC1/bin/a.pdf"
	final := "https://pmc.ncbi.nlm.nih.gov/articles/PMC1/paper.pdf"

	withRedirect := func(location string, calls *int) *Downloader {
		return newTestDownloader(roundTripFunc(func(req *http.Request) (*http.Response, error) {
			*calls++
			if req.URL.String() == initial {
				h := make(http.Header)
				h.Set("Location", location)
				return &http.Response{StatusCode: http.StatusFound, Status: "302 Found", Header: h, Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
			}
			return reply(req, http.StatusOK, minimalPDF), nil
		}))
	}

	calls := 0
	data, err := withRedirect(final, &calls).Download(context.Background(), confirmed(initial))
	if err != nil || string(data) != minimalPDF {
		t.Fatalf("allowed redirect: data=%q err=%v", data, err)
	}
	if calls != 2 {
		t.Fatalf("calls = %d, want 2", calls)
	}

	rejected := map[string]string{
		"outside-allowlist": "https://evil.example/a.pdf",
		"protocol-relative": "//evil.example/a.pdf",
		"userinfo":          "https://user@pmc.ncbi.nlm.nih.gov/a.pdf",
		"nonstandard-port":  "https://pmc.ncbi.nlm.nih.gov:8443/a.pdf",
		"http":              "http://pmc.ncbi.nlm.nih.gov/a.pdf",
		"private-literal":   "https://10.0.0.1/a.pdf",
	}
	for name, loc := range rejected {
		calls := 0
		_, err := withRedirect(loc, &calls).Download(context.Background(), confirmed(initial))
		if !errors.Is(err, ErrURLNotAllowed) && !errors.Is(err, ErrUnsafeAddress) {
			t.Fatalf("%s: err = %v, want allowlist rejection", name, err)
		}
		if calls != 1 {
			t.Fatalf("%s: calls = %d, redirect must not be followed", name, calls)
		}
	}
}

func TestDownloadBoundsRedirectCount(t *testing.T) {
	initial := "https://europepmc.org/a.pdf"
	next := "https://pmc.ncbi.nlm.nih.gov/a.pdf"
	calls := 0
	d := newTestDownloader(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		h := make(http.Header)
		target := next
		if req.URL.String() == next {
			target = initial
		}
		h.Set("Location", target)
		return &http.Response{StatusCode: http.StatusFound, Status: "302 Found", Header: h, Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
	}))
	if _, err := d.Download(context.Background(), confirmed(initial)); !errors.Is(err, ErrTooManyRedirects) {
		t.Fatalf("err = %v, want ErrTooManyRedirects", err)
	}
	if calls != DefaultMaxRedirects+1 {
		t.Fatalf("calls = %d, want %d", calls, DefaultMaxRedirects+1)
	}

	calls = 0
	d.MaxRedirects = 2
	if _, err := d.Download(context.Background(), confirmed(initial)); !errors.Is(err, ErrTooManyRedirects) {
		t.Fatalf("err = %v, want ErrTooManyRedirects", err)
	}
	if calls != 3 {
		t.Fatalf("calls = %d, want 3", calls)
	}
}

func TestDownloadRejectsBadResponses(t *testing.T) {
	cases := map[string]struct {
		status int
		body   string
		want   error
	}{
		"html":      {http.StatusOK, "<html><body>not a pdf</body></html>", ErrNotPDF},
		"empty":     {http.StatusOK, "", ErrNotPDF},
		"json":      {http.StatusOK, "{\"error\":\"nope\"}", ErrNotPDF},
		"pdf-head":  {http.StatusOK, "%PDF-1.7 no trailer", ErrTruncated},
		"no-magic":  {http.StatusOK, " PDF-1.4\n%%EOF", ErrNotPDF},
		"not-found": {http.StatusNotFound, minimalPDF, ErrBadStatus},
		"forbidden": {http.StatusForbidden, minimalPDF, ErrBadStatus},
		"error":     {http.StatusInternalServerError, minimalPDF, ErrBadStatus},
	}
	for name, tc := range cases {
		d := newTestDownloader(mockTransport(tc.status, tc.body, nil))
		if _, err := d.Download(context.Background(), confirmed("https://europepmc.org/a.pdf")); !errors.Is(err, tc.want) {
			t.Fatalf("%s: err = %v, want %v", name, err, tc.want)
		}
	}
}

func TestDownloadRejectsOversizeAndTruncatedBodies(t *testing.T) {
	d := newTestDownloader(mockTransport(http.StatusOK, minimalPDF, nil))
	d.MaxBytes = int64(len(minimalPDF) - 1)
	if _, err := d.Download(context.Background(), confirmed("https://europepmc.org/a.pdf")); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("oversize err = %v, want ErrTooLarge", err)
	}

	d = newTestDownloader(mockTransport(http.StatusOK, minimalPDF, nil))
	d.MaxBytes = int64(len(minimalPDF))
	if _, err := d.Download(context.Background(), confirmed("https://europepmc.org/a.pdf")); err != nil {
		t.Fatalf("exact limit err = %v", err)
	}

	mismatch := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		resp := reply(req, http.StatusOK, minimalPDF)
		resp.ContentLength = int64(len(minimalPDF) + 100)
		return resp, nil
	})
	if _, err := newTestDownloader(mismatch).Download(context.Background(), confirmed("https://europepmc.org/a.pdf")); !errors.Is(err, ErrTruncated) {
		t.Fatalf("content-length mismatch err = %v, want ErrTruncated", err)
	}

	readErr := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Status:     "200 OK",
			Header:     make(http.Header),
			Body:       io.NopCloser(io.MultiReader(strings.NewReader("%PDF-1.4\n"), errReader{})),
			Request:    req,
		}, nil
	})
	if _, err := newTestDownloader(readErr).Download(context.Background(), confirmed("https://europepmc.org/a.pdf")); !errors.Is(err, ErrTruncated) {
		t.Fatalf("read error err = %v, want ErrTruncated", err)
	}

	d = newTestDownloader(mockTransport(http.StatusOK, minimalPDF, nil))
	d.MaxRedirects = -1
	d.Timeout = 0
	if _, err := d.Download(context.Background(), confirmed("https://europepmc.org/a.pdf")); err != nil {
		t.Fatalf("non-positive knobs must fall back to defaults: %v", err)
	}
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }

func TestDownloadRespectsContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	called := false
	d := newTestDownloader(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		called = true
		return reply(req, http.StatusOK, minimalPDF), nil
	}))
	if _, err := d.Download(ctx, confirmed("https://europepmc.org/a.pdf")); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if called {
		t.Fatal("transport was called with a canceled context")
	}
	if _, err := d.Download(nil, confirmed("https://europepmc.org/a.pdf")); err == nil {
		t.Fatal("nil context must be rejected")
	}
}

func TestPublicAddressRules(t *testing.T) {
	blocked := []string{
		"127.0.0.1", "10.0.0.1", "172.16.0.1", "192.168.1.1", "169.254.169.254",
		"0.0.0.0", "100.64.0.1", "224.0.0.1", "::1", "fc00::1", "fe80::1",
		"::ffff:127.0.0.1", "64:ff9b::7f00:1", "2002:7f00:1::1", "192.0.2.1",
	}
	for _, raw := range blocked {
		if err := checkPublicAddr(netip.MustParseAddr(raw)); !errors.Is(err, ErrUnsafeAddress) {
			t.Errorf("%s: err = %v, want ErrUnsafeAddress", raw, err)
		}
	}
	for _, raw := range []string{"93.184.216.34", "2606:2800:220:1:248:1893:25c8:1946"} {
		if err := checkPublicAddr(netip.MustParseAddr(raw)); err != nil {
			t.Errorf("%s: unexpected error %v", raw, err)
		}
	}
}

func TestDefaultTransportDisablesProxyAndChecksResolverAtDial(t *testing.T) {
	d := &Downloader{Resolver: fixedResolver("127.0.0.1")}
	tr, ok := d.transport().(*http.Transport)
	if !ok {
		t.Fatalf("transport type = %T", d.transport())
	}
	if tr.Proxy != nil {
		t.Fatal("default transport must disable environment proxies")
	}
	if _, err := tr.DialContext(context.Background(), "tcp", "europepmc.org:443"); !errors.Is(err, ErrUnsafeAddress) {
		t.Fatalf("dial err = %v, want ErrUnsafeAddress", err)
	}
	if _, err := tr.DialContext(context.Background(), "tcp", "evil.example:443"); !errors.Is(err, ErrURLNotAllowed) {
		t.Fatalf("dial err = %v, want ErrURLNotAllowed", err)
	}

	noAddr := &Downloader{Resolver: fixedResolver()}
	tr2 := noAddr.transport().(*http.Transport)
	if _, err := tr2.DialContext(context.Background(), "tcp", "europepmc.org:443"); !errors.Is(err, ErrUnsafeAddress) {
		t.Fatalf("dial err = %v, want ErrUnsafeAddress", err)
	}
}

func TestDefaultTransportVerifiesTLSHostname(t *testing.T) {
	tr, ok := (&Downloader{Resolver: fixedResolver(publicIP)}).transport().(*http.Transport)
	if !ok {
		t.Fatalf("transport type = %T", (&Downloader{}).transport())
	}
	if tr.TLSClientConfig != nil && tr.TLSClientConfig.InsecureSkipVerify {
		t.Fatal("default transport must not skip TLS certificate verification")
	}
	if tr.TLSClientConfig != nil && tr.TLSClientConfig.ServerName != "" {
		t.Fatal("default transport must not pin ServerName away from the request host")
	}
}
