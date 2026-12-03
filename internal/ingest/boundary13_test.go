package ingest

import (
	"context"
	"strings"
	"testing"

	"fieldwork/internal/arxiv"
	"fieldwork/internal/chunker"
	"fieldwork/internal/marker"
	"fieldwork/internal/parsed"
)

// Issue #13 boundary: a short paper whose front matter is >25% of the text.
const shortAbs = "Latent entropy was proposed as a genuine multipartite entanglement measure that is monotone under local operations and classical communication on average. We show that it is not. A deterministic three-qutrit transformation strictly increases latent entropy and each of its bipartite factors, and average-increasing measurements exist for three, four and five qubits."

func shortPaper() string {
	body := strings.Repeat("The reflected entropy of the canonical purification fails to be monotone under the protocol, as the explicit spectra show. ", 7)
	return "# Comment on L Entropy\n\n" +
		"Masoud Gharahi\\*\n\n" +
		"Faculty of Physics, Astronomy and Applied Computer Science, Jagiellonian University, 30-348 Kraków, Poland\n\n" +
		shortAbs + "\n\n" +
		"## I. INTRODUCTION\n\n" + body
}

func TestIssue13BoundaryReproduction(t *testing.T) {
	md := shortPaper()
	front := strings.Index(md, "## I. INTRODUCTION")
	t.Logf("doc %d chars, front matter %d chars (%.0f%%)", len(md), front, 100*float64(front)/float64(len(md)))

	chunks := chunker.Split(md, chunker.DefaultOptions())
	leak := false
	for _, c := range chunks {
		if strings.Contains(c.Text, "We show that it is not") {
			leak = true
		}
	}
	if leak {
		t.Fatal("chunker alone: abstract leaked into text chunks on a short paper (front matter >25%)")
	}

	st := &fakeStore{}
	in := &Ingester{Embedder: &fakeEmb{}, Store: st, Opts: Options{Chunk: chunker.DefaultOptions()}}
	doc := &parsed.Document{ID: "x", Result: &marker.ParseResult{Markdown: md}}
	if _, err := in.Paper(context.Background(), arxiv.Paper{Title: "C", Abstract: shortAbs}, doc); err != nil {
		t.Fatal(err)
	}
	ingestLeak := false
	for _, p := range st.points {
		if p.Payload["point_type"] == "text_chunk" && strings.Contains(p.Payload["chunk_text"].(string), "We show that it is not") {
			ingestLeak = true
		}
	}
	if ingestLeak {
		t.Fatal("full ingest: abstract leaked")
	}
}

func TestIssue13LongAuthorListShortPaper(t *testing.T) {
	var authors, affil strings.Builder
	for i := 1; i <= 11; i++ {
		authors.WriteString("G. M. Timmer,1, 2 L. J. Feije,1, 2 ")
		affil.WriteString("QuTech, Delft University of Technology, PO Box 5046, 2600 GA Delft, The Netherlands; Kavli Institute of Nanoscience Delft, Delft University of Technology. ")
	}
	body := strings.Repeat("The cavity resonance shifts with the outcoupling gap as measured. ", 10)
	md := "# TM photonic crystal cavities\n\n" + authors.String() + "\n\n" + affil.String() + "\n\n" + shortAbs + "\n\n## I. INTRODUCTION\n\n" + body
	absAt := strings.Index(md, shortAbs)
	t.Logf("doc %d chars, abstract starts at %.0f%%", len(md), 100*float64(absAt)/float64(len(md)))

	st := &fakeStore{}
	in := &Ingester{Embedder: &fakeEmb{}, Store: st, Opts: Options{Chunk: chunker.DefaultOptions()}}
	doc := &parsed.Document{ID: "y", Result: &marker.ParseResult{Markdown: md}}
	if _, err := in.Paper(context.Background(), arxiv.Paper{Title: "T", Abstract: shortAbs}, doc); err != nil {
		t.Fatal(err)
	}
	leak := false
	for _, p := range st.points {
		if p.Payload["point_type"] == "text_chunk" && strings.Contains(p.Payload["chunk_text"].(string), "We show that it is not") {
			leak = true
		}
	}
	if leak {
		t.Fatal("full ingest: abstract leaked on short paper with long author list (abstract past 30%)")
	}
}

// The other side of the boundary: a lot of real prose before a late body
// heading must be kept (and reported), not dropped as "front matter".
func TestIssue13RealContentBeforeLateHeadingKept(t *testing.T) {
	var pre strings.Builder
	for i := 0; i < 12; i++ {
		pre.WriteString("We analyse the spectral gap of the transfer matrix in regime ")
		pre.WriteString(strings.Repeat("with careful bounds on every subleading correction term ", 3))
		pre.WriteString("and find a robust scaling law.\n\n")
	}
	md := "# Title\n\n" + pre.String() + "## Background\n\nShort background paragraph with enough words in it to stay.\n"
	chunks, rep := chunker.SplitReport(md, chunker.DefaultOptions())
	if rep.FrontMatterDropped {
		t.Fatalf("real content dropped as front matter (%d chars)", rep.FrontMatterChars)
	}
	if rep.FrontMatterNote == "" {
		t.Fatal("kept front region not reported")
	}
	if len(chunks) == 0 || chunks[0].Section != "Title" {
		t.Fatal("prose before the late heading was lost")
	}
}

func TestIssue13RemovalIsReported(t *testing.T) {
	st := &fakeStore{}
	in := &Ingester{Embedder: &fakeEmb{}, Store: st, Opts: Options{Chunk: chunker.DefaultOptions()}}
	doc := &parsed.Document{ID: "z", Result: &marker.ParseResult{Markdown: shortPaper()}}
	res, err := in.Paper(context.Background(), arxiv.Paper{Title: "C", Abstract: shortAbs}, doc)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Chunking.FrontMatterDropped && res.AbstractCopyChars == 0 {
		t.Fatalf("nothing reported as removed: %+v", res.Chunking)
	}
}
