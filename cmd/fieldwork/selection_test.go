package main

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"fieldwork/config"
	"fieldwork/internal/arxiv"
	"fieldwork/internal/store"

	"github.com/alicebob/miniredis/v2"
)

func testConfig() *config.Config {
	return &config.Config{
		RedisURL:          "redis://127.0.0.1:6379",
		ChunkTokens:       512,
		EmbedBatchSize:    16,
		MaxChartsPerPaper: 40,
		PipelineWorkers:   3,
		ArxivPaperLimit:   10,
	}
}

func newMiniStore(t *testing.T) *store.RedisStore {
	t.Helper()
	mr := miniredis.RunT(t)
	s, err := store.NewRedisStore("redis://" + mr.Addr())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestSelectionTargetCoversVersionSpellings(t *testing.T) {
	t.Parallel()

	target := selectionTarget([]arxiv.Paper{{ID: "2401.12345", ResolvedID: "2401.12345v2"}})
	for _, want := range []string{"2401.12345", "2401.12345v2"} {
		if !target[want] {
			t.Fatalf("target missing %s: %v", want, target)
		}
	}

	// A paper stored under an older version spelling must still be selected.
	ids := []string{"2401.12345v1", "9999.99999v1"}
	got := filterIDs(ids, target)
	if len(got) != 1 || got[0] != "2401.12345v1" {
		t.Fatalf("filterIDs = %v, want only the version-matching paper", got)
	}
}

func TestReuseStoredKeysAvoidsDuplicates(t *testing.T) {
	t.Parallel()

	papers := []arxiv.Paper{
		{ID: "2401.12345v2", ResolvedID: "2401.12345v2", Title: "A"},
		{ID: "2401.12345", Title: "A duplicate spelling"},
		{ID: "2501.00001v1", ResolvedID: "2501.00001v1", Title: "B"},
	}
	existing := map[string]string{"2401.12345": "2401.12345v1"}

	got := reuseStoredKeys(papers, existing)
	if len(got) != 2 {
		t.Fatalf("got %d papers, want 2 after canonical dedupe: %#v", len(got), got)
	}
	if got[0].ID != "2401.12345v1" {
		t.Fatalf("first paper ID = %q, want the stored key", got[0].ID)
	}
	if got[0].ResolvedID != "2401.12345v2" {
		t.Fatalf("resolved ID lost: %q", got[0].ResolvedID)
	}
	if got[1].ID != "2501.00001v1" {
		t.Fatalf("second paper ID = %q, want unchanged", got[1].ID)
	}
}

func TestCanonicalKeyIndexPrefersAdvancedStatus(t *testing.T) {
	t.Parallel()

	s := newMiniStore(t)
	ctx := context.Background()
	if err := s.SetStatus(ctx, "2401.12345v1", "done"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetStatus(ctx, "2401.12345v2", "downloaded"); err != nil {
		t.Fatal(err)
	}

	index, err := canonicalKeyIndex(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	if index["2401.12345"] != "2401.12345v1" {
		t.Fatalf("index = %v, want the completed key", index)
	}
}

func TestParseSearchDates(t *testing.T) {
	t.Parallel()

	from, to, err := parseSearchDates("2020-01-02", "2021-03-04")
	if err != nil {
		t.Fatal(err)
	}
	if from.Format("2006-01-02") != "2020-01-02" || to.Format("2006-01-02") != "2021-03-04" {
		t.Fatalf("parsed %s..%s", from, to)
	}

	if from, to, err := parseSearchDates("", ""); err != nil || !from.IsZero() || !to.IsZero() {
		t.Fatalf("empty bounds -> %v %v %v", from, to, err)
	}

	for _, tc := range [][2]string{{"2020/01/02", ""}, {"", "not-a-date"}, {"2021-01-01", "2020-01-01"}} {
		if _, _, err := parseSearchDates(tc[0], tc[1]); err == nil {
			t.Fatalf("%v: expected an error", tc)
		}
	}
}

func TestRunDryRunReportsCountsWithoutWriting(t *testing.T) {
	t.Parallel()

	s := newMiniStore(t)
	ctx := context.Background()
	if err := s.SetStatus(ctx, "2401.00001v1", "done"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetStatus(ctx, "2401.00002v1", "parsed"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetMetaFields(ctx, "2401.00002v1", map[string]any{"parse_chars": "40960"}); err != nil {
		t.Fatal(err)
	}

	papers := []arxiv.Paper{
		{ID: "2401.00001v1", Title: "Already done"},
		{ID: "2401.00002v1", Title: "Parsed only"},
		{ID: "2401.00003v1", Title: "New"},
	}
	var out bytes.Buffer
	if err := runDryRun(ctx, &out, testConfig(), s, papers, "full", 0, nil); err != nil {
		t.Fatalf("runDryRun: %v", err)
	}

	text := out.String()
	for _, want := range []string{"dry run: 3 selected", "2 to embed", "1 already complete", "estimated embedding workload", "no download, parse or embed"} {
		if !strings.Contains(text, want) {
			t.Fatalf("output missing %q:\n%s", want, text)
		}
	}
	// 40960 chars ~ 10240 tokens -> 20 chunks of 512.
	if !strings.Contains(text, "~20 text chunk(s)") {
		t.Fatalf("text estimate wrong:\n%s", text)
	}
	// The preview must not mutate status.
	if status, _ := s.GetStatus(ctx, "2401.00003v1"); status != "" {
		t.Fatalf("dry run wrote status %q", status)
	}
}

func TestDigRejectsConflictingSelectors(t *testing.T) {
	t.Parallel()

	cases := [][]string{
		{"dig", "--arxiv-id", "2401.12345", "--query", "reservoir"},
		{"dig", "--arxiv-id", "2401.12345", "--category", "quant-ph"},
		{"dig", "--query", "reservoir", "--phase", "parse-oops"},
		{"dig", "--since", "2020-01-01"},
		{"dig", "--dry-run"},
		{"dig", "--query", "reservoir", "--since", "2020/01/01"},
	}
	for _, args := range cases {
		cmd := newDigCommand(testConfig())
		cmd.SetArgs(args[1:])
		cmd.SetOut(&bytes.Buffer{})
		cmd.SetErr(&bytes.Buffer{})
		if err := cmd.Execute(); err == nil {
			t.Fatalf("%v: expected an error, got nil", args)
		}
	}
}

func TestUniqueIDsDedupsVersionVariants(t *testing.T) {
	t.Parallel()
	got := uniqueIDs([]string{" 2401.12345 ", "2401.12345v2", "hep-th/0002034", "", "HEP-TH/0002034v1"})
	want := []string{"2401.12345", "hep-th/0002034"}
	if len(got) != len(want) {
		t.Fatalf("uniqueIDs = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("uniqueIDs = %v, want %v", got, want)
		}
	}
}

func TestEstimateChunks(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ chars, want int }{{0, 0}, {4, 1}, {2048, 1}, {2052, 2}, {40960, 20}} {
		if got := estimateChunks(tc.chars, 512); got != tc.want {
			t.Fatalf("estimateChunks(%d) = %d, want %d", tc.chars, got, tc.want)
		}
	}
}

// A targeted selection must restrict the parse and embed queues to the
// selected papers, even when the broader backlog holds other work.
func TestSelectionRestrictsPhaseQueues(t *testing.T) {
	t.Parallel()

	s := newMiniStore(t)
	ctx := context.Background()
	for id, status := range map[string]string{
		"2401.00001v1": "downloaded",
		"2401.00002v1": "downloaded",
		"2401.00003v1": "parsed",
		"2401.00004v1": "done",
		"2401.00005v1": "failed",
	} {
		if err := s.SetStatus(ctx, id, status); err != nil {
			t.Fatal(err)
		}
	}

	parseQueue, err := idsWithStatus(ctx, s, "downloaded")
	if err != nil {
		t.Fatal(err)
	}
	embedQueue, err := idsWithStatus(ctx, s, "parsed")
	if err != nil {
		t.Fatal(err)
	}

	target := selectionTarget([]arxiv.Paper{{ID: "2401.00002", ResolvedID: "2401.00002v3"}})

	if got := filterIDs(parseQueue, target); len(got) != 1 || got[0] != "2401.00002v1" {
		t.Fatalf("parse queue = %v, want only 2401.00002v1", got)
	}
	if got := filterIDs(embedQueue, target); len(got) != 0 {
		t.Fatalf("embed queue = %v, want empty (selected paper is not parsed)", got)
	}
}

// --arxiv-id may be repeated as well as comma-separated; both forms resolve to
// the same ordered, deduplicated list.
func TestArxivIDFlagAcceptsRepeatsAndLists(t *testing.T) {
	t.Parallel()

	cfg := testConfig()
	cfg.RedisURL = "redis://127.0.0.1:1" // fail fast; this test only parses flags
	cmd := newDigCommand(cfg)
	cmd.SetArgs([]string{"--phase", "harvest", "--dry-run", "--arxiv-id", "2401.12345,2501.00002v1", "--arxiv-id", "2401.12345"})
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetErr(&bytes.Buffer{})

	// Flags are only populated once the command parses them; the run itself is
	// expected to fail here (no Redis), but parsing happens first.
	_ = cmd.Execute()
	flag := cmd.Flags().Lookup("arxiv-id")
	if flag == nil {
		t.Fatal("arxiv-id flag missing")
	}
	if got, err := cmd.Flags().GetStringArray("arxiv-id"); err != nil || len(got) != 2 {
		t.Fatalf("parsed values = %v err=%v", got, err)
	}

	ids, err := splitIDs("2401.12345,2501.00002v1,2401.12345")
	if err != nil {
		t.Fatal(err)
	}
	got := uniqueIDs(ids)
	if len(got) != 2 || got[0] != "2401.12345" || got[1] != "2501.00002v1" {
		t.Fatalf("uniqueIDs = %v", got)
	}
}
