package model

import "testing"

func TestWilsonLowerBoundOrdering(t *testing.T) {
	if got := WilsonLowerBound(0, 0); got != 0.5 {
		t.Fatalf("WilsonLowerBound(0,0) = %v, want 0.5", got)
	}
	lowN := WilsonLowerBound(1, 0)
	highN := WilsonLowerBound(10, 0)
	if highN <= lowN {
		t.Fatalf("expected 10/10 (%v) > 1/1 (%v)", highN, lowN)
	}
	failing := WilsonLowerBound(1, 5)
	if failing >= lowN {
		t.Fatalf("expected 1/6 (%v) < 1/1 (%v)", failing, lowN)
	}
}

func TestTierAndFreshnessWeights(t *testing.T) {
	if TierPrior(TierVerified) <= TierPrior(TierDraft) || TierPrior(TierDraft) <= TierPrior(TierMined) {
		t.Fatalf("tier priors must satisfy verified > draft > mined")
	}
	if FreshnessWeight(FreshnessFresh) <= FreshnessWeight(FreshnessDrifted) || FreshnessWeight(FreshnessStale) != 0 {
		t.Fatalf("freshness weights must satisfy fresh > drifted > stale(0)")
	}
}
