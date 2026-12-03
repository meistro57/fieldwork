package parsed

import (
	"os"
	"path/filepath"
	"testing"

	"fieldwork/internal/marker"
)

func TestSaveAndLoadRoundTrip(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "parsed")
	in := &marker.ParseResult{
		Markdown:    "# Title\n\nBody $$E=mc^2$$",
		Title:       "Title",
		Sections:    []string{"Title"},
		Charts:      []marker.Chart{{Index: 0, Name: "_page_0_Figure_1.jpeg", ImageB64: "aGk=", Caption: "Figure 1: x"}},
		LatexBlocks: []string{"E=mc^2"},
		PageCount:   3,
	}

	path, err := Save(dir, "2401.12345v1", in)
	if err != nil {
		t.Fatalf("save: %v", err)
	}
	if path != filepath.Join(dir, "2401.12345v1.json") {
		t.Fatalf("unexpected path %s", path)
	}

	doc, err := Load(dir, "2401.12345v1")
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if doc.ID != "2401.12345v1" || doc.Result.Title != "Title" || len(doc.Result.Charts) != 1 || doc.Result.PageCount != 3 {
		t.Fatalf("round trip mismatch: %+v", doc)
	}

	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Fatalf("expected exactly one file (no temp leftovers), got %d", len(entries))
	}
}

func TestOldStyleIDDoesNotNest(t *testing.T) {
	dir := t.TempDir()
	path, err := Save(dir, "hep-th/9901001v1", &marker.ParseResult{Markdown: "x"})
	if err != nil {
		t.Fatalf("save: %v", err)
	}
	if filepath.Dir(path) != dir {
		t.Fatalf("id created a subdirectory: %s", path)
	}
}

func TestSaveRejectsEmpty(t *testing.T) {
	if _, err := Save(t.TempDir(), " ", &marker.ParseResult{}); err == nil {
		t.Fatal("expected error for empty id")
	}
	if _, err := Save(t.TempDir(), "x", nil); err == nil {
		t.Fatal("expected error for nil result")
	}
}
