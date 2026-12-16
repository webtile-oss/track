package store

import (
	"fmt"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/webtile-oss/track/internal/model"
	"github.com/webtile-oss/track/internal/terr"
)

// approxEqual reports whether a and b differ by less than 1e-9.
func approxEqual(a, b float64) bool {
	return math.Abs(a-b) < 1e-9
}

func TestLookupExactPriorityFiltersAndLimit(t *testing.T) {
	s := openTestStore(t)
	ctx := t.Context()

	verified := testCard("pat_exact_v")
	verified.Signature.FPApp = "appX"
	verified.Signature.FPAll = "allX"
	mustUpsert(t, s, verified, testAnchors(), model.SearchDocument{Text: "exact verified"})

	draft := testCard("pat_exact_d")
	draft.Tier = model.TierDraft
	draft.Source = model.SourceHookEpisode
	draft.Signature.FPApp = "appX"
	draft.Signature.FPAll = "allZ"
	mustUpsert(t, s, draft, testAnchors(), model.SearchDocument{Text: "exact draft"})

	byAll := testCard("pat_exact_all")
	byAll.Signature.FPApp = "appY"
	byAll.Signature.FPAll = "allX"
	mustUpsert(t, s, byAll, testAnchors(), model.SearchDocument{Text: "exact all"})

	got, err := s.LookupExact(ctx, "appX", "allX", model.SignatureAlgoVersion, 10)
	if err != nil {
		t.Fatalf("LookupExact: %v", err)
	}
	want := []struct {
		id    string
		basis string
	}{
		{"pat_exact_v", basisExactApp},
		{"pat_exact_d", basisExactApp},
		{"pat_exact_all", basisExactAll},
	}
	if len(got) != len(want) {
		t.Fatalf("LookupExact returned %v, want %d cards", idsOf(got), len(want))
	}
	for i, w := range want {
		if got[i].Card.ID != w.id || got[i].Basis != w.basis {
			t.Fatalf("result %d = (%s, %s), want (%s, %s)", i, got[i].Card.ID, got[i].Basis, w.id, w.basis)
		}
	}

	none, err := s.LookupExact(ctx, "appX", "allX", model.SignatureAlgoVersion+1, 10)
	if err != nil || len(none) != 0 {
		t.Fatalf("algo_version mismatch returned %v, err %v", idsOf(none), err)
	}
	one, err := s.LookupExact(ctx, "appX", "allX", model.SignatureAlgoVersion, 1)
	if err != nil || len(one) != 1 || one[0].Card.ID != "pat_exact_v" {
		t.Fatalf("limit 1 returned %v, err %v", idsOf(one), err)
	}

	if _, err := s.RecordOutcome(ctx, "pat_exact_v", model.OutcomeStale, "", ""); err != nil {
		t.Fatalf("RecordOutcome: %v", err)
	}
	if err := s.SupersedeCard(ctx, "pat_exact_all", "pat_exact_v"); err != nil {
		t.Fatalf("SupersedeCard: %v", err)
	}
	after, err := s.LookupExact(ctx, "", "allX", model.SignatureAlgoVersion, 10)
	if err != nil {
		t.Fatalf("LookupExact fp_all only: %v", err)
	}
	// pat_exact_v was reported stale, so it is hidden unless stale cards are asked for; the superseded pat_exact_all
	// must never show.
	if len(after) != 0 {
		t.Fatalf("fp_all lookup after the report and the supersession = %v, want no card", idsOf(after))
	}
	withStale, err := s.LookupExact(ctx, "", "allX", model.SignatureAlgoVersion, 10, model.WithStaleCards(true))
	if err != nil {
		t.Fatalf("LookupExact with stale cards: %v", err)
	}
	if !reflect.DeepEqual(idsOf(withStale), []string{"pat_exact_v"}) {
		t.Fatalf("fp_all lookup with stale cards = %v, want [pat_exact_v]", idsOf(withStale))
	}
}

func TestLookupDiagnosticRanksByAnchorOverlap(t *testing.T) {
	s := openTestStore(t)
	ctx := t.Context()

	withOverlap := testCard("pat_diag_x")
	withOverlap.Signature.DiagCode = "TS2345"
	mustUpsert(t, s, withOverlap, []model.Anchor{
		{Role: model.AnchorRaise, Path: "src/a.ts", Symbol: "f"},
	}, model.SearchDocument{Text: "diag x"})

	partial := testCard("pat_diag_y")
	partial.Signature.DiagCode = "TS2345"
	mustUpsert(t, s, partial, []model.Anchor{
		{Role: model.AnchorRaise, Path: "src/b.ts", Symbol: "g"},
	}, model.SearchDocument{Text: "diag y"})

	other := testCard("pat_diag_z")
	other.Signature.DiagCode = "TS9999"
	mustUpsert(t, s, other, []model.Anchor{{Role: model.AnchorRaise, Path: "src/a.ts"}}, model.SearchDocument{Text: "diag z"})

	got, err := s.LookupDiagnostic(ctx, "TS2345", []string{"src/a.ts"}, []string{"f"}, 5)
	if err != nil {
		t.Fatalf("LookupDiagnostic: %v", err)
	}
	if !reflect.DeepEqual(idsOf(got), []string{"pat_diag_x", "pat_diag_y"}) {
		t.Fatalf("LookupDiagnostic order = %v, want [pat_diag_x pat_diag_y]", idsOf(got))
	}
	if got[0].Score != 3 || !reflect.DeepEqual(got[0].MatchedTokens, []string{"f", "src/a.ts"}) {
		t.Fatalf("overlapping card score/matches = %v %v, want 3 and [f src/a.ts]", got[0].Score, got[0].MatchedTokens)
	}
	if got[1].Score != 1 || got[1].Basis != basisDiagnostic {
		t.Fatalf("non-overlapping card = %+v, want score 1 with basis diagnostic", got[1])
	}

	empty, err := s.LookupDiagnostic(ctx, "", []string{"src/a.ts"}, nil, 5)
	if err != nil || empty != nil {
		t.Fatalf("empty diagnostic code returned %v, err %v", idsOf(empty), err)
	}
}

func TestLookupLexicalRanksWithStatsAndOrFallback(t *testing.T) {
	s := openTestStore(t)
	ctx := t.Context()
	seedDoc(t, s, "pat_a", model.SearchDocument{Text: "alpha beta gamma"})
	seedDoc(t, s, "pat_b", model.SearchDocument{Text: "alpha beta"})
	seedDoc(t, s, "pat_c", model.SearchDocument{Text: "gamma delta"})
	seedDoc(t, s, "pat_d", model.SearchDocument{Text: "delta"})

	got, stats, err := s.LookupLexical(ctx, []string{"alpha", "gamma"}, 5, 0.25, model.LexicalAndThenOr)
	if err != nil {
		t.Fatalf("LookupLexical: %v", err)
	}
	if stats.TotalDocs != 4 {
		t.Fatalf("TotalDocs = %d, want 4", stats.TotalDocs)
	}
	// alpha and gamma each occur in two of four documents, and the AND query matches one card.
	if !stats.UsedOrFallback {
		t.Fatalf("UsedOrFallback = false, want true (AND matched one card)")
	}
	if !reflect.DeepEqual(slices.Sorted(slices.Values(stats.SurvivingTokens)), []string{"alpha", "gamma"}) || len(stats.PrunedTokens) != 0 {
		t.Fatalf("surviving %v pruned %v, want alpha and gamma kept", stats.SurvivingTokens, stats.PrunedTokens)
	}
	wantMass := 2 * inverseDocFreq(2, 4)
	if !approxEqual(stats.TotalIDFMass, wantMass) {
		t.Fatalf("TotalIDFMass = %v, want %v", stats.TotalIDFMass, wantMass)
	}
	if !approxEqual(stats.MatchedIDFMass, wantMass) {
		t.Fatalf("MatchedIDFMass = %v, want the top card's full mass %v", stats.MatchedIDFMass, wantMass)
	}
	if !containsID(idsOf(got), "pat_a") || !containsID(idsOf(got), "pat_b") || !containsID(idsOf(got), "pat_c") {
		t.Fatalf("OR fallback results = %v, want pat_a, pat_b, pat_c", idsOf(got))
	}
	if got[0].Card.ID != "pat_a" || !reflect.DeepEqual(got[0].MatchedTokens, []string{"alpha", "gamma"}) {
		t.Fatalf("top result = %s matched %v, want pat_a matching both terms", got[0].Card.ID, got[0].MatchedTokens)
	}
	if got[0].Basis != basisLexicalOr || got[0].Score <= 0 {
		t.Fatalf("top result basis/score = %q %v", got[0].Basis, got[0].Score)
	}
}

func TestLookupLexicalAndBeforeOr(t *testing.T) {
	s := openTestStore(t)
	ctx := t.Context()
	seedDoc(t, s, "pat_d1", model.SearchDocument{Text: "alpha beta gamma"})
	seedDoc(t, s, "pat_d2", model.SearchDocument{Text: "alpha beta"})
	seedDoc(t, s, "pat_d3", model.SearchDocument{Text: "alpha beta"})
	seedDoc(t, s, "pat_d4", model.SearchDocument{Text: "alpha delta"})
	seedDoc(t, s, "pat_d5", model.SearchDocument{Text: "gamma delta"})

	// alpha and beta both match three or more cards with AND, so the OR form must not run.
	and, stats, err := s.LookupLexical(ctx, []string{"alpha", "beta"}, 5, 0.25, model.LexicalAndThenOr)
	if err != nil {
		t.Fatalf("LookupLexical and: %v", err)
	}
	if stats.UsedOrFallback || len(and) != 3 {
		t.Fatalf("AND-only query: fallback=%v results=%v, want no fallback and three cards", stats.UsedOrFallback, idsOf(and))
	}
	if and[0].Basis != basisLexical {
		t.Fatalf("AND basis = %q, want %q", and[0].Basis, basisLexical)
	}

	// With three terms, alpha (4 of 5 documents) is pruned. beta and gamma are kept. AND matches only
	// pat_d1, so the lookup falls back to OR and finds pat_d2, pat_d3, and pat_d5 too.
	or, stats, err := s.LookupLexical(ctx, []string{"alpha", "beta", "gamma"}, 5, 0.25, model.LexicalAndThenOr)
	if err != nil {
		t.Fatalf("LookupLexical or: %v", err)
	}
	if !stats.UsedOrFallback {
		t.Fatalf("UsedOrFallback = false, want true")
	}
	if !reflect.DeepEqual(stats.PrunedTokens, []string{"alpha"}) || !reflect.DeepEqual(stats.SurvivingTokens, []string{"beta", "gamma"}) {
		t.Fatalf("surviving %v pruned %v, want [beta gamma] and [alpha]", stats.SurvivingTokens, stats.PrunedTokens)
	}
	// Ranking is not asserted: FTS5's bm25() clamps the IDF of terms present in more than half the
	// documents, so length normalization decides the order among these cards.
	if len(or) != 4 || !slices.Equal(slices.Sorted(slices.Values(idsOf(or))), []string{"pat_d1", "pat_d2", "pat_d3", "pat_d5"}) {
		t.Fatalf("OR results = %v, want pat_d1, pat_d2, pat_d3, pat_d5", idsOf(or))
	}
	if or[0].Basis != basisLexicalOr {
		t.Fatalf("OR basis = %q, want %q", or[0].Basis, basisLexicalOr)
	}
}

func TestLookupLexicalDFPruningKeepsRareTokens(t *testing.T) {
	s := openTestStore(t)
	ctx := t.Context()
	// 40 cards. "panic" occurs in 30 of them. "zephyr" occurs in one card and "quark" in two.
	for i := range 40 {
		words := []string{fmt.Sprintf("filler%02d", i)}
		if i%4 != 0 {
			words = append(words, "panic")
		}
		switch i {
		case 0:
			words = append(words, "zephyr")
		case 1, 2:
			words = append(words, "quark")
		}
		seedDoc(t, s, fmt.Sprintf("pat_df_%02d", i), model.SearchDocument{Text: strings.Join(words, " ")})
	}

	got, stats, err := s.LookupLexical(ctx, []string{"panic", "zephyr", "quark"}, 10, 0.25, model.LexicalAndThenOr)
	if err != nil {
		t.Fatalf("LookupLexical: %v", err)
	}
	if !reflect.DeepEqual(stats.PrunedTokens, []string{"panic"}) {
		t.Fatalf("PrunedTokens = %v, want [panic]", stats.PrunedTokens)
	}
	if !reflect.DeepEqual(stats.SurvivingTokens, []string{"zephyr", "quark"}) {
		t.Fatalf("SurvivingTokens = %v, want [zephyr quark]", stats.SurvivingTokens)
	}
	// AND of zephyr and quark matches nothing, so the OR fallback runs over the three cards that
	// contain either rare token. The panic cards do not come back for the pruned term alone.
	if !stats.UsedOrFallback {
		t.Fatalf("UsedOrFallback = false, want true")
	}
	ids := idsOf(got)
	slices.Sort(ids)
	if !reflect.DeepEqual(ids, []string{"pat_df_00", "pat_df_01", "pat_df_02"}) {
		t.Fatalf("results = %v, want the three rare-token cards", ids)
	}

	// A query made only of a common token prunes everything, so it returns nothing.
	none, stats, err := s.LookupLexical(ctx, []string{"panic"}, 10, 0.25, model.LexicalAndThenOr)
	if err != nil {
		t.Fatalf("LookupLexical common: %v", err)
	}
	if len(none) != 0 || len(stats.SurvivingTokens) != 0 || !reflect.DeepEqual(stats.PrunedTokens, []string{"panic"}) {
		t.Fatalf("common-only query: results %v stats %+v, want nothing and panic pruned", idsOf(none), stats)
	}
}

func TestLookupLexicalSanitizesFTSSpecialCharacters(t *testing.T) {
	s := openTestStore(t)
	ctx := t.Context()
	seedDoc(t, s, "pat_special", model.SearchDocument{
		Signature: `NEAR NOT literal "quoted" a:b c-d`,
		Text:      "special operator escape",
	})
	seedDoc(t, s, "pat_plain", model.SearchDocument{Text: "unrelated words here"})
	// Filler documents keep the corpus large enough that the 0.25 DF ratio does not prune the
	// matching terms, which would test pruning rather than sanitization.
	for i := range 20 {
		seedDoc(t, s, fmt.Sprintf("pat_filler_%02d", i), model.SearchDocument{Text: fmt.Sprintf("filler text %02d", i)})
	}

	tokens := []string{`"NEAR"`, "NOT", "a:b", "c-d", `"quoted"`, "foo*", "OR)", "(x", `col:"x"`, "^start", `a"b`, "NEAR(", "x y", "*", ":", `""`}
	got, stats, err := s.LookupLexical(ctx, tokens, 5, 0.25, model.LexicalAndThenOr)
	if err != nil {
		t.Fatalf("LookupLexical with operator characters: %v", err)
	}
	if stats.TotalDocs != 22 {
		t.Fatalf("TotalDocs = %d, want 22", stats.TotalDocs)
	}
	if !containsID(idsOf(got), "pat_special") || containsID(idsOf(got), "pat_plain") {
		t.Fatalf("results = %v, want pat_special only", idsOf(got))
	}

	// Tokens made only of punctuation have no words, so they must produce no query and no error.
	punct, _, err := s.LookupLexical(ctx, []string{`"`, "*", ":", "()", `""`}, 5, 0.25, model.LexicalAndThenOr)
	if err != nil || len(punct) != 0 {
		t.Fatalf("punctuation-only tokens: results %v err %v", idsOf(punct), err)
	}

	_, _, err = s.LookupLexical(ctx, []string{"x"}, 5, 0, model.LexicalAndThenOr)
	requireCode(t, err, terr.CodeInvalidRequest)
}

func TestMatchExpressionQuotesEveryValue(t *testing.T) {
	got := matchExpression([]string{`a"b`, "NEAR", "x:y"}, " ")
	want := `"a""b" "NEAR" "x:y"`
	if got != want {
		t.Fatalf("matchExpression = %s, want %s", got, want)
	}
	if got := matchExpression([]string{"a", "b"}, " OR "); got != `"a" OR "b"` {
		t.Fatalf("OR expression = %s", got)
	}
}

func TestLookupTrigramMatchesSubstrings(t *testing.T) {
	s := openTestStore(t)
	ctx := t.Context()
	card := testCard("pat_tri")
	card.Signature.ErrorPattern = "lookup failure"
	card.Signature.Symbols = []string{"ObjectNotFoundError"}
	mustUpsert(t, s, card, testAnchors(), model.SearchDocument{
		Signature: "lookup failure",
		Symbols:   "ObjectNotFoundError",
		Text:      "unrelated",
	})

	got, err := s.LookupTrigram(ctx, "NotFound", 5)
	if err != nil {
		t.Fatalf("LookupTrigram: %v", err)
	}
	if len(got) != 1 || got[0].Card.ID != "pat_tri" || !reflect.DeepEqual(got[0].MatchedTokens, []string{"NotFound"}) {
		t.Fatalf("trigram results = %v, matches %v", idsOf(got), got)
	}
	short, err := s.LookupTrigram(ctx, "ab", 5)
	if err != nil || short != nil {
		t.Fatalf("query under three runes returned %v, err %v", idsOf(short), err)
	}
	// Quotes and operators are literal inside a trigram phrase, so this must not be a syntax error.
	odd, err := s.LookupTrigram(ctx, `x"yz:*`, 5)
	if err != nil || len(odd) != 0 {
		t.Fatalf("punctuated trigram query: results %v err %v", idsOf(odd), err)
	}
}

func TestQueryDocFreqCountsActiveDocuments(t *testing.T) {
	s := openTestStore(t)
	ctx := t.Context()
	seedDoc(t, s, "pat_df_a", model.SearchDocument{Text: "alpha beta"})
	seedDoc(t, s, "pat_df_b", model.SearchDocument{Text: "alpha"})
	seedDoc(t, s, "pat_df_c", model.SearchDocument{Text: "gamma"})

	df, total, err := s.QueryDocFreq(ctx, []string{"Alpha", "missing-term", "beta"})
	if err != nil {
		t.Fatalf("QueryDocFreq: %v", err)
	}
	if total != 3 {
		t.Fatalf("total = %d, want 3", total)
	}
	want := map[string]int{"alpha": 2, "missing": 0, "term": 0, "beta": 1}
	if !reflect.DeepEqual(df, want) {
		t.Fatalf("df = %v, want %v", df, want)
	}
}

func TestLookupLexicalAndOnlyNeverWidensToOr(t *testing.T) {
	s := openTestStore(t)
	ctx := t.Context()
	seedDoc(t, s, "pat_a", model.SearchDocument{Text: "alpha beta"})
	seedDoc(t, s, "pat_b", model.SearchDocument{Text: "gamma delta"})
	seedDoc(t, s, "pat_c", model.SearchDocument{Text: "epsilon zeta"})

	// Only OR could find a card here: no card holds both alpha and gamma.
	widened, stats, err := s.LookupLexical(ctx, []string{"alpha", "gamma"}, 5, 1.0, model.LexicalAndThenOr)
	if err != nil || len(widened) == 0 || !stats.UsedOrFallback || widened[0].Basis != basisLexicalOr {
		t.Fatalf("AND-then-OR = %v %+v err %v, want an OR hit", idsOf(widened), stats, err)
	}
	strict, stats, err := s.LookupLexical(ctx, []string{"alpha", "gamma"}, 5, 1.0, model.LexicalAndOnly)
	if err != nil {
		t.Fatalf("LookupLexical AND only: %v", err)
	}
	if len(strict) != 0 || stats.UsedOrFallback {
		t.Fatalf("AND-only = %v fallback %v, want nothing and no OR", idsOf(strict), stats.UsedOrFallback)
	}
	both, _, err := s.LookupLexical(ctx, []string{"alpha", "beta"}, 5, 1.0, model.LexicalAndOnly)
	if err != nil || len(both) != 1 || both[0].Card.ID != "pat_a" || both[0].Basis != basisLexical {
		t.Fatalf("AND-only with every term present = %v err %v, want pat_a with the AND basis", idsOf(both), err)
	}
}

func TestLookupLexicalStatsCountOnlySurvivingTerms(t *testing.T) {
	s := openTestStore(t)
	ctx := t.Context()
	// 40 cards. "panic" is in 30 of them and is pruned. "zephyr" is in one card and "quark" in two.
	for i := range 40 {
		words := []string{fmt.Sprintf("filler%02d", i)}
		if i%4 != 0 {
			words = append(words, "panic")
		}
		switch i {
		case 0:
			words = append(words, "zephyr", "quark", "panic")
		case 1:
			words = append(words, "quark")
		}
		seedDoc(t, s, fmt.Sprintf("pat_%02d", i), model.SearchDocument{Text: strings.Join(words, " ")})
	}

	got, stats, err := s.LookupLexical(ctx, []string{"panic", "zephyr", "quark", "neverseen"}, 10, 0.25, model.LexicalAndThenOr)
	if err != nil {
		t.Fatalf("LookupLexical: %v", err)
	}
	if !reflect.DeepEqual(stats.PrunedTokens, []string{"panic"}) {
		t.Fatalf("PrunedTokens = %v, want [panic]", stats.PrunedTokens)
	}
	wantMass := inverseDocFreq(1, 40) + inverseDocFreq(2, 40) + inverseDocFreq(0, 40)
	if !approxEqual(stats.TotalIDFMass, wantMass) {
		t.Fatalf("TotalIDFMass = %v, want %v: the pruned term must add no mass", stats.TotalIDFMass, wantMass)
	}
	if !reflect.DeepEqual(stats.NovelTokens, []string{"neverseen"}) || !approxEqual(stats.NovelIDFMass, inverseDocFreq(0, 40)) {
		t.Fatalf("novel tokens %v mass %v, want [neverseen] with its own mass", stats.NovelTokens, stats.NovelIDFMass)
	}
	if len(got) == 0 || got[0].Card.ID != "pat_00" {
		t.Fatalf("results = %v, want pat_00 first", idsOf(got))
	}
	if !reflect.DeepEqual(got[0].MatchedTokens, []string{"zephyr", "quark"}) {
		t.Fatalf("MatchedTokens = %v, want the surviving terms [zephyr quark] and not the pruned panic", got[0].MatchedTokens)
	}
	if want := inverseDocFreq(1, 40) + inverseDocFreq(2, 40); !approxEqual(stats.MatchedIDFMass, want) {
		t.Fatalf("MatchedIDFMass = %v, want %v: the pruned term must not count as matched", stats.MatchedIDFMass, want)
	}

	// A term that no card holds cannot match under AND, so the strict form does not even run the query.
	strict, stats, err := s.LookupLexical(ctx, []string{"zephyr", "neverseen"}, 10, 0.25, model.LexicalAndOnly)
	if err != nil || len(strict) != 0 || !reflect.DeepEqual(stats.NovelTokens, []string{"neverseen"}) {
		t.Fatalf("AND-only with an unseen term = %v %+v err %v, want nothing", idsOf(strict), stats, err)
	}
}
