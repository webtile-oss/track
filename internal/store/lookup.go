// Package store implements tiered Pattern Card retrieval over the contentless FTS5 indexes and the
// authoritative cards table.
package store

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/webtile-oss/track/internal/config"
	"github.com/webtile-oss/track/internal/model"
	"github.com/webtile-oss/track/internal/terr"
)

// Result basis labels and scores. Exact fingerprint matches outrank diagnostic and lexical hits in
// the raw score returned to the engine, which fuses tiers later.
const (
	basisExactApp   = "exact_fp_app"
	basisExactAll   = "exact_fp_all"
	basisDiagnostic = "diagnostic"
	basisLexical    = "lexical_bm25"
	basisLexicalOr  = "lexical_bm25_or"
	basisTrigram    = "trigram"

	scoreExactApp = 1.0
	scoreExactAll = 0.9
)

// Retrieval bounds.
const (
	maxResultLimit          = 100
	maxDiagnosticCandidates = 200
	// lexicalOrFallbackRows is the AND-result size below which the lexical lookup also runs OR.
	lexicalOrFallbackRows = 3
)

// SQL for the read paths. Superseded cards are excluded in SQL, so only active cards are returned
// by the exact and diagnostic lookups and by CardsByFile.
const (
	exactAppSQL = `SELECT body FROM cards
		WHERE fp_app = ? AND algo_version = ? AND (superseded_by IS NULL OR superseded_by = '')
			AND (? = 1 OR freshness != 'stale')
		ORDER BY CASE tier WHEN 'verified' THEN 0 WHEN 'draft' THEN 1 ELSE 2 END, updated_at DESC, id
		LIMIT ?`
	exactAllSQL = `SELECT body FROM cards
		WHERE fp_all = ? AND algo_version = ? AND (superseded_by IS NULL OR superseded_by = '')
			AND (? = 1 OR freshness != 'stale')
		ORDER BY CASE tier WHEN 'verified' THEN 0 WHEN 'draft' THEN 1 ELSE 2 END, updated_at DESC, id
		LIMIT ?`
	diagnosticCandidatesSQL = `SELECT body FROM cards
		WHERE diag_code = ? AND (superseded_by IS NULL OR superseded_by = '')
			AND (? = 1 OR freshness != 'stale')
		ORDER BY updated_at DESC, id
		LIMIT ?`
	diagnosticAnchorsSQL = `SELECT card_id, path, symbol FROM anchors
		WHERE card_id IN (SELECT value FROM json_each(?))`
	cardsByFileSQL = `SELECT body FROM cards
		WHERE (superseded_by IS NULL OR superseded_by = '')
			AND (? = 1 OR freshness != 'stale')
			AND id IN (SELECT card_id FROM anchors WHERE path IN (SELECT value FROM json_each(?)))
		ORDER BY updated_at DESC, id
		LIMIT ?`
	// scarCardsByFileSQL keeps only the cards that carry a dead end or a blast radius, and does so before the limit, so
	// that routine cards on the same file cannot hide a card that records a scar.
	scarCardsByFileSQL = `SELECT body FROM cards
		WHERE (superseded_by IS NULL OR superseded_by = '')
			AND (? = 1 OR freshness != 'stale')
			AND (COALESCE(json_array_length(body, '$.card.dead_ends'), 0) > 0
				OR COALESCE(json_array_length(body, '$.card.blast_radius'), 0) > 0)
			AND id IN (SELECT card_id FROM anchors WHERE path IN (SELECT value FROM json_each(?)))
		ORDER BY updated_at DESC, id
		LIMIT ?`
	// The FTS subquery maps each match to its card, drops the cards that were reported stale, then ranks and limits, so
	// that stale cards never take a place from a live one. The relevance is negated so that larger scores are better.
	// bm25 weights follow the column order: signature, symbols, files, text for cards_fts and
	// signature, symbols for cards_tri. Signature matches count most.
	ftsLexicalSQL = `SELECT c.body, -f.relevance FROM (
		SELECT cards_fts.rowid AS fts_rowid, bm25(cards_fts, 8.0, 4.0, 2.0, 1.0) AS relevance
		FROM cards_fts
		JOIN card_fts_map AS fm ON fm.rowid = cards_fts.rowid
		JOIN cards AS fc ON fc.id = fm.card_id
		WHERE cards_fts MATCH ? AND (? = 1 OR fc.freshness != 'stale')
		ORDER BY relevance, cards_fts.rowid LIMIT ?
	) AS f
	JOIN card_fts_map AS m ON m.rowid = f.fts_rowid
	JOIN cards AS c ON c.id = m.card_id
	ORDER BY f.relevance, f.fts_rowid`
	ftsTrigramSQL = `SELECT c.body, -f.relevance FROM (
		SELECT cards_tri.rowid AS fts_rowid, bm25(cards_tri, 8.0, 4.0) AS relevance
		FROM cards_tri
		JOIN card_fts_map AS fm ON fm.rowid = cards_tri.rowid
		JOIN cards AS fc ON fc.id = fm.card_id
		WHERE cards_tri MATCH ? AND (? = 1 OR fc.freshness != 'stale')
		ORDER BY relevance, cards_tri.rowid LIMIT ?
	) AS f
	JOIN card_fts_map AS m ON m.rowid = f.fts_rowid
	JOIN cards AS c ON c.id = m.card_id
	ORDER BY f.relevance, f.fts_rowid`
	termDocFreqSQL = `SELECT doc FROM cards_fts_vocab WHERE term = ?`
	indexedDocsSQL = `SELECT COUNT(*) FROM card_fts_map`
)

// hit is one ranked full-text match. score is positive and larger is better.
type hit struct {
	stored storedCard
	score  float64
}

// normalizeLimit returns limit, defaulting to the configured lookup size and capping at maxResultLimit.
func normalizeLimit(limit int) int {
	if limit <= 0 {
		return config.DefaultMaxLookupCards
	}
	return min(limit, maxResultLimit)
}

// LookupExact returns active cards whose fp_app equals fpApp, then cards whose fp_all equals fpAll,
// both restricted to algoVersion. The result lists fingerprint-app hits first and never repeats a card. Cards that were
// reported stale are left out before the limit applies unless model.WithStaleCards(true) is passed.
func (s *SQLiteStore) LookupExact(ctx context.Context, fpApp, fpAll string, algoVersion, limit int, opts ...model.LookupOption) ([]model.ScoredCard, error) {
	limit = normalizeLimit(limit)
	stale := boolInt(model.ResolveLookupOptions(opts).IncludeStale)
	var out []model.ScoredCard
	seen := make(map[string]struct{})
	if fpApp != "" {
		cards, err := s.queryStored(ctx, exactAppSQL, fpApp, algoVersion, stale, limit)
		if err != nil {
			return nil, classify("lookup by fp_app", err)
		}
		for _, sc := range cards {
			seen[sc.Card.ID] = struct{}{}
			out = append(out, model.ScoredCard{Card: sc.Card, Score: scoreExactApp, Basis: basisExactApp})
		}
	}
	if fpAll != "" && len(out) < limit {
		cards, err := s.queryStored(ctx, exactAllSQL, fpAll, algoVersion, stale, limit+len(seen))
		if err != nil {
			return nil, classify("lookup by fp_all", err)
		}
		for _, sc := range cards {
			if _, dup := seen[sc.Card.ID]; dup {
				continue
			}
			if len(out) == limit {
				break
			}
			out = append(out, model.ScoredCard{Card: sc.Card, Score: scoreExactAll, Basis: basisExactAll})
		}
	}
	return out, nil
}

// LookupDiagnostic returns active cards with the diagnostic code diagCode. Each card's score is one
// plus the number of distinct anchor paths and symbols that the query's files and symbols name. Cards
// without overlap are still returned, ranked after cards with overlap.
func (s *SQLiteStore) LookupDiagnostic(ctx context.Context, diagCode string, files, symbols []string, limit int, opts ...model.LookupOption) ([]model.ScoredCard, error) {
	if diagCode == "" {
		return nil, nil
	}
	limit = normalizeLimit(limit)
	stale := boolInt(model.ResolveLookupOptions(opts).IncludeStale)
	candidates, err := s.queryStored(ctx, diagnosticCandidatesSQL, diagCode, stale, maxDiagnosticCandidates)
	if err != nil {
		return nil, classify("lookup by diagnostic code", err)
	}
	if len(candidates) == 0 {
		return nil, nil
	}
	ids := make([]string, 0, len(candidates))
	for _, sc := range candidates {
		ids = append(ids, sc.Card.ID)
	}
	overlap, err := s.anchorOverlap(ctx, ids, files, symbols)
	if err != nil {
		return nil, classify("lookup diagnostic anchors", err)
	}
	out := make([]model.ScoredCard, 0, len(candidates))
	for _, sc := range candidates {
		matched := overlap[sc.Card.ID]
		out = append(out, model.ScoredCard{
			Card:          sc.Card,
			Score:         float64(1 + len(matched)),
			Basis:         basisDiagnostic,
			MatchedTokens: matched,
		})
	}
	slices.SortStableFunc(out, func(a, b model.ScoredCard) int {
		return cmp.Compare(b.Score, a.Score)
	})
	return out[:min(len(out), limit)], nil
}

// anchorOverlap returns, for each card ID, the sorted distinct anchor paths and symbols that appear in
// files or symbols. A card with no overlap has no entry.
func (s *SQLiteStore) anchorOverlap(ctx context.Context, cardIDs, files, symbols []string) (map[string][]string, error) {
	wanted := make(map[string]struct{}, len(files)+len(symbols))
	for _, f := range files {
		wanted[f] = struct{}{}
	}
	for _, sym := range symbols {
		wanted[sym] = struct{}{}
	}
	delete(wanted, "")
	if len(wanted) == 0 {
		return nil, nil
	}
	idsJSON, err := json.Marshal(cardIDs)
	if err != nil {
		return nil, fmt.Errorf("encode candidate IDs: %w", err)
	}
	rows, err := s.reader.QueryContext(ctx, diagnosticAnchorsSQL, string(idsJSON))
	if err != nil {
		return nil, fmt.Errorf("query anchors: %w", err)
	}
	defer closeRows(rows)
	matched := make(map[string]map[string]struct{})
	for rows.Next() {
		var cardID, path, symbol string
		if err := rows.Scan(&cardID, &path, &symbol); err != nil {
			return nil, fmt.Errorf("scan anchor: %w", err)
		}
		for _, key := range []string{path, symbol} {
			if _, ok := wanted[key]; !ok {
				continue
			}
			if matched[cardID] == nil {
				matched[cardID] = make(map[string]struct{})
			}
			matched[cardID][key] = struct{}{}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate anchors: %w", err)
	}
	out := make(map[string][]string, len(matched))
	for cardID, keys := range matched {
		out[cardID] = slices.Sorted(maps.Keys(keys))
	}
	return out, nil
}

// LookupLexical ranks active cards against the query tokens with BM25F over the cards_fts index.
//
// Tokens are split into words, deduplicated, and capped at 64. Each term's document frequency comes
// from cards_fts_vocab, and terms whose frequency ratio exceeds dfMaxRatio are pruned, except the two
// rarest. The surviving terms run as an AND query. With LexicalAndThenOr the OR form runs when the AND
// query returns fewer than three cards; with LexicalAndOnly it never runs. Scores are positive, larger is better.
//
// QueryStats reports the indexed document count, the kept and pruned terms, the IDF mass of the surviving
// terms, the surviving terms that no card contains, the largest IDF mass of surviving terms that a returned
// card matched, and whether the OR fallback ran. Each card's MatchedTokens are surviving terms as well. The
// IDF of a term is ln((N+1)/(df+1)) + 1.
func (s *SQLiteStore) LookupLexical(ctx context.Context, tokens []string, limit int, dfMaxRatio float64, mode model.LexicalMode, opts ...model.LookupOption) ([]model.ScoredCard, model.QueryStats, error) {
	if dfMaxRatio <= 0 || dfMaxRatio > 1 {
		return nil, model.QueryStats{}, terr.New(terr.CodeInvalidRequest, fmt.Sprintf("df max ratio must be in (0, 1], got %v", dfMaxRatio))
	}
	limit = normalizeLimit(limit)
	terms := normalizeTerms(tokens)
	total, err := s.indexedDocCount(ctx)
	if err != nil {
		return nil, model.QueryStats{}, classify("count indexed cards", err)
	}
	stats := model.QueryStats{TotalDocs: total}
	if len(terms) == 0 || total == 0 {
		return nil, stats, nil
	}
	df, err := s.termDocFreq(ctx, terms)
	if err != nil {
		return nil, stats, classify("read term document frequencies", err)
	}
	stats.SurvivingTokens, stats.PrunedTokens = pruneTerms(terms, df, total, dfMaxRatio)
	if len(stats.SurvivingTokens) == 0 {
		return nil, stats, nil
	}
	idf := make(map[string]float64, len(stats.SurvivingTokens))
	for _, term := range stats.SurvivingTokens {
		idf[term] = inverseDocFreq(df[term], total)
		stats.TotalIDFMass += idf[term]
		if df[term] == 0 {
			stats.NovelTokens = append(stats.NovelTokens, term)
			stats.NovelIDFMass += idf[term]
		}
	}
	if mode == model.LexicalAndOnly && len(stats.NovelTokens) > 0 {
		// No card contains a term that the index has never seen, so the AND form cannot match.
		return nil, stats, nil
	}
	hits, usedOr, err := s.lexicalHits(ctx, stats.SurvivingTokens, limit, mode, boolInt(model.ResolveLookupOptions(opts).IncludeStale))
	if err != nil {
		return nil, stats, classify("lexical lookup", err)
	}
	stats.UsedOrFallback = usedOr
	basis := basisLexical
	if usedOr {
		basis = basisLexicalOr
	}
	out := make([]model.ScoredCard, 0, len(hits))
	for _, h := range hits {
		matched := matchedTerms(stats.SurvivingTokens, h.stored.Doc)
		var mass float64
		for _, term := range matched {
			mass += idf[term]
		}
		stats.MatchedIDFMass = max(stats.MatchedIDFMass, mass)
		out = append(out, model.ScoredCard{
			Card:           h.stored.Card,
			Score:          h.score,
			Basis:          basis,
			MatchedTokens:  matched,
			MatchedIDFMass: mass,
		})
	}
	return out, stats, nil
}

// lexicalHits returns up to limit hits for the kept terms. The AND form runs first. The OR form runs
// only in LexicalAndThenOr mode, when the AND form returns fewer than lexicalOrFallbackRows cards and there are
// at least two terms. usedOr reports whether the OR form ran.
func (s *SQLiteStore) lexicalHits(ctx context.Context, kept []string, limit int, mode model.LexicalMode, stale int) ([]hit, bool, error) {
	probe := max(limit, lexicalOrFallbackRows)
	hits, err := s.ftsHits(ctx, ftsLexicalSQL, matchExpression(kept, " "), stale, probe)
	if err != nil {
		return nil, false, err
	}
	usedOr := false
	if mode == model.LexicalAndThenOr && len(hits) < lexicalOrFallbackRows && len(kept) > 1 {
		usedOr = true
		hits, err = s.ftsHits(ctx, ftsLexicalSQL, matchExpression(kept, " OR "), stale, probe)
		if err != nil {
			return nil, false, err
		}
	}
	return hits[:min(len(hits), limit)], usedOr, nil
}

// LookupTrigram matches substrings of the query against card signatures and symbols with the trigram
// index. Only whitespace-separated fields of three or more runes take part, and they are combined with OR.
// Results are ranked by BM25 and carry the matched fields as MatchedTokens.
func (s *SQLiteStore) LookupTrigram(ctx context.Context, query string, limit int, opts ...model.LookupOption) ([]model.ScoredCard, error) {
	fields := trigramFields(query)
	if len(fields) == 0 {
		return nil, nil
	}
	hits, err := s.ftsHits(ctx, ftsTrigramSQL, matchExpression(fields, " OR "), boolInt(model.ResolveLookupOptions(opts).IncludeStale), normalizeLimit(limit))
	if err != nil {
		return nil, classify("trigram lookup", err)
	}
	out := make([]model.ScoredCard, 0, len(hits))
	for _, h := range hits {
		out = append(out, model.ScoredCard{
			Card:          h.stored.Card,
			Score:         h.score,
			Basis:         basisTrigram,
			MatchedTokens: trigramMatches(fields, h.stored.Doc),
		})
	}
	return out, nil
}

// QueryDocFreq returns the document frequency of each normalized token and the number of indexed
// documents. Keys are the normalized words that LookupLexical uses. Tokens absent from the index map to 0.
func (s *SQLiteStore) QueryDocFreq(ctx context.Context, tokens []string) (map[string]int, int, error) {
	terms := normalizeTerms(tokens)
	total, err := s.indexedDocCount(ctx)
	if err != nil {
		return nil, 0, classify("count indexed cards", err)
	}
	df, err := s.termDocFreq(ctx, terms)
	if err != nil {
		return nil, 0, classify("read term document frequencies", err)
	}
	return df, total, nil
}

// CardsByFile returns active cards with an anchor on any of files, most recently updated first.
// Stale cards are included only when includeStale is set. The limit defaults and caps as in LookupExact.
func (s *SQLiteStore) CardsByFile(ctx context.Context, files []string, includeStale bool, limit int) ([]model.Card, error) {
	if len(files) == 0 {
		return nil, nil
	}
	filesJSON, err := json.Marshal(files)
	if err != nil {
		return nil, terr.Wrap(terr.CodeInvalidRequest, "encode file list", err)
	}
	stored, err := s.queryStored(ctx, cardsByFileSQL, boolInt(includeStale), string(filesJSON), normalizeLimit(limit))
	if err != nil {
		return nil, classify("lookup cards by file", err)
	}
	return cardsOf(stored), nil
}

// ScarCardsByFile is CardsByFile restricted to the cards that record a dead end or a blast radius. The restriction
// applies before the limit, so cards that record neither never take the place of one that does.
func (s *SQLiteStore) ScarCardsByFile(ctx context.Context, files []string, includeStale bool, limit int) ([]model.Card, error) {
	if len(files) == 0 {
		return nil, nil
	}
	filesJSON, err := json.Marshal(files)
	if err != nil {
		return nil, terr.Wrap(terr.CodeInvalidRequest, "encode file list", err)
	}
	stored, err := s.queryStored(ctx, scarCardsByFileSQL, boolInt(includeStale), string(filesJSON), normalizeLimit(limit))
	if err != nil {
		return nil, classify("lookup scar cards by file", err)
	}
	return cardsOf(stored), nil
}

// indexedDocCount returns the number of documents in the derived index, which is the number of active cards.
func (s *SQLiteStore) indexedDocCount(ctx context.Context) (int, error) {
	var n int
	if err := s.reader.QueryRowContext(ctx, indexedDocsSQL).Scan(&n); err != nil {
		return 0, fmt.Errorf("count indexed documents: %w", err)
	}
	return n, nil
}

// termDocFreq returns the document frequency of each term from cards_fts_vocab. Terms absent from
// the index map to 0.
func (s *SQLiteStore) termDocFreq(ctx context.Context, terms []string) (map[string]int, error) {
	df := make(map[string]int, len(terms))
	for _, term := range terms {
		var n int
		err := s.reader.QueryRowContext(ctx, termDocFreqSQL, term).Scan(&n)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			df[term] = 0
		case err != nil:
			return nil, fmt.Errorf("read document frequency of %q: %w", term, err)
		default:
			df[term] = n
		}
	}
	return df, nil
}

// queryStored runs a query that selects card bodies on the read pool and decodes each body.
func (s *SQLiteStore) queryStored(ctx context.Context, query string, args ...any) ([]storedCard, error) {
	rows, err := s.reader.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("query cards: %w", err)
	}
	defer closeRows(rows)
	var out []storedCard
	for rows.Next() {
		var body string
		if err := rows.Scan(&body); err != nil {
			return nil, fmt.Errorf("scan card: %w", err)
		}
		var sc storedCard
		if err := json.Unmarshal([]byte(body), &sc); err != nil {
			return nil, fmt.Errorf("decode card: %w", err)
		}
		out = append(out, sc)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate cards: %w", err)
	}
	return out, nil
}

// ftsHits runs a ranked full-text query whose statement takes the MATCH expression, the include-stale flag, and a row
// limit. It returns the decoded cards with positive relevance scores.
func (s *SQLiteStore) ftsHits(ctx context.Context, query, match string, includeStale, limit int) ([]hit, error) {
	rows, err := s.reader.QueryContext(ctx, query, match, includeStale, limit)
	if err != nil {
		return nil, fmt.Errorf("run full-text query: %w", err)
	}
	defer closeRows(rows)
	var out []hit
	for rows.Next() {
		var body string
		var score float64
		if err := rows.Scan(&body, &score); err != nil {
			return nil, fmt.Errorf("scan full-text hit: %w", err)
		}
		var sc storedCard
		if err := json.Unmarshal([]byte(body), &sc); err != nil {
			return nil, fmt.Errorf("decode full-text hit: %w", err)
		}
		out = append(out, hit{stored: sc, score: score})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate full-text hits: %w", err)
	}
	return out, nil
}

// cardsOf returns the cards of stored in order.
func cardsOf(stored []storedCard) []model.Card {
	out := make([]model.Card, 0, len(stored))
	for _, sc := range stored {
		out = append(out, sc.Card)
	}
	return out
}
