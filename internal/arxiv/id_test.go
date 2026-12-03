package arxiv

import "testing"

func TestExtractArxivIDLegacy(t *testing.T) {
	for in, want := range map[string]string{
		"http://arxiv.org/abs/hep-th/0002034v2":      "hep-th/0002034v2",
		"http://arxiv.org/abs/2612.02612v1":          "2612.02612v1",
		"https://export.arxiv.org/abs/gr-qc/0002034": "gr-qc/0002034",
		"2612.02612v1":     "2612.02612v1",
		"hep-th/0002034v2": "hep-th/0002034v2",
		"":                 "",
		// PDF and API routes must resolve to the ID, not the route (D2).
		"http://arxiv.org/pdf/2401.12345v1":         "2401.12345v1",
		"http://arxiv.org/pdf/hep-th/0002034v2":     "hep-th/0002034v2",
		"http://arxiv.org/pdf/hep-th/0002034v2.pdf": "hep-th/0002034v2",
	} {
		if got := extractArxivID(in); got != want {
			t.Fatalf("extractArxivID(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestFileName(t *testing.T) {
	for in, want := range map[string]string{
		"2401.12345":       "2401.12345",
		"hep-th/0002034v2": "hep-th_0002034v2",
		"gr-qc/0002034":    "gr-qc_0002034",
		" 2401.12345 ":     "2401.12345",
	} {
		if got := FileName(in); got != want {
			t.Fatalf("FileName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestToPDFURLLegacy(t *testing.T) {
	if got := toPDFURL("hep-th/0002034v2"); got != "https://arxiv.org/pdf/hep-th/0002034v2.pdf" {
		t.Fatalf("toPDFURL = %q", got)
	}
	if got := toPDFURL("http://arxiv.org/abs/hep-th/0002034v2"); got != "https://arxiv.org/pdf/hep-th/0002034v2.pdf" {
		t.Fatalf("toPDFURL(abs) = %q", got)
	}
}
