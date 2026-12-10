package eval

import (
	"testing"
	"time"
)

// TestCommonRanksAreDistinct checks that the three common-token ranks are distinct and occur in the corpus.
func TestCommonRanksAreDistinct(t *testing.T) {
	t.Parallel()
	const n = 200
	c := buildPerfCorpus(n)
	ranks := commonRanks(c.df, n)
	if ranks[0] == ranks[1] || ranks[1] == ranks[2] || ranks[0] == ranks[2] {
		t.Fatalf("common ranks %v are not distinct", ranks)
	}
	for _, r := range ranks {
		if c.df[r] == 0 {
			t.Fatalf("common rank %d occurs in no card", r)
		}
	}
}

// TestZipfRankBounds checks that the sampler maps the unit interval onto valid ranks, with rank zero the most likely.
func TestZipfRankBounds(t *testing.T) {
	t.Parallel()
	z := newZipf(100, perfZipfExponent)
	if got := z.rank(0); got != 0 {
		t.Fatalf("rank(0) = %d, want 0", got)
	}
	if got := z.rank(0.999999999); got != 99 {
		t.Fatalf("rank(near 1) = %d, want 99", got)
	}
	if z.cdf[len(z.cdf)-1] != 1 {
		t.Fatalf("cumulative distribution ends at %v, want 1", z.cdf[len(z.cdf)-1])
	}
}

// TestBuildPerfCorpusIsDeterministic checks that two builds of the same size produce the same document frequencies.
func TestBuildPerfCorpusIsDeterministic(t *testing.T) {
	t.Parallel()
	a := buildPerfCorpus(120)
	b := buildPerfCorpus(120)
	for r := range a.df {
		if a.df[r] != b.df[r] {
			t.Fatalf("document frequency of rank %d differs: %d and %d", r, a.df[r], b.df[r])
		}
	}
	if a.cards[7].Signature.FPApp != b.cards[7].Signature.FPApp {
		t.Fatal("fingerprints differ between builds")
	}
}

// TestMeasurePerformanceExpectedResults times the four lookup cases on a small store. The exact, rare, and unseen cases
// must return the result their probe expects on every sample, which validates the probes that the report relies on.
func TestMeasurePerformanceExpectedResults(t *testing.T) {
	run, err := measurePerformance(t.Context(), t.TempDir(), 120, 30)
	if err != nil {
		t.Fatalf("measurePerformance: %v", err)
	}
	if len(run.Cases) != 4 {
		t.Fatalf("cases = %d, want 4", len(run.Cases))
	}
	for _, c := range run.Cases {
		if c.Samples != 30 {
			t.Fatalf("%s: samples = %d, want 30", c.Name, c.Samples)
		}
		if c.P50us <= 0 || c.P99us < c.P50us {
			t.Fatalf("%s: p50 %.3f us, p99 %.3f us are not ordered", c.Name, c.P50us, c.P99us)
		}
	}
	for _, c := range run.Cases[:2] {
		if c.Expected.Value != 1 {
			t.Fatalf("%s: expected-result share = %v, want 1", c.Name, c.Expected.Value)
		}
	}
	if run.Cases[3].Expected.Value != 1 {
		t.Fatalf("unseen tokens: expected-result share = %v, want 1", run.Cases[3].Expected.Value)
	}
	if run.DBBytes <= 0 || run.FileBytes < run.DBBytes {
		t.Fatalf("db_bytes = %d, file_bytes = %d, want a positive database size no larger than its files", run.DBBytes, run.FileBytes)
	}
}

// TestSummarizeNearestRank checks the nearest-rank percentiles on 1 to 100 microseconds.
func TestSummarizeNearestRank(t *testing.T) {
	t.Parallel()
	samples := make([]time.Duration, 0, 100)
	for i := range 100 {
		samples = append(samples, time.Duration(100-i)*time.Microsecond)
	}
	got := summarize(samples)
	if got.p50us != 50 || got.p99us != 99 {
		t.Fatalf("summarize = p50 %v us, p99 %v us, want 50 and 99", got.p50us, got.p99us)
	}
	if empty := summarize(nil); empty.p50us != 0 || empty.p99us != 0 {
		t.Fatalf("summarize(nil) = %+v, want zero", empty)
	}
}

// TestDigestSeparatesParts checks that the digest depends on part boundaries, so that different part lists never share
// a fingerprint by concatenation.
func TestDigestSeparatesParts(t *testing.T) {
	t.Parallel()
	if digest("a", "bc") == digest("ab", "c") {
		t.Fatal("digest joins parts without a separator")
	}
	first, second := digest("a", "b"), digest("a", "b")
	if first != second {
		t.Fatal("digest is not deterministic")
	}
}
