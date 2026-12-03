// Package chunker splits parsed paper markdown into retrieval-sized chunks.
//
// Strategy: split on markdown headers first so a chunk never straddles two
// sections, then slide a word-aligned window of ~MaxTokens with Overlap
// tokens carried into the next chunk. Token counts are estimated
// (~4 characters per token), which is close enough for chunk sizing and
// keeps us well under Gemini Embedding 2's 8,192-token input limit.
package chunker

import (
	"fmt"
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
	// DropFrontMatter skips everything before the first body heading
	// (Introduction, Background, or a numbered "1"/"I" section): title,
	// author and affiliation lines, and the abstract, which has its own
	// vector. Applied only when such a heading exists and the front matter
	// is under a quarter of the document.
	DropFrontMatter bool
	// DropMetadata skips chunks that read as author/affiliation/contact
	// blocks rather than prose (see IsMetadata).
	DropMetadata bool
}

// DefaultOptions mirrors the roadmap: 512-token windows, 64 overlap.
func DefaultOptions() Options {
	return Options{
		MaxTokens:       512,
		OverlapTokens:   64,
		SkipSections:    []string{"abstract", "references", "bibliography", "acknowledg", "acknowledgement", "acknowledgment"},
		MinTokens:       16,
		DropFrontMatter: true,
		DropMetadata:    true,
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

// Report says what Split removed, so a paper whose front matter was kept
// (or dropped) is visible rather than inferred from point counts.
type Report struct {
	FrontMatterDropped bool   // sections before the first body heading were skipped
	FrontMatterChars   int    // size of that region (dropped or kept)
	FrontMatterNote    string // why it was kept, when it was
	MetadataParagraphs int    // author/affiliation paragraphs stripped
	MetadataChunks     int    // whole chunks dropped as metadata
}

// Split chunks a markdown document.
func Split(markdown string, opt Options) []Chunk {
	chunks, _ := SplitReport(markdown, opt)
	return chunks
}

// SplitReport chunks a markdown document and reports what was removed.
func SplitReport(markdown string, opt Options) ([]Chunk, Report) {
	var rep Report
	if opt.MaxTokens <= 0 {
		opt = DefaultOptions()
	}
	if opt.OverlapTokens < 0 || opt.OverlapTokens >= opt.MaxTokens {
		opt.OverlapTokens = 0
	}

	sections := splitSections(markdown)
	if opt.DropFrontMatter {
		sections = dropFrontMatter(sections, len(markdown), &rep)
	}
	var out []Chunk
	for i, sec := range sections {
		if skip(sec.name, opt.SkipSections) {
			continue
		}
		raw := sec.body.String()
		if opt.DropMetadata && i < 2 && !bodyHeadingRe.MatchString(strings.Trim(sec.name, "*_ ")) {
			var n int
			raw, n = stripMetadataParagraphs(raw)
			rep.MetadataParagraphs += n
		}
		body := clean(raw)
		if body == "" {
			continue
		}
		for _, text := range window(body, opt.MaxTokens, opt.OverlapTokens) {
			tokens := EstimateTokens(text)
			if tokens < opt.MinTokens {
				continue
			}
			if opt.DropMetadata && IsMetadata(text) {
				rep.MetadataChunks++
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
	return out, rep
}

// EstimateTokens approximates token count (~4 chars/token).
func EstimateTokens(s string) int {
	n := utf8.RuneCountInString(s)
	return (n + 3) / 4
}

var (
	bodyHeadingRe = regexp.MustCompile(`(?i)^(?:(?:1|i)(?:\.|\s)\s*\S|(?:[0-9]+\.?\s+|[ivx]+\.?\s+)?(?:introduction|background|overview|motivation|preliminaries)\b)`)
	sentenceEndRe = regexp.MustCompile(`[a-z0-9)\]][.!?](\s|$)`)
	emailRe       = regexp.MustCompile(`\S+@\S+\.\S+`)
	affilWordsRe  = regexp.MustCompile(`(?i)\b(university|universit[aä]t|institute|instituto|department|dept\.|laboratory|laboratories|school of|faculty|college|centre|center|academy|e-mail|email|orcid|corresponding author)\b`)
	wordRe        = regexp.MustCompile(`[\p{L}][\p{L}'´\-.]*`)
	mdLinkRe      = regexp.MustCompile(`\[([^\]]*)\]\([^)]*\)`)
	urlRe         = regexp.MustCompile(`https?://\S+`)
	htmlTagRe     = regexp.MustCompile(`</?[a-zA-Z][^>]*>`)
)

// metaClean strips link targets, URLs and HTML tags so they don't count as
// words when judging whether text is metadata.
func metaClean(s string) string {
	s = mdLinkRe.ReplaceAllString(s, "$1")
	s = urlRe.ReplaceAllString(s, " ")
	return htmlTagRe.ReplaceAllString(s, " ")
}

// stripMetadataParagraphs drops author/affiliation/contact paragraphs from
// front-of-paper text that wasn't split off by headings (e.g. PRL-style
// papers whose first section holds authors, affiliations and abstract).
func stripMetadataParagraphs(body string) (string, int) {
	paras := strings.Split(body, "\n\n")
	kept := paras[:0]
	dropped := 0
	for _, p := range paras {
		if strings.TrimSpace(p) == "" {
			continue
		}
		if IsMetadata(p) {
			dropped++
			continue
		}
		kept = append(kept, p)
	}
	return strings.Join(kept, "\n\n"), dropped
}

// Front-matter limits. A title, author list, affiliations and abstract are
// bounded in size and contain at most a couple of prose paragraphs (the
// abstract, sometimes split in two). Real content before a late heading has
// more prose than that.
const (
	frontMatterMaxChars = 6000
	frontMatterMaxProse = 2
)

// dropFrontMatter removes sections before the first body heading when the
// region is front-matter shaped: under a quarter of the document, or at most
// frontMatterMaxChars with at most frontMatterMaxProse prose paragraphs.
// Otherwise it is kept (and reported) rather than risking real content.
func dropFrontMatter(sections []*section, docLen int, rep *Report) []*section {
	for i, sec := range sections {
		name := strings.TrimSpace(strings.Trim(sec.name, "*_ "))
		if !bodyHeadingRe.MatchString(name) {
			continue
		}
		if i == 0 {
			return sections
		}
		front, prose := 0, 0
		for _, s := range sections[:i] {
			front += len(s.name) + s.body.Len()
			for _, p := range strings.Split(s.body.String(), "\n\n") {
				if len(strings.Fields(p)) >= 20 && !IsMetadata(p) {
					prose++
				}
			}
		}
		rep.FrontMatterChars = front
		small := docLen > 0 && float64(front) <= 0.25*float64(docLen)
		shaped := front <= frontMatterMaxChars && prose <= frontMatterMaxProse
		if small || shaped {
			rep.FrontMatterDropped = true
			return sections[i:]
		}
		rep.FrontMatterNote = fmt.Sprintf("kept %d chars before %q: %d prose paragraphs, too much to be front matter", front, name, prose)
		return sections
	}
	return sections
}

// IsMetadata reports whether a chunk reads as an author/affiliation/contact
// block instead of prose: no sentence punctuation, or dominated by
// capitalised words, emails and affiliation terms. Chunks with LaTeX are
// never treated as metadata.
func IsMetadata(text string) bool {
	signals := len(emailRe.FindAllString(text, -1))
	text = metaClean(text)
	if strings.Contains(text, "$") || strings.Contains(text, "\\begin{") || strings.Contains(text, "|") {
		return false // math or a markdown table: content, not metadata
	}
	words := wordRe.FindAllString(text, -1)
	if len(words) == 0 {
		return true
	}
	caps := 0
	for _, w := range words {
		r := []rune(w)
		if len(r) > 0 && r[0] >= 'A' && r[0] <= 'Z' || len(r) > 0 && r[0] > 127 && strings.ToUpper(string(r[0])) == string(r[0]) {
			caps++
		}
	}
	capRatio := float64(caps) / float64(len(words))
	signals += len(affilWordsRe.FindAllString(text, -1))
	sentences := len(sentenceEndRe.FindAllString(text, -1))

	switch {
	case capRatio > 0.6 && len(words) >= 3:
		return true
	case sentences == 0 && len(words) < 120 && (capRatio > 0.4 || signals > 0):
		return true
	case signals >= 3 && capRatio > 0.35:
		return true
	}
	return false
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
