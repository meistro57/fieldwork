package paperid

import (
	"errors"
	"strings"
	"testing"
)

func TestParseDOISeedShapes(t *testing.T) {
	cases := []string{
		"10.1000/xyz",
		"10.1111/phc3.70073",
		"10.1002/(SICI)1097-4571(199205)43:4<300::AID-ASI8>3.0.CO;2-0",
		"10.1007/s00442-024-05601-3",
		"10.1145/3290605.3300233",
		"10.1103/PhysRevLett.116.061102",
		"10.1093/mnras/stz1234",
		"10.1038/s41586-020-2649-2",
	}
	for _, raw := range cases {
		id, err := ParseDOI(raw)
		if err != nil {
			t.Fatalf("ParseDOI(%q) unexpected error: %v", raw, err)
		}
		if id.Kind != KindDOI || id.Kind.String() != "doi" {
			t.Fatalf("ParseDOI(%q).Kind = %v, want DOI", raw, id.Kind)
		}
		if got, want := id.Key, "doi:"+strings.ToLower(raw); got != want {
			t.Fatalf("ParseDOI(%q).Key = %q, want %q", raw, got, want)
		}
		if id.FileName == "" || id.FileName != encodeKey(id.Key) {
			t.Fatalf("ParseDOI(%q).FileName = %q; want encoding of key", raw, id.FileName)
		}
		assertPathSafe(t, id.FileName)
	}
}

func TestDOICaseAndWrapperAliases(t *testing.T) {
	canonical, err := ParseDOI("10.1145/abc.1")
	if err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{
		"10.1145/abc.1",
		" 10.1145/AbC.1 ",
		"10.1145/ABC.1",
		"doi:10.1145/ABC.1",
		"DOI:10.1145/AbC.1",
		"doi.org/10.1145/AbC.1",
		"dx.doi.org/10.1145/ABC.1",
		"https://doi.org/10.1145/AbC.1",
		"http://doi.org/10.1145/ABC.1",
		"https://dx.doi.org/10.1145/aBc.1",
		"http://dx.doi.org/10.1145/AbC.1",
		"HTTPS://DOI.ORG/10.1145/AbC.1",
		"Http://Dx.Doi.Org/10.1145/aBc.1",
	} {
		id, err := ParseDOI(raw)
		if err != nil {
			t.Fatalf("ParseDOI(%q): %v", raw, err)
		}
		if id != canonical {
			t.Fatalf("ParseDOI(%q) = %+v, want %+v", raw, id, canonical)
		}
	}
	if canonical.Key != "doi:10.1145/abc.1" {
		t.Fatalf("canonical key = %q", canonical.Key)
	}
	assertPathSafe(t, canonical.FileName)
}

func assertPathSafe(t *testing.T, name string) {
	t.Helper()
	if name == "" {
		t.Fatal("empty filename")
	}
	if name == "." || name == ".." {
		t.Fatalf("filename %q is a dot path", name)
	}
	if strings.Contains(name, "..") {
		t.Fatalf("filename %q contains traversal", name)
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if c < 0x20 || c == 0x7f || c == '/' || c == '\\' || c == ':' {
			t.Fatalf("filename %q not path-safe at byte %d", name, i)
		}
		if c == '%' && (i+2 >= len(name) || !isHex(name[i+1]) || !isHex(name[i+2])) {
			t.Fatalf("filename %q has malformed percent escape at %d", name, i)
		}
	}
}

func isHex(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F'
}

func TestParseErrors(t *testing.T) {
	bad := []string{
		"",
		"   ",
		"10.",
		"10.1234",
		"10.1234/",
		"10.01234/leading-zero",
		"10.12345/has space",
		"10.1234/quote\"suffix",
		`10.1234/back\slash`,
		"10.1234/../traversal",
		"10.1234/a..b",
		"10.1234/a\x00b",
		"10.1234/a\x7fb",
		"10.1234/a\nb",
		"../../etc/passwd",
		"10.1234/a//b",
		"10.1234/trailing/",
	}
	for _, raw := range bad {
		if _, err := ParseDOI(raw); !errors.Is(err, ErrMalformed) {
			t.Errorf("ParseDOI(%q) err = %v, want ErrMalformed", raw, err)
		}
	}
}

func TestArxivVersionedPreserved(t *testing.T) {
	cases := []string{
		"2612.02612v1",
		"2401.12345v2",
		"hep-th/0002034v2",
		"gr-qc/0002034",
		"hep-th/9901001",
		"math.AG/0101001v10",
	}
	for _, raw := range cases {
		id, err := ParseArxiv(raw)
		if err != nil {
			t.Fatalf("ParseArxiv(%q) unexpected error: %v", raw, err)
		}
		if id.Kind != KindArxiv || id.Kind.String() != "arxiv" {
			t.Fatalf("ParseArxiv(%q).Kind = %v, want arXiv", raw, id.Kind)
		}
		if got, want := id.Key, "arxiv:"+raw; got != want {
			t.Fatalf("ParseArxiv(%q).Key = %q, want %q", raw, id.Key, want)
		}
		// FileName encodes the namespaced key, so legacy flat filenames
		// (e.g. "hep-th_0002034v2", "2401.12345v1") can never be produced.
		if want := encodeKey(id.Key); id.FileName != want {
			t.Fatalf("ParseArxiv(%q).FileName = %q, want %q", raw, id.FileName, want)
		}
		assertPathSafe(t, id.FileName)
	}
}

func TestParseArxivRejectsInvalid(t *testing.T) {
	bad := []string{
		"",
		"2401.12345", // bare, not versioned
		// A legacy archive id with no version is a valid identity: the pin's
		// internal/arxiv.FileName and scripts/gen_catalog.py both accept
		// "gr-qc/0002034", and the valid table above requires it. Only the
		// new-style form must be versioned.
		"2401.12345v",                        // missing version digits
		"2401.12345v0",                       // v0 not canonical
		"2401.12345v99999",                   // version too long
		"hep-th/0002034v0",                   // v0 not canonical
		"hep-th/../0002034v1",                // traversal
		"https://arxiv.org/abs/2401.12345v1", // URL is not canonical
		"2401.12345v1 extra",
		"2401.12345v1\x00",
		"arXiv:2401.12345v1",
		"10.1234/abc",
	}
	for _, raw := range bad {
		if _, err := ParseArxiv(raw); err == nil {
			t.Errorf("ParseArxiv(%q) accepted invalid input", raw)
		}
	}
}

func TestParseKindDisambiguation(t *testing.T) {
	if id, err := Parse("10.1234/abc"); err != nil || id.Kind != KindDOI {
		t.Fatalf("Parse DOI = (%v, %v)", id, err)
	}
	if id, err := Parse("hep-th/0002034v2"); err != nil || id.Kind != KindArxiv {
		t.Fatalf("Parse arXiv = (%v, %v)", id, err)
	}
	// Neither a DOI nor an arXiv identifier: ambiguous kind.
	for _, raw := range []string{"foo/bar", "1647.06483v1", "10.foo/bar", "arxiv/bogus", "not-an-id"} {
		if _, err := Parse(raw); !errors.Is(err, ErrAmbiguous) {
			t.Errorf("Parse(%q) err = %v, want ErrAmbiguous", raw, err)
		}
	}
	// arXiv URLs are classified as arXiv-shaped but are not canonical
	// versioned IDs, so Parse must reject them rather than guessing. They
	// contain traversal-like dots in the host, so they fail as malformed.
	if _, err := Parse("https://arxiv.org/abs/2401.12345v1"); !errors.Is(err, ErrMalformed) {
		t.Errorf("Parse arXiv URL err = %v, want ErrMalformed", err)
	}
	// Invalid DOI shape is reported as malformed, not misclassified.
	if _, err := Parse("10.1234/has space"); !errors.Is(err, ErrMalformed) {
		t.Errorf("Parse malformed DOI err = %v, want ErrMalformed", err)
	}
}

func TestParseAsKindAndRejectsWrongKind(t *testing.T) {
	if _, err := ParseAs(KindDOI, "10.1234/abc"); err != nil {
		t.Fatalf("ParseAs DOI: %v", err)
	}
	if _, err := ParseAs(KindArxiv, "2401.12345v1"); err != nil {
		t.Fatalf("ParseAs arXiv: %v", err)
	}
	if _, err := ParseAs(KindUnknown, "10.1234/abc"); !errors.Is(err, ErrUnknownKind) {
		t.Fatalf("ParseAs unknown = %v, want ErrUnknownKind", err)
	}
	if _, err := ParseAs(KindDOI, "2401.12345v1"); !errors.Is(err, ErrAmbiguous) {
		t.Fatalf("ParseAs(DOI, arXiv-shaped) = %v, want ErrAmbiguous", err)
	}
	if _, err := ParseAs(KindArxiv, "10.1234/abc"); !errors.Is(err, ErrAmbiguous) {
		t.Fatalf("ParseAs(arXiv, DOI-shaped) = %v, want ErrAmbiguous", err)
	}
	if _, err := ParseAt(KindDOI, "10.1234/abc"); err != nil {
		t.Fatalf("ParseAt DOI: %v", err)
	}
}

func TestDOIAndArxivNeverCollide(t *testing.T) {
	// A DOI suffix can mimic an arXiv identifier; keys and filenames must
	// stay distinct in both directions.
	doi, err := ParseDOI("10.1234/2401.12345v1")
	if err != nil {
		t.Fatal(err)
	}
	arx, err := ParseArxiv("2401.12345v1")
	if err != nil {
		t.Fatal(err)
	}
	if doi.Key == arx.Key {
		t.Fatalf("DOI key %q collides with arXiv key %q", doi.Key, arx.Key)
	}
	if doi.FileName == arx.FileName {
		t.Fatalf("DOI filename %q collides with arXiv filename %q", doi.FileName, arx.FileName)
	}
	// Legacy arXiv filenames use an underscore in place of the slash and
	// carry no namespace; DOI filenames always keep their percent-encoded
	// namespace, so they cannot match either legacy shape.
	if doi.FileName == "2401.12345v1" || doi.FileName == "hep-th_0002034v2" {
		t.Fatalf("DOI filename %q matches legacy arXiv filename", doi.FileName)
	}
	if !strings.HasPrefix(doi.FileName, "doi%3A") {
		t.Fatalf("DOI filename %q missing encoded namespace", doi.FileName)
	}
	if !strings.HasPrefix(arx.FileName, "arxiv%3A") {
		t.Fatalf("arXiv filename %q missing encoded namespace", arx.FileName)
	}
	if arx.FileName == "2401.12345v1" || arx.FileName == "hep-th_0002034v2" {
		t.Fatalf("arXiv filename %q changed legacy shape", arx.FileName)
	}
}

func TestFileNameForRoundTripAndPathSafety(t *testing.T) {
	keys := []string{
		DOIKey("10.1234/abc"),
		DOIKey("10.1002/(SICI)1097-4571(199205)43:4<300::AID-ASI8>3.0.CO;2-0"),
		ArxivKey("2401.12345v1"),
		ArxivKey("hep-th/0002034v2"),
	}
	for _, key := range keys {
		name, err := FileNameFor(key)
		if err != nil {
			t.Fatalf("FileNameFor(%q): %v", key, err)
		}
		assertPathSafe(t, name)
		if name == "." || name == ".." {
			t.Fatalf("FileNameFor(%q) = %q", key, name)
		}
	}
	if _, err := FileNameFor("plain-no-namespace"); !errors.Is(err, ErrAmbiguous) {
		t.Fatalf("FileNameFor unqualified key err = %v, want ErrAmbiguous", err)
	}
	if _, err := FileNameFor(""); !errors.Is(err, ErrMalformed) {
		t.Fatalf("FileNameFor empty key err = %v, want ErrMalformed", err)
	}
	// Malformed keys are rejected rather than encoded into a filename.
	if _, err := FileNameFor("doi:10.1234/../escape"); !errors.Is(err, ErrMalformed) {
		t.Fatalf("FileNameFor traversal err = %v, want ErrMalformed", err)
	}
	if _, err := FileNameFor("arxiv:2401.12345"); !errors.Is(err, ErrMalformed) {
		t.Fatalf("FileNameFor unversioned arXiv err = %v, want ErrMalformed", err)
	}
}
