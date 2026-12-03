// Package parsed persists Marker parse results to disk so later pipeline
// stages (chunking, embedding) can read them without re-running Marker.
//
// Layout: {dir}/{arxiv_id}.json — one file per paper, written atomically.
package parsed

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"fieldwork/internal/marker"
)

// Document is the on-disk record for one parsed paper.
type Document struct {
	ID       string              `json:"id"`
	ParsedAt time.Time           `json:"parsed_at"`
	Result   *marker.ParseResult `json:"result"`
}

// Path returns where a paper's parse result lives.
func Path(dir, id string) string {
	return filepath.Join(dir, sanitizeID(id)+".json")
}

// Save writes the parse result for id under dir and returns the file path.
// It writes to a temp file then renames, so a crash never leaves half a JSON.
func Save(dir, id string, result *marker.ParseResult) (string, error) {
	if strings.TrimSpace(id) == "" {
		return "", fmt.Errorf("id cannot be empty")
	}
	if result == nil {
		return "", fmt.Errorf("result cannot be nil")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("create parsed dir: %w", err)
	}

	doc := Document{ID: id, ParsedAt: time.Now().UTC(), Result: result}
	data, err := json.Marshal(doc)
	if err != nil {
		return "", fmt.Errorf("marshal parse result: %w", err)
	}

	final := Path(dir, id)
	tmp, err := os.CreateTemp(dir, ".tmp-"+sanitizeID(id)+"-*")
	if err != nil {
		return "", fmt.Errorf("create temp file: %w", err)
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return "", fmt.Errorf("write parse result: %w", err)
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return "", fmt.Errorf("close parse result: %w", err)
	}
	if err := os.Rename(tmpName, final); err != nil {
		os.Remove(tmpName)
		return "", fmt.Errorf("finalize parse result: %w", err)
	}
	return final, nil
}

// Load reads a saved parse result.
func Load(dir, id string) (*Document, error) {
	data, err := os.ReadFile(Path(dir, id))
	if err != nil {
		return nil, err
	}
	var doc Document
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("decode %s: %w", Path(dir, id), err)
	}
	return &doc, nil
}

// sanitizeID keeps old-style arXiv IDs (e.g. hep-th/9901001) from becoming
// subdirectories.
func sanitizeID(id string) string {
	return strings.NewReplacer("/", "_", "\\", "_").Replace(strings.TrimSpace(id))
}
