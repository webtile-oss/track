package store

import (
	"bytes"
	"strings"
	"testing"

	"github.com/webtile-oss/track/internal/model"
	"github.com/webtile-oss/track/internal/terr"
)

// seedJSONLFixture stores three cards with different tiers, anchors, and supersession, and returns the store.
func seedJSONLFixture(t *testing.T) *SQLiteStore {
	t.Helper()
	s := openTestStore(t)
	ctx := t.Context()

	first := testCard("pat_j1")
	first.Provenance.PatchID = "patch-j1"
	first.Provenance.FixCommit = "fix1"
	first.Signature.DiagCode = "TS2345"
	first.DeadEnds = []string{"rolled back the lock change", "reverted the cache"}
	mustUpsert(t, s, first, []model.Anchor{
		{Role: model.AnchorRaise, Path: "cache/store.go", Symbol: "Store.Put"},
		{Role: model.AnchorTest, Path: "cache/store_test.go", Symbol: "TestPut", LineHash: "h1"},
	}, model.SearchDocument{Signature: "nil map", Symbols: "Store.Put", Files: "cache/store.go", Text: "zephyr fix"})

	second := testCard("pat_j2")
	second.Tier = model.TierDraft
	second.Source = model.SourceHookEpisode
	second.Provenance.PatchID = "patch-j2"
	mustUpsert(t, s, second, testAnchors(), model.SearchDocument{Text: "quark draft"})

	third := testCard("pat_j3")
	mustUpsert(t, s, third, testAnchors(), model.SearchDocument{Text: "old zephyr"})
	if err := s.SupersedeCard(ctx, "pat_j3", "pat_j1"); err != nil {
		t.Fatalf("SupersedeCard: %v", err)
	}
	if _, err := s.RecordOutcome(ctx, "pat_j2", model.OutcomeWorked, "run"); err != nil {
		t.Fatalf("RecordOutcome: %v", err)
	}
	return s
}

// exportBytes exports s and returns the JSONL bytes and the card count.
func exportBytes(t *testing.T, s *SQLiteStore) ([]byte, int) {
	t.Helper()
	var buf bytes.Buffer
	n, err := s.ExportJSONL(t.Context(), &buf)
	if err != nil {
		t.Fatalf("ExportJSONL: %v", err)
	}
	return buf.Bytes(), n
}

func TestJSONLRoundTripIsByteStableAndIdempotent(t *testing.T) {
	src := seedJSONLFixture(t)
	ctx := t.Context()
	exported, count := exportBytes(t, src)
	if count != 3 {
		t.Fatalf("exported %d cards, want 3 (superseded cards included)", count)
	}

	dst := openTestStore(t)
	stats, err := dst.ImportJSONL(ctx, bytes.NewReader(exported))
	if err != nil {
		t.Fatalf("ImportJSONL: %v", err)
	}
	if stats.Imported != 3 || stats.Deduplicated != 0 || stats.Skipped != 0 {
		t.Fatalf("first import stats = %+v, want 3 imported", stats)
	}
	reexported, _ := exportBytes(t, dst)
	if !bytes.Equal(exported, reexported) {
		t.Fatalf("export after import differs from the original export:\n%s\n---\n%s", exported, reexported)
	}

	again, err := dst.ImportJSONL(ctx, bytes.NewReader(exported))
	if err != nil {
		t.Fatalf("second ImportJSONL: %v", err)
	}
	if again.Imported != 0 || again.Deduplicated != 3 {
		t.Fatalf("re-import stats = %+v, want 3 deduplicated", again)
	}
	if unchanged, _ := exportBytes(t, dst); !bytes.Equal(exported, unchanged) {
		t.Fatalf("re-import changed the stored cards")
	}

	st, err := dst.Stats(ctx)
	if err != nil {
		t.Fatalf("Stats: %v", err)
	}
	if st.TotalCards != 2 {
		t.Fatalf("active cards after import = %d, want 2 (the superseded card is inactive)", st.TotalCards)
	}
	if err := dst.CheckIntegrity(ctx); err != nil {
		t.Fatalf("CheckIntegrity after import: %v", err)
	}
	exact, err := dst.LookupExact(ctx, "app-pat_j1", "", model.SignatureAlgoVersion, 3)
	if err != nil || len(exact) != 1 || exact[0].Card.ID != "pat_j1" {
		t.Fatalf("imported card not recallable: %v, err %v", idsOf(exact), err)
	}
	lexical, _, err := dst.LookupLexical(ctx, []string{"zephyr"}, 5, 0.25)
	if err != nil {
		t.Fatalf("LookupLexical: %v", err)
	}
	if containsID(idsOf(lexical), "pat_j3") {
		t.Fatalf("superseded card was indexed after import")
	}
}

func TestJSONLImportSkipsInvalidLinesAndDeduplicatesPatchIDs(t *testing.T) {
	src := seedJSONLFixture(t)
	exported, _ := exportBytes(t, src)

	dst := openTestStore(t)
	// Another active card already owns patch-j1 under a different ID.
	owner := testCard("pat_owner")
	owner.Provenance.PatchID = "patch-j1"
	mustUpsert(t, dst, owner, testAnchors(), model.SearchDocument{Text: "owner"})

	input := "not json at all\n\n{}\n" + string(exported)
	stats, err := dst.ImportJSONL(t.Context(), strings.NewReader(input))
	if err != nil {
		t.Fatalf("ImportJSONL: %v", err)
	}
	// Two lines are invalid. pat_j1 is a different ID, but its patch id is owned by pat_owner.
	if stats.Skipped != 2 || stats.Imported != 2 || stats.Deduplicated != 1 {
		t.Fatalf("stats = %+v, want skipped 2, imported 2, deduplicated 1", stats)
	}
	if _, _, _, err := dst.GetCard(t.Context(), "pat_j1"); err == nil {
		t.Fatalf("pat_j1 was stored although its patch id belongs to pat_owner")
	}
	if got := mustGet(t, dst, "pat_owner"); got.Provenance.WorkedCount != 0 {
		t.Fatalf("import changed the owning card's counters: %+v", got.Provenance)
	}
}

func TestJSONLImportFailsOnOversizedLine(t *testing.T) {
	dst := openTestStore(t)
	huge := `{"card":{"id":"pat_huge","payload":"` + strings.Repeat("x", maxJSONLLine) + `"}}`
	_, err := dst.ImportJSONL(t.Context(), strings.NewReader(huge))
	requireCode(t, err, terr.CodeInvalidRequest)
	if st, _ := dst.Stats(t.Context()); st.TotalCards != 0 {
		t.Fatalf("failed import stored %d cards, want none", st.TotalCards)
	}
}
