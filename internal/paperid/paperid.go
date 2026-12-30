// Package paperid provides pure, stable paper identity helpers. DOI identity
// is namespaced separately from legacy versioned arXiv identifiers and exists
// only in memory: callers decide where (if anywhere) canonical keys and paths
// are persisted. It performs no I/O.
package paperid

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

var (
	// ErrMalformed is returned for syntactically invalid identifiers.
	ErrMalformed = errors.New("paperid: malformed identifier")
	// ErrAmbiguous is returned when an identifier is not clearly DOI or arXiv.
	ErrAmbiguous = errors.New("paperid: ambiguous identifier kind")
)

// Kind distinguishes DOI identity from arXiv identity. Values are explicit so
// an unset kind cannot silently behave like either one.
type Kind uint8

const (
	KindUnknown Kind = iota
	KindDOI
	KindArxiv
)

func (k Kind) String() string {
	switch k {
	case KindDOI:
		return "doi"
	case KindArxiv:
		return "arxiv"
	default:
		return "unknown"
	}
}

// Canonical keys have disjoint namespaces: a DOI key can never equal an
// arXiv key or a bare/legacy arXiv ID. ArXiv IDs keep their original case
// and version suffix verbatim; DOI keys are lowercased.
const (
	doiKeyPrefix   = "doi:"
	arxivKeyPrefix = "arxiv:"
)

// ErrUnknownKind is returned when an identifier is built with an unset kind.
var ErrUnknownKind = errors.New("paperid: unknown identifier kind")

// ID is an explicit paper identity. Key is the namespaced canonical key;
// FileName is a flat, path-safe filename fragment derived from Key.
type ID struct {
	Kind     Kind
	Key      string
	FileName string
}

// ParseDOI normalizes a DOI and returns its canonical namespaced identity.
// DOIs are case-insensitive: registrant and suffix are lowercased. Accepted
// wrappers are doi:, doi.org/, dx.doi.org, and their http(s) origins.
func ParseDOI(raw string) (ID, error) {
	doi, err := normalizeDOI(raw)
	if err != nil {
		return ID{}, err
	}
	return doiID(doi), nil
}

// ParseArxiv validates an arXiv identifier and returns its explicit identity.
// The identifier is preserved verbatim (including any version suffix) after
// trimming outer ASCII spaces; legacy category prefixes keep their slash.
// New-style IDs must carry a version ("2401.12345v1"); a legacy archive ID
// ("gr-qc/0002034") is accepted with or without one, because legacy
// identifiers were minted before the version convention and internal/arxiv
// already treats the unversioned form as a valid ID.
func ParseArxiv(raw string) (ID, error) {
	id := strings.Trim(raw, " ")
	if id == "" {
		return ID{}, fmt.Errorf("%w: empty arXiv identifier", ErrMalformed)
	}
	if err := checkSafeText(raw, true); err != nil {
		return ID{}, err
	}
	if !isVersionedArxiv(id) {
		return ID{}, fmt.Errorf("%w: expected versioned arXiv identifier, got %q", ErrMalformed, raw)
	}
	return arxivID(id), nil
}

// ParseAt validates a raw identifier as a declared kind without shape
// inference. Provider-tagged records use this; untyped input uses Parse.
func ParseAt(kind Kind, raw string) (ID, error) { return ParseAs(kind, raw) }

// String returns the canonical namespaced key.
func (id ID) String() string { return id.Key }

// Parse classifies raw as exactly one kind. Inputs matching neither shape,
// or matching both unambiguous shape patterns, are rejected as ErrAmbiguous
// rather than guessed. Note that DOI suffixes may legally contain slashes
// and arXiv-looking text, so shape overlap inside a DOI suffix is resolved
// as DOI when the whole string is valid DOI syntax; callers with provider
// tags should prefer ParseAs.
func Parse(raw string) (ID, error) {
	trimmed := strings.Trim(raw, " ")
	if trimmed == "" {
		return ID{}, fmt.Errorf("%w: empty identifier", ErrMalformed)
	}
	if err := checkSafeText(raw, true); err != nil {
		return ID{}, err
	}

	isDOI := looksLikeDOI(raw)
	isArxiv := looksLikeArxiv(trimmed)
	switch {
	case isDOI && isArxiv:
		return ID{}, fmt.Errorf("%w: %q matches both DOI and arXiv shapes", ErrAmbiguous, raw)
	case isDOI:
		return ParseDOI(raw)
	case isArxiv:
		return ParseArxiv(raw)
	default:
		return ID{}, fmt.Errorf("%w: %q is neither DOI nor arXiv", ErrAmbiguous, raw)
	}
}

// ParseAs accepts an explicit kind plus raw identifier and requires the raw
// identifier to match the declared kind. Provider-tagged records use this
// instead of inferring kind from string shape.
func ParseAs(kind Kind, raw string) (ID, error) {
	switch kind {
	case KindDOI:
		// A DOI string may legally contain arXiv-looking text in its suffix
		// (DOIs are opaque strings), so classification here is by declared
		// kind and validation still rejects malformed DOI shapes.
		if !looksLikeDOI(raw) {
			return ID{}, fmt.Errorf("%w: %q declared DOI is not DOI-shaped", ErrAmbiguous, raw)
		}
		return ParseDOI(raw)
	case KindArxiv:
		if looksLikeDOI(raw) {
			return ID{}, fmt.Errorf("%w: %q declared arXiv also matches DOI shape", ErrAmbiguous, raw)
		}
		return ParseArxiv(raw)
	default:
		return ID{}, fmt.Errorf("%w: %d", ErrUnknownKind, kind)
	}
}

// DOIKey formats a normalized DOI as its canonical namespaced key.
func DOIKey(doi string) string { return doiKeyPrefix + doi }

// ArxivKey formats a versioned arXiv identifier as its canonical key. The
// identifier is preserved verbatim, so legacy PointID inputs do not change.
func ArxivKey(id string) string { return arxivKeyPrefix + id }

// FileNameFor returns a flat filename fragment for a namespaced canonical
// key. It percent-encodes every byte outside [a-z0-9._-] (so '/' and ':' in
// keys never reach a path) and revalidates the key, which keeps the mapping
// injective and path-safe. Callers should pass ID.FileName rather than
// constructing filenames by hand.
func FileNameFor(key string) (string, error) {
	if key == "" {
		return "", fmt.Errorf("%w: empty key", ErrMalformed)
	}
	if strings.HasPrefix(key, doiKeyPrefix) {
		doi, err := normalizeDOI(strings.TrimPrefix(key, doiKeyPrefix))
		if err != nil {
			return "", err
		}
		// normalizeDOI has already rejected control characters, backslashes
		// and traversal, and allowSlash=true is correct here: the slash in a
		// DOI key separates registrant from suffix and is normalised away by
		// encodeKey, which percent-encodes everything outside [a-z0-9._-].
		return encodeKey(doiKeyPrefix + doi), nil
	}
	if strings.HasPrefix(key, arxivKeyPrefix) {
		id, err := ParseArxiv(strings.TrimPrefix(key, arxivKeyPrefix))
		if err != nil {
			return "", err
		}
		return id.FileName, nil
	}
	return "", fmt.Errorf("%w: key must start with %q or %q", ErrAmbiguous, doiKeyPrefix, arxivKeyPrefix)
}

func doiID(doi string) ID {
	key := DOIKey(doi)
	fname := encodeKey(key)
	return ID{Kind: KindDOI, Key: key, FileName: fname}
}

func arxivID(id string) ID {
	key := ArxivKey(id)
	fname := encodeKey(key)
	return ID{Kind: KindArxiv, Key: key, FileName: fname}
}

func encodeKey(key string) string {
	var b strings.Builder
	b.Grow(len(key))
	for i := 0; i < len(key); i++ {
		c := key[i]
		if isPlainFilenameByte(c) {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

func isPlainFilenameByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '.' || c == '_' || c == '-'
}

// checkSafeText rejects control characters and traversal segments in raw
// identifiers before normalization. allowSlash preserves the slash that
// legitimately separates DOI registrant/suffix and arXiv categories.
func checkSafeText(raw string, allowSlash bool) error {
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if c < 0x20 || c == 0x7f {
			return fmt.Errorf("%w: control character in %q", ErrMalformed, raw)
		}
		if c == '\\' {
			return fmt.Errorf("%w: path separator in %q", ErrMalformed, raw)
		}
		if !allowSlash && c == '/' {
			return fmt.Errorf("%w: path separator in %q", ErrMalformed, raw)
		}
	}
	if strings.Contains(raw, "..") {
		return fmt.Errorf("%w: traversal segment in %q", ErrMalformed, raw)
	}
	return nil
}

func normalizeDOI(raw string) (string, error) {
	doi := strings.TrimSpace(raw)
	if doi == "" {
		return "", fmt.Errorf("%w: empty DOI", ErrMalformed)
	}
	if err := checkSafeText(raw, true); err != nil {
		return "", err
	}
	lower := strings.ToLower(doi)
	for _, prefix := range []string{
		"https://doi.org/",
		"http://doi.org/",
		"https://dx.doi.org/",
		"http://dx.doi.org/",
		"doi.org/",
		"dx.doi.org/",
		"doi:",
	} {
		if strings.HasPrefix(lower, prefix) {
			doi = strings.TrimSpace(doi[len(prefix):])
			break
		}
	}
	if !validDOI(doi) {
		return "", fmt.Errorf("%w: DOI %q has invalid shape", ErrMalformed, raw)
	}
	return strings.ToLower(doi), nil
}

func validDOI(doi string) bool {
	if len(doi) < 8 || !strings.HasPrefix(doi, "10.") {
		return false
	}
	registrant, suffix, ok := strings.Cut(doi[3:], "/")
	if !ok || len(registrant) < 4 || len(registrant) > 9 || registrant[0] == '0' {
		return false
	}
	for i := 0; i < len(registrant); i++ {
		if registrant[i] < '0' || registrant[i] > '9' {
			return false
		}
	}
	if suffix == "" || strings.HasSuffix(suffix, "/") || strings.Contains(suffix, "//") {
		return false
	}
	// A suffix made only of dots (or ending in one) is not a usable DOI
	// suffix: it yields a filename with a trailing dot, which Windows
	// silently strips, and "."/".." are path segments everywhere.
	if strings.HasSuffix(suffix, ".") || strings.HasPrefix(suffix, ".") {
		return false
	}
	for _, ch := range suffix {
		if !strings.ContainsRune("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789._;()/:<>+-", ch) {
			return false
		}
	}
	return true
}

// looksLikeDOI reports whether raw carries a DOI wrapper, doi: form, or a
// 10.xxxx/ DOI prefix. It is intentionally looser than validation so malformed
// DOI-looking input is classified as DOI and then rejected by ParseDOI, never
// mistaken for something else. Strings like "10.foo" (not DOI-shaped) are not
// treated as DOI and fall through to the ambiguous-kind error instead.
func looksLikeDOI(raw string) bool {
	lower := strings.ToLower(strings.TrimSpace(raw))
	for _, prefix := range []string{
		"https://doi.org/",
		"http://doi.org/",
		"https://dx.doi.org/",
		"http://dx.doi.org/",
		"doi.org/",
		"dx.doi.org/",
		"doi:",
	} {
		if strings.HasPrefix(lower, prefix) {
			return true
		}
	}
	rest, ok := strings.CutPrefix(lower, "10.")
	if !ok {
		return false
	}
	for i := 0; i < len(rest); i++ {
		if rest[i] < '0' || rest[i] > '9' {
			return rest[i] == '/' && i >= 4 && i <= 9
		}
	}
	return false
}

var (
	newArxivPattern    = regexp.MustCompile(`^[0-9]{2}(0[1-9]|1[0-2])\.[0-9]{4,5}(v[1-9][0-9]{0,3})?$`)
	newArxivVersion    = regexp.MustCompile(`^[0-9]{2}(0[1-9]|1[0-2])\.[0-9]{4,5}v[1-9][0-9]{0,3}$`)
	legacyArxivPattern = regexp.MustCompile(`^[\w.-]+/[0-9]{4,7}(v[1-9][0-9]{0,3})?$`)
	legacyArxivVersion = regexp.MustCompile(`^[\w.-]+/[0-9]{4,7}v[1-9][0-9]{0,3}$`)
	arxivURLPattern    = regexp.MustCompile(`^https?://([a-z0-9-]+\.)?arxiv\.org/(abs|pdf)/`)
)

// looksLikeArxiv recognizes bare, versioned and URL-wrapped arXiv
// identifiers, plus an explicit arxiv: prefix. It is used for
// disambiguation in Parse; ParseArxiv remains the strict validator.
func looksLikeArxiv(trimmed string) bool {
	lower := strings.ToLower(trimmed)
	if newArxivPattern.MatchString(lower) || legacyArxivPattern.MatchString(lower) {
		return true
	}
	if arxivURLPattern.MatchString(lower) {
		return true
	}
	return strings.HasPrefix(lower, "arxiv:")
}

// isVersionedArxiv reports whether id is a canonical arXiv identity: a
// new-style id must be versioned, while a legacy archive id may omit the
// version (internal/arxiv.FileName accepts "gr-qc/0002034").
func isVersionedArxiv(id string) bool {
	return newArxivVersion.MatchString(id) || legacyArxivPattern.MatchString(id)
}
