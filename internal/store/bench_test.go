package store

import (
	"fmt"
	"math/rand/v2"
	"path/filepath"
	"strings"
	"testing"

	"github.com/webtile-oss/track/internal/model"
)

// benchVocabulary is the number of background words the synthetic corpus draws from.
const benchVocabulary = 2000

// BenchmarkLookup10k builds a 10,000-card store and measures three lookups: an exact fingerprint hit, a
// lexical query for one rare token, and a lexical query for one common token that DF pruning removes.
// It also reports the database size in bytes with the contentless FTS5 indexes in place. The fixture is
// built once per benchmark invocation. Use -benchtime=1x to measure only one invocation.
func BenchmarkLookup10k(b *testing.B) {
	ctx := b.Context()
	s, err := Open(ctx, filepath.Join(b.TempDir(), "bench.db"), Options{})
	if err != nil {
		b.Fatalf("Open: %v", err)
	}
	b.Cleanup(func() {
		if err := s.Close(); err != nil {
			b.Errorf("Close: %v", err)
		}
	})

	b.StopTimer()
	rng := rand.New(rand.NewPCG(7, 11)) //nolint:gosec // seeded synthetic corpus for a repeatable benchmark, not a security use
	const cards = 10_000
	for i := range cards {
		card := testCard(fmt.Sprintf("pat_%06d", i))
		words := make([]string, 0, 12)
		for range 10 {
			words = append(words, fmt.Sprintf("word%04d", rng.IntN(benchVocabulary)))
		}
		words = append(words, fmt.Sprintf("rare%06d", i))
		if i%2 == 0 {
			words = append(words, "panic")
		}
		doc := model.SearchDocument{
			Signature: card.Signature.ErrorPattern,
			Symbols:   fmt.Sprintf("Pkg%04d.Func%02d", i%500, i%37),
			Files:     fmt.Sprintf("pkg/dir%03d/file%04d.go", i%300, i),
			Text:      strings.Join(words, " "),
		}
		anchors := []model.Anchor{{Role: model.AnchorRaise, Path: doc.Files, Symbol: doc.Symbols}}
		if _, _, err := s.UpsertCard(ctx, card, anchors, doc); err != nil {
			b.Fatalf("seed card %d: %v", i, err)
		}
	}
	st, err := s.Stats(ctx)
	if err != nil {
		b.Fatalf("Stats: %v", err)
	}
	dbBytes := float64(st.DBBytes)
	bytesPerCard := dbBytes / float64(st.TotalCards)

	// The size is reported on every sub-benchmark, because metrics set on a parent that has sub-benchmarks are not printed.
	b.Run("exact_fingerprint", func(b *testing.B) {
		b.ReportMetric(dbBytes, "db-bytes")
		b.ReportMetric(bytesPerCard, "db-bytes/card")
		for i := range b.N {
			id := (i * 7919) % cards
			got, err := s.LookupExact(ctx, fmt.Sprintf("app-pat_%06d", id), "", model.SignatureAlgoVersion, 3)
			if err != nil || len(got) != 1 {
				b.Fatalf("exact lookup %d: %d results, err %v", id, len(got), err)
			}
		}
	})
	b.Run("rare_token_lexical", func(b *testing.B) {
		b.ReportMetric(dbBytes, "db-bytes")
		for i := range b.N {
			id := (i * 104729) % cards
			got, _, err := s.LookupLexical(ctx, []string{fmt.Sprintf("rare%06d", id)}, 3, 0.25, model.LexicalAndThenOr)
			if err != nil || len(got) != 1 {
				b.Fatalf("rare lookup %d: %d results, err %v", id, len(got), err)
			}
		}
	})
	// Three terms are needed: the two rarest terms are always kept, so only the common one can be pruned.
	b.Run("common_token_lexical_pruned", func(b *testing.B) {
		b.ReportMetric(dbBytes, "db-bytes")
		for range b.N {
			got, stats, err := s.LookupLexical(ctx, []string{"panic", "word0042", "word0043"}, 3, 0.25, model.LexicalAndThenOr)
			if err != nil {
				b.Fatalf("common lookup: %v", err)
			}
			if len(stats.PrunedTokens) != 1 {
				b.Fatalf("panic was not pruned: stats %+v, results %d", stats, len(got))
			}
		}
	})
}
