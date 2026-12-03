// Package chunker splits parsed paper markdown into retrieval-sized chunks.
//
// Strategy: split on markdown headers first so a chunk never straddles two
// sections, then slide a word-aligned window of ~MaxTokens with Overlap
// tokens carried into the next chunk. Token counts are estimated
// (~4 characters per token), which is close enough for chunk sizing and
// keeps us well under Gemini Embedding 2's 8,192-token input limit.
package chunker

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

// Chunk is one embeddable slice of a paper.
type Chunk struct {
	Section     string   `json:"section"`
	Index       int      `json:"chunk_index"` // position across the whole paper
	Text        string   `json:"chunk_text"`
	LatexBlocks []string `json:"latex_blocks"`
	TokenCount  int      `json:"token_count"` // estimated
}

// Options control chunk sizing.
type Options struct {
	MaxTokens     int
	OverlapTokens int
	// SkipSections are lowercased section-name prefixes dropped entirely
	// (reference lists embed as noise and dominate similarity scores).
	SkipSections []string
	// MinTokens drops fragments too small to carry meaning.
	MinTokens int
}

// DefaultOptions mirrors the roadmap: 512-token windows, 64 overlap.
func DefaultOptions() Options {
	return Options{
		MaxTokens:     512,
		OverlapTokens: 64,
		SkipSections:  []string{"references", "bibliography", "acknowledg", "acknowledgement", "acknowledgment"},
		MinTokens:     16,
	}
}

var (
	headerRe   = regexp.MustCompile(`^#{1,6}\s+(.*)$`)
	imageRefRe = regexp.MustCompile(`!\[[^\]]*\]\([^)]*\)`)
	latexRe    = regexp.MustCompile(`(?s)\$\$(.*?)\$\$`)
	spanTagRe  = regexp.MustCompile(`</?span[^>]*>`)
	blankRunRe = regexp.MustCompile(`\n{3,}`)
)

type section struct {
	name string
	body strings.Builder
}

// Split chunks a markdown document.
func Split(markdown string, opt Options) []Chunk {
	if opt.MaxTokens <= 0 {
		opt = DefaultOptions()
	}
	if opt.OverlapTokens < 0 || opt.OverlapTokens >= opt.MaxTokens {
		opt.OverlapTokens = 0
	}

	sections := splitSections(markdown)
	var out []Chunk
	for _, sec := range sections {
		if skip(sec.name, opt.SkipSections) {
			continue
		}
		body := clean(sec.body.String())
		if body == "" {
			continue
		}
		for _, text := range window(body, opt.MaxTokens, opt.OverlapTokens) {
			tokens := EstimateTokens(text)
			if tokens < opt.MinTokens {
				continue
			}
			out = append(out, Chunk{
				Section:     sec.name,
				Index:       len(out),
				Text:        text,
				LatexBlocks: latexIn(text),
				TokenCount:  tokens,
			})
		}
	}
	return out
}

// EstimateTokens approximates token count (~4 chars/token).
func EstimateTokens(s string) int {
	n := utf8.RuneCountInString(s)
	return (n + 3) / 4
}

func splitSections(markdown string) []*section {
	cur := &section{name: "Preamble"}
	sections := []*section{cur}
	for _, line := range strings.Split(markdown, "\n") {
		if m := headerRe.FindStringSubmatch(strings.TrimSpace(line)); m != nil {
			name := strings.TrimSpace(strings.Trim(spanTagRe.ReplaceAllString(m[1], ""), "*_ "))
			if name == "" {
				name = "Untitled"
			}
			cur = &section{name: name}
			sections = append(sections, cur)
			continue
		}
		cur.body.WriteString(line)
		cur.body.WriteByte('\n')
	}
	return sections
}

func skip(name string, prefixes []string) bool {
	n := strings.ToLower(strings.TrimLeft(name, "0123456789.IVXivx "))
	for _, p := range prefixes {
		if strings.HasPrefix(n, p) {
			return true
		}
	}
	return false
}

func clean(body string) string {
	body = imageRefRe.ReplaceAllString(body, "")
	body = spanTagRe.ReplaceAllString(body, "")
	body = blankRunRe.ReplaceAllString(body, "\n\n")
	return strings.TrimSpace(body)
}

// window slides a word-aligned window over text. Words keep their original
// spacing/newlines so equations and paragraphs survive intact.
func window(text string, maxTokens, overlapTokens int) []string {
	if EstimateTokens(text) <= maxTokens {
		return []string{text}
	}

	words := splitKeepSpace(text)
	maxChars, overlapChars := maxTokens*4, overlapTokens*4

	var chunks []string
	start := 0
	for start < len(words) {
		size, end := 0, start
		for end < len(words) && (size+len(words[end]) <= maxChars || end == start) {
			size += len(words[end])
			end++
		}
		chunks = append(chunks, strings.TrimSpace(strings.Join(words[start:end], "")))
		if end >= len(words) {
			break
		}
		// step back for overlap, but always advance at least one word
		back, next := 0, end
		for next > start+1 && back+len(words[next-1]) <= overlapChars {
			back += len(words[next-1])
			next--
		}
		start = next
	}
	return chunks
}

// splitKeepSpace splits into tokens of "word + trailing whitespace".
func splitKeepSpace(s string) []string {
	var out []string
	var b strings.Builder
	inSpace := false
	for _, r := range s {
		isSpace := r == ' ' || r == '\n' || r == '\t' || r == '\r'
		if !isSpace && inSpace {
			out = append(out, b.String())
			b.Reset()
		}
		inSpace = isSpace
		b.WriteRune(r)
	}
	if b.Len() > 0 {
		out = append(out, b.String())
	}
	return out
}

func latexIn(text string) []string {
	var out []string
	for _, m := range latexRe.FindAllStringSubmatch(text, -1) {
		if s := strings.TrimSpace(m[1]); s != "" {
			out = append(out, s)
		}
	}
	return out
}
