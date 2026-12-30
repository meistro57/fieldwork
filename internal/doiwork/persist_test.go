package doiwork

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"fieldwork/internal/crossref"
	"fieldwork/internal/openaccess"
)

func completeResult(t *testing.T, doi string, pdf []byte) *Result {
	t.Helper()
	sum := sha256.Sum256(pdf)
	return &Result{
		DOI:     doi,
		PaperID: "doi:" + strings.ToLower(doi),
		Metadata: &crossref.Work{
			DOI:   doi,
			Title: "A Title",
			Authors: []crossref.Author{
				{Given: "Ada", Family: "Lovelace"},
				{Name: "Consortium"},
			},
		},
		OA:     foundOA(),
		Status: StatusComplete,
		PDF:    pdf,
		SHA256: hex.EncodeToString(sum[:]),
	}
}

func readManifest(t *testing.T, path string) Manifest {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read manifest: %v", err)
	}
	var m Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("decode manifest: %v", err)
	}
	return m
}

func TestSaveCompleteWritesPDFAndManifest(t *testing.T) {
	root := t.TempDir()
	pdf := []byte("%PDF-1.7 body bytes")
	res := completeResult(t, "10.1000/ABC.1", pdf)

	item, err := NewStore(root).Save(res)
	if err != nil {
		t.Fatalf("Save: %v", err)
	}
	gotPDF, err := os.ReadFile(item.PDFPath)
	if err != nil {
		t.Fatalf("read pdf: %v", err)
	}
	if string(gotPDF) != string(pdf) {
		t.Fatalf("pdf = %q", gotPDF)
	}
	// The approved identity contract (internal/paperid.FileNameFor) percent-encodes
	// every byte outside [a-z0-9._-], so ':' and '/' never reach a path while the
	// DOI text still appears inside the encoded fragment. Assert path safety, not
	// substring absence: one flat item directory, a flat pdf filename, no separator.
	if got := filepath.Dir(item.PDFPath); got != item.Dir {
		t.Fatalf("pdf path escapes item dir: %q not in %q", item.PDFPath, item.Dir)
	}
	if base := filepath.Base(item.PDFPath); strings.ContainsAny(base, "/\\") || base != item.Key+".pdf" {
		t.Fatalf("pdf filename is not the flat item key: %q", base)
	}
	if strings.ContainsAny(item.Key, "/\\") || strings.Contains(item.Key, "..") {
		t.Fatalf("item key is not path-safe: %q", item.Key)
	}

	raw, err := os.ReadFile(item.ManifestPath)
	if err != nil {
		t.Fatalf("read manifest: %v", err)
	}
	if strings.Contains(string(raw), string(pdf)) {
		t.Fatal("manifest contains PDF bytes")
	}
	m := readManifest(t, item.ManifestPath)
	if m.DOI != "10.1000/abc.1" || m.Status != StatusComplete {
		t.Fatalf("manifest identity = %q / %q", m.DOI, m.Status)
	}
	if m.Metadata == nil || m.Metadata.Title != "A Title" || len(m.Metadata.Authors) != 2 {
		t.Fatalf("manifest metadata = %+v", m.Metadata)
	}
	if m.Provenance == nil || m.Provenance.Evidence != res.OA.Evidence || !m.Provenance.IsOpenAccess {
		t.Fatalf("manifest provenance = %+v", m.Provenance)
	}
	if m.PDF == nil || m.PDF.SHA256 != res.SHA256 || m.PDF.Bytes != len(pdf) {
		t.Fatalf("manifest pdf = %+v", m.PDF)
	}
	if m.PDF.Filename != filepath.Base(item.PDFPath) {
		t.Fatalf("manifest filename = %q", m.PDF.Filename)
	}

	again, err := NewStore(root).Save(res)
	if err != nil {
		t.Fatalf("idempotent Save: %v", err)
	}
	if again.PDFPath != item.PDFPath || again.ManifestPath != item.ManifestPath {
		t.Fatalf("paths changed on retry: %+v", again)
	}
}

func TestSaveSkipRecordsEvidenceWithoutPDF(t *testing.T) {
	root := t.TempDir()
	oa := &openaccess.Result{
		State:        openaccess.StateNotOpenAccess,
		DOI:          "10.1000/skip",
		IsOpenAccess: false,
		Evidence:     "not flagged open access",
	}
	res := &Result{
		DOI:      "10.1000/skip",
		Metadata: &crossref.Work{DOI: "10.1000/skip", Title: "Title"},
		OA:       oa,
		Status:   StatusNotOpenAccess,
	}
	item, err := NewStore(root).Save(res)
	if err != nil {
		t.Fatalf("Save: %v", err)
	}
	if item.PDFPath != "" {
		t.Fatalf("skip wrote PDF path %q", item.PDFPath)
	}
	entries, err := os.ReadDir(item.Dir)
	if err != nil {
		t.Fatalf("read dir: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != item.Key+".json" {
		t.Fatalf("item dir = %v, want only manifest", entries)
	}
	m := readManifest(t, item.ManifestPath)
	if m.Status != StatusNotOpenAccess || m.PDF != nil {
		t.Fatalf("manifest = %+v", m)
	}
	if m.Provenance == nil || m.Provenance.Evidence != oa.Evidence {
		t.Fatalf("provenance = %+v", m.Provenance)
	}
}

func TestSaveFailedRecordsPartialEvidenceWithoutPDF(t *testing.T) {
	root := t.TempDir()
	res := &Result{
		DOI:      "10.1000/fail",
		Metadata: &crossref.Work{DOI: "10.1000/fail"},
		OA:       foundOA(),
		Status:   StatusFailed,
	}
	item, err := NewStore(root).Save(res)
	if err != nil {
		t.Fatalf("Save: %v", err)
	}
	m := readManifest(t, item.ManifestPath)
	if m.Status != StatusFailed || m.PDF != nil || m.Provenance == nil {
		t.Fatalf("manifest = %+v", m)
	}
}

func TestSaveConflictDoesNotOverwrite(t *testing.T) {
	root := t.TempDir()
	first := completeResult(t, "10.1000/abc", []byte("%PDF-1.7 first"))
	item, err := NewStore(root).Save(first)
	if err != nil {
		t.Fatalf("Save first: %v", err)
	}

	second := completeResult(t, "10.1000/abc", []byte("%PDF-1.7 second"))
	if _, err := NewStore(root).Save(second); !errors.Is(err, ErrItemConflict) {
		t.Fatalf("Save second err = %v, want ErrItemConflict", err)
	}
	gotPDF, err := os.ReadFile(item.PDFPath)
	if err != nil {
		t.Fatalf("read pdf: %v", err)
	}
	if string(gotPDF) != "%PDF-1.7 first" {
		t.Fatalf("existing PDF overwritten: %q", gotPDF)
	}
	raw, err := os.ReadFile(item.ManifestPath)
	if err != nil {
		t.Fatalf("read manifest: %v", err)
	}
	var m Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("decode manifest: %v", err)
	}
	if m.PDF == nil || m.PDF.SHA256 != first.SHA256 {
		t.Fatalf("existing manifest overwritten: %+v", m.PDF)
	}

	metaChange := completeResult(t, "10.1000/abc", []byte("%PDF-1.7 first"))
	metaChange.Metadata.Title = "Other"
	metaChange.OA.Evidence = "different provenance"
	if _, err := NewStore(root).Save(metaChange); !errors.Is(err, ErrItemConflict) {
		t.Fatalf("Save changed metadata err = %v, want ErrItemConflict", err)
	}
}

func TestSaveInvalidDigestWritesNothing(t *testing.T) {
	root := t.TempDir()
	pdf := []byte("%PDF-1.7 body")

	bad := completeResult(t, "10.1000/abc", pdf)
	bad.SHA256 = strings.Repeat("0", 64)
	item, err := NewStore(root).Save(bad)
	if !errors.Is(err, ErrDigestMismatch) {
		t.Fatalf("err = %v, want ErrDigestMismatch", err)
	}
	if item != nil {
		t.Fatalf("item = %+v, want nil", item)
	}

	malformed := completeResult(t, "10.1000/abc", pdf)
	malformed.SHA256 = "not-a-digest"
	if _, err := NewStore(root).Save(malformed); !errors.Is(err, ErrInvalidResult) {
		t.Fatalf("err = %v, want ErrInvalidResult", err)
	}

	if entries, err := os.ReadDir(root); err != nil || len(entries) != 0 {
		t.Fatalf("root entries = %v, err = %v; want empty", entries, err)
	}
}

func TestSaveRejectsUnsafeOutputs(t *testing.T) {
	res := completeResult(t, "10.1000/abc", []byte("%PDF-1.7 body"))

	if _, err := NewStore("").Save(res); !errors.Is(err, ErrUnsafeOutputDir) {
		t.Fatalf("empty dir err = %v", err)
	}

	root := t.TempDir()
	real := filepath.Join(t.TempDir(), "real")
	if err := os.MkdirAll(real, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(real, link); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	if _, err := NewStore(link).Save(res); !errors.Is(err, ErrUnsafeOutputDir) {
		t.Fatalf("symlink dir err = %v", err)
	}
	if entries, err := os.ReadDir(real); err != nil || len(entries) != 0 {
		t.Fatalf("symlink target written: %v / %v", entries, err)
	}
}

func TestSaveRejectsSymlinkedManifest(t *testing.T) {
	root := t.TempDir()
	res := completeResult(t, "10.1000/abc", []byte("%PDF-1.7 body"))
	key, err := ItemKey(res.DOI)
	if err != nil {
		t.Fatal(err)
	}
	itemDir := filepath.Join(root, key)
	if err := os.MkdirAll(itemDir, 0o755); err != nil {
		t.Fatal(err)
	}
	victim := filepath.Join(t.TempDir(), "victim.json")
	if err := os.WriteFile(victim, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, filepath.Join(itemDir, key+".json")); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	if _, err := NewStore(root).Save(res); !errors.Is(err, ErrUnsafeOutput) {
		t.Fatalf("err = %v, want ErrUnsafeOutput", err)
	}
	got, err := os.ReadFile(victim)
	if err != nil || string(got) != "keep" {
		t.Fatalf("symlink target modified: %q / %v", got, err)
	}
}

func TestSaveRejectsNonOpenAccessCarryingPDF(t *testing.T) {
	root := t.TempDir()
	res := completeResult(t, "10.1000/abc", []byte("%PDF-1.7 body"))
	res.Status = StatusNotOpenAccess
	if _, err := NewStore(root).Save(res); !errors.Is(err, ErrInvalidResult) {
		t.Fatalf("err = %v, want ErrInvalidResult", err)
	}
}

func TestSaveManifestConflictDoesNotLeaveOrphanPDF(t *testing.T) {
	root := t.TempDir()
	res := completeResult(t, "10.1000/abc", []byte("%PDF-1.7 body"))
	key, err := ItemKey(res.DOI)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, key)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	// A manifest from some other item already occupies this path, but no PDF
	// has been published yet.
	if err := os.WriteFile(filepath.Join(dir, key+".json"), []byte("tampered"), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := NewStore(root).Save(res); !errors.Is(err, ErrItemConflict) {
		t.Fatalf("err = %v, want ErrItemConflict", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".pdf") {
			t.Fatalf("orphan PDF published before manifest conflict: %s", e.Name())
		}
	}
	if len(entries) != 1 {
		t.Fatalf("item dir = %v, want only the pre-existing manifest", entries)
	}
}

func TestSaveTraversalDOIProducesFlatKey(t *testing.T) {
	root := t.TempDir()
	res := completeResult(t, "10.1000/../../etc/passwd", []byte("%PDF-1.7 body"))
	item, err := NewStore(root).Save(res)
	if err == nil {
		if strings.Contains(item.PDFPath, "..") || !strings.HasPrefix(item.PDFPath, root) {
			t.Fatalf("path escaped output root: %q", item.PDFPath)
		}
		if strings.Contains(item.Key, "/") {
			t.Fatalf("key is not flat: %q", item.Key)
		}
	}
}

func TestSaveRejectsSymlinkedItemDir(t *testing.T) {
	root := t.TempDir()
	res := completeResult(t, "10.1000/abc", []byte("%PDF-1.7 body"))
	key, err := ItemKey(res.DOI)
	if err != nil {
		t.Fatal(err)
	}
	victim := t.TempDir()
	if err := os.Symlink(victim, filepath.Join(root, key)); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	if _, err := NewStore(root).Save(res); !errors.Is(err, ErrUnsafeOutput) {
		t.Fatalf("err = %v, want ErrUnsafeOutput", err)
	}
	if entries, err := os.ReadDir(victim); err != nil || len(entries) != 0 {
		t.Fatalf("wrote through symlinked item dir: %v / %v", entries, err)
	}
}
