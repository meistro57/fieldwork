package main

import (
	"context"
	"fmt"
	"io"
	"math"
	"path/filepath"
	"sort"
	"strings"

	"fieldwork/config"
	"fieldwork/internal/embedder"
	"fieldwork/internal/ingest"
	"fieldwork/internal/parsed"
	"fieldwork/internal/qdrant"
	"fieldwork/internal/store"

	"github.com/spf13/cobra"
)

// verify checks the ingested collection actually works:
//
//  1. inventory   point counts per type, papers missing an abstract point
//  2. retrieval   cross-content queries against each named vector, ranked
//     at paper level (title -> abstract, abstract -> text,
//     title -> chart)
//  3. images      re-embeds sample charts as text-only, image-only and
//     joint, and compares each with the stored vector; then
//     searches the chart vector with the image alone
func newVerifyCommand(cfg *config.Config) *cobra.Command {
	var charts int
	var query string

	cmd := &cobra.Command{
		Use:   "verify",
		Short: "Check retrieval quality and multimodal chart embeddings in Qdrant",
		RunE: func(cmd *cobra.Command, args []string) error {
			if cfg.OpenRouterAPIKey == "" {
				return fmt.Errorf("verify needs OPENROUTER_API_KEY")
			}
			ctx := cmd.Context()
			out := cmd.OutOrStdout()

			qc := qdrant.New(cfg.QdrantURL, cfg.QdrantAPIKey, cfg.QdrantCollection)
			emb := embedder.New(cfg.OpenRouterBaseURL, cfg.OpenRouterAPIKey, cfg.EmbeddingModel, cfg.EmbeddingDimensions, cfg.EmbedBatchSize)

			points, err := qc.ScrollAll(ctx, nil)
			if err != nil {
				return fmt.Errorf("scroll %s: %w", cfg.QdrantCollection, err)
			}
			if len(points) == 0 {
				return fmt.Errorf("collection %s is empty; run dig --phase embed first", cfg.QdrantCollection)
			}
			papers := groupPapers(points)

			fmt.Fprintf(out, "FIELDWORK verify  (%s collection %s, model %s)\n\n", cfg.QdrantURL, cfg.QdrantCollection, cfg.EmbeddingModel)
			reportInventory(out, papers)
			reportAudit(out, points)

			if err := reportRetrieval(ctx, out, qc, emb, papers); err != nil {
				return err
			}

			// Redis only tells us where parse files live; fall back to PARSED_DIR.
			s, err := store.NewRedisStore(cfg.RedisURL)
			if err != nil {
				s = nil
			} else {
				defer s.Close()
			}
			if err := reportImages(ctx, out, cfg, qc, emb, s, papers, charts); err != nil {
				return err
			}

			if strings.TrimSpace(query) != "" {
				if err := reportQuery(ctx, out, qc, emb, query); err != nil {
					return err
				}
			}

			reqs, tokens, cost := emb.Usage.Snapshot()
			fmt.Fprintf(out, "\nverify cost: %d requests, %d tokens, $%.4f\n", reqs, tokens, cost)
			return nil
		},
	}
	cmd.Flags().IntVar(&charts, "charts", 6, "number of charts to run the image test on")
	cmd.Flags().StringVar(&query, "query", "", "also run a free-text query and show the top hits per vector")
	return cmd
}

type paperPoints struct {
	id, title, abstract string
	text, charts        []qdrant.Hit
	hasAbstract         bool
}

func groupPapers(points []qdrant.Hit) []*paperPoints {
	byID := map[string]*paperPoints{}
	for _, p := range points {
		id := str(p.Payload["arxiv_id"])
		pp := byID[id]
		if pp == nil {
			pp = &paperPoints{id: id, title: str(p.Payload["title"])}
			byID[id] = pp
		}
		switch str(p.Payload["point_type"]) {
		case "text_chunk":
			pp.text = append(pp.text, p)
		case "chart":
			pp.charts = append(pp.charts, p)
		case "abstract":
			pp.hasAbstract = true
			pp.abstract = str(p.Payload["abstract"])
		}
	}
	out := make([]*paperPoints, 0, len(byID))
	for _, p := range byID {
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].id < out[j].id })
	return out
}

// ---------------------------------------------------------------- inventory

func reportInventory(out io.Writer, papers []*paperPoints) {
	var nText, nChart, nAbs int
	var missing []string
	for _, p := range papers {
		nText += len(p.text)
		nChart += len(p.charts)
		if p.hasAbstract {
			nAbs++
		} else {
			missing = append(missing, p.id)
		}
	}
	fmt.Fprintln(out, "1. Inventory")
	fmt.Fprintf(out, "   papers %d  |  text %d  abstract %d  chart %d\n", len(papers), nText, nAbs, nChart)
	if len(missing) > 0 {
		fmt.Fprintf(out, "   papers without an abstract point: %s\n", strings.Join(missing, ", "))
		fmt.Fprintln(out, "   (fix: dig --phase embed --force; missing abstracts are now backfilled from the arXiv API)")
	} else {
		fmt.Fprintln(out, "   every paper has an abstract point")
	}
	fmt.Fprintln(out)
}

// Payload audit over live points (read through the API, not snapshot bytes):
// exact chunk fields per point type, submitted_at present, and chunk indices
// 0..n-1 contiguous per paper.
func reportAudit(out io.Writer, points []qdrant.Hit) {
	var problems []string
	chunkFields := []string{"chunk_index", "chunk_text", "token_count", "section"}
	idx := map[string][]int{}
	for _, h := range points {
		typ := str(h.Payload["point_type"])
		id := str(h.Payload["arxiv_id"])
		if str(h.Payload["submitted_at"]) == "" {
			problems = append(problems, fmt.Sprintf("%s %s point %s: no submitted_at", id, typ, h.ID))
		}
		for _, f := range chunkFields {
			_, has := h.Payload[f]
			if typ == "text_chunk" && !has {
				problems = append(problems, fmt.Sprintf("%s text_chunk %s: missing %s", id, h.ID, f))
			}
			if typ != "text_chunk" && has {
				problems = append(problems, fmt.Sprintf("%s %s %s: has stray %s", id, typ, h.ID, f))
			}
		}
		if typ == "text_chunk" {
			idx[id] = append(idx[id], num(h.Payload["chunk_index"]))
		}
	}
	for id, xs := range idx {
		sort.Ints(xs)
		for i, v := range xs {
			if v != i {
				problems = append(problems, fmt.Sprintf("%s chunk indices not 0..%d contiguous (min %d, max %d, n %d)", id, len(xs)-1, xs[0], xs[len(xs)-1], len(xs)))
				break
			}
		}
	}
	fmt.Fprintln(out, "   payload audit (via API): per-type fields, submitted_at, chunk indices 0..n-1 per paper")
	if len(problems) == 0 {
		fmt.Fprintf(out, "   payload audit: OK across %d points\n\n", len(points))
		return
	}
	sort.Strings(problems)
	fmt.Fprintf(out, "   payload audit: %d problem(s)\n", len(problems))
	for i, p := range problems {
		if i == 20 {
			fmt.Fprintf(out, "     ... %d more\n", len(problems)-20)
			break
		}
		fmt.Fprintf(out, "     %s\n", p)
	}
	fmt.Fprintln(out)
}

// ---------------------------------------------------------------- retrieval

type rankStat struct {
	name        string
	n, at1, at3 int
	rr          float64
	misses      []string
	gaps        []float64 // correct paper's best score minus best other paper's score
}

func (r *rankStat) add(id string, rank int, gap float64) {
	r.n++
	r.gaps = append(r.gaps, gap)
	if rank == 1 {
		r.at1++
	}
	if rank >= 1 && rank <= 3 {
		r.at3++
	}
	if rank >= 1 {
		r.rr += 1 / float64(rank)
	}
	if rank != 1 {
		if rank < 1 {
			r.misses = append(r.misses, id+"(not found)")
		} else {
			r.misses = append(r.misses, fmt.Sprintf("%s(#%d)", id, rank))
		}
	}
}

func (r *rankStat) line(out io.Writer, papers int) {
	if r.n == 0 {
		fmt.Fprintf(out, "   %-24s  no test cases\n", r.name)
		return
	}
	minGap, sumGap := math.Inf(1), 0.0
	nGap := 0
	for _, g := range r.gaps {
		if math.IsNaN(g) {
			continue
		}
		sumGap += g
		minGap = math.Min(minGap, g)
		nGap++
	}
	if nGap == 0 {
		nGap, minGap = 1, math.NaN()
	}
	fmt.Fprintf(out, "   %-24s  n=%-3d top-1 %3.0f%%  top-3 %3.0f%%  MRR %.2f  score gap to next paper: mean %+.3f, min %+.3f\n",
		r.name, r.n, pct(r.at1, r.n), pct(r.at3, r.n), r.rr/float64(r.n), sumGap/float64(nGap), minGap)
	if len(r.misses) > 0 {
		fmt.Fprintf(out, "   %-24s  not first: %s\n", "", strings.Join(r.misses, " "))
	}
}

// paperRank returns the 1-based rank of wantID among distinct papers in hits.
func paperRank(hits []qdrant.Hit, wantID string) int {
	seen := map[string]bool{}
	rank := 0
	for _, h := range hits {
		id := str(h.Payload["arxiv_id"])
		if seen[id] {
			continue
		}
		seen[id] = true
		rank++
		if id == wantID {
			return rank
		}
	}
	return 0
}

// paperGap returns the best score of wantID minus the best score of any other
// paper among hits (negative when another paper outranks it).
func paperGap(hits []qdrant.Hit, wantID string) float64 {
	own, other := math.NaN(), math.NaN()
	for _, h := range hits {
		if str(h.Payload["arxiv_id"]) == wantID {
			if math.IsNaN(own) {
				own = h.Score
			}
		} else if math.IsNaN(other) {
			other = h.Score
		}
	}
	if math.IsNaN(own) || math.IsNaN(other) {
		return math.NaN()
	}
	return own - other
}

func reportRetrieval(ctx context.Context, out io.Writer, qc *qdrant.Client, emb *embedder.Client, papers []*paperPoints) error {
	fmt.Fprintln(out, "2. Self-match sanity: each query comes from the same paper it should find, and every stored")
	fmt.Fprintln(out, "   chunk carries its paper's title, so these check wiring and separation, not ranking quality.")

	titles := make([]string, len(papers))
	for i, p := range papers {
		titles[i] = embedder.FormatQuery(p.title)
	}
	titleVecs, err := emb.EmbedTexts(ctx, titles)
	if err != nil {
		return fmt.Errorf("embed title queries: %w", err)
	}

	var absIdx []int
	var absQ []string
	for i, p := range papers {
		if p.abstract != "" {
			absIdx = append(absIdx, i)
			absQ = append(absQ, embedder.FormatQuery(p.abstract))
		}
	}
	absVecs, err := emb.EmbedTexts(ctx, absQ)
	if err != nil {
		return fmt.Errorf("embed abstract queries: %w", err)
	}

	tAbs := &rankStat{name: "title    -> abstract"}
	tText := &rankStat{name: "abstract -> text chunks"}
	tChart := &rankStat{name: "title    -> chart"}
	tTextT := &rankStat{name: "title    -> text chunks"}

	for i, p := range papers {
		hits, err := qc.Search(ctx, qdrant.VectorAbstract, titleVecs[i], 20, nil)
		if err != nil {
			return err
		}
		if p.hasAbstract {
			tAbs.add(p.id, paperRank(hits, p.id), paperGap(hits, p.id))
		}
		hits, err = qc.Search(ctx, qdrant.VectorText, titleVecs[i], 60, nil)
		if err != nil {
			return err
		}
		tTextT.add(p.id, paperRank(hits, p.id), paperGap(hits, p.id))
		if len(p.charts) > 0 {
			hits, err = qc.Search(ctx, qdrant.VectorChart, titleVecs[i], 40, nil)
			if err != nil {
				return err
			}
			tChart.add(p.id, paperRank(hits, p.id), paperGap(hits, p.id))
		}
	}
	for j, i := range absIdx {
		hits, err := qc.Search(ctx, qdrant.VectorText, absVecs[j], 60, nil)
		if err != nil {
			return err
		}
		tText.add(papers[i].id, paperRank(hits, papers[i].id), paperGap(hits, papers[i].id))
	}

	for _, r := range []*rankStat{tAbs, tTextT, tText, tChart} {
		r.line(out, len(papers))
	}

	// Negative control: nonsense of similar length must score clearly below
	// real titles, or the score scale carries no meaning.
	nonsense := []string{
		"velvet harbor quietly tangerine ladder orbit seventeen marble whisper",
		"copper meadow sideways lantern biscuit fathom crimson pebble yonder",
		"glacier umbrella nimble saxophone porridge tundra waffle zephyr",
	}
	nq := make([]string, len(nonsense))
	for i, n := range nonsense {
		nq[i] = embedder.FormatQuery(n)
	}
	nVecs, err := emb.EmbedTexts(ctx, nq)
	if err != nil {
		return fmt.Errorf("embed nonsense queries: %w", err)
	}
	var realTop []float64
	for i, p := range papers {
		if !p.hasAbstract {
			continue
		}
		hits, err := qc.Search(ctx, qdrant.VectorAbstract, titleVecs[i], 1, nil)
		if err != nil {
			return err
		}
		if len(hits) > 0 {
			realTop = append(realTop, hits[0].Score)
		}
	}
	var junkTop []float64
	for _, v := range nVecs {
		hits, err := qc.Search(ctx, qdrant.VectorAbstract, v, 1, nil)
		if err != nil {
			return err
		}
		if len(hits) > 0 {
			junkTop = append(junkTop, hits[0].Score)
		}
	}
	rMin, rMean := minMean(realTop)
	jMax, jMean := maxMean(junkTop)
	verdict := "PASS"
	if jMax >= rMin {
		verdict = "FAIL: nonsense scores as high as a real title"
	}
	fmt.Fprintf(out, "   negative control (nonsense -> abstract): top score mean %.3f max %.3f  vs real titles mean %.3f min %.3f  [%s]\n",
		jMean, jMax, rMean, rMin, verdict)

	// Cross-paper probe: with the paper itself filtered out, which other
	// paper does its abstract land on? Real semantic retrieval shows up as
	// topically related neighbours, which self-match tests can't reveal.
	fmt.Fprintln(out, "   cross-paper probe (abstract -> text chunks of OTHER papers):")
	for j, i := range absIdx {
		p := papers[i]
		hits, err := qc.Search(ctx, qdrant.VectorText, absVecs[j], 1, map[string]any{
			"must_not": []any{map[string]any{"key": "arxiv_id", "match": map[string]any{"value": p.id}}},
		})
		if err != nil {
			return err
		}
		if len(hits) == 0 {
			continue
		}
		h := hits[0]
		fmt.Fprintf(out, "     %-13s %.38s\n       -> %.3f %-13s %.38s  [%s]\n",
			p.id, p.title, h.Score, str(h.Payload["arxiv_id"]), str(h.Payload["title"]), oneLine(str(h.Payload["section"])))
	}
	fmt.Fprintln(out)
	return nil
}

func minMean(xs []float64) (float64, float64) {
	if len(xs) == 0 {
		return math.NaN(), math.NaN()
	}
	m, sum := math.Inf(1), 0.0
	for _, x := range xs {
		m = math.Min(m, x)
		sum += x
	}
	return m, sum / float64(len(xs))
}

func maxMean(xs []float64) (float64, float64) {
	if len(xs) == 0 {
		return math.NaN(), math.NaN()
	}
	m, sum := math.Inf(-1), 0.0
	for _, x := range xs {
		m = math.Max(m, x)
		sum += x
	}
	return m, sum / float64(len(xs))
}

// ------------------------------------------------------------------- images

func reportImages(ctx context.Context, out io.Writer, cfg *config.Config, qc *qdrant.Client, emb *embedder.Client, s *store.RedisStore, papers []*paperPoints, limit int) error {
	fmt.Fprintln(out, "3. Charts: is the image really in the vector?")
	fmt.Fprintln(out, "   Each column is a cosine between two vectors of the SAME chart unless noted:")
	fmt.Fprintln(out, "     s~txt   stored chart vector vs fresh text-only embedding (caption+context)")
	fmt.Fprintln(out, "     s~img   stored chart vector vs fresh image-only embedding")
	fmt.Fprintln(out, "     s~jnt   stored chart vector vs fresh text+image embedding (should be ~1.000)")
	fmt.Fprintln(out, "     margin  image-only vs its OWN stored chart, minus mean vs the OTHER sampled charts' stored vectors")
	fmt.Fprintln(out, "     rank    where the image-only vector ranks its own chart among all charts")

	type sample struct {
		hit                qdrant.Hit
		paper              *paperPoints
		text, image, joint []embedder.Part
	}
	var samples []sample
	docs := map[string]*parsed.Document{}
	// spread samples across papers
	for round := 0; len(samples) < limit; round++ {
		added := false
		for _, p := range papers {
			if round >= len(p.charts) || len(samples) >= limit {
				continue
			}
			h := p.charts[round]
			doc := docs[p.id]
			if doc == nil {
				dir := cfg.ParsedDir
				if s != nil {
					if path, _ := s.GetMetaField(ctx, p.id, "parsed_path"); path != "" {
						dir = filepath.Dir(path)
					}
				}
				d, err := parsed.Load(dir, p.id)
				if err != nil {
					fmt.Fprintf(out, "   skip %s: %v\n", p.id, err)
					continue
				}
				docs[p.id], doc = d, d
			}
			idx := num(h.Payload["chart_index"])
			for _, ch := range doc.Result.Charts {
				if ch.Index != idx {
					continue
				}
				txt := ingest.ChartText(p.title, ch)
				img := embedder.ImagePNGPart(ch.ImageB64)
				samples = append(samples, sample{
					hit: h, paper: p,
					text:  []embedder.Part{embedder.TextPart(txt)},
					image: []embedder.Part{img},
					joint: []embedder.Part{embedder.TextPart(txt), img},
				})
				added = true
				break
			}
		}
		if !added {
			break
		}
	}
	if len(samples) == 0 {
		fmt.Fprintln(out, "   no charts available to test")
		return nil
	}

	var inputs [][]embedder.Part
	ids := make([]string, len(samples))
	for i, sm := range samples {
		inputs = append(inputs, sm.text, sm.image, sm.joint)
		ids[i] = sm.hit.ID
	}
	vecs, err := emb.EmbedMultimodal(ctx, inputs)
	if err != nil {
		return fmt.Errorf("embed chart variants: %w", err)
	}
	stored, err := qc.Vectors(ctx, qdrant.VectorChart, ids)
	if err != nil {
		return err
	}

	var sumText, sumImg, sumJoint, sumMargin float64
	imgHits, imgTop3 := 0, 0
	imgVecs := make([][]float32, len(samples))
	for i := range samples {
		imgVecs[i] = vecs[3*i+1]
	}
	total := countCharts(papers)
	fmt.Fprintf(out, "   %-13s %-5s %-28s %6s %6s %6s %7s  %s\n", "paper", "chart", "caption", "s~txt", "s~img", "s~jnt", "margin", "rank")
	for i, sm := range samples {
		tv, iv, jv := vecs[3*i], vecs[3*i+1], vecs[3*i+2]
		sv := stored[sm.hit.ID]
		ct, ci, cj := cosine(sv, tv), cosine(sv, iv), cosine(sv, jv)
		sumText, sumImg, sumJoint = sumText+ct, sumImg+ci, sumJoint+cj

		// own-vs-foreign on the same kind of pair (image-only vs stored)
		var foreign float64
		nf := 0
		for j, other := range samples {
			if j == i {
				continue
			}
			foreign += cosine(iv, stored[other.hit.ID])
			nf++
		}
		margin := math.NaN()
		if nf > 0 {
			margin = ci - foreign/float64(nf)
			sumMargin += margin
		}

		hits, err := qc.Search(ctx, qdrant.VectorChart, iv, 10, nil)
		if err != nil {
			return err
		}
		rank := 0
		for r, h := range hits {
			if h.ID == sm.hit.ID {
				rank = r + 1
				break
			}
		}
		if rank == 1 {
			imgHits++
		}
		if rank >= 1 && rank <= 3 {
			imgTop3++
		}
		rankS := ">10"
		if rank > 0 {
			rankS = fmt.Sprintf("#%d/%d", rank, total)
		}
		fmt.Fprintf(out, "   %-13s %-5d %-28.28s %6.3f %6.3f %6.3f %+7.3f  %s\n",
			sm.paper.id, num(sm.hit.Payload["chart_index"]), oneLine(str(sm.hit.Payload["caption"])), ct, ci, cj, margin, rankS)
	}
	n := float64(len(samples))
	meanMargin := sumMargin / n
	fmt.Fprintf(out, "   mean          s~txt %.3f  s~img %.3f  s~jnt %.3f  margin %+.3f  | image-only finds own chart: top-1 %d/%d, top-3 %d/%d (chance ~%.0f%%)\n",
		sumText/n, sumImg/n, sumJoint/n, meanMargin, imgHits, len(samples), imgTop3, len(samples), 100/float64(max(total, 1)))
	var pair, pairs float64
	for i := range imgVecs {
		for j := i + 1; j < len(imgVecs); j++ {
			pair += cosine(imgVecs[i], imgVecs[j])
			pairs++
		}
	}
	if pairs > 0 {
		fmt.Fprintf(out, "   (context) image-only vs image-only across different charts: mean %.3f; a different pair type from s~img, not its baseline\n", pair/pairs)
	}

	half := (len(samples) + 1) / 2
	discriminative := meanMargin > 0.03 && imgTop3 >= half
	switch {
	case sumJoint/n < 0.97:
		fmt.Fprintln(out, "   VERDICT: stored vectors don't match a fresh joint embedding; ingest and verify disagree (re-embed with --force)")
	case sumText/n > 0.995:
		fmt.Fprintln(out, "   VERDICT: images are NOT contributing; stored vectors equal the text-only embedding")
	case discriminative && sumText/n > sumImg/n+0.1:
		fmt.Fprintln(out, "   VERDICT: images ARE embedded (image alone finds its chart), but text dominates the joint vector;")
		fmt.Fprintln(out, "            word search over charts is strong, purely visual similarity is weaker")
	case discriminative:
		fmt.Fprintln(out, "   VERDICT: images ARE embedded; the picture alone retrieves its own chart")
	case sumText/n < 0.99:
		fmt.Fprintln(out, "   VERDICT: images change the vector, but image-only is not discriminative (low margin or rank); check results above")
	default:
		fmt.Fprintln(out, "   VERDICT: inconclusive; see numbers above")
	}
	return nil
}

// -------------------------------------------------------------------- query

func reportQuery(ctx context.Context, out io.Writer, qc *qdrant.Client, emb *embedder.Client, q string) error {
	vecs, err := emb.EmbedTexts(ctx, []string{embedder.FormatQuery(q)})
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "\n4. Query: %q\n", q)
	for _, name := range qdrant.VectorNames {
		hits, err := qc.Search(ctx, name, vecs[0], 3, nil)
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "   [%s]\n", name)
		for _, h := range hits {
			snip := str(h.Payload["chunk_text"])
			if name == qdrant.VectorAbstract {
				snip = str(h.Payload["abstract"])
			}
			if name == qdrant.VectorChart {
				snip = str(h.Payload["caption"])
			}
			fmt.Fprintf(out, "     %.3f  %s  %.50s\n            %.110s\n", h.Score, str(h.Payload["arxiv_id"]), str(h.Payload["title"]), oneLine(snip))
		}
	}
	return nil
}

// ------------------------------------------------------------------ helpers

func cosine(a, b []float32) float64 {
	if len(a) == 0 || len(a) != len(b) {
		return math.NaN()
	}
	var dot, na, nb float64
	for i := range a {
		dot += float64(a[i]) * float64(b[i])
		na += float64(a[i]) * float64(a[i])
		nb += float64(b[i]) * float64(b[i])
	}
	return dot / (math.Sqrt(na) * math.Sqrt(nb))
}

func countCharts(papers []*paperPoints) int {
	n := 0
	for _, p := range papers {
		n += len(p.charts)
	}
	return n
}

func str(v any) string {
	s, _ := v.(string)
	return s
}

func num(v any) int {
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	}
	return -1
}

func pct(a, b int) float64 { return 100 * float64(a) / float64(b) }

func oneLine(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if s == "" {
		return "-"
	}
	return s
}
