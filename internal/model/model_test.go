package model

import "testing"

func TestWilsonLowerBoundIsStrictlyMonotoneInWorkedAndFailed(t *testing.T) {
	// A card with no outcomes must rank strictly below a card with one worked outcome, so that feedback always helps.
	if zero, one := WilsonLowerBound(0, 0), WilsonLowerBound(1, 0); zero >= one {
		t.Fatalf("WilsonLowerBound(0,0) = %v, want below WilsonLowerBound(1,0) = %v", zero, one)
	}
	steps := []struct {
		name       string
		lower, big float64
	}{
		{"0 worked over 1 worked", WilsonLowerBound(0, 0), WilsonLowerBound(1, 0)},
		{"1 worked over 2 worked", WilsonLowerBound(1, 0), WilsonLowerBound(2, 0)},
		{"2 worked over 5 worked", WilsonLowerBound(2, 0), WilsonLowerBound(5, 0)},
		{"1 failed under 0 failed", WilsonLowerBound(0, 1), WilsonLowerBound(0, 0)},
		{"2 failed under 1 failed", WilsonLowerBound(0, 2), WilsonLowerBound(0, 1)},
	}
	for _, s := range steps {
		if s.lower >= s.big {
			t.Fatalf("%s: %v >= %v, want strictly increasing trust", s.name, s.lower, s.big)
		}
	}
}

func TestWilsonLowerBoundIsMonotoneAcrossCounts(t *testing.T) {
	for failed := range 6 {
		for worked := range 40 {
			if got, next := WilsonLowerBound(worked, failed), WilsonLowerBound(worked+1, failed); next <= got {
				t.Fatalf("WilsonLowerBound(%d,%d) = %v, WilsonLowerBound(%d,%d) = %v: want strict increase in worked",
					worked, failed, got, worked+1, failed, next)
			}
		}
	}
	for worked := range 6 {
		for failed := range 40 {
			if got, next := WilsonLowerBound(worked, failed), WilsonLowerBound(worked, failed+1); next >= got {
				t.Fatalf("WilsonLowerBound(%d,%d) = %v, WilsonLowerBound(%d,%d) = %v: want strict decrease in failed",
					worked, failed, got, worked, failed+1, next)
			}
		}
	}
}

func TestWilsonLowerBoundStaysStrictlyInsideUnitInterval(t *testing.T) {
	for _, c := range [][2]int{{0, 0}, {1, 0}, {0, 1}, {100000, 0}, {0, 100000}, {-3, -3}} {
		got := WilsonLowerBound(c[0], c[1])
		if got <= 0 || got >= 1 {
			t.Fatalf("WilsonLowerBound(%d,%d) = %v, want a value strictly between 0 and 1", c[0], c[1], got)
		}
	}
}

func TestWilsonLowerBoundNegativeCountsCountAsZero(t *testing.T) {
	if got, want := WilsonLowerBound(-5, -2), WilsonLowerBound(0, 0); got != want {
		t.Fatalf("WilsonLowerBound(-5,-2) = %v, want the zero-count value %v", got, want)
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
