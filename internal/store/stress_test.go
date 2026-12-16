package store

import (
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/webtile-oss/track/internal/model"
)

// TestConcurrentReadersWriterAndCheckpoints runs four readers, one writer, and a periodic WAL
// checkpoint against one store. Every operation must succeed.
func TestConcurrentReadersWriterAndCheckpoints(t *testing.T) {
	s := openTestStore(t)
	ctx := t.Context()
	const seeded = 60
	for i := range seeded {
		seedDoc(t, s, fmt.Sprintf("pat_seed_%03d", i), model.SearchDocument{
			Text: fmt.Sprintf("alpha common word%03d", i),
		})
	}

	const readers = 4
	const readOps = 150
	const writeOps = 150

	var failures atomic.Int64
	report := func(op string, err error) {
		failures.Add(1)
		t.Errorf("%s: %v", op, err)
	}

	var wg sync.WaitGroup
	for r := range readers {
		wg.Go(func() {
			for i := range readOps {
				if _, _, err := s.LookupLexical(ctx, []string{"alpha", fmt.Sprintf("word%03d", (i+r)%seeded)}, 3, 0.25, model.LexicalAndThenOr); err != nil {
					report("lexical", err)
				}
				if _, err := s.LookupExact(ctx, fmt.Sprintf("app-pat_seed_%03d", i%seeded), "", model.SignatureAlgoVersion, 3); err != nil {
					report("exact", err)
				}
				if _, err := s.ListCards(ctx, model.CardFilter{Limit: 5}); err != nil {
					report("list", err)
				}
			}
		})
	}

	writerDone := make(chan struct{})
	wg.Go(func() {
		defer close(writerDone)
		for i := range writeOps {
			card := testCard(fmt.Sprintf("pat_live_%04d", i))
			if _, _, err := s.UpsertCard(ctx, card, testAnchors(), model.SearchDocument{Text: fmt.Sprintf("live zephyr %d", i)}); err != nil {
				report("upsert", err)
			}
			if i%5 == 0 {
				if _, err := s.RecordOutcome(ctx, "pat_seed_000", model.OutcomeWorked, "stress", ""); err != nil {
					report("outcome", err)
				}
			}
		}
	})

	wg.Go(func() {
		ticker := time.NewTicker(5 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-writerDone:
				return
			case <-ticker.C:
				if _, err := s.writer.ExecContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
					report("checkpoint", err)
				}
			}
		}
	})

	wg.Wait()
	if n := failures.Load(); n != 0 {
		t.Fatalf("%d operations failed under concurrency", n)
	}
	st, err := s.Stats(ctx)
	if err != nil {
		t.Fatalf("Stats: %v", err)
	}
	if st.TotalCards != seeded+writeOps {
		t.Fatalf("TotalCards = %d, want %d", st.TotalCards, seeded+writeOps)
	}
	if err := s.CheckIntegrity(ctx); err != nil {
		t.Fatalf("CheckIntegrity after stress: %v", err)
	}
}
