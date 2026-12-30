// Package openaccess resolves open-access full-text PDF locations from a
// reputable OA metadata API (Europe PMC).
//
// It never downloads full text. A returned PDF URL is metadata only; the
// downloader must re-validate DNS, every redirect target, and the response
// bytes (a real PDF) before trusting it.
package openaccess

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strings"

	"fieldwork/internal/crossref"
	"fieldwork/internal/version"
)

const (
	DefaultBaseURL = "https://www.ebi.ac.uk/europepmc/webservices/rest"
	defaultMaxBody = 2 << 20
	maxErrorBody   = 2048
)

const (
	// StateFound means an exact-DOI record with explicit OA evidence and a
	// safe PDF candidate URL was located.
	StateFound = "found"
	// StateNotOpenAccess means the DOI resolved to a record that is not
	// flagged open access.
	StateNotOpenAccess = "not_open_access"
	// StateNotFound means the metadata API has no record with that DOI.
	StateNotFound = "not_found"
	// StateUnknown means the API could not answer: transport failure, error
	// status, malformed payload, mismatched or ambiguous identity, or an OA
	// record without an acceptable PDF candidate. Callers must not treat it
	// as "not open access".
	StateUnknown = "unknown"
)

var doiSyntax = regexp.MustCompile(`^[^\s"<>]+$`)

var (
	// ErrInvalidDOI is returned for DOIs that fail crossref.NormalizeDOI.
	ErrInvalidDOI = crossref.ErrInvalidDOI
	// ErrNotConfigured is returned when the client has no HTTP client or no
	// valid contact for the upstream API. The contact is mandatory: Europe
	// PMC asks API users to identify themselves, and we never invent one.
	ErrNotConfigured = errors.New("openaccess: client is not configured")
	// ErrUnsafeURL is returned for a PDF candidate URL that is not a safe
	// external HTTPS URL.
	ErrUnsafeURL = errors.New("openaccess: unsafe PDF candidate URL")
)

// Client resolves DOIs against one OA metadata API. Everything is injected by
// the caller; nothing is read from the environment here.
type Client struct {
	// BaseURL is the Europe PMC REST root. DefaultBaseURL is used when empty.
	BaseURL string
	// Contact is the e-mail address sent with every request. Mandatory; it
	// must look like an address at an external domain.
	Contact string
	// UserAgent overrides the default version.UserAgent.
	UserAgent string
	// HTTPClient performs requests, including any redirects it is configured
	// to follow. Mandatory; no implicit transport is created so callers
	// control timeouts and redirect policy.
	HTTPClient *http.Client
	// MaxBody caps the metadata response body in bytes.
	MaxBody int64
}

// Result describes the outcome of a single lookup. State is always one of the
// State* constants.
type Result struct {
	State        string
	DOI          string
	Title        string
	Source       string
	PMID         string
	PMCID        string
	IsOpenAccess bool
	// PDFURL is a candidate location only, set when State is StateFound.
	// It is never fetched here.
	PDFURL string
	// Evidence explains which fact determined the state.
	Evidence string
}

// NewClient returns a client with the default Europe PMC endpoint and user
// agent. httpClient and contact must be supplied.
func NewClient(httpClient *http.Client, contact string) *Client {
	return &Client{
		BaseURL:    DefaultBaseURL,
		Contact:    contact,
		HTTPClient: httpClient,
		UserAgent:  version.UserAgent,
	}
}

type response struct {
	HitCount int           `json:"hitCount"`
	Result   []resultEntry `json:"resultList"`
}

// europepmcResultType = "core" is what makes Europe PMC include
// fullTextUrlList; without it the OA evidence is absent from the payload.

type resultEntry struct {
	DOI          string          `json:"doi"`
	Title        string          `json:"title"`
	Source       string          `json:"source"`
	PMID         string          `json:"pmid"`
	PMCID        string          `json:"pmcid"`
	IsOpenAccess string          `json:"isOpenAccess"`
	FullTextList fullTextURLList `json:"fullTextUrlList"`
}

type fullTextURLList struct {
	FullTextURL []fullTextLink `json:"fullTextUrl"`
}

type fullTextLink struct {
	DocumentStyle string `json:"documentStyle"`
	Site          string `json:"site"`
	URL           string `json:"url"`
	Availability  string `json:"availability"`
}

// isOAEvidence requires BOTH an explicit open-access/free availability label
// on the link and an OA repository site. A "DOI" site entry, or one with no
// availability, is never evidence of OA even on an isOpenAccess=Y record:
// an HTTP 200 from such a URL (often a publisher paywall) proves nothing.
//
// Site strings are compared with underscores and hyphens folded to spaces
// because Europe PMC really returns "Europe_PMC"; the underscore form would
// otherwise never match an OA-evidence test and every real OA record would
// be reported as having no explicit OA evidence.
func isOAEvidence(site, availability string) bool {
	oaAvailability := availability == "open access" || availability == "free"
	oaSite := site == "europepmc" || site == "pmc" || site == "europe pmc"
	return oaAvailability && oaSite
}

// normalizeSite folds the separators Europe PMC uses in its site labels so
// "Europe_PMC", "europe-pmc" and "Europe PMC" all compare equal.
func normalizeSite(site string) string {
	site = strings.ToLower(strings.TrimSpace(site))
	site = strings.ReplaceAll(site, "_", " ")
	return strings.ReplaceAll(site, "-", " ")
}

// Resolve looks up rawDOI on the configured API and reports, without
// downloading anything, whether an OA full-text PDF candidate exists.
// Invalid input and unconfigured clients return errors; every upstream or
// payload problem yields StateUnknown rather than a negative answer.
func (c *Client) Resolve(ctx context.Context, rawDOI string) (*Result, error) {
	doi, err := crossref.NormalizeDOI(rawDOI)
	if err != nil {
		return nil, fmt.Errorf("%w: %q", ErrInvalidDOI, rawDOI)
	}
	if c == nil {
		return nil, fmt.Errorf("%w: nil client", ErrNotConfigured)
	}
	if ctx == nil {
		return nil, errors.New("openaccess: nil context")
	}
	if c.HTTPClient == nil {
		return nil, fmt.Errorf("%w: HTTP client is not configured", ErrNotConfigured)
	}
	contact := strings.TrimSpace(c.Contact)
	if !validContact(contact) {
		return nil, fmt.Errorf("%w: contact must be an e-mail address at an external domain", ErrNotConfigured)
	}
	base := strings.TrimRight(strings.TrimSpace(c.BaseURL), "/")
	if base == "" {
		base = DefaultBaseURL
	}
	query := url.Values{}
	if !doiSyntax.MatchString(doi) {
		return nil, fmt.Errorf("%w: %q is not a plain DOI", ErrInvalidDOI, rawDOI)
	}
	query.Set("query", `DOI:"`+doi+`"`)
	query.Set("format", "json")
	query.Set("resultType", "core")
	query.Set("pageSize", "10")
	query.Set("email", contact)
	endpoint := base + "/search?" + query.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return unknown(doi, "build request failed"), nil
	}
	req.Header.Set("Accept", "application/json")
	ua := strings.TrimSpace(c.UserAgent)
	if ua == "" {
		ua = version.UserAgent
	}
	req.Header.Set("User-Agent", ua)

	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return unknown(doi, "request failed: "+err.Error()), nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
		return unknown(doi, "unexpected HTTP status "+resp.Status), nil
	}
	limit := c.MaxBody
	if limit <= 0 {
		limit = defaultMaxBody
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return unknown(doi, "read response failed: "+err.Error()), nil
	}
	if int64(len(data)) > limit {
		return unknown(doi, fmt.Sprintf("response exceeds %d bytes", limit)), nil
	}
	var payload response
	if err := json.Unmarshal(data, &payload); err != nil {
		return unknown(doi, "decode response failed: "+err.Error()), nil
	}
	if payload.Result == nil {
		return unknown(doi, "response has no resultList"), nil
	}
	if len(payload.Result) == 0 {
		// An empty page is only "no record for this DOI" when the API also
		// reports zero hits. A non-zero hitCount with an empty resultList
		// means the page was truncated or the payload is inconsistent, which
		// is unknown rather than a negative answer.
		if payload.HitCount != 0 {
			return unknown(doi, fmt.Sprintf("API reported %d hits but returned no records", payload.HitCount)), nil
		}
		return &Result{State: StateNotFound, DOI: doi, Evidence: "no record for this DOI"}, nil
	}
	return evaluate(doi, payload.Result), nil
}

func unknown(doi, reason string) *Result {
	return &Result{State: StateUnknown, DOI: doi, Evidence: reason}
}

// evaluate inspects the returned records. Only the single record whose DOI
// normalizes to exactly the requested DOI may speak for it: other records
// are fuzzy matches and must not supply OA evidence or turn a lookup into a
// negative. Mismatch, ambiguity, or an OA record lacking an acceptable PDF
// candidate is unknown, never "not open access".
func evaluate(doi string, records []resultEntry) *Result {
	var matched []resultEntry
	var others []string
	for _, record := range records {
		got, err := crossref.NormalizeDOI(strings.TrimSpace(record.DOI))
		if err != nil || got != doi {
			others = append(others, strings.TrimSpace(record.DOI))
			continue
		}
		matched = append(matched, record)
	}
	switch {
	case len(matched) == 0:
		return unknown(doi, "response has no record with the requested DOI (saw "+strings.Join(others, ", ")+")")
	case len(matched) > 1:
		return unknown(doi, fmt.Sprintf("response has %d records claiming the requested DOI", len(matched)))
	}
	record := matched[0]
	out := &Result{
		DOI:    doi,
		Title:  strings.TrimSpace(record.Title),
		Source: strings.TrimSpace(record.Source),
		PMID:   strings.TrimSpace(record.PMID),
		PMCID:  strings.TrimSpace(record.PMCID),
	}
	// OA is a positive claim about this record; absence of the flag or an
	// explicit "N" is not. Europe PMC documents both Y and 1 as true.
	flag := strings.TrimSpace(record.IsOpenAccess)
	if !strings.EqualFold(flag, "Y") && flag != "1" {
		out.State = StateNotOpenAccess
		out.Evidence = "Europe PMC does not flag this record as open access"
		return out
	}
	out.IsOpenAccess = true
	evidence, candidate, reason := selectPDF(record.FullTextList)
	if candidate == "" {
		out.State = StateUnknown
		out.Evidence = reason
		return out
	}
	out.State = StateFound
	out.Evidence = evidence
	out.PDFURL = candidate
	return out
}

// selectPDF picks an OA PDF candidate from the record's fullTextUrlList.
// isOpenAccess=Y on the record is necessary but not sufficient: the chosen
// link itself must declare open-access or free availability and come from an
// OA repository site (Europe PMC or PMC). Publisher links and links with
// unknown availability are never assumed to be downloadable, even when the
// record is flagged OA.
func selectPDF(list fullTextURLList) (evidence, candidate, reason string) {
	var rejectedURL string
	var sawPDF bool
	for _, link := range list.FullTextURL {
		if !strings.EqualFold(strings.TrimSpace(link.DocumentStyle), "pdf") {
			continue
		}
		sawPDF = true
		safe, err := ValidatePDFURL(link.URL)
		if err != nil {
			if rejectedURL == "" {
				rejectedURL = err.Error()
			}
			continue
		}
		availability := strings.ToLower(strings.TrimSpace(link.Availability))
		site := normalizeSite(link.Site)
		if !isOAEvidence(site, availability) {
			if reason == "" {
				reason = fmt.Sprintf("PDF link from site %q has availability %q, which is not explicit OA evidence", link.Site, link.Availability)
			}
			continue
		}
		return fmt.Sprintf("Europe PMC marks isOpenAccess=Y and lists an %s PDF on site %q", availability, link.Site), safe, ""
	}
	if !sawPDF {
		return "", "", "record is flagged open access but lists no PDF full-text URL"
	}
	if reason != "" {
		return "", "", reason
	}
	return "", "", "no acceptable PDF candidate URL: " + rejectedURL
}

// ValidatePDFURL accepts only absolute HTTPS URLs for public external hosts.
// It rejects embedded credentials, non-HTTPS schemes, and literal hosts that
// are loopback, private, link-local, unspecified, multicast, or otherwise not
// global unicast. Hostnames are not resolved here: a DNS name can still point
// at an internal address, so the downloader must resolve DNS, re-validate
// every redirect target, and verify the response body is actually a PDF.
func ValidatePDFURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", fmt.Errorf("%w: empty URL", ErrUnsafeURL)
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("%w: cannot parse URL", ErrUnsafeURL)
	}
	if u.Scheme != "https" {
		return "", fmt.Errorf("%w: scheme %q is not https", ErrUnsafeURL, u.Scheme)
	}
	if u.User != nil {
		return "", fmt.Errorf("%w: embedded credentials are not allowed", ErrUnsafeURL)
	}
	host := u.Hostname()
	if host == "" {
		return "", fmt.Errorf("%w: missing host", ErrUnsafeURL)
	}
	if port := u.Port(); port != "" && port != "443" {
		n, err := parsePort(port)
		if err != nil || n <= 0 || n > 65535 {
			return "", fmt.Errorf("%w: invalid port", ErrUnsafeURL)
		}
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		if err := checkAddr(addr); err != nil {
			return "", err
		}
		return u.String(), nil
	}
	lower := strings.TrimSuffix(strings.ToLower(host), ".")
	if lower == "" {
		return "", fmt.Errorf("%w: missing host", ErrUnsafeURL)
	}
	if lower == "localhost" || strings.HasSuffix(lower, ".localhost") {
		return "", fmt.Errorf("%w: loopback host %q", ErrUnsafeURL, host)
	}
	if !strings.Contains(lower, ".") {
		return "", fmt.Errorf("%w: host %q is not an external domain name", ErrUnsafeURL, host)
	}
	return u.String(), nil
}

func parsePort(s string) (int, error) {
	if s == "" {
		return 0, errors.New("empty port")
	}
	n := 0
	for _, ch := range s {
		if ch < '0' || ch > '9' {
			return 0, errors.New("non-numeric port")
		}
		n = n*10 + int(ch-'0')
		if n > 65535 {
			return 0, errors.New("port out of range")
		}
	}
	return n, nil
}

func checkAddr(addr netip.Addr) error {
	if !addr.IsValid() {
		return fmt.Errorf("%w: invalid address literal", ErrUnsafeURL)
	}
	if addr.IsLoopback() || addr.IsPrivate() || addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() ||
		addr.IsMulticast() || addr.IsUnspecified() || addr.IsInterfaceLocalMulticast() {
		return fmt.Errorf("%w: non-public address literal %s", ErrUnsafeURL, addr)
	}
	if !addr.IsGlobalUnicast() {
		return fmt.Errorf("%w: non-global address literal %s", ErrUnsafeURL, addr)
	}
	return nil
}

func validContact(s string) bool {
	if s == "" || len(s) > 254 || strings.ContainsAny(s, " \t\r\n") {
		return false
	}
	at := strings.IndexByte(s, '@')
	if at <= 0 || at != strings.LastIndexByte(s, '@') || at == len(s)-1 {
		return false
	}
	domain := s[at+1:]
	if !strings.Contains(domain, ".") || strings.HasPrefix(domain, ".") || strings.HasSuffix(domain, ".") {
		return false
	}
	if _, err := netip.ParseAddr(domain); err == nil {
		return false
	}
	lower := strings.ToLower(strings.TrimSuffix(domain, "."))
	return lower != "localhost" && !strings.HasSuffix(lower, ".localhost")
}
