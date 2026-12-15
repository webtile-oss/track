package eval

import (
	"math"
	"strings"
	"testing"

	"github.com/webtile-oss/track/internal/model"
)

// TestRetrievalSelfHitGuard runs suite (b) end to end over the fixture and checks its bookkeeping: every seeded family
// is queried once per repeat kind, no repeat is the recorded rendering, and no query writes a card. The guard holds only
// if the store's active card count is the same before and after the queries.
func TestRetrievalSelfHitGuard(t *testing.T) {
	requireGit(t)
	ret, sil, err := runRetrieval(t.Context(), t.TempDir())
	if err != nil {
		t.Fatalf("runRetrieval: %v", err)
	}
	if ret.NotMeasured != "" || sil.NotMeasured != "" {
		t.Fatalf("retrieval not measured: %q / %q", ret.NotMeasured, sil.NotMeasured)
	}
	families := seededFamilies()
	if ret.SeededFamilies+len(ret.Excluded) != len(families) {
		t.Fatalf("seeded %d plus excluded %d, want %d families", ret.SeededFamilies, len(ret.Excluded), len(families))
	}
	if ret.StoreCards != ret.SeededFamilies+ret.Distractors {
		t.Fatalf("store holds %d cards, want %d seeded plus %d distractors", ret.StoreCards, ret.SeededFamilies, ret.Distractors)
	}
	if !ret.StoreUnchanged {
		t.Fatal("queries changed the active card count: the self-hit guard does not hold")
	}
	if ret.IdenticalToRecorded != 0 {
		t.Fatalf("%d repeats equal the recorded rendering", ret.IdenticalToRecorded)
	}
	if ret.Queries != 3*ret.SeededFamilies || len(ret.Occurrences) != 3 {
		t.Fatalf("queries = %d over %d kinds, want %d over 3", ret.Queries, len(ret.Occurrences), 3*ret.SeededFamilies)
	}
	for _, o := range ret.Occurrences {
		if o.Queries != ret.SeededFamilies {
			t.Fatalf("%s has %d repeats, want %d", o.Kind, o.Queries, ret.SeededFamilies)
		}
	}
	if sil.Silent.Total != len(unseenFamilies()) || sil.Silent.Hits+len(sil.Found) != sil.Silent.Total {
		t.Fatalf("silence = %+v with %d found cases, want %d unseen cases split between silent and found",
			sil.Silent, len(sil.Found), len(unseenFamilies()))
	}
}

// TestRecallAndMRR checks the rank arithmetic on a known list: ranks 1, 2, miss, and 4 give Recall@1 1/4, Recall@3 2/4,
// and MRR (1 + 1/2 + 0 + 1/4) / 4.
func TestRecallAndMRR(t *testing.T) {
	t.Parallel()
	r1, r3, mrr := recallAndMRR([]int{1, 2, 0, 4})
	if r1.Hits != 1 || r1.Total != 4 || r3.Hits != 2 || r3.Total != 4 {
		t.Fatalf("recall@1 = %+v, recall@3 = %+v, want 1/4 and 2/4", r1, r3)
	}
	if want := (1 + 0.5 + 0 + 0.25) / 4; math.Abs(mrr-want) > 1e-12 {
		t.Fatalf("MRR = %v, want %v", mrr, want)
	}
}

// TestRankOf checks that rankOf returns the one-based position of a card and zero when it is absent.
func TestRankOf(t *testing.T) {
	t.Parallel()
	cards := []model.RetrievedCard{
		{Card: model.Card{ID: "pat_a"}},
		{Card: model.Card{ID: "pat_b"}},
	}
	if got := rankOf(cards, "pat_a"); got != 1 {
		t.Fatalf("rankOf(pat_a) = %d, want 1", got)
	}
	if got := rankOf(cards, "pat_b"); got != 2 {
		t.Fatalf("rankOf(pat_b) = %d, want 2", got)
	}
	if got := rankOf(cards, "pat_missing"); got != 0 {
		t.Fatalf("rankOf(pat_missing) = %d, want 0", got)
	}
	if got := rankOf(nil, "pat_a"); got != 0 {
		t.Fatalf("rankOf on no cards = %d, want 0", got)
	}
}

// TestRepeatsDifferFromRecordedRendering checks that every repeat kind renders the failure differently from the
// recorded rendering, for every seeded family. This is the per-family half of the self-hit guard.
func TestRepeatsDifferFromRecordedRendering(t *testing.T) {
	t.Parallel()
	fx := fixture{checkout: "/fixture/checkout", worktree: "/fixture/worktrees/feature-x"}
	seed := baseVariant(fx.checkout)
	for _, f := range seededFamilies() {
		recorded := f.render(seed)
		for _, o := range occurrences(fx) {
			if f.render(o.v) == recorded {
				t.Fatalf("%s: %q repeat equals the recorded rendering", f.label, o.name)
			}
		}
		if strings.Contains(f.render(occurrences(fx)[0].v), "c000012345") {
			t.Fatalf("%s: repeat still carries the recorded address", f.label)
		}
	}
}

// TestUnseenFailuresStaySilentWhileRepeatsAreRetrieved holds the precision floor: at least 95% of the unseen failures
// return nothing, and every repeat of a recorded failure, including the repeat whose values changed, is still the
// first card.
func TestUnseenFailuresStaySilentWhileRepeatsAreRetrieved(t *testing.T) {
	requireGit(t)
	ret, sil, err := runRetrieval(t.Context(), t.TempDir())
	if err != nil {
		t.Fatalf("runRetrieval: %v", err)
	}
	if sil.Silent.Value < 0.95 {
		t.Fatalf("unseen silence = %d/%d (%v), want at least 95%%; found: %+v", sil.Silent.Hits, sil.Silent.Total, sil.Silent.Value, sil.Found)
	}
	if ret.RecallAt1.Hits != ret.RecallAt1.Total || ret.RecallAt3.Hits != ret.RecallAt3.Total {
		t.Fatalf("recall@1 = %+v, recall@3 = %+v, want every repeat retrieved first", ret.RecallAt1, ret.RecallAt3)
	}
}
