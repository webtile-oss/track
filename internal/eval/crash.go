package eval

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/webtile-oss/track/internal/model"
	"github.com/webtile-oss/track/internal/store"
)

// killLoopNote states where the SIGKILL crash loop is measured. The CLI command does not run it.
const killLoopNote = "not run by the eval command: the SIGKILL loop runs under go test, " +
	"go test ./internal/eval -run TestCrashKillLoop -count=1"

// Crash is suite (e): whether committed cards survive a reopen and whether the derived indexes rebuild cleanly.
type Crash struct {
	Workload string `json:"workload"`
	Method   string `json:"method"`
	// Cards is the number of cards committed before the checks.
	Cards int `json:"cards_committed"`
	// CheckBeforeRebuild is the result of CheckIntegrity on the committed store: "ok" or the failure.
	CheckBeforeRebuild string `json:"integrity_check"`
	// Rebuild is the result of RebuildIndexes: "ok" or the failure.
	Rebuild string `json:"rebuild_indexes"`
	// CheckAfterRebuild is the result of CheckIntegrity after the rebuild.
	CheckAfterRebuild string `json:"integrity_after_rebuild"`
	// CardsAfterRebuild is the active card count after the rebuild.
	CardsAfterRebuild int `json:"cards_after_rebuild"`
	// LookupsReturningCard counts exact-fingerprint lookups that return their own card after the rebuild.
	LookupsReturningCard Ratio `json:"exact_lookups_returning_their_card"`
	// RebuiltOnReopen reports whether Open rebuilt the derived indexes when the store was reopened. A clean store reports false.
	RebuiltOnReopen bool `json:"rebuilt_on_reopen"`
	// CheckAfterReopen is the result of CheckIntegrity on the reopened store, or the reopen failure.
	CheckAfterReopen string `json:"integrity_after_reopen"`
	// CardsAfterReopen is the active card count after the reopen.
	CardsAfterReopen int `json:"cards_after_reopen"`
	// SIGKILLLoop says where the kill loop is measured.
	SIGKILLLoop string `json:"sigkill_loop"`
}

// runCrash commits cards to a fresh store under dir, checks it, rebuilds its derived indexes, and reopens it.
// A failed check or reopen is recorded as the measured result. Only a failure to run the measurement is an error.
func runCrash(ctx context.Context, dir string, cards int) (*Crash, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create crash directory: %w", err)
	}
	dbPath := filepath.Join(dir, "crash.db")
	c := &Crash{
		Workload: fmt.Sprintf("%d cards committed one transaction each, then integrity checks, a full derived-index rebuild, "+
			"and a reopen of the store", cards),
		Method: "store.CheckIntegrity runs PRAGMA quick_check and the FTS5 integrity-check on cards_fts and cards_tri, and " +
			"confirms the row counts. store.RebuildIndexes drops and recreates the derived tables from the cards table. After " +
			"the rebuild, every card is looked up by its exact fingerprint. The store is then closed and reopened with store.Open, " +
			"which runs the same checks, and RebuiltOnReopen reports whether Open had to rebuild.",
		Cards:       cards,
		SIGKILLLoop: killLoopNote,
	}

	st, err := store.Open(ctx, dbPath, store.Options{})
	if err != nil {
		return nil, fmt.Errorf("open crash store: %w", err)
	}
	for i := range cards {
		card, anchors, doc := crashCard(i)
		if _, _, err := st.UpsertCard(ctx, card, anchors, doc); err != nil {
			return nil, closeAfter(st, fmt.Errorf("commit card %d: %w", i, err))
		}
	}
	c.CheckBeforeRebuild = outcome(st.CheckIntegrity(ctx))
	c.Rebuild = outcome(st.RebuildIndexes(ctx))
	c.CheckAfterRebuild = outcome(st.CheckIntegrity(ctx))

	stats, err := st.Stats(ctx)
	if err != nil {
		return nil, closeAfter(st, fmt.Errorf("read store stats: %w", err))
	}
	c.CardsAfterRebuild = stats.TotalCards

	found := 0
	for i := range cards {
		card, _, _ := crashCard(i)
		got, err := st.LookupExact(ctx, card.Signature.FPApp, "", model.SignatureAlgoVersion, perfExactResultLimit)
		if err != nil {
			return nil, closeAfter(st, fmt.Errorf("exact lookup of card %d: %w", i, err))
		}
		if len(got) == 1 && got[0].Card.ID == card.ID {
			found++
		}
	}
	c.LookupsReturningCard = newRatio(found, cards)
	if err := st.Close(); err != nil {
		return nil, fmt.Errorf("close crash store: %w", err)
	}

	reopened, err := store.Open(ctx, dbPath, store.Options{})
	if err != nil {
		c.CheckAfterReopen = "reopen failed: " + err.Error()
		c.CardsAfterReopen = -1
		return c, nil //nolint:nilerr // a failed reopen is the measured result, recorded in CheckAfterReopen
	}
	c.RebuiltOnReopen = reopened.RebuiltOnOpen()
	c.CheckAfterReopen = outcome(reopened.CheckIntegrity(ctx))
	reopenStats, err := reopened.Stats(ctx)
	if err != nil {
		return nil, closeAfter(reopened, fmt.Errorf("read reopened store stats: %w", err))
	}
	c.CardsAfterReopen = reopenStats.TotalCards
	if err := reopened.Close(); err != nil {
		return nil, fmt.Errorf("close reopened store: %w", err)
	}
	return c, nil
}

// crashCard returns the i-th committed card of the crash suite, with its anchors and search document.
func crashCard(i int) (model.Card, []model.Anchor, model.SearchDocument) {
	card := model.Card{
		ID:     fmt.Sprintf("pat_crash_%05d", i),
		Tier:   model.TierVerified,
		Source: model.SourceAgentRecord,
		Title:  fmt.Sprintf("committed failure %05d", i),
		Signature: model.Signature{
			AlgoVersion:  model.SignatureAlgoVersion,
			FPApp:        digest("crash-app", fmt.Sprint(i)),
			FPAll:        digest("crash-all", fmt.Sprint(i)),
			ErrorPattern: "crash fixture failure",
		},
		Provenance: model.Provenance{Freshness: model.FreshnessFresh},
	}
	doc := model.SearchDocument{
		Signature: "crash fixture failure",
		Text:      fmt.Sprintf("committedtoken%05d shared fixture text", i),
	}
	return card, nil, doc
}

// outcome returns "ok" for a nil error and the failure text otherwise.
func outcome(err error) string {
	if err != nil {
		return "failed: " + err.Error()
	}
	return "ok"
}

// closeAfter closes st and joins any close failure to err.
func closeAfter(st *store.SQLiteStore, err error) error {
	if closeErr := st.Close(); closeErr != nil {
		return fmt.Errorf("%w; close: %w", err, closeErr)
	}
	return err
}
