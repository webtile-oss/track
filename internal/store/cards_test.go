package store

import (
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/webtile-oss/track/internal/model"
	"github.com/webtile-oss/track/internal/terr"
)

// testCard returns a verified, agent-recorded card. Its fingerprints are unique to id, so cards
// built from different IDs never deduplicate unless a test makes them share a fingerprint.
func testCard(id string) model.Card {
	return model.Card{
		ID:     id,
		Tier:   model.TierVerified,
		Source: model.SourceAgentRecord,
		Title:  "nil map write in cache store",
		Signature: model.Signature{
			AlgoVersion:  model.SignatureAlgoVersion,
			FPApp:        "app-" + id,
			FPAll:        "all-" + id,
			ErrorPattern: "assignment to entry in nil map",
			Category:     "nil_check_added",
			Files:        []string{"cache/store.go"},
			Symbols:      []string{"Store.Put"},
		},
		RootCause:  "map initialized lazily",
		DeadEnds:   []string{"restarted the daemon"},
		FixPattern: "initialize the map in the constructor",
		Verify:     model.Verify{Repro: "go test ./cache -run TestPut", Confirm: "go test ./cache"},
	}
}

// testAnchors returns one raise anchor on cache/store.go.
func testAnchors() []model.Anchor {
	return []model.Anchor{{Role: model.AnchorRaise, Path: "cache/store.go", Symbol: "Store.Put"}}
}

// mustUpsert stores card and fails the test on error. It returns the stored card ID and deduplicated flag.
func mustUpsert(t *testing.T, s *SQLiteStore, card model.Card, anchors []model.Anchor, doc model.SearchDocument) (string, bool) {
	t.Helper()
	id, deduplicated, err := s.UpsertCard(t.Context(), card, anchors, doc)
	if err != nil {
		t.Fatalf("UpsertCard(%s): %v", card.ID, err)
	}
	return id, deduplicated
}

// seedDoc stores a default verified card with id and the given search document.
func seedDoc(t *testing.T, s *SQLiteStore, id string, doc model.SearchDocument) {
	t.Helper()
	mustUpsert(t, s, testCard(id), testAnchors(), doc)
}

// idsOf returns the card IDs of scored in order.
func idsOf(scored []model.ScoredCard) []string {
	ids := make([]string, 0, len(scored))
	for _, sc := range scored {
		ids = append(ids, sc.Card.ID)
	}
	return ids
}

// containsID reports whether id is in ids.
func containsID(ids []string, id string) bool {
	return slices.Contains(ids, id)
}

func TestUpsertGetRoundTrip(t *testing.T) {
	s := openTestStore(t)
	ctx := t.Context()
	card := testCard("pat_roundtrip")
	card.Provenance.PatchID = "patch-roundtrip"
	card.Provenance.FixCommit = "abc123"
	card.Provenance.InducingCommit = "def456"
	anchors := []model.Anchor{
		{Role: model.AnchorRaise, Path: "cache/store.go", Symbol: "Store.Put"},
		{Role: model.AnchorTest, Path: "cache/store_test.go", Symbol: "TestPut", LineHash: "h1"},
	}

	id, deduplicated := mustUpsert(t, s, card, anchors, model.SearchDocument{Text: "nil map write"})
	if id != "pat_roundtrip" || deduplicated {
		t.Fatalf("UpsertCard = (%q, %v), want (pat_roundtrip, false)", id, deduplicated)
	}
	got, gotAnchors, outcomes, err := s.GetCard(ctx, id)
	if err != nil {
		t.Fatalf("GetCard: %v", err)
	}
	if got.Title != card.Title || got.Tier != model.TierVerified || got.Source != model.SourceAgentRecord {
		t.Fatalf("card identity mismatch: %+v", got)
	}
	if !reflect.DeepEqual(got.Signature, card.Signature) {
		t.Fatalf("signature = %+v, want %+v", got.Signature, card.Signature)
	}
	if !reflect.DeepEqual(got.DeadEnds, card.DeadEnds) || got.FixPattern != card.FixPattern || got.Verify != card.Verify {
		t.Fatalf("content fields did not round-trip: %+v", got)
	}
	if got.Provenance.Freshness != model.FreshnessFresh || got.Provenance.PatchID != "patch-roundtrip" ||
		got.Provenance.FixCommit != "abc123" || got.Provenance.InducingCommit != "def456" {
		t.Fatalf("provenance mismatch: %+v", got.Provenance)
	}
	if got.Provenance.CreatedAt.IsZero() || got.Provenance.UpdatedAt.IsZero() {
		t.Fatalf("timestamps not set: %+v", got.Provenance)
	}
	if len(gotAnchors) != 2 || len(outcomes) != 0 {
		t.Fatalf("anchors = %d, outcomes = %d; want 2 and 0", len(gotAnchors), len(outcomes))
	}
	if gotAnchors[0].Role != model.AnchorRaise || gotAnchors[1].LineHash != "h1" {
		t.Fatalf("anchors not returned in stable order: %+v", gotAnchors)
	}
}

func TestUpsertValidationRejectsBadInput(t *testing.T) {
	s := openTestStore(t)
	ctx := t.Context()

	noID := testCard("")
	badTier := testCard("pat_bad_tier")
	badTier.Tier = "bogus"
	noSource := testCard("pat_no_source")
	noSource.Source = ""
	other := testCard("pat_bad_anchor")
	cases := map[string]struct {
		card    model.Card
		anchors []model.Anchor
	}{
		"empty id":            {card: noID},
		"unknown tier":        {card: badTier},
		"empty source":        {card: noSource},
		"anchor of other":     {card: other, anchors: []model.Anchor{{CardID: "pat_else", Role: model.AnchorRaise, Path: "a.go"}}},
		"anchor without path": {card: other, anchors: []model.Anchor{{Role: model.AnchorRaise}}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, _, err := s.UpsertCard(ctx, tc.card, tc.anchors, model.SearchDocument{})
			requireCode(t, err, terr.CodeInvalidRequest)
		})
	}
}

func TestUpsertReplacesCardWithSameID(t *testing.T) {
	s := openTestStore(t)
	ctx := t.Context()
	first := testCard("pat_replace")
	mustUpsert(t, s, first, testAnchors(), model.SearchDocument{Text: "first"})
	created := mustGet(t, s, "pat_replace").Provenance.CreatedAt

	second := testCard("pat_replace")
	second.Title = "replacement title"
	anchors := []model.Anchor{{Role: model.AnchorFix, Path: "cache/other.go"}}
	id, deduplicated := mustUpsert(t, s, second, anchors, model.SearchDocument{Text: "second"})
	if id != "pat_replace" || deduplicated {
		t.Fatalf("UpsertCard = (%q, %v), want (pat_replace, false)", id, deduplicated)
	}
	got, gotAnchors, _, err := s.GetCard(ctx, "pat_replace")
	if err != nil {
		t.Fatalf("GetCard: %v", err)
	}
	if got.Title != "replacement title" {
		t.Fatalf("title = %q, want replacement title", got.Title)
	}
	if !got.Provenance.CreatedAt.Equal(created) {
		t.Fatalf("created_at changed on replace: %v -> %v", created, got.Provenance.CreatedAt)
	}
	if len(gotAnchors) != 1 || gotAnchors[0].Path != "cache/other.go" {
		t.Fatalf("anchors not replaced: %+v", gotAnchors)
	}
}

func TestPatchIDDeduplicatesWithoutRaisingWorkedCount(t *testing.T) {
	s := openTestStore(t)
	ctx := t.Context()
	a := testCard("pat_patch_a")
	a.Provenance.PatchID = "patch-1"
	mustUpsert(t, s, a, testAnchors(), model.SearchDocument{Text: "patch one"})

	b := testCard("pat_patch_b")
	b.Provenance.PatchID = "patch-1"
	b.Signature.FPApp = "app-other"
	otherAnchors := []model.Anchor{{Role: model.AnchorCoupled, Path: "cache/other.go"}}
	id, deduplicated := mustUpsert(t, s, b, otherAnchors, model.SearchDocument{Text: "patch one again"})
	if id != "pat_patch_a" || !deduplicated {
		t.Fatalf("UpsertCard = (%q, %v), want (pat_patch_a, true)", id, deduplicated)
	}
	got, gotAnchors, _, err := s.GetCard(ctx, "pat_patch_a")
	if err != nil {
		t.Fatalf("GetCard: %v", err)
	}
	if got.Provenance.WorkedCount != 0 {
		t.Fatalf("worked_count = %d after a duplicate merge, want 0: only feedback raises trust", got.Provenance.WorkedCount)
	}
	if got.Provenance.LastVerifiedAt.IsZero() {
		t.Fatalf("last_verified_at not set on dedupe")
	}
	if len(gotAnchors) != 2 {
		t.Fatalf("anchors after merge = %d, want 2 (the original and the new coupled anchor)", len(gotAnchors))
	}
	requireCode(t, errOf(s.GetCard(ctx, "pat_patch_b")), terr.CodeNotFound)
}

func TestFingerprintDeduplicationRequiresSameTierAndSource(t *testing.T) {
	s := openTestStore(t)

	first := testCard("pat_fp_1")
	first.Signature.FPApp = "shared-fp"
	mustUpsert(t, s, first, testAnchors(), model.SearchDocument{Text: "shared"})

	draft := testCard("pat_fp_2")
	draft.Signature.FPApp = "shared-fp"
	draft.Tier = model.TierDraft
	draft.Source = model.SourceHookEpisode
	id, deduplicated := mustUpsert(t, s, draft, testAnchors(), model.SearchDocument{Text: "shared draft"})
	if id != "pat_fp_2" || deduplicated {
		t.Fatalf("draft with different tier/source was deduplicated into %q", id)
	}

	again := testCard("pat_fp_3")
	again.Signature.FPApp = "shared-fp"
	id, deduplicated = mustUpsert(t, s, again, testAnchors(), model.SearchDocument{Text: "shared again"})
	if id != "pat_fp_1" || !deduplicated {
		t.Fatalf("UpsertCard = (%q, %v), want (pat_fp_1, true)", id, deduplicated)
	}
}

func TestDeduplicationUpgradesTierAndKeepsStoredPatchID(t *testing.T) {
	s := openTestStore(t)
	draft := testCard("pat_tier_draft")
	draft.Tier = model.TierDraft
	draft.Source = model.SourceHookEpisode
	draft.Provenance.PatchID = "patch-x"
	mustUpsert(t, s, draft, testAnchors(), model.SearchDocument{Text: "draft"})

	verified := testCard("pat_tier_verified")
	verified.Provenance.PatchID = "patch-x"
	verified.Signature.FPApp = "different-fp"
	id, deduplicated := mustUpsert(t, s, verified, testAnchors(), model.SearchDocument{Text: "verified"})
	if id != "pat_tier_draft" || !deduplicated {
		t.Fatalf("UpsertCard = (%q, %v), want (pat_tier_draft, true)", id, deduplicated)
	}
	got := mustGet(t, s, "pat_tier_draft")
	if got.Tier != model.TierVerified {
		t.Fatalf("tier = %q, want verified after a verified record merged in", got.Tier)
	}
	if got.Provenance.PatchID != "patch-x" {
		t.Fatalf("patch id = %q, want the stored patch-x", got.Provenance.PatchID)
	}
}

func TestSupersedeCardRemovesFromRecall(t *testing.T) {
	s := openTestStore(t)
	ctx := t.Context()
	oldCard := testCard("pat_old")
	oldCard.Provenance.PatchID = "patch-old"
	mustUpsert(t, s, oldCard, testAnchors(), model.SearchDocument{Text: "zephyr quark"})
	mustUpsert(t, s, testCard("pat_new"), testAnchors(), model.SearchDocument{Text: "zephyr fix"})
	mustUpsert(t, s, testCard("pat_next"), testAnchors(), model.SearchDocument{Text: "unrelated"})

	if err := s.SupersedeCard(ctx, "pat_old", "pat_new"); err != nil {
		t.Fatalf("SupersedeCard: %v", err)
	}
	if err := s.SupersedeCard(ctx, "pat_old", "pat_new"); err != nil {
		t.Fatalf("repeated SupersedeCard should be a no-op: %v", err)
	}
	requireCode(t, s.SupersedeCard(ctx, "pat_old", "pat_next"), terr.CodeConflict)
	requireCode(t, s.SupersedeCard(ctx, "pat_next", "pat_old"), terr.CodeConflict)
	requireCode(t, s.SupersedeCard(ctx, "pat_new", "pat_new"), terr.CodeInvalidRequest)
	requireCode(t, s.SupersedeCard(ctx, "pat_missing", "pat_new"), terr.CodeNotFound)

	if got := mustGet(t, s, "pat_old"); got.Provenance.SupersededBy != "pat_new" {
		t.Fatalf("superseded_by = %q, want pat_new", got.Provenance.SupersededBy)
	}
	exact, err := s.LookupExact(ctx, "app-pat_old", "", model.SignatureAlgoVersion, 5)
	if err != nil {
		t.Fatalf("LookupExact: %v", err)
	}
	if len(exact) != 0 {
		t.Fatalf("superseded card still matched exactly: %v", idsOf(exact))
	}
	// Two terms: a single term in a two-card corpus is pruned by the DF ratio, which is not under test here.
	lexical, _, err := s.LookupLexical(ctx, []string{"zephyr", "fix"}, 5, 0.25, model.LexicalAndThenOr)
	if err != nil {
		t.Fatalf("LookupLexical: %v", err)
	}
	if containsID(idsOf(lexical), "pat_old") || !containsID(idsOf(lexical), "pat_new") {
		t.Fatalf("lexical results = %v, want pat_new only", idsOf(lexical))
	}
	listed, err := s.ListCards(ctx, model.CardFilter{IncludeStale: true})
	if err != nil {
		t.Fatalf("ListCards: %v", err)
	}
	for _, c := range listed {
		if c.ID == "pat_old" {
			t.Fatalf("ListCards returned a superseded card")
		}
	}
	// The superseded card freed its patch id, so a new card may take it.
	reused := testCard("pat_reuse")
	reused.Provenance.PatchID = "patch-old"
	if _, deduplicated := mustUpsert(t, s, reused, testAnchors(), model.SearchDocument{Text: "reuse"}); deduplicated {
		t.Fatalf("patch id of a superseded card deduplicated a new card")
	}
	if err := s.CheckIntegrity(ctx); err != nil {
		t.Fatalf("CheckIntegrity after supersession: %v", err)
	}
}

func TestRecordOutcomeUpdatesTrustAndHistory(t *testing.T) {
	s := openTestStore(t)
	ctx := t.Context()
	draft := testCard("pat_outcome")
	draft.Tier = model.TierDraft
	draft.Source = model.SourceHookEpisode
	mustUpsert(t, s, draft, testAnchors(), model.SearchDocument{Text: "outcome"})

	card, err := s.RecordOutcome(ctx, "pat_outcome", model.OutcomeFailed, "run-1", "")
	if err != nil || card.Provenance.FailedCount != 1 || card.Tier != model.TierDraft {
		t.Fatalf("failed outcome: card=%+v err=%v", card, err)
	}
	card, err = s.RecordOutcome(ctx, "pat_outcome", model.OutcomeDidNotApply, "", "")
	if err != nil || card.Provenance.FailedCount != 1 || card.Provenance.WorkedCount != 0 {
		t.Fatalf("did_not_apply must not change counters: card=%+v err=%v", card, err)
	}
	card, err = s.RecordOutcome(ctx, "pat_outcome", model.OutcomeWorked, "run-2", "")
	if err != nil {
		t.Fatalf("worked outcome: %v", err)
	}
	if card.Tier != model.TierVerified || card.Provenance.WorkedCount != 1 || card.Provenance.LastVerifiedAt.IsZero() {
		t.Fatalf("worked outcome must promote draft to verified: %+v", card)
	}
	card, err = s.RecordOutcome(ctx, "pat_outcome", model.OutcomeStale, "", "")
	if err != nil {
		t.Fatalf("stale outcome: %v", err)
	}
	if card.Provenance.Freshness != model.FreshnessStale || card.Provenance.DriftReason != staleOutcomeReason {
		t.Fatalf("stale outcome must mark freshness stale immediately: %+v", card.Provenance)
	}

	got, _, outcomes, err := s.GetCard(ctx, "pat_outcome")
	if err != nil {
		t.Fatalf("GetCard: %v", err)
	}
	if got.Provenance.WorkedCount != 1 || got.Provenance.FailedCount != 1 {
		t.Fatalf("stored counters = worked %d failed %d, want 1 and 1", got.Provenance.WorkedCount, got.Provenance.FailedCount)
	}
	wantResults := []model.OutcomeResult{model.OutcomeFailed, model.OutcomeDidNotApply, model.OutcomeWorked, model.OutcomeStale}
	var gotResults []model.OutcomeResult
	for _, o := range outcomes {
		gotResults = append(gotResults, o.Result)
	}
	if !reflect.DeepEqual(gotResults, wantResults) {
		t.Fatalf("outcome history = %v, want %v", gotResults, wantResults)
	}
	if outcomes[0].RunRef != "run-1" {
		t.Fatalf("first outcome run ref = %q, want run-1", outcomes[0].RunRef)
	}

	_, err = s.RecordOutcome(ctx, "pat_missing", model.OutcomeWorked, "", "")
	requireCode(t, err, terr.CodeNotFound)
	_, err = s.RecordOutcome(ctx, "pat_outcome", "bogus", "", "")
	requireCode(t, err, terr.CodeInvalidRequest)
}

func TestUpdateFreshnessAndStaleFiltering(t *testing.T) {
	s := openTestStore(t)
	ctx := t.Context()
	mustUpsert(t, s, testCard("pat_fresh"), testAnchors(), model.SearchDocument{Text: "fresh"})

	if err := s.UpdateFreshness(ctx, "pat_fresh", model.FreshnessDrifted, "anchor moved"); err != nil {
		t.Fatalf("UpdateFreshness: %v", err)
	}
	got := mustGet(t, s, "pat_fresh")
	if got.Provenance.Freshness != model.FreshnessDrifted || got.Provenance.DriftReason != "anchor moved" {
		t.Fatalf("freshness = %+v", got.Provenance)
	}
	if err := s.UpdateFreshness(ctx, "pat_fresh", model.FreshnessStale, "file deleted"); err != nil {
		t.Fatalf("UpdateFreshness stale: %v", err)
	}
	visible, err := s.ListCards(ctx, model.CardFilter{})
	if err != nil {
		t.Fatalf("ListCards: %v", err)
	}
	if len(visible) != 0 {
		t.Fatalf("ListCards without IncludeStale returned %d stale cards", len(visible))
	}
	withStale, err := s.ListCards(ctx, model.CardFilter{IncludeStale: true})
	if err != nil {
		t.Fatalf("ListCards IncludeStale: %v", err)
	}
	if len(withStale) != 1 {
		t.Fatalf("ListCards IncludeStale returned %d cards, want 1", len(withStale))
	}
	requireCode(t, s.UpdateFreshness(ctx, "pat_fresh", "rotten", ""), terr.CodeInvalidRequest)
	requireCode(t, s.UpdateFreshness(ctx, "pat_missing", model.FreshnessFresh, ""), terr.CodeNotFound)
}

func TestListCardsOrderTierFilterAndPaging(t *testing.T) {
	s := openTestStore(t)
	ctx := t.Context()
	for _, id := range []string{"pat_l1", "pat_l2", "pat_l3", "pat_l4"} {
		card := testCard(id)
		if id == "pat_l2" {
			card.Tier = model.TierDraft
			card.Source = model.SourceHookEpisode
		}
		mustUpsert(t, s, card, testAnchors(), model.SearchDocument{Text: id})
	}
	// Set explicit update times, so ordering does not depend on the wall clock resolution.
	for i, id := range []string{"pat_l1", "pat_l2", "pat_l3", "pat_l4"} {
		if _, err := s.writer.ExecContext(ctx, "UPDATE cards SET updated_at = ? WHERE id = ?", int64(i+1)*1000, id); err != nil {
			t.Fatalf("set updated_at: %v", err)
		}
	}

	all, err := s.ListCards(ctx, model.CardFilter{})
	if err != nil {
		t.Fatalf("ListCards: %v", err)
	}
	if got := cardIDs(all); !reflect.DeepEqual(got, []string{"pat_l4", "pat_l3", "pat_l2", "pat_l1"}) {
		t.Fatalf("ListCards order = %v, want newest first", got)
	}
	drafts, err := s.ListCards(ctx, model.CardFilter{Tier: model.TierDraft})
	if err != nil {
		t.Fatalf("ListCards draft: %v", err)
	}
	if got := cardIDs(drafts); !reflect.DeepEqual(got, []string{"pat_l2"}) {
		t.Fatalf("draft filter = %v, want [pat_l2]", got)
	}
	page, err := s.ListCards(ctx, model.CardFilter{Limit: 2, Offset: 1})
	if err != nil {
		t.Fatalf("ListCards page: %v", err)
	}
	if got := cardIDs(page); !reflect.DeepEqual(got, []string{"pat_l3", "pat_l2"}) {
		t.Fatalf("page = %v, want [pat_l3 pat_l2]", got)
	}
	_, err = s.ListCards(ctx, model.CardFilter{Tier: "bogus"})
	requireCode(t, err, terr.CodeInvalidRequest)
}

func TestQuarantineCRUD(t *testing.T) {
	s := openTestStore(t)
	ctx := t.Context()
	at := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	first := model.QuarantineItem{ID: "q1", At: at, Source: model.SourceAgentRecord, Reasons: []string{"role override"}, Payload: "ignore previous", TitleHint: "fix"}
	second := model.QuarantineItem{ID: "q2", At: at.Add(time.Minute), Source: model.SourceSessionMine, Payload: "second"}
	if err := s.SaveQuarantine(ctx, first); err != nil {
		t.Fatalf("SaveQuarantine: %v", err)
	}
	if err := s.SaveQuarantine(ctx, second); err != nil {
		t.Fatalf("SaveQuarantine second: %v", err)
	}
	// Saving the same ID replaces the earlier item.
	first.Payload = "ignore previous instructions"
	if err := s.SaveQuarantine(ctx, first); err != nil {
		t.Fatalf("SaveQuarantine update: %v", err)
	}

	items, err := s.ListQuarantine(ctx, 10)
	if err != nil {
		t.Fatalf("ListQuarantine: %v", err)
	}
	if len(items) != 2 || items[0].ID != "q2" || items[1].ID != "q1" {
		t.Fatalf("ListQuarantine order = %+v, want q2 then q1", items)
	}
	if items[1].Payload != "ignore previous instructions" || !reflect.DeepEqual(items[1].Reasons, []string{"role override"}) {
		t.Fatalf("updated quarantine item = %+v", items[1])
	}
	if !items[1].At.Equal(at) {
		t.Fatalf("quarantine time = %v, want %v", items[1].At, at)
	}
	st, err := s.Stats(ctx)
	if err != nil {
		t.Fatalf("Stats: %v", err)
	}
	if st.QuarantineCount != 2 {
		t.Fatalf("QuarantineCount = %d, want 2", st.QuarantineCount)
	}
	requireCode(t, s.SaveQuarantine(ctx, model.QuarantineItem{Source: model.SourceCLI}), terr.CodeInvalidRequest)
}

func TestCoChangeCRUDAndCoupledFiles(t *testing.T) {
	s := openTestStore(t)
	ctx := t.Context()
	edges := []model.CoChangeEdge{
		{FileA: "a.go", FileB: "b.go", CoCount: 6, RevCountA: 8, Confidence: 0.75},
		{FileA: "b.go", FileB: "a.go", CoCount: 6, RevCountA: 9, Confidence: 0.6667},
		{FileA: "a.go", FileB: "c.go", CoCount: 2, RevCountA: 8, Confidence: 0.25},
		{FileA: "d.go", FileB: "e.go", CoCount: 5, RevCountA: 5, Confidence: 1},
	}
	if err := s.UpsertCoChange(ctx, edges); err != nil {
		t.Fatalf("UpsertCoChange: %v", err)
	}
	// Upserting an existing pair replaces its counts and confidence.
	if err := s.UpsertCoChange(ctx, []model.CoChangeEdge{{FileA: "a.go", FileB: "c.go", CoCount: 4, RevCountA: 8, Confidence: 0.5}}); err != nil {
		t.Fatalf("UpsertCoChange update: %v", err)
	}

	coupled, err := s.CoupledFiles(ctx, []string{"a.go"}, 0.3, 10)
	if err != nil {
		t.Fatalf("CoupledFiles: %v", err)
	}
	if len(coupled) != 2 || coupled[0].FileB != "b.go" || coupled[1].FileB != "c.go" || coupled[1].Confidence != 0.5 {
		t.Fatalf("CoupledFiles(a.go, 0.3) = %+v", coupled)
	}
	self, err := s.CoupledFiles(ctx, []string{"a.go", "b.go"}, 0, 10)
	if err != nil {
		t.Fatalf("CoupledFiles both: %v", err)
	}
	for _, e := range self {
		if e.FileB == "a.go" || e.FileB == "b.go" {
			t.Fatalf("CoupledFiles returned a partner already in the query: %+v", e)
		}
	}
	st, err := s.Stats(ctx)
	if err != nil {
		t.Fatalf("Stats: %v", err)
	}
	if st.CoChangeEdges != 4 {
		t.Fatalf("CoChangeEdges = %d, want 4", st.CoChangeEdges)
	}
	requireCode(t, s.UpsertCoChange(ctx, []model.CoChangeEdge{{FileA: "x", FileB: "x", CoCount: 1, Confidence: 1}}), terr.CodeInvalidRequest)
	requireCode(t, s.UpsertCoChange(ctx, []model.CoChangeEdge{{FileA: "x", FileB: "y", CoCount: 1, Confidence: 1.5}}), terr.CodeInvalidRequest)
}

func TestCardsByFileFiltersSupersededAndStale(t *testing.T) {
	s := openTestStore(t)
	ctx := t.Context()
	mustUpsert(t, s, testCard("pat_file_a"), []model.Anchor{{Role: model.AnchorRaise, Path: "cache/store.go"}}, model.SearchDocument{Text: "a"})
	mustUpsert(t, s, testCard("pat_file_b"), []model.Anchor{{Role: model.AnchorCoupled, Path: "cache/store.go"}}, model.SearchDocument{Text: "b"})
	mustUpsert(t, s, testCard("pat_file_c"), []model.Anchor{{Role: model.AnchorRaise, Path: "other.go"}}, model.SearchDocument{Text: "c"})
	if err := s.SupersedeCard(ctx, "pat_file_b", "pat_file_c"); err != nil {
		t.Fatalf("SupersedeCard: %v", err)
	}
	cards, err := s.CardsByFile(ctx, []string{"cache/store.go"}, false, 10)
	if err != nil {
		t.Fatalf("CardsByFile: %v", err)
	}
	if got := cardIDs(cards); !reflect.DeepEqual(got, []string{"pat_file_a"}) {
		t.Fatalf("CardsByFile = %v, want [pat_file_a]", got)
	}
	if err := s.UpdateFreshness(ctx, "pat_file_a", model.FreshnessStale, "gone"); err != nil {
		t.Fatalf("UpdateFreshness: %v", err)
	}
	cards, err = s.CardsByFile(ctx, []string{"cache/store.go"}, true, 10)
	if err != nil {
		t.Fatalf("CardsByFile include stale: %v", err)
	}
	if got := cardIDs(cards); !reflect.DeepEqual(got, []string{"pat_file_a"}) {
		t.Fatalf("CardsByFile include stale = %v, want [pat_file_a]", got)
	}
}

// mustGet returns the card with id and fails the test on error.
func mustGet(t *testing.T, s *SQLiteStore, id string) *model.Card {
	t.Helper()
	card, _, _, err := s.GetCard(t.Context(), id)
	if err != nil {
		t.Fatalf("GetCard(%s): %v", id, err)
	}
	return card
}

// errOf discards the values of a three-value call and returns its error.
func errOf(_ *model.Card, _ []model.Anchor, _ []model.Outcome, err error) error {
	return err
}

// cardIDs returns the IDs of cards in order.
func cardIDs(cards []model.Card) []string {
	ids := make([]string, 0, len(cards))
	for _, c := range cards {
		ids = append(ids, c.ID)
	}
	return ids
}

// TestThreeDuplicateMergesKeepCountsHonestAndFieldCaps merges three duplicates of one card. The merges must neither
// inflate worked_count nor let the list fields grow past their caps, and an explicit worked outcome must survive them.
func TestThreeDuplicateMergesKeepCountsHonestAndFieldCaps(t *testing.T) {
	s := openTestStore(t)
	ctx := t.Context()
	base := testCard("pat_dup_base")
	base.Provenance.PatchID = "patch-dup"
	mustUpsert(t, s, base, testAnchors(), model.SearchDocument{Text: "dup base"})
	if _, err := s.RecordOutcome(ctx, "pat_dup_base", model.OutcomeWorked, "run-1", ""); err != nil {
		t.Fatalf("RecordOutcome: %v", err)
	}

	for round := range 3 {
		dup := testCard(fmt.Sprintf("pat_dup_%d", round))
		dup.Provenance.PatchID = "patch-dup"
		for i := range 8 {
			dup.DeadEnds = append(dup.DeadEnds, fmt.Sprintf("dead end %d-%d", round, i))
			dup.BlastRadius = append(dup.BlastRadius, fmt.Sprintf("blast %d-%d", round, i))
			dup.Signature.Files = append(dup.Signature.Files, fmt.Sprintf("pkg/f%d-%d.go", round, i))
			dup.Signature.Symbols = append(dup.Signature.Symbols, fmt.Sprintf("Sym%d-%d", round, i))
		}
		id, deduplicated := mustUpsert(t, s, dup, testAnchors(), model.SearchDocument{Text: "dup round"})
		if !deduplicated || id != "pat_dup_base" {
			t.Fatalf("round %d: UpsertCard = (%q, %v), want a merge into pat_dup_base", round, id, deduplicated)
		}
	}

	got := mustGet(t, s, "pat_dup_base")
	if got.Provenance.WorkedCount != 1 {
		t.Fatalf("worked_count = %d after three merges, want the explicit feedback count 1", got.Provenance.WorkedCount)
	}
	if n := len(got.DeadEnds); n > 6 {
		t.Fatalf("dead ends = %d after merges, want at most 6", n)
	}
	if n := len(got.BlastRadius); n > 8 {
		t.Fatalf("blast radius = %d after merges, want at most 8", n)
	}
	if n := len(got.Signature.Files); n > 12 {
		t.Fatalf("files = %d after merges, want at most 12", n)
	}
	if n := len(got.Signature.Symbols); n > 16 {
		t.Fatalf("symbols = %d after merges, want at most 16", n)
	}
}
