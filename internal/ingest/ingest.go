// Package ingest turns one parsed paper into Qdrant points:
//
//	text      one point per markdown chunk          (named vector "text")
//	abstract  one point for the abstract            (named vector "abstract")
//	chart     one point per figure: image + caption
//	          + surrounding text, embedded jointly  (named vector "chart")
//
// A paper's old points are deleted before the new ones are written, so
// re-ingesting after a re-parse never leaves stale chunks behind.
package ingest

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"

	"fieldwork/internal/arxiv"
	"fieldwork/internal/chunker"
	"fieldwork/internal/embedder"
	"fieldwork/internal/marker"
	"fieldwork/internal/parsed"
	"fieldwork/internal/qdrant"
)

// Embedder is satisfied by *embedder.Client.
type Embedder interface {
	EmbedTexts(ctx context.Context, texts []string) ([][]float32, error)
	EmbedMultimodal(ctx context.Context, inputs [][]embedder.Part) ([][]float32, error)
}

// VectorStore is satisfied by *qdrant.Client.
type VectorStore interface {
	Upsert(ctx context.Context, points []qdrant.Point) error
	DeletePaperExcept(ctx context.Context, arxivID string, keep []string) error
	Count(ctx context.Context, arxivID string) (int, error)
	ExistingIDs(ctx context.Context, ids []string) (map[string]bool, error)
}

// Options tune what gets embedded.
type Options struct {
	Chunk     chunker.Options
	MaxCharts int
	// MinChartB64 skips tiny images (logos, glyphs, rule lines). Base64 length.
	MinChartB64 int
}

// Result summarizes one paper's ingest.
type Result struct {
	TextPoints     int
	AbstractPoints int
	ChartPoints    int
	ChartsSkipped  int
	Duration       time.Duration
	// What was removed before embedding (issue #13: make it observable).
	AbstractCopyChars int
	Chunking          chunker.Report
}

// Total points written.
func (r Result) Total() int { return r.TextPoints + r.AbstractPoints + r.ChartPoints }

// Ingester wires the pieces together.
type Ingester struct {
	Embedder Embedder
	Store    VectorStore
	Model    string
	Opts     Options
}

// Paper ingests one parsed paper. meta supplies title/authors/abstract from
// the harvest; doc is the saved Marker parse.
func (in *Ingester) Paper(ctx context.Context, meta arxiv.Paper, doc *parsed.Document) (Result, error) {
	started := time.Now()
	var res Result
	if doc == nil || doc.Result == nil {
		return res, fmt.Errorf("no parse result")
	}
	id := doc.ID
	md := doc.Result.Markdown
	title := firstNonEmpty(meta.Title, doc.Result.Title, id)
	base := basePayload(id, title, meta)
	base["embedding_model"] = in.Model

	var points []qdrant.Point

	// The abstract gets its own vector, so a copy of it in the body (papers
	// with no "Abstract" heading) would only create a cross-paper hub.
	abstract := CleanAbstract(meta.Abstract)
	if abstract == "" {
		abstract = AbstractFromMarkdown(md)
	}
	md, res.AbstractCopyChars = stripAbstractDuplicate(md, abstract)

	// ---- text chunks
	chunks, rep := chunker.SplitReport(md, in.Opts.Chunk)
	res.Chunking = rep
	if err := ValidateChunks(chunks, md); err != nil {
		return res, err
	}
	if len(chunks) > 0 {
		inputs := make([]string, len(chunks))
		for i, c := range chunks {
			inputs[i] = embedder.FormatDocument(title, c.Section+"\n\n"+c.Text)
		}
		vecs, err := in.Embedder.EmbedTexts(ctx, inputs)
		if err != nil {
			return res, fmt.Errorf("embed text chunks: %w", err)
		}
		for i, c := range chunks {
			p := clone(base)
			p["point_type"] = "text_chunk"
			p["section"] = c.Section
			p["chunk_index"] = c.Index
			p["chunk_text"] = c.Text
			p["latex_blocks"] = nonNil(c.LatexBlocks)
			p["token_count"] = c.TokenCount
			points = append(points, qdrant.Point{
				ID:      qdrant.PointID(id, "text", fmt.Sprint(c.Index)),
				Vector:  map[string][]float32{qdrant.VectorText: vecs[i]},
				Payload: p,
			})
		}
		res.TextPoints = len(chunks)
	}

	// ---- abstract
	if abstract != "" {
		vecs, err := in.Embedder.EmbedTexts(ctx, []string{embedder.FormatDocument(title, abstract)})
		if err != nil {
			return res, fmt.Errorf("embed abstract: %w", err)
		}
		p := clone(base)
		p["point_type"] = "abstract"
		p["abstract"] = abstract
		points = append(points, qdrant.Point{
			ID:      qdrant.PointID(id, "abstract"),
			Vector:  map[string][]float32{qdrant.VectorAbstract: vecs[0]},
			Payload: p,
		})
		res.AbstractPoints = 1
	}

	// ---- charts: image + caption + context as one joint embedding
	type chartIn struct {
		idx                       int
		name, caption, ctxB, ctxA string
	}
	var charts []chartIn
	var mm [][]embedder.Part
	for _, ch := range doc.Result.Charts {
		if len(ch.ImageB64) < in.Opts.MinChartB64 || (in.Opts.MaxCharts > 0 && len(charts) >= in.Opts.MaxCharts) {
			res.ChartsSkipped++
			continue
		}
		mm = append(mm, []embedder.Part{embedder.TextPart(ChartText(title, ch)), embedder.ImagePNGPart(ch.ImageB64)})
		charts = append(charts, chartIn{ch.Index, ch.Name, ch.Caption, ch.ContextBefore, ch.ContextAfter})
	}
	if len(mm) > 0 {
		vecs, err := in.Embedder.EmbedMultimodal(ctx, mm)
		if err != nil {
			return res, fmt.Errorf("embed charts: %w", err)
		}
		for i, c := range charts {
			p := clone(base)
			p["point_type"] = "chart"
			p["chart_index"] = c.idx
			p["chart_name"] = c.name
			p["caption"] = c.caption
			p["context_before"] = c.ctxB
			p["context_after"] = c.ctxA
			p["parsed_path"] = doc.ID + ".json"
			points = append(points, qdrant.Point{
				ID:      qdrant.PointID(id, "chart", fmt.Sprint(c.idx)),
				Vector:  map[string][]float32{qdrant.VectorChart: vecs[i]},
				Payload: p,
			})
		}
		res.ChartPoints = len(charts)
	}

	if len(points) == 0 {
		return res, fmt.Errorf("nothing to embed (empty markdown, no abstract, no charts)")
	}

	// Replace without a window where the paper is empty:
	//  1. upsert every new point (IDs are deterministic, so unchanged chunks
	//     overwrite themselves in place)
	//  2. only after every batch succeeded, delete this paper's points that
	//     are not in the new set (stale chunks from an older chunking)
	//  3. confirm the paper now has exactly len(points) points
	// A failure in 1 leaves the old points in place (some possibly already
	// refreshed); nothing is deleted until the new set is fully written.
	if err := in.Store.Upsert(ctx, points); err != nil {
		return res, fmt.Errorf("upsert (existing points kept): %w", err)
	}
	keep := make([]string, len(points))
	for i, p := range points {
		keep[i] = p.ID
	}
	if err := in.Store.DeletePaperExcept(ctx, id, keep); err != nil {
		return res, fmt.Errorf("remove stale points (new points are written): %w", err)
	}
	if err := in.reconcile(ctx, id, points, keep); err != nil {
		return res, err
	}
	res.Duration = time.Since(started)
	return res, nil
}

// reconcile confirms the paper holds exactly the new point set and, if not,
// repairs it once without re-embedding: missing points are re-upserted, and
// extra points are pruned again. Only a mismatch that survives one repair
// pass is an error.
func (in *Ingester) reconcile(ctx context.Context, id string, points []qdrant.Point, keep []string) error {
	n, err := in.Store.Count(ctx, id)
	if err != nil {
		return fmt.Errorf("count after write: %w", err)
	}
	if n == len(points) {
		return nil
	}

	if n < len(points) {
		present, err := in.Store.ExistingIDs(ctx, keep)
		if err != nil {
			return fmt.Errorf("paper has %d of %d points; listing missing: %w", n, len(points), err)
		}
		var missing []qdrant.Point
		for _, p := range points {
			if !present[p.ID] {
				missing = append(missing, p)
			}
		}
		if len(missing) > 0 {
			if err := in.Store.Upsert(ctx, missing); err != nil {
				return fmt.Errorf("re-upsert %d missing points: %w", len(missing), err)
			}
		}
	}
	// Covers n > len(points), and any stale point a concurrent writer added.
	if err := in.Store.DeletePaperExcept(ctx, id, keep); err != nil {
		return fmt.Errorf("re-prune: %w", err)
	}

	n2, err := in.Store.Count(ctx, id)
	if err != nil {
		return fmt.Errorf("count after repair: %w", err)
	}
	if n2 != len(points) {
		return fmt.Errorf("paper has %d points after write and one repair pass, expected %d (was %d)", n2, len(points), n)
	}
	return nil
}

func basePayload(id, title string, meta arxiv.Paper) map[string]any {
	p := map[string]any{
		"arxiv_id":    id,
		"title":       title,
		"authors":     nonNil(meta.Authors),
		"categories":  nonNil(meta.Categories),
		"pdf_url":     firstNonEmpty(meta.PDFURL, "https://arxiv.org/pdf/"+id),
		"ingested_at": time.Now().UTC().Format(time.RFC3339),
	}
	if !meta.SubmittedAt.IsZero() {
		p["submitted_at"] = meta.SubmittedAt.UTC().Format(time.RFC3339)
	}
	return p
}

// ChunkError marks a paper whose chunks fail validation. Retrying won't
// help, so callers should mark the paper failed rather than retry.
type ChunkError struct{ Reason string }

func (e *ChunkError) Error() string { return "chunk validation: " + e.Reason }

// ValidateChunks guards against output that is non-empty but unusable:
// chunk indices must run 0..n-1 with no gaps, and a substantial document
// must produce chunks that cover a sane share of it.
func ValidateChunks(chunks []chunker.Chunk, markdown string) error {
	body := len(strings.TrimSpace(markdown))
	if len(chunks) == 0 {
		if body > 2000 {
			return &ChunkError{fmt.Sprintf("no chunks from %d chars of markdown", body)}
		}
		return nil
	}
	covered := 0
	for i, c := range chunks {
		if c.Index != i {
			return &ChunkError{fmt.Sprintf("chunk %d has index %d (indices must be 0..%d contiguous)", i, c.Index, len(chunks)-1)}
		}
		if strings.TrimSpace(c.Text) == "" {
			return &ChunkError{fmt.Sprintf("chunk %d is empty", i)}
		}
		covered += len(c.Text)
	}
	// Overlap inflates coverage and skipped reference lists deflate it, so
	// only a very low ratio is treated as broken.
	if body > 2000 && float64(covered) < 0.15*float64(body) {
		return &ChunkError{fmt.Sprintf("chunks cover %d of %d markdown chars (<15%%)", covered, body)}
	}
	return nil
}

// ChartText is the text half of a chart's joint embedding: caption plus the
// markdown around the figure, in document format.
func ChartText(title string, ch marker.Chart) string {
	desc := strings.TrimSpace(strings.Join(nonEmpty(ch.Caption, ch.ContextBefore, ch.ContextAfter), "\n\n"))
	return embedder.FormatDocument(title, firstNonEmpty(desc, "figure"))
}

var (
	rssAbstractRe = regexp.MustCompile(`(?is)^.*?\babstract:\s*`)
	spanRe        = regexp.MustCompile(`</?span[^>]*>`)
	headerLineRe  = regexp.MustCompile(`(?m)^#{1,6}\s+(.*)$`)
)

// CleanAbstract strips the "arXiv:... Announce Type: new Abstract:" preamble
// the arXiv RSS description carries.
func CleanAbstract(s string) string {
	s = strings.TrimSpace(s)
	if strings.Contains(strings.ToLower(s), "abstract:") {
		s = rssAbstractRe.ReplaceAllString(s, "")
	}
	return strings.TrimSpace(s)
}

// AbstractFromMarkdown pulls the Abstract section, or failing that an
// "Abstract." lead paragraph, from Marker output.
func AbstractFromMarkdown(md string) string {
	locs := headerLineRe.FindAllStringSubmatchIndex(md, -1)
	for i, loc := range locs {
		name := strings.ToLower(strings.Trim(spanRe.ReplaceAllString(md[loc[2]:loc[3]], ""), "*_ "))
		if strings.HasPrefix(name, "abstract") {
			end := len(md)
			if i+1 < len(locs) {
				end = locs[i+1][0]
			}
			return truncate(strings.TrimSpace(md[loc[1]:end]), 4000)
		}
	}
	lower := strings.ToLower(md)
	for _, marker := range []string{"**abstract**", "abstract.", "abstract:", "abstract—"} {
		if i := strings.Index(lower, marker); i >= 0 && i < 6000 {
			rest := strings.TrimSpace(md[i+len(marker):])
			if j := strings.Index(rest, "\n\n"); j > 200 {
				rest = rest[:j]
			}
			return truncate(strings.Trim(rest, "*_.:— \n"), 4000)
		}
	}
	return ""
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

func clone(m map[string]any) map[string]any {
	out := make(map[string]any, len(m)+8)
	for k, v := range m {
		out[k] = v
	}
	return out
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func nonEmpty(xs ...string) []string {
	var out []string
	for _, x := range xs {
		if strings.TrimSpace(x) != "" {
			out = append(out, strings.TrimSpace(x))
		}
	}
	return out
}

func firstNonEmpty(xs ...string) string {
	for _, x := range xs {
		if strings.TrimSpace(x) != "" {
			return strings.TrimSpace(x)
		}
	}
	return ""
}

// StripAbstractDuplicate removes paragraphs near the start of the markdown
// (first 30% or first 8,000 chars, whichever is larger, so a long author
// list on a short paper can't push the abstract out of range) that repeat
// the paper's abstract (>=85% of their content words
// appear in it). Calibrated on real papers: abstract copies score 1.00, body
// paragraphs 0.15, and an introduction that restates the abstract 0.67.
func StripAbstractDuplicate(md, abstract string) string {
	out, _ := stripAbstractDuplicate(md, abstract)
	return out
}

func stripAbstractDuplicate(md, abstract string) (string, int) {
	if len(contentWords(abstract)) < 20 {
		return md, 0
	}
	limit := max(len(md)*3/10, 8000)
	removed := 0
	paras := strings.Split(md, "\n\n")
	kept := make([]string, 0, len(paras))
	pos := 0
	for _, para := range paras {
		start := pos
		pos += len(para) + 2
		if start <= limit && len(contentWords(para)) >= 20 && AbstractContainment(para, abstract) >= 0.85 {
			removed += len(para)
			continue
		}
		kept = append(kept, para)
	}
	return strings.Join(kept, "\n\n"), removed
}

// AbstractContainment is the share of a paragraph's distinct content words
// that also appear in the abstract (0..1). High values mean the paragraph
// is the abstract repeated in the body.
func AbstractContainment(paragraph, abstract string) float64 {
	pw, aw := contentWords(paragraph), contentWords(abstract)
	if len(pw) == 0 || len(aw) == 0 {
		return 0
	}
	hit := 0
	for w := range pw {
		if aw[w] {
			hit++
		}
	}
	return float64(hit) / float64(len(pw))
}

func contentWords(s string) map[string]bool {
	out := map[string]bool{}
	for _, w := range strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r > 127)
	}) {
		if len(w) > 3 {
			out[w] = true
		}
	}
	return out
}
