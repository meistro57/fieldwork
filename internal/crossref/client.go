package crossref

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"fieldwork/internal/version"
)

const (
	DefaultBaseURL = "https://api.crossref.org/works"
	defaultMaxBody = 4 << 20
	maxErrorBody   = 2048
)

var (
	ErrInvalidDOI        = errors.New("invalid DOI")
	ErrMalformedResponse = errors.New("malformed Crossref response")
)

type Link struct {
	URL                 string `json:"URL"`
	ContentType         string `json:"content_type"`
	ContentVersion      string `json:"content_version"`
	IntendedApplication string `json:"intended_application"`
}

type Author struct {
	Given  string `json:"given,omitempty"`
	Family string `json:"family,omitempty"`
	Name   string `json:"name,omitempty"`
}

type Work struct {
	DOI             string   `json:"DOI"`
	Title           string   `json:"title"`
	Authors         []Author `json:"authors"`
	Abstract        string   `json:"abstract"`
	PublicationDate string   `json:"publication_date"`
	LandingURL      string   `json:"landing_url"`
	Links           []Link   `json:"links"`
}

type Client struct {
	BaseURL    string
	HTTPClient *http.Client
	UserAgent  string
	MaxBody    int64
}

func NewClient(httpClient *http.Client) *Client {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 30 * time.Second}
	}
	return &Client{
		BaseURL:    DefaultBaseURL,
		HTTPClient: httpClient,
		UserAgent:  version.UserAgent,
		MaxBody:    defaultMaxBody,
	}
}

func NormalizeDOI(raw string) (string, error) {
	doi := strings.TrimSpace(raw)
	for _, prefix := range []string{
		"https://doi.org/",
		"http://doi.org/",
		"https://dx.doi.org/",
		"http://dx.doi.org/",
		"doi.org/",
		"dx.doi.org/",
		"doi:",
	} {
		lowerDOI := strings.ToLower(doi)
		if strings.HasPrefix(lowerDOI, prefix) {
			doi = strings.TrimSpace(doi[len(prefix):])
			break
		}
	}
	if !isValidDOI(doi) {
		return "", fmt.Errorf("%w: %q: expected form 10.xxxx/suffix", ErrInvalidDOI, raw)
	}
	return strings.ToLower(doi), nil
}

func isValidDOI(doi string) bool {
	if len(doi) < 8 || !strings.HasPrefix(doi, "10.") {
		return false
	}
	registrant, suffix, ok := strings.Cut(doi[3:], "/")
	if !ok || len(registrant) < 4 || len(registrant) > 9 || strings.HasPrefix(registrant, "0") {
		return false
	}
	for _, ch := range registrant {
		if ch < '0' || ch > '9' {
			return false
		}
	}
	if suffix == "" {
		return false
	}
	for _, ch := range suffix {
		if !strings.ContainsRune("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789._;()/:<>+-", ch) {
			return false
		}
	}
	return true
}

func (c *Client) Fetch(ctx context.Context, rawDOI string) (*Work, error) {
	doi, err := NormalizeDOI(rawDOI)
	if err != nil {
		return nil, err
	}
	if c == nil {
		return nil, errors.New("crossref: nil client")
	}
	if ctx == nil {
		return nil, errors.New("crossref: nil context")
	}
	base := strings.TrimRight(strings.TrimSpace(c.BaseURL), "/")
	if base == "" {
		return nil, errors.New("crossref: base URL is not configured")
	}
	if c.HTTPClient == nil {
		return nil, errors.New("crossref: HTTP client is not configured")
	}
	endpoint := base + "/" + url.PathEscape(doi)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("crossref: build request: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	if ua := strings.TrimSpace(c.UserAgent); ua != "" {
		req.Header.Set("User-Agent", ua)
	}
	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("crossref: DOI %s: %w", doi, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
		detail := strings.TrimSpace(string(body))
		if detail == "" {
			return nil, fmt.Errorf("crossref: DOI %s: unexpected HTTP status %s", doi, resp.Status)
		}
		return nil, fmt.Errorf("crossref: DOI %s: unexpected HTTP status %s: %s", doi, resp.Status, detail)
	}
	limit := c.MaxBody
	if limit <= 0 {
		limit = defaultMaxBody
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("crossref: DOI %s: read response: %w", doi, err)
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%w: response exceeds %d bytes", ErrMalformedResponse, limit)
	}
	var envelope struct {
		Status  string          `json:"status"`
		Message json.RawMessage `json:"message"`
	}
	if err := json.Unmarshal(data, &envelope); err != nil {
		return nil, fmt.Errorf("%w: decode response: %v", ErrMalformedResponse, err)
	}
	if envelope.Status != "" && envelope.Status != "ok" {
		return nil, fmt.Errorf("%w: status is %q", ErrMalformedResponse, envelope.Status)
	}
	if len(envelope.Message) == 0 || string(envelope.Message) == "null" {
		return nil, fmt.Errorf("%w: field message is missing", ErrMalformedResponse)
	}
	work, err := decodeWork(envelope.Message)
	if err != nil {
		return nil, err
	}
	// A response whose DOI does not match the one requested is not this
	// paper's metadata. Silently overwriting work.DOI with the requested value
	// would hide a redirected or mismatched record behind the right-looking
	// id, so reject it instead.
	if work.DOI != doi {
		return nil, fmt.Errorf("%w: requested DOI %s, response DOI %s", ErrMalformedResponse, doi, work.DOI)
	}
	return work, nil
}

type resource struct {
	Primary struct {
		URL string `json:"URL"`
	} `json:"primary"`
}

type crossrefMessage struct {
	DOI             string          `json:"DOI"`
	Title           []string        `json:"title"`
	Author          []Author        `json:"author"`
	Abstract        string          `json:"abstract"`
	URL             string          `json:"URL"`
	Resource        *resource       `json:"resource"`
	Link            []Link          `json:"link"`
	Published       json.RawMessage `json:"published"`
	Issued          json.RawMessage `json:"issued"`
	PublishedPrint  json.RawMessage `json:"published-print"`
	PublishedOnline json.RawMessage `json:"published-online"`
}

func decodeWork(raw json.RawMessage) (*Work, error) {
	var message crossrefMessage
	if err := json.Unmarshal(raw, &message); err != nil {
		return nil, fmt.Errorf("%w: decode message: %v", ErrMalformedResponse, err)
	}
	doi, err := NormalizeDOI(message.DOI)
	if err != nil {
		return nil, fmt.Errorf("%w: message.DOI: %v", ErrMalformedResponse, err)
	}
	reg, suffix, _ := strings.Cut(doi[3:], "/")
	doi = "10." + reg + "/" + strings.ToLower(suffix)
	work := &Work{
		DOI:      doi,
		Title:    firstNonEmpty(message.Title),
		Abstract: strings.TrimSpace(message.Abstract),
		Authors:  make([]Author, 0, len(message.Author)),
	}
	if message.Resource != nil && strings.TrimSpace(message.Resource.Primary.URL) != "" {
		work.LandingURL = strings.TrimSpace(message.Resource.Primary.URL)
	} else {
		work.LandingURL = strings.TrimSpace(message.URL)
	}
	work.PublicationDate = publicationDate(message.Published, message.Issued, message.PublishedPrint, message.PublishedOnline)
	for _, author := range message.Author {
		author.Given = strings.TrimSpace(author.Given)
		author.Family = strings.TrimSpace(author.Family)
		author.Name = strings.TrimSpace(author.Name)
		if author.Given == "" && author.Family == "" && author.Name == "" {
			continue
		}
		work.Authors = append(work.Authors, author)
	}
	for _, link := range message.Link {
		link.URL = strings.TrimSpace(link.URL)
		link.ContentType = strings.TrimSpace(link.ContentType)
		link.ContentVersion = strings.TrimSpace(link.ContentVersion)
		link.IntendedApplication = strings.TrimSpace(link.IntendedApplication)
		if link.URL == "" {
			continue
		}
		work.Links = append(work.Links, link)
	}
	if len(work.PublicationDate) > 0 && work.PublicationDate[0] == ' ' {
		work.PublicationDate = ""
	}
	return work, nil
}

func publicationDate(candidates ...json.RawMessage) string {
	for _, raw := range candidates {
		if len(raw) == 0 || string(raw) == "null" {
			continue
		}
		var parsed struct {
			DateParts [][]json.RawMessage `json:"date-parts"`
		}
		if err := json.Unmarshal(raw, &parsed); err != nil || len(parsed.DateParts) == 0 || len(parsed.DateParts[0]) == 0 {
			continue
		}
		parts := parsed.DateParts[0]
		year := datePart(parts, 0)
		if year <= 0 {
			continue
		}
		month := datePart(parts, 1)
		day := datePart(parts, 2)
		// Round-trip through time.Date so the validation is calendar-correct:
		// 2024-02-31 is not a date, and must fall back rather than be emitted.
		if month >= 1 && month <= 12 && day >= 1 && day <= 31 {
			if t := time.Date(year, time.Month(month), day, 0, 0, 0, 0, time.UTC); t.Year() == year && int(t.Month()) == month && t.Day() == day {
				return fmt.Sprintf("%04d-%02d-%02d", year, month, day)
			}
		}
		if month >= 1 && month <= 12 {
			return fmt.Sprintf("%04d-%02d", year, month)
		}
		return fmt.Sprintf("%04d", year)
	}
	return ""
}

func datePart(parts []json.RawMessage, index int) int {
	if index >= len(parts) {
		return 0
	}
	var value float64
	if err := json.Unmarshal(parts[index], &value); err == nil {
		return int(value)
	}
	var text string
	if err := json.Unmarshal(parts[index], &text); err == nil {
		var parsed int
		if _, err := fmt.Sscanf(strings.TrimSpace(text), "%d", &parsed); err == nil {
			return parsed
		}
	}
	return 0
}

func firstNonEmpty(values []string) string {
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			return trimmed
		}
	}
	return ""
}
