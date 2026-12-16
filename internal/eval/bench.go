package eval

import (
	"context"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/webtile-oss/track/internal/config"
	"github.com/webtile-oss/track/internal/model"
	"github.com/webtile-oss/track/internal/store"
)

// Synthetic corpus shape. The Zipf exponent and the 120-token documents match the in-house measurement in
// research/zero-inference-pattern-cards-findings.md section 3.3, so the numbers are comparable in shape.
const (
	perfVocabulary       = 5000
	perfWordsPerCard     = 119
	perfZipfExponent     = 1.1
	perfWarmup           = 50
	perfSeedHigh         = 7
	perfSeedLow          = 11
	perfSampleStride     = 7919
	perfUnseenFirst      = "nosuchtermalpha"
	perfUnseenSecond     = "nosuchtermbeta"
	perfExactResultLimit = 3
)

// Performance is suite (d): latency, size, and resident memory of the contentless FTS5 lookups.
type Performance struct {
	Workload string    `json:"workload"`
	Method   string    `json:"method"`
	Runs     []PerfRun `json:"runs"`
}

// PerfRun is the measurement of one store size.
type PerfRun struct {
	Cards       int           `json:"cards"`
	SeedSeconds float64       `json:"seed_seconds"`
	DBBytes     int64         `json:"db_bytes"`
	FileBytes   int64         `json:"file_bytes"`
	RSSMeasured bool          `json:"rss_measured"`
	RSSKiB      int64         `json:"rss_kib"`
	RSSNote     string        `json:"rss_note"`
	Cases       []LatencyCase `json:"cases"`
}

// LatencyCase is one timed lookup. P50 and P99 are nearest-rank percentiles in microseconds. Expected is the share of
// samples whose result matched what the probe expects, which checks that the timed query did the work it names.
type LatencyCase struct {
	Name     string  `json:"name"`
	Query    string  `json:"query"`
	Samples  int     `json:"samples"`
	P50us    float64 `json:"p50_us"`
	P99us    float64 `json:"p99_us"`
	Expected Ratio   `json:"expected_result"`
}

// probe runs one lookup for sample i and reports whether its result is the expected one.
type probe func(i int) (bool, error)

// perfCorpus is the synthetic store content of one run, with the document frequency of each vocabulary rank.
type perfCorpus struct {
	cards   []model.Card
	anchors [][]model.Anchor
	docs    []model.SearchDocument
	df      []int
}

// runPerformance measures each store size in p.perfCards, one fresh store per size, under dir.
func runPerformance(ctx context.Context, dir string, p plan) (*Performance, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create performance directory: %w", err)
	}
	perf := &Performance{
		Workload: fmt.Sprintf("synthetic stores of %s cards: %d Zipf-distributed tokens per card (exponent %.1f) from a vocabulary "+
			"of %d, plus one unique token per card; %d timed samples per lookup", cardList(p.perfCards), perfWordsPerCard,
			perfZipfExponent, perfVocabulary, p.perfSamples),
		Method: "Cards are written with store.UpsertCard, one transaction each, so seed_seconds includes the per-card transaction " +
			"cost. Lookups use the store directly: exact fingerprint (LookupExact), one rare term (LookupLexical), three common " +
			"terms (LookupLexical at the configured 0.25 document-frequency limit, which prunes the most common term), and " +
			"two unseen terms. Each lookup runs 50 warm-up calls and then the timed samples. p50 and p99 are nearest-rank " +
			"percentiles. expected_result is the share of samples whose result matched the probe: the intended card for exact " +
			"and rare lookups, a hit with exactly one pruned term for common lookups, and no hit for unseen terms. db_bytes is " +
			"page_count times page_size from store.Stats, and file_bytes is the database file plus its WAL file on disk before " +
			"close. rss_kib is VmRSS from /proc/self/status after two GCs and FreeOSMemory, with the store open, on Linux, and " +
			"the peak resident size from getrusage on macOS. It is process-wide, so it includes earlier runs in this process, " +
			"and it is not measured elsewhere.",
	}
	for _, n := range p.perfCards {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		run, err := measurePerformance(ctx, dir, n, p.perfSamples)
		if err != nil {
			return nil, fmt.Errorf("performance run at %d cards: %w", n, err)
		}
		perf.Runs = append(perf.Runs, run)
	}
	return perf, nil
}

// measurePerformance seeds a fresh store with cards synthetic cards and times each lookup case with samples samples.
func measurePerformance(ctx context.Context, dir string, cards, samples int) (PerfRun, error) {
	dbPath := filepath.Join(dir, fmt.Sprintf("perf-%d.db", cards))
	st, err := store.Open(ctx, dbPath, store.Options{})
	if err != nil {
		return PerfRun{}, fmt.Errorf("open performance store: %w", err)
	}
	corpus := buildPerfCorpus(cards)
	seedStart := time.Now()
	for i := range corpus.cards {
		if _, _, err := st.UpsertCard(ctx, corpus.cards[i], corpus.anchors[i], corpus.docs[i]); err != nil {
			return PerfRun{}, errors.Join(fmt.Errorf("seed card %d: %w", i, err), st.Close())
		}
	}
	run := PerfRun{Cards: cards, SeedSeconds: time.Since(seedStart).Seconds()}

	cases, err := measureCases(ctx, st, corpus, samples)
	if err != nil {
		return PerfRun{}, errors.Join(err, st.Close())
	}
	stats, err := st.Stats(ctx)
	if err != nil {
		return PerfRun{}, errors.Join(fmt.Errorf("read store stats: %w", err), st.Close())
	}
	run.Cases = cases
	run.DBBytes = stats.DBBytes
	run.FileBytes = fileBytes(dbPath)

	runtime.GC()
	runtime.GC()
	debug.FreeOSMemory()
	if kib, ok := readRSSKiB(); ok {
		run.RSSMeasured, run.RSSKiB = true, kib
		run.RSSNote = "VmRSS from /proc/self/status after two GCs, store open; process-wide"
		if runtime.GOOS == "darwin" {
			run.RSSNote = "peak resident size from getrusage after two GCs, store open; process-wide"
		}
	} else {
		run.RSSNote = "not measured: resident set size is read on Linux and macOS only"
	}
	if err := st.Close(); err != nil {
		return PerfRun{}, fmt.Errorf("close performance store: %w", err)
	}
	return run, nil
}

// measureCases times the four lookup cases on st.
func measureCases(ctx context.Context, st *store.SQLiteStore, c perfCorpus, samples int) ([]LatencyCase, error) {
	n := len(c.cards)
	ranks := commonRanks(c.df, n)
	common := []string{wordOf(ranks[0]), wordOf(ranks[1]), wordOf(ranks[2])}
	commonQuery := fmt.Sprintf("three terms at document frequency %.0f%%, %.0f%%, and %.0f%% of cards; the 0.25 limit prunes the first",
		100*float64(c.df[ranks[0]])/float64(n), 100*float64(c.df[ranks[1]])/float64(n), 100*float64(c.df[ranks[2]])/float64(n))

	exact := func(i int) (bool, error) {
		id := sampleID(i, n)
		got, err := st.LookupExact(ctx, c.cards[id].Signature.FPApp, "", model.SignatureAlgoVersion, perfExactResultLimit)
		if err != nil {
			return false, err
		}
		return len(got) == 1 && got[0].Card.ID == c.cards[id].ID, nil
	}
	rare := func(i int) (bool, error) {
		id := sampleID(i, n)
		hits, _, err := st.LookupLexical(ctx, []string{uniqueOf(id)}, perfExactResultLimit, config.DefaultDFMaxRatio, model.LexicalAndThenOr)
		if err != nil {
			return false, err
		}
		return len(hits) == 1 && hits[0].Card.ID == c.cards[id].ID, nil
	}
	commonProbe := func(int) (bool, error) {
		hits, stats, err := st.LookupLexical(ctx, common, perfExactResultLimit, config.DefaultDFMaxRatio, model.LexicalAndThenOr)
		if err != nil {
			return false, err
		}
		return len(hits) > 0 && len(stats.PrunedTokens) == 1, nil
	}
	unseen := func(int) (bool, error) {
		hits, _, err := st.LookupLexical(ctx, []string{perfUnseenFirst, perfUnseenSecond}, perfExactResultLimit, config.DefaultDFMaxRatio, model.LexicalAndThenOr)
		if err != nil {
			return false, err
		}
		return len(hits) == 0, nil
	}

	type caseSpec struct {
		name, query string
		p           probe
	}
	specs := []caseSpec{
		{"exact fingerprint (fp_app)", "one card's fp_app, LookupExact", exact},
		{"rare token (one term)", "one token that occurs in one card", rare},
		{"common tokens, DF-pruned", commonQuery, commonProbe},
		{"unseen tokens (silence)", perfUnseenFirst + " " + perfUnseenSecond + ", occur in no card", unseen},
	}
	out := make([]LatencyCase, 0, len(specs))
	for _, s := range specs {
		lc, err := runProbe(s.name, s.query, samples, s.p)
		if err != nil {
			return nil, err
		}
		out = append(out, lc)
	}
	return out, nil
}

// runProbe runs warm-up calls, then timed samples of p, and summarizes the latencies and expected results.
func runProbe(name, query string, samples int, p probe) (LatencyCase, error) {
	for i := range perfWarmup {
		if _, err := p(i); err != nil {
			return LatencyCase{}, fmt.Errorf("%s warm-up: %w", name, err)
		}
	}
	durations := make([]time.Duration, 0, samples)
	expected := 0
	for i := range samples {
		start := time.Now()
		ok, err := p(i)
		durations = append(durations, time.Since(start))
		if err != nil {
			return LatencyCase{}, fmt.Errorf("%s sample %d: %w", name, i, err)
		}
		if ok {
			expected++
		}
	}
	lat := summarize(durations)
	return LatencyCase{
		Name:     name,
		Query:    query,
		Samples:  samples,
		P50us:    lat.p50us,
		P99us:    lat.p99us,
		Expected: newRatio(expected, samples),
	}, nil
}

// sampleID returns the card that sample i looks up, spreading the samples over the n cards.
func sampleID(i, n int) int {
	return (i * perfSampleStride) % n
}

// wordOf returns the vocabulary word of a Zipf rank.
func wordOf(rank int) string {
	return fmt.Sprintf("tok%04d", rank)
}

// uniqueOf returns the token that occurs in card i only.
func uniqueOf(i int) string {
	return fmt.Sprintf("uniq%06d", i)
}

// commonRanks returns three vocabulary ranks whose document frequencies are nearest to 90%, 50%, and 40% of n cards.
func commonRanks(df []int, n int) [3]int {
	var out [3]int
	used := make(map[int]struct{}, len(out))
	for k, target := range []float64{0.9, 0.5, 0.4} {
		best, bestGap := 0, math.Inf(1)
		for r, c := range df {
			if _, taken := used[r]; taken || c == 0 {
				continue
			}
			if gap := math.Abs(float64(c)/float64(n) - target); gap < bestGap {
				best, bestGap = r, gap
			}
		}
		out[k] = best
		used[best] = struct{}{}
	}
	return out
}

// buildPerfCorpus generates n synthetic cards from a fixed seed, so that every run builds the same store.
func buildPerfCorpus(n int) perfCorpus {
	rng := rand.New(rand.NewPCG(perfSeedHigh, perfSeedLow)) //nolint:gosec // G404: seeded synthetic workload, not a security use
	zf := newZipf(perfVocabulary, perfZipfExponent)
	c := perfCorpus{df: make([]int, perfVocabulary)}
	for i := range n {
		seen := make(map[int]struct{}, perfWordsPerCard)
		words := make([]string, 0, perfWordsPerCard+1)
		for range perfWordsPerCard {
			r := zf.rank(rng.Float64())
			words = append(words, wordOf(r))
			seen[r] = struct{}{}
		}
		for r := range seen {
			c.df[r]++
		}
		words = append(words, uniqueOf(i))

		file := fmt.Sprintf("internal/pkg%03d/file%04d.go", i%300, i)
		sym := fmt.Sprintf("Pkg%03d.Func%02d", i%500, i%37)
		c.cards = append(c.cards, model.Card{
			ID:     fmt.Sprintf("pat_%06d", i),
			Tier:   model.TierVerified,
			Source: model.SourceAgentRecord,
			Title:  fmt.Sprintf("synthetic failure %06d", i),
			Signature: model.Signature{
				AlgoVersion:  model.SignatureAlgoVersion,
				FPApp:        digest("perf-app", fmt.Sprint(i)),
				FPAll:        digest("perf-all", fmt.Sprint(i)),
				ErrorPattern: "panic: synthetic failure",
				Files:        []string{file},
				Symbols:      []string{sym},
			},
			Provenance: model.Provenance{Freshness: model.FreshnessFresh},
		})
		c.anchors = append(c.anchors, []model.Anchor{{Role: model.AnchorRaise, Path: file, Symbol: sym}})
		c.docs = append(c.docs, model.SearchDocument{
			Signature: "panic synthetic failure",
			Symbols:   sym,
			Files:     file,
			Text:      strings.Join(words, " "),
		})
	}
	return c
}

// zipf samples vocabulary ranks by inverse transform over a precomputed cumulative distribution.
type zipf struct {
	cdf []float64
}

// newZipf returns a sampler over ranks 0 to n-1 with weight (rank+1)^-s.
func newZipf(n int, s float64) zipf {
	cdf := make([]float64, n)
	total := 0.0
	for k := range n {
		total += math.Pow(float64(k+1), -s)
		cdf[k] = total
	}
	for k := range cdf {
		cdf[k] /= total
	}
	return zipf{cdf: cdf}
}

// rank returns the rank whose cumulative weight first reaches u, for u in [0, 1).
func (z zipf) rank(u float64) int {
	k, _ := slices.BinarySearch(z.cdf, u)
	return min(k, len(z.cdf)-1)
}

// cardList formats store sizes for a sentence, such as "1000 and 10000".
func cardList(sizes []int) string {
	parts := make([]string, len(sizes))
	for i, n := range sizes {
		parts[i] = strconv.Itoa(n)
	}
	return strings.Join(parts, " and ")
}

// fileBytes returns the size of the database file at dbPath and of its WAL file, when present.
func fileBytes(dbPath string) int64 {
	var total int64
	for _, p := range []string{dbPath, dbPath + "-wal"} {
		if info, err := os.Stat(p); err == nil {
			total += info.Size()
		}
	}
	return total
}
