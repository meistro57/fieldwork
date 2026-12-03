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

	chunks := Split(md, DefaultOptions())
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
