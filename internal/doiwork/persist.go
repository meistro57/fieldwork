package doiwork

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"fieldwork/internal/paperid"
)

var (
	ErrInvalidResult   = errors.New("doiwork: invalid result for persistence")
	ErrUnsafeOutputDir = errors.New("doiwork: unsafe output directory")
	ErrUnsafeOutput    = errors.New("doiwork: unsafe output path")
	ErrDigestMismatch  = errors.New("doiwork: pdf digest mismatch")
	ErrItemConflict    = errors.New("doiwork: existing item has different content")
)

// Manifest is the per-item JSON record: metadata, OA provenance, status and
// PDF digest. PMID and PMCID are OA identifiers and live under provenance.
type Manifest struct {
	DOI        string        `json:"doi"`
	PaperID    string        `json:"paper_id"`
	Status     Status        `json:"status"`
	Metadata   *ManifestMeta `json:"metadata,omitempty"`
	Provenance *ManifestOA   `json:"oa_provenance,omitempty"`
	PDF        *ManifestPDF  `json:"pdf,omitempty"`
}

type ManifestMeta struct {
	DOI             string   `json:"doi,omitempty"`
	Title           string   `json:"title,omitempty"`
	Abstract        string   `json:"abstract,omitempty"`
	PublicationDate string   `json:"publication_date,omitempty"`
	LandingURL      string   `json:"landing_url,omitempty"`
	Authors         []string `json:"authors,omitempty"`
}

type ManifestOA struct {
	State        string `json:"state,omitempty"`
	Source       string `json:"source,omitempty"`
	PMID         string `json:"pmid,omitempty"`
	PMCID        string `json:"pmcid,omitempty"`
	IsOpenAccess bool   `json:"is_open_access"`
	PDFURL       string `json:"pdf_url,omitempty"`
	Evidence     string `json:"evidence,omitempty"`
}

type ManifestPDF struct {
	Filename string `json:"filename"`
	Bytes    int    `json:"bytes"`
	SHA256   string `json:"sha256"`
}

type StoredItem struct {
	Dir          string
	Key          string
	PDFPath      string
	ManifestPath string
}

// ItemKey returns the stable, path-safe item name for a canonical DOI.
func ItemKey(rawDOI string) (string, error) {
	id, err := paperid.ParseDOI(rawDOI)
	if err != nil {
		return "", err
	}
	return id.FileName, nil
}

// Store persists acquisition results under a caller-supplied directory. It
// runs no network or database I/O and never deletes or replaces content.
type Store struct {
	Dir string
}

func NewStore(dir string) *Store {
	return &Store{Dir: dir}
}

// Save writes the item's manifest (and PDF when present) atomically. It fails
// with ErrItemConflict if the item already exists with different content. A
// retry with identical content succeeds without rewriting.
func (s *Store) Save(res *Result) (*StoredItem, error) {
	if res == nil {
		return nil, fmt.Errorf("%w: nil result", ErrInvalidResult)
	}
	key, err := ItemKey(res.DOI)
	if err != nil {
		return nil, fmt.Errorf("%w: doi: %v", ErrInvalidResult, err)
	}
	if res.PaperID != "" {
		want := "doi:" + strings.ToLower(strings.TrimSpace(res.DOI))
		if got := strings.ToLower(strings.TrimSpace(res.PaperID)); got != want {
			return nil, fmt.Errorf("%w: paper id %q does not match DOI %q", ErrInvalidResult, res.PaperID, res.DOI)
		}
	}
	if res.Status == StatusComplete && res.OA == nil {
		return nil, fmt.Errorf("%w: complete result without OA provenance", ErrInvalidResult)
	}
	pdf, manifest, err := buildItem(res, key)
	if err != nil {
		return nil, err
	}
	dir, err := s.prepareDir()
	if err != nil {
		return nil, err
	}
	item := &StoredItem{Dir: filepath.Join(dir, key), Key: key}
	if pdf != nil {
		item.PDFPath = filepath.Join(item.Dir, pdf.filename)
	}
	item.ManifestPath = filepath.Join(item.Dir, key+".json")

	if err := os.Mkdir(item.Dir, 0o755); err != nil {
		if !errors.Is(err, os.ErrExist) {
			return nil, fmt.Errorf("doiwork: create item dir: %w", err)
		}
		info, statErr := os.Lstat(item.Dir)
		if statErr != nil {
			return nil, fmt.Errorf("doiwork: inspect item dir: %w", statErr)
		}
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("%w: item path %q is not a directory", ErrUnsafeOutput, item.Dir)
		}
	}

	// Pre-flight both targets before publishing anything. Without this, a
	// conflicting manifest would be discovered only after a new PDF had
	// already been linked into place, leaving a torn item: our PDF beside
	// somebody else's manifest.
	if pdf != nil {
		if err := checkTarget(item.PDFPath, pdf.data); err != nil {
			return nil, err
		}
	}
	if err := checkTarget(item.ManifestPath, manifest); err != nil {
		return nil, err
	}

	if pdf != nil {
		if err := ensureFile(item.PDFPath, pdf.data); err != nil {
			return nil, err
		}
	}
	if err := ensureFile(item.ManifestPath, manifest); err != nil {
		return nil, err
	}
	return item, nil
}

type pdfArtifact struct {
	filename string
	data     []byte
}

func buildItem(res *Result, key string) (*pdfArtifact, []byte, error) {
	manifest := &Manifest{
		DOI:        strings.ToLower(strings.TrimSpace(res.DOI)),
		PaperID:    "doi:" + strings.ToLower(strings.TrimSpace(res.DOI)),
		Status:     res.Status,
		Metadata:   manifestMeta(res),
		Provenance: manifestOA(res),
	}

	switch res.Status {
	case StatusComplete:
		if len(res.PDF) == 0 {
			return nil, nil, fmt.Errorf("%w: complete result without PDF", ErrInvalidResult)
		}
		want := strings.ToLower(strings.TrimSpace(res.SHA256))
		if len(want) != sha256.Size*2 {
			return nil, nil, fmt.Errorf("%w: sha256 must be 64 hex characters", ErrInvalidResult)
		}
		sum := sha256.Sum256(res.PDF)
		if got := hex.EncodeToString(sum[:]); got != want {
			return nil, nil, fmt.Errorf("%w: declared %s, computed %s", ErrDigestMismatch, want, got)
		}
		manifest.PDF = &ManifestPDF{
			Filename: key + ".pdf",
			Bytes:    len(res.PDF),
			SHA256:   want,
		}
	case StatusNotOpenAccess, StatusFailed:
		if len(res.PDF) != 0 || strings.TrimSpace(res.SHA256) != "" {
			return nil, nil, fmt.Errorf("%w: status %q must not carry PDF or digest", ErrInvalidResult, res.Status)
		}
	default:
		return nil, nil, fmt.Errorf("%w: unknown status %q", ErrInvalidResult, res.Status)
	}

	raw, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return nil, nil, fmt.Errorf("doiwork: encode manifest: %w", err)
	}
	raw = append(raw, '\n')

	var pdf *pdfArtifact
	if manifest.PDF != nil {
		pdf = &pdfArtifact{filename: manifest.PDF.Filename, data: res.PDF}
	}
	return pdf, raw, nil
}

func manifestMeta(res *Result) *ManifestMeta {
	if res.Metadata == nil {
		return nil
	}
	m := &ManifestMeta{
		DOI:             res.Metadata.DOI,
		Title:           res.Metadata.Title,
		Abstract:        res.Metadata.Abstract,
		PublicationDate: res.Metadata.PublicationDate,
		LandingURL:      res.Metadata.LandingURL,
	}
	for _, a := range res.Metadata.Authors {
		name := strings.TrimSpace(strings.TrimSpace(a.Given) + " " + strings.TrimSpace(a.Family))
		if name == "" {
			name = strings.TrimSpace(a.Name)
		}
		if name != "" {
			m.Authors = append(m.Authors, name)
		}
	}
	return m
}

func manifestOA(res *Result) *ManifestOA {
	if res.OA == nil {
		return nil
	}
	return &ManifestOA{
		State:        res.OA.State,
		Source:       res.OA.Source,
		PMID:         res.OA.PMID,
		PMCID:        res.OA.PMCID,
		IsOpenAccess: res.OA.IsOpenAccess,
		PDFURL:       res.OA.PDFURL,
		Evidence:     res.OA.Evidence,
	}
}

// prepareDir resolves and validates the caller-supplied output directory.
// Symlinked components are rejected so writes cannot be redirected elsewhere.
func (s *Store) prepareDir() (string, error) {
	if strings.TrimSpace(s.Dir) == "" {
		return "", fmt.Errorf("%w: empty output directory", ErrUnsafeOutputDir)
	}
	abs, err := filepath.Abs(s.Dir)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrUnsafeOutputDir, err)
	}
	if err := rejectSymlinkPath(abs); err != nil {
		return "", err
	}
	if err := os.MkdirAll(abs, 0o755); err != nil {
		return "", fmt.Errorf("%w: create output dir: %v", ErrUnsafeOutputDir, err)
	}
	real, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", fmt.Errorf("%w: resolve output dir: %v", ErrUnsafeOutputDir, err)
	}
	info, err := os.Lstat(real)
	if err != nil {
		return "", fmt.Errorf("%w: stat output dir: %v", ErrUnsafeOutputDir, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("%w: %q is not a directory", ErrUnsafeOutputDir, s.Dir)
	}
	return real, nil
}

func rejectSymlinkPath(abs string) error {
	cur := filepath.VolumeName(abs) + string(filepath.Separator)
	rest := strings.TrimPrefix(strings.TrimPrefix(abs, filepath.VolumeName(abs)), string(filepath.Separator))
	for _, part := range strings.Split(rest, string(filepath.Separator)) {
		if part == "" {
			continue
		}
		cur = filepath.Join(cur, part)
		info, err := os.Lstat(cur)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("%w: inspect %q: %v", ErrUnsafeOutputDir, cur, err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%w: symlink in path %q", ErrUnsafeOutputDir, cur)
		}
	}
	return nil
}

// checkTarget performs ensureFile's validation without writing: a target that
// exists with identical content, or is absent, is fine; a symlink, non-regular
// file, or different content is an error.
func checkTarget(path string, data []byte) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("%w: inspect %q: %v", ErrUnsafeOutput, path, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%w: %q is a symlink", ErrUnsafeOutput, path)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%w: %q is not a regular file", ErrUnsafeOutput, path)
	}
	existing, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("doiwork: read existing %q: %w", path, err)
	}
	if string(existing) == string(data) {
		return nil
	}
	return fmt.Errorf("%w: %q already exists with different content", ErrItemConflict, path)
}

// ensureFile publishes content at path. Existing symlinks, non-regular files,
// and different content are errors; identical regular files are left in place.
func ensureFile(path string, data []byte) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return writeAtomic(path, data)
	}
	if err != nil {
		return fmt.Errorf("%w: inspect %q: %v", ErrUnsafeOutput, path, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%w: %q is a symlink", ErrUnsafeOutput, path)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%w: %q is not a regular file", ErrUnsafeOutput, path)
	}
	existing, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("doiwork: read existing %q: %w", path, err)
	}
	if string(existing) == string(data) {
		return nil
	}
	return fmt.Errorf("%w: %q already exists with different content", ErrItemConflict, path)
}

// writeAtomic writes to a temp file in the same directory and hard-links it
// into place. link(2) fails if the target appeared meanwhile, so existing
// content is never replaced.
func writeAtomic(path string, data []byte) (err error) {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return fmt.Errorf("doiwork: create temp file: %w", err)
	}
	tmpName := tmp.Name()
	defer func() {
		if err != nil {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err = tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("doiwork: write temp file: %w", err)
	}
	if err = tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("doiwork: sync temp file: %w", err)
	}
	if err = tmp.Close(); err != nil {
		return fmt.Errorf("doiwork: close temp file: %w", err)
	}
	if err = os.Chmod(tmpName, 0o644); err != nil {
		return fmt.Errorf("doiwork: chmod temp file: %w", err)
	}
	if err = os.Link(tmpName, path); err != nil {
		if errors.Is(err, os.ErrExist) {
			_ = os.Remove(tmpName)
			return ensureFile(path, data)
		}
		return fmt.Errorf("doiwork: publish %q: %w", path, err)
	}
	if err = os.Remove(tmpName); err != nil {
		return fmt.Errorf("doiwork: remove temp file: %w", err)
	}
	return nil
}
