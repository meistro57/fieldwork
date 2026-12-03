package chunker

import (
	"strings"
	"testing"
)

func TestSplitRespectsSectionsAndSkipsReferences(t *testing.T) {
	md := "# Title\n\nintro words here that are long enough to keep around for sure ok\n\n" +
		"## 1. Methods\n\nWe solve $$H\\psi = E\\psi$$ numerically with enough words to count as a chunk.\n\n" +
		"![](_page_1_Figure_2.jpeg)\n\n" +
		"## References\n\n[1] Somebody, Some Journal (2020) with plenty of words to pass min tokens.\n"

	opt := DefaultOptions()
	opt.DropFrontMatter = false // this test is about section splitting
	chunks := Split(md, opt)
	if len(chunks) != 2 {
		t.Fatalf("want 2 chunks (Title, Methods), got %d: %+v", len(chunks), chunks)
	}
	if chunks[0].Section != "Title" || chunks[1].Section != "1. Methods" {
		t.Fatalf("sections wrong: %q, %q", chunks[0].Section, chunks[1].Section)
	}
	if chunks[1].Index != 1 {
		t.Fatalf("index not sequential: %d", chunks[1].Index)
	}
	if len(chunks[1].LatexBlocks) != 1 || chunks[1].LatexBlocks[0] != `H\psi = E\psi` {
		t.Fatalf("latex not captured: %+v", chunks[1].LatexBlocks)
	}
	if strings.Contains(chunks[1].Text, "_page_1_Figure_2") {
		t.Fatal("image reference leaked into chunk text")
	}
}

func TestWindowOverlapAndBounds(t *testing.T) {
	var b strings.Builder
	for i := 0; i < 3000; i++ {
		b.WriteString("word ")
	}
	opt := Options{MaxTokens: 100, OverlapTokens: 20, MinTokens: 1}
	chunks := Split("# S\n\n"+b.String(), opt)
	if len(chunks) < 30 {
		t.Fatalf("expected many chunks, got %d", len(chunks))
	}
	for _, c := range chunks {
		if c.TokenCount > 100 {
			t.Fatalf("chunk over budget: %d tokens", c.TokenCount)
		}
	}
	// 15000 chars of content in 400-char windows stepping ~320 chars
	// => roughly 47 chunks; without overlap it would be 38.
	if len(chunks) < 42 {
		t.Fatalf("overlap not applied, got %d chunks", len(chunks))
	}
}

func TestHugeSingleWordStillProgresses(t *testing.T) {
	long := strings.Repeat("x", 5000)
	chunks := Split("# S\n\n"+long+" tail words", Options{MaxTokens: 100, OverlapTokens: 10, MinTokens: 1})
	if len(chunks) == 0 {
		t.Fatal("no chunks")
	}
}

// Issue #12: front matter (title, author lines, affiliations, abstract)
// must not become text chunks; body sections must.
func TestFrontMatterAndMetadataDropped(t *testing.T) {
	body := strings.Repeat("Operator growth under Krylov dynamics is characterised by the Lanczos coefficients. ", 40)
	md := "# Krylov Dynamics and Operator Growth in Open Systems\n\n" +
		"## András Grabarits E. Medina-Guerra Adolfo del Campo\n\n" +
		"Department of Physics and Materials Science, University of Luxembourg, L-1511 Luxembourg\n\n" +
		"## Abstract\n\nWe study Krylov complexity in open quantum systems and show a universal bound.\n\n" +
		"## I. INTRODUCTION\n\n" + body + "\n\n" +
		"## II. MODEL\n\n" + body
	chunks := Split(md, DefaultOptions())
	if len(chunks) == 0 {
		t.Fatal("no chunks")
	}
	for _, c := range chunks {
		if strings.Contains(c.Section, "Grabarits") || strings.Contains(c.Text, "University of Luxembourg") ||
			strings.EqualFold(c.Section, "Abstract") || strings.Contains(c.Section, "Krylov Dynamics and Operator") {
			t.Fatalf("front matter leaked into chunk: section=%q text=%.60q", c.Section, c.Text)
		}
	}
	if chunks[0].Section != "I. INTRODUCTION" || chunks[0].Index != 0 {
		t.Fatalf("first chunk should be the Introduction at index 0, got %q/%d", chunks[0].Section, chunks[0].Index)
	}
}

func TestFrontMatterKeptWithoutBodyHeading(t *testing.T) {
	// A short comment paper with one heading: nothing is dropped by position.
	text := strings.Repeat("The proposed entropy fails monotonicity under local operations, as we show below. ", 10)
	chunks := Split("# Comment on L Entropy\n\n"+text, DefaultOptions())
	if len(chunks) == 0 || chunks[0].Section != "Comment on L Entropy" {
		t.Fatalf("body of a paper without an Introduction heading was dropped: %+v", chunks)
	}
}

func TestFrontMatterGuardOnHugePreamble(t *testing.T) {
	// If "front matter" would be most of the document, headings are odd: keep it.
	pre := strings.Repeat("Real content sentence that happens to precede a late heading. ", 200)
	md := "# Title\n\n" + pre + "\n\n## Introduction\n\nShort intro sentence with enough words to keep it.\n"
	chunks := Split(md, DefaultOptions())
	if chunks[0].Section != "Title" {
		t.Fatalf("large preamble dropped: first section %q", chunks[0].Section)
	}
}

func TestIsMetadata(t *testing.T) {
	meta := []string{
		"András Grabarits E. Medina-Guerra Adolfo del Campo",
		"Department of Physics, University of Luxembourg, L-1511 Luxembourg; Institute for Quantum Optics, Ulm University",
		"Corresponding author: jane.doe@example.edu ORCID 0000-0002-1825-0097 University of Somewhere",
	}
	for _, m := range meta {
		if !IsMetadata(m) {
			t.Errorf("not detected as metadata: %q", m)
		}
	}
	prose := []string{
		"| T (K) | gap (meV) |\n|---|---|\n| 4 | 1.2 |\n| 10 | 0.8 |",
		"intro words here that are long enough to keep around for sure ok",
		"We study Krylov complexity in open quantum systems and show a universal bound on operator growth.",
		"The Hamiltonian $H = J \\sum_i S_i S_{i+1}$ has a gapped phase",
		"As shown in Fig. 2, the Lindblad dynamics saturate. This implies a finite Krylov dimension for all times.",
	}
	for _, p := range prose {
		if IsMetadata(p) {
			t.Errorf("prose wrongly flagged as metadata: %q", p)
		}
	}
}

// Real Marker front matter from the 2026-12-03 collection (issue #12).
func TestIsMetadataRealSamples(t *testing.T) {
	meta := map[string]string{
		"2605.05256 authors": "[Sumeet Shirgure](https://orcid.org/0009-0009-7585-1938) su711773@ucf.edu University of Central Florida Orlando, FL, USA",
		"2605.05268 affil":   "Wilczek Quantum Center, School of Physics and Astronomy Shanghai Jiao Tong University, Minhang, Shanghai, China ∗",
		"2605.05239 author":  "Jianhao M. Yang<sup>∗</sup> Qualcomm, San Diego, CA 92121, USA (Dated: May 8, 2026)",
		"2612.02613 authors": "N. Gigena,<sup>1</sup> N. L. Diaz,2, 3 Federico Petrovich,<sup>2</sup> R. Rossignoli,4, 5 and M. Cerezo2, [∗](#page-4-0)",
		"2612.02613 affil":   "1 IFLP/CONICET and Departamento de F´ısica, Universidad Nacional de La Plata, C.C. 67, La Plata (1900), Argentina 2 Information Sciences, Los Alamos National Laboratory, Los Alamos, New Mexico 87545, USA <sup>3</sup>Center for Non-Linear Studies, Los Alamos National Laboratory, Los Alamos, NM 87545, USA",
		"2612.02612 author":  "Masoud Gharahi\\*",
		"2612.02612 affil":   "Faculty of Physics, Astronomy and Applied Computer Science, Jagiellonian University, 30-348 Kraków, Poland",
		"2605.05290 email":   "E-mail: [andras.grabarits@uni.lu](mailto:andras.grabarits@uni.lu)",
		"2605.05261 author":  "Shun-Cai Zhao [ID](https://orcid.org/0000-0003-1565-6208) 1, [∗](#page-0-0)",
	}
	for name, m := range meta {
		if !IsMetadata(m) {
			t.Errorf("%s not detected as metadata: %q", name, m)
		}
	}
	prose := map[string]string{
		"2612.02612 abstract": "Latent entropy (L entropy) was proposed as a genuine multipartite entanglement measure that is monotone under local operations and classical communication (LOCC) on average [Phys. Rev. Lett. 136, 080202 (2026)]. We show that it is not.",
		"2612.02613 intro":    "Introduction—Quantum resource theories (QRTs) characterize quantum states and their transformations relative to a prescribed set of free operations [\\[1](#page-4-1)[–3\\]](#page-4-2). In ET, these are local operations and classical communication (LOCC).",
		"2612.02583 intro":    "Solid-state colour centers integrated with nanophotonic structures are a promising platform for quantum networks,[1](#page-7-0) combining an intrinsic spin-photon interface with on-chip photonics and efficient photon collection.",
		"2605.05261 keywords": "Keywords: Negative refraction, absorption suppressed, electromagnetic induced transparency(EIT), left-handed",
	}
	for name, p := range prose {
		if IsMetadata(p) {
			t.Errorf("%s wrongly flagged as metadata: %q", name, p)
		}
	}
}

// PRL-style paper: no Introduction heading, authors/affiliations/abstract
// in the title section. Author and affiliation paragraphs go; prose stays.
func TestPRLStyleFrontMatterStripped(t *testing.T) {
	md := "# Nested resource theories of entanglement\n\n" +
		"N. Gigena,<sup>1</sup> N. L. Diaz,2, 3 Federico Petrovich,<sup>2</sup> and M. Cerezo2\n\n" +
		"1 IFLP/CONICET and Departamento de Física, Universidad Nacional de La Plata, Argentina 2 Los Alamos National Laboratory, Los Alamos, New Mexico 87545, USA\n\n" +
		"The resource theory of entanglement and those for fermionic non-Gaussianity are generally treated as distinct. Here we show that every invertible local operation can be realized.\n\n" +
		"Introduction—Quantum resource theories characterize quantum states and their transformations relative to free operations. In ET these are LOCC.\n"
	chunks := Split(md, DefaultOptions())
	if len(chunks) != 1 {
		t.Fatalf("want 1 chunk, got %d", len(chunks))
	}
	txt := chunks[0].Text
	if strings.Contains(txt, "Gigena") || strings.Contains(txt, "Universidad") {
		t.Fatalf("author/affiliation paragraph kept: %.120q", txt)
	}
	if !strings.Contains(txt, "Introduction—Quantum resource theories") {
		t.Fatalf("body prose lost: %.120q", txt)
	}
}
