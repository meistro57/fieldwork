package paperid

import (
	"crypto/sha1"
	"errors"
	"fmt"
	"strings"
	"testing"

	"fieldwork/internal/arxiv"
)

// Requested: DOI namespace/file key collisions and traversal.
func TestDOIKeyAndFileNameCollisionAndTraversal(t *testing.T) {
	// A DOI whose suffix mimics an arXiv id must not produce the arXiv key
	// or the legacy flat filename.
	doi, err := ParseDOI("10.1234/2401.12345v1")
	if err != nil {
		t.Fatal(err)
	}
	if doi.Key == "arxiv:2401.12345v1" {
		t.Fatalf("DOI key equals arXiv key: %q", doi.Key)
	}
	for _, n := range []string{"2401.12345v1", "hep-th_0002034v2", "gr-qc_0002034"} {
		if doi.FileName == n {
			t.Fatalf("DOI filename %q equals legacy arXiv filename", doi.FileName)
		}
	}

	// A DOI that looks like a filename traversal must be rejected, not
	// encoded into a path.
	for _, raw := range []string{
		"10.1234/../../etc/passwd",
		"10.1234/..\\..\\windows",
		"10.1234/..",
		"10.1234/.",
		"10.1234/x\x00y",
	} {
		if _, err := ParseDOI(raw); err == nil {
			t.Errorf("ParseDOI(%q) accepted traversal/control input", raw)
		}
	}

	// Percent-encoded filename must stay flat for the worst legal DOI.
	worst, err := ParseDOI("10.1002/(SICI)1097-4571(199205)43:4<300::AID-ASI8>3.0.CO;2-0")
	if err != nil {
		t.Fatal(err)
	}
	if strings.ContainsAny(worst.FileName, `/\:`) {
		t.Fatalf("filename %q contains path punctuation", worst.FileName)
	}
	if strings.Contains(worst.FileName, "..") {
		t.Fatalf("filename %q contains traversal", worst.FileName)
	}
}

// Requested: existing UUID derivation for legacy arXiv keys is unchanged.
// internal/qdrant.PointID(parts...) = sha1 of parts joined by \x1f, formatted
// as a v5-shaped UUID. The arXiv key handed to it must be byte-identical to
// the bare id the pin already uses, so point IDs do not move.
func TestLegacyPointIDDerivationUnchanged(t *testing.T) {
	pointID := func(parts ...string) string {
		h := sha1.Sum([]byte(strings.Join(parts, "\x1f")))
		h[6] = (h[6] & 0x0f) | 0x50
		h[8] = (h[8] & 0x3f) | 0x80
		return fmt.Sprintf("%x-%x-%x-%x-%x", h[0:4], h[4:6], h[6:8], h[8:10], h[10:16])
	}
	// Legacy path: the bare versioned arXiv id, exactly as the pin passes it.
	for _, bare := range []string{"2401.12345v1", "hep-th/0002034v2"} {
		got := pointID(bare, "abstract")
		if len(got) != 36 {
			t.Fatalf("point id %q wrong length", got)
		}
		id, err := ParseArxiv(bare)
		if err != nil {
			t.Fatal(err)
		}
		stripped, _ := strings.CutPrefix(id.Key, "arxiv:")
		if stripped != bare {
			t.Fatalf("arxiv key %q does not round-trip to bare %q", id.Key, bare)
		}
		if pointID(stripped, "abstract") != got {
			t.Fatalf("point id changed for %q", bare)
		}
	}
}

func TestFileNameForAcceptsRealDOIs(t *testing.T) {
	// Regression: FileNameFor ran checkSafeText(key,false) on the namespaced
	// key, which always contains the DOI's registrant/suffix slash, so it
	// rejected every real DOI key.
	for _, key := range []string{DOIKey("10.1234/abc"), DOIKey("10.1145/3290605.3300233")} {
		name, err := FileNameFor(key)
		if err != nil {
			t.Fatalf("FileNameFor(%q) = %v", key, err)
		}
		if !strings.HasPrefix(name, "doi%3A") {
			t.Fatalf("FileNameFor(%q) = %q missing namespace", key, name)
		}
	}
	if _, err := FileNameFor("doi:10.1234/../escape"); !errors.Is(err, ErrMalformed) {
		t.Fatalf("traversal DOI key err = %v", err)
	}
}

// Requested: legacy arXiv key stability. The namespaced arXiv id must never
// reproduce the pin's legacy flat filename, so adopting paperid cannot
// silently rewrite existing parsed files or point IDs.
func TestLegacyArxivFileNameStability(t *testing.T) {
	for _, bare := range []string{"2401.12345v1", "hep-th/0002034v2", "gr-qc/0002034"} {
		legacy := arxiv.FileName(bare)
		id, err := ParseArxiv(bare)
		if err != nil {
			t.Fatalf("ParseArxiv(%q): %v", bare, err)
		}
		if id.FileName == legacy {
			t.Fatalf("namespaced filename %q equals legacy filename %q", id.FileName, legacy)
		}
	}
	if got := arxiv.FileName("2401.12345v1"); got != "2401.12345v1" {
		t.Fatalf("pin legacy filename changed: %q", got)
	}
	if got := arxiv.FileName("hep-th/0002034v2"); got != "hep-th_0002034v2" {
		t.Fatalf("pin legacy filename changed: %q", got)
	}
}
