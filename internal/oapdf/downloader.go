// Package oapdf downloads PDFs for open-access results that the Europe PMC
// resolver (internal/openaccess) confirmed.
//
// The downloader is deliberately narrow: only confirmed OpenAccess results
// whose PDF URL lives on an exact trusted Europe PMC/NCBI HTTPS host are
// accepted. Every URL, including each redirect target, is re-validated
// against the host allowlist and public-address rules. The default transport
// ignores environment proxies and re-checks the resolved address at dial
// time, so a DNS name cannot be rebound to an internal address between
// validation and connection. Nothing here is wired into the CLI yet.
package oapdf

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"syscall"
	"time"

	"fieldwork/internal/openaccess"
	"fieldwork/internal/version"
)

const (
	// DefaultMaxBytes caps the downloaded PDF size (32 MiB).
	DefaultMaxBytes = 32 << 20
	// DefaultMaxRedirects is the maximum number of redirects followed.
	DefaultMaxRedirects = 5
	// DefaultTimeout bounds one download attempt, including body read.
	DefaultTimeout = 60 * time.Second
	readBufferSize = 32 << 10
)

// Trusted Europe PMC/NCBI hosts. Matching is exact (case-insensitive ASCII)
// after stripping a single trailing dot; subdomains are not implicitly
// trusted except the explicit ones listed here.
var trustedHosts = map[string]struct{}{
	"europepmc.org":        {},
	"www.europepmc.org":    {},
	"pmc.ncbi.nlm.nih.gov": {},
	"www.ncbi.nlm.nih.gov": {},
	"ftp.ncbi.nlm.nih.gov": {},
	"cdn.ncbi.nlm.nih.gov": {},
	"www.ebi.ac.uk":        {},
	"europepmc.ebi.ac.uk":  {},
}

var (
	// ErrNotConfirmed means the input was not a confirmed open-access
	// result from the Europe PMC resolver.
	ErrNotConfirmed = errors.New("oapdf: open-access result is not confirmed")
	// ErrURLNotAllowed means a URL (initial or redirect) is outside the
	// trusted host allowlist or is otherwise unsafe.
	ErrURLNotAllowed = errors.New("oapdf: URL is not allowed")
	// ErrUnsafeAddress means a host resolved to a non-public address.
	ErrUnsafeAddress = errors.New("oapdf: host resolves to a non-public address")
	// ErrTooManyRedirects means the redirect chain exceeded the bound.
	ErrTooManyRedirects = errors.New("oapdf: too many redirects")
	// ErrBadStatus means the final response was not a successful HTTP status.
	ErrBadStatus = errors.New("oapdf: unexpected HTTP status")
	// ErrNotPDF means the response did not start with %PDF- (for example HTML).
	ErrNotPDF = errors.New("oapdf: response is not a PDF")
	// ErrTooLarge means the response exceeded the byte cap.
	ErrTooLarge = errors.New("oapdf: response exceeds size limit")
	// ErrTruncated means the response body ended early or was incomplete.
	ErrTruncated = errors.New("oapdf: response was truncated")
	// ErrResolverFailed means the injected DNS resolver returned an error.
	ErrResolverFailed = errors.New("oapdf: DNS resolution failed")
)

// Resolver looks up IP addresses for a host. It is injected so tests can
// supply fixed answers without network access.
type Resolver interface {
	LookupIPAddr(ctx context.Context, host string) ([]net.IPAddr, error)
}

// ResolveFunc adapts a function to Resolver.
type ResolveFunc func(ctx context.Context, host string) ([]net.IPAddr, error)

// LookupIPAddr implements Resolver.
func (f ResolveFunc) LookupIPAddr(ctx context.Context, host string) ([]net.IPAddr, error) {
	return f(ctx, host)
}

// Downloader validates and downloads confirmed open-access PDFs. The zero
// value is not usable; call New.
type Downloader struct {
	// MaxBytes caps the response body in bytes. DefaultMaxBytes when <= 0.
	MaxBytes int64
	// MaxRedirects caps followed redirects. DefaultMaxRedirects when <= 0.
	MaxRedirects int
	// Timeout bounds a single download. DefaultTimeout when <= 0.
	Timeout time.Duration
	// UserAgent overrides the default version.UserAgent.
	UserAgent string

	// Transport performs the HTTP exchange. When nil, a default transport
	// is created with environment proxies disabled and a dialer that
	// re-validates the resolved destination IP at dial time. Tests may
	// inject a fake transport; URL allowlist, redirect, status, and body
	// checks still apply to it.
	Transport http.RoundTripper
	// Resolver resolves hosts to IPs at dial time for the default
	// transport. When nil, net.DefaultResolver is wrapped. The default
	// transport ignores environment proxies.
	Resolver Resolver
}

// New returns a Downloader with safe defaults.
func New() *Downloader {
	return &Downloader{
		MaxBytes:     DefaultMaxBytes,
		MaxRedirects: DefaultMaxRedirects,
		Timeout:      DefaultTimeout,
		UserAgent:    version.UserAgent,
	}
}

// Download validates result, fetches its PDF URL, and returns the bytes.
// No files are written; callers own any persistence and temp-file handling.
func (d *Downloader) Download(ctx context.Context, result *openaccess.Result) ([]byte, error) {
	if ctx == nil {
		return nil, errors.New("oapdf: nil context")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := checkConfirmed(result); err != nil {
		return nil, err
	}
	if d == nil {
		return nil, errors.New("oapdf: nil downloader")
	}
	if _, err := validateURL(result.PDFURL); err != nil {
		return nil, err
	}
	timeout := d.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	maxRedirects := d.MaxRedirects
	if maxRedirects <= 0 {
		maxRedirects = DefaultMaxRedirects
	}
	client := &http.Client{
		Transport:     d.transport(),
		Timeout:       timeout,
		CheckRedirect: redirectPolicy(maxRedirects),
	}
	limit := d.MaxBytes
	if limit <= 0 {
		limit = DefaultMaxBytes
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, result.PDFURL, nil)
	if err != nil {
		return nil, fmt.Errorf("oapdf: build request: %w", err)
	}
	req.Header.Set("Accept", "application/pdf")
	ua := strings.TrimSpace(d.UserAgent)
	if ua == "" {
		ua = version.UserAgent
	}
	req.Header.Set("User-Agent", ua)

	resp, err := client.Do(req)
	if err != nil {
		return nil, classifyTransportError(err)
	}
	defer resp.Body.Close()
	if resp.Request != nil && resp.Request.URL != nil {
		if _, err := validateURL(resp.Request.URL.String()); err != nil {
			return nil, err
		}
	}

	if resp.StatusCode < 200 || resp.StatusCode > 299 || resp.StatusCode == http.StatusPartialContent {
		return nil, fmt.Errorf("%w: %s", ErrBadStatus, resp.Status)
	}

	data, err := readBounded(resp.Body, limit)
	if err != nil {
		return nil, err
	}
	if len(data) < 5 || !bytes.Equal(data[:5], []byte("%PDF-")) {
		return nil, ErrNotPDF
	}
	if resp.ContentLength >= 0 && int64(len(data)) != resp.ContentLength {
		return nil, ErrTruncated
	}
	if err := checkComplete(data, resp); err != nil {
		return nil, err
	}
	return data, nil
}

func (d *Downloader) transport() http.RoundTripper {
	if d.Transport != nil {
		return d.Transport
	}
	resolver := d.Resolver
	if resolver == nil {
		resolver = ResolveFunc(net.DefaultResolver.LookupIPAddr)
	}
	dialer := &net.Dialer{
		Timeout:   10 * time.Second,
		KeepAlive: 30 * time.Second,
		Control: func(network, address string, _ syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return err
			}
			addr, err := netip.ParseAddr(host)
			if err != nil {
				return err
			}
			return checkPublicAddr(addr)
		},
	}
	return &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			if err := validateHost(host); err != nil {
				return nil, err
			}
			ips, err := resolver.LookupIPAddr(ctx, host)
			if err != nil {
				return nil, fmt.Errorf("%w: %v", ErrResolverFailed, err)
			}
			if len(ips) == 0 {
				return nil, fmt.Errorf("%w: no addresses for %q", ErrUnsafeAddress, host)
			}
			for _, ip := range ips {
				addr, ok := netip.AddrFromSlice(ip.IP)
				if !ok {
					return nil, fmt.Errorf("%w: invalid address for %q", ErrUnsafeAddress, host)
				}
				if err := checkPublicAddr(addr.Unmap()); err != nil {
					return nil, err
				}
			}
			var lastErr error
			for _, ip := range ips {
				conn, err := dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
				if err == nil {
					return conn, nil
				}
				lastErr = err
			}
			return nil, lastErr
		},
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 20 * time.Second,
		ForceAttemptHTTP2:     true,
	}
}

func checkConfirmed(result *openaccess.Result) error {
	if result == nil {
		return fmt.Errorf("%w: nil result", ErrNotConfirmed)
	}
	if result.State != openaccess.StateFound || !result.IsOpenAccess {
		return fmt.Errorf("%w: state %q open-access %v", ErrNotConfirmed, result.State, result.IsOpenAccess)
	}
	if strings.TrimSpace(result.Evidence) == "" {
		return fmt.Errorf("%w: missing resolver evidence", ErrNotConfirmed)
	}
	if strings.TrimSpace(result.PDFURL) == "" {
		return fmt.Errorf("%w: missing PDF URL", ErrNotConfirmed)
	}
	return nil
}

func redirectPolicy(maxRedirects int) func(*http.Request, []*http.Request) error {
	return func(req *http.Request, via []*http.Request) error {
		if len(via) > maxRedirects {
			return ErrTooManyRedirects
		}
		if len(via) > 0 && len(via[0].Header.Get("Authorization")) > 0 {
			delete(req.Header, "Authorization")
		}
		if req.URL == nil {
			return fmt.Errorf("%w: missing redirect URL", ErrURLNotAllowed)
		}
		_, err := validateURL(req.URL.String())
		return err
	}
}

func validateURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", fmt.Errorf("%w: cannot parse URL", ErrURLNotAllowed)
	}
	if u.Scheme != "https" {
		return "", fmt.Errorf("%w: scheme %q is not https", ErrURLNotAllowed, u.Scheme)
	}
	if u.User != nil {
		return "", fmt.Errorf("%w: embedded credentials", ErrURLNotAllowed)
	}
	if u.Host == "" || u.Hostname() == "" {
		return "", fmt.Errorf("%w: missing host", ErrURLNotAllowed)
	}
	if u.Port() != "" && u.Port() != "443" {
		return "", fmt.Errorf("%w: nonstandard port %q", ErrURLNotAllowed, u.Port())
	}
	if err := validateHost(u.Hostname()); err != nil {
		return "", err
	}
	return u.String(), nil
}

func validateHost(host string) error {
	lower := strings.ToLower(strings.TrimSuffix(host, "."))
	if lower == "" || strings.ContainsAny(lower, " \t\r\n/@\\:") {
		return fmt.Errorf("%w: invalid host %q", ErrURLNotAllowed, host)
	}
	if addr, err := netip.ParseAddr(lower); err == nil {
		_ = checkPublicAddr(addr)
		return fmt.Errorf("%w: IP literal %q is not an allowlisted host", ErrURLNotAllowed, host)
	}
	if _, ok := trustedHosts[lower]; !ok {
		return fmt.Errorf("%w: host %q is not in the allowlist", ErrURLNotAllowed, host)
	}
	return nil
}

func checkPublicAddr(addr netip.Addr) error {
	if !addr.IsValid() {
		return fmt.Errorf("%w: invalid address", ErrUnsafeAddress)
	}
	addr = addr.Unmap()
	if addr.IsLoopback() || addr.IsPrivate() || addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() ||
		addr.IsMulticast() || addr.IsUnspecified() || addr.IsInterfaceLocalMulticast() ||
		!addr.IsGlobalUnicast() || isSpecialUse(addr) {
		return fmt.Errorf("%w: %s", ErrUnsafeAddress, addr)
	}
	return nil
}

var specialUse = []netip.Prefix{
	netip.MustParsePrefix("100.64.0.0/10"),   // carrier-grade NAT
	netip.MustParsePrefix("192.0.0.0/24"),    // IETF protocol assignments
	netip.MustParsePrefix("192.0.2.0/24"),    // TEST-NET-1
	netip.MustParsePrefix("198.18.0.0/15"),   // benchmarking
	netip.MustParsePrefix("198.51.100.0/24"), // TEST-NET-2
	netip.MustParsePrefix("203.0.113.0/24"),  // TEST-NET-3
	netip.MustParsePrefix("240.0.0.0/4"),     // reserved
	netip.MustParsePrefix("64:ff9b::/96"),    // NAT64
	netip.MustParsePrefix("64:ff9b:1::/48"),
	netip.MustParsePrefix("100::/64"), // discard-only
	netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("2001::/23"), // IETF protocol assignments
	netip.MustParsePrefix("2002::/16"), // 6to4
	netip.MustParsePrefix("fc00::/7"),
	netip.MustParsePrefix("fe80::/10"),
	netip.MustParsePrefix("fec0::/10"),
}

func isSpecialUse(addr netip.Addr) bool {
	for _, p := range specialUse {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

func readBounded(r io.Reader, limit int64) ([]byte, error) {
	if limit <= 0 {
		return nil, fmt.Errorf("%w: non-positive limit", ErrTooLarge)
	}
	var buf bytes.Buffer
	tmp := make([]byte, readBufferSize)
	var total int64
	for {
		n, err := r.Read(tmp)
		if n > 0 {
			total += int64(n)
			if total > limit {
				return nil, fmt.Errorf("%w: over %d bytes", ErrTooLarge, limit)
			}
			buf.Write(tmp[:n])
		}
		if err == io.EOF {
			return buf.Bytes(), nil
		}
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrTruncated, err)
		}
	}
}

func checkComplete(data []byte, resp *http.Response) error {
	if resp.ContentLength >= 0 && int64(len(data)) != resp.ContentLength {
		return fmt.Errorf("%w: read %d of %d bytes", ErrTruncated, len(data), resp.ContentLength)
	}
	if !bytes.Contains(data, []byte("%%EOF")) {
		return fmt.Errorf("%w: missing %%EOF marker", ErrTruncated)
	}
	return nil
}

func classifyTransportError(err error) error {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return err
	}
	if errors.Is(err, ErrUnsafeAddress) || errors.Is(err, ErrURLNotAllowed) || errors.Is(err, ErrResolverFailed) || errors.Is(err, ErrTooManyRedirects) {
		return err
	}
	return fmt.Errorf("oapdf: request failed: %w", err)
}
