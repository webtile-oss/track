// Package engine implements the Webtile Track backend. This file runs the tiered Pattern Card retrieval:
// exact fingerprint, structured diagnostic, DF-pruned BM25F lexical, and trigram fallback. Hits are fused,
// ranked by trust and live freshness, and held behind a strict relevance cutoff.
package engine

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/webtile-oss/track/internal/config"
	"github.com/webtile-oss/track/internal/model"
	"github.com/webtile-oss/track/internal/signature"
	"github.com/webtile-oss/track/internal/terr"
)

// Lookup thresholds and labels.
const (
	// smallCorpusCards is the active card count below which lexical lookups skip document-frequency pruning,
	// so that a single shared term is not pruned away in a small corpus.
	smallCorpusCards = 20
	// coupledMinConfidence and coupledMaxFiles bound the one-hop co-change expansion.
	coupledMinConfidence = 0.30
	coupledMaxFiles      = 8
	// coupledBoost multiplies the score of a card anchored on a file that co-changes with a query file.
	coupledBoost = 1.1
	// trigramMinRunes is the shortest field that the trigram tier matches, which is the shortest substring
	// the trigram tokenizer can index.
	trigramMinRunes = 3
	// maxTrigramFields bounds the substrings one trigram query matches. It mirrors the store's bound.
	maxTrigramFields = 8
	// maxNovelMassRatio is the largest share of a failure's distinctive IDF mass that words no card contains may carry
	// for the failure to still count as a repeat whose values changed.
	maxNovelMassRatio = 0.25
	// noMatchReason explains a none verdict to the caller.
	noMatchReason = "no card cleared the relevance cutoff"
)

// lookupMode says what a lookup is for, which decides how loosely its text tiers may match.
type lookupMode int

const (
	// lookupExplore serves a free-text symptom query: the lexical tier may widen from all terms to any term, and a
	// card that shares two terms with the query is a hit even without a shared anchor.
	lookupExplore lookupMode = iota
	// lookupObserved serves an observed failure, from a hook or from error output. A card must contain every
	// distinctive term of the failure and share an anchor with it. A card that shares only some terms describes
	// another failure, and showing it is noise.
	lookupObserved
)

// candidate is one card under consideration with the base relevance that its retrieval tier gave it.
type candidate struct {
	card    model.Card
	basis   string
	base    float64
	matched []string
}

// Lookup returns the Pattern Cards that match an error output, diagnostic code, symptom query, file, or symbol.
// Exact fingerprint hits and diagnostic hits with anchor overlap are accepted directly. Lexical and trigram
// hits must clear the strict relevance cutoff. Stale cards are excluded unless req.IncludeStale is set. Every
// returned card is advisory and is never executed by the server.
func (s *Service) Lookup(ctx context.Context, req model.LookupRequest) (*model.LookupResponse, error) {
	if err := validateLookup(req); err != nil {
		return nil, err
	}
	l, err := s.acquire(ctx, req.Workspace)
	if err != nil {
		return nil, err
	}
	defer l.release()
	mode := lookupExplore
	if strings.TrimSpace(req.Query) == "" && strings.TrimSpace(req.ErrorOutput) != "" {
		mode = lookupObserved
	}
	return s.lookupWith(ctx, l, req, extractSignature(req.ErrorOutput, "", l.ident.Root), mode)
}

// validateLookup requires at least one query signal.
func validateLookup(req model.LookupRequest) error {
	if strings.TrimSpace(req.ErrorOutput) == "" && strings.TrimSpace(req.Query) == "" &&
		strings.TrimSpace(req.DiagCode) == "" && len(req.Files) == 0 && len(req.Symbols) == 0 {
		return terr.New(terr.CodeInvalidRequest, "lookup needs error_output, query, diag_code, files, or symbols")
	}
	return nil
}

// lookupWith runs the tiers in order for req, with sig already extracted from its error output. It returns at
// the first tier that accepts a card. mode sets how loosely the text tiers match.
func (s *Service) lookupWith(ctx context.Context, l *lease, req model.LookupRequest, sig signature.Extracted, mode lookupMode) (*model.LookupResponse, error) {
	limit := lookupLimit(req.Limit, s.cfg.MaxLookupCards)
	files := repoPaths(l.ident.Root, slices.Concat(req.Files, sig.Files))
	symbols := distinctTrimmed(slices.Concat(req.Symbols, sig.Symbols), maxAnchorSymbols)
	diag := strings.TrimSpace(req.DiagCode)
	if diag == "" {
		diag = sig.DiagCode
	}
	query := strings.TrimSpace(req.Query)

	staleOpt := model.WithStaleCards(req.IncludeStale)

	if sig.FPApp != "" {
		exact, err := l.st.LookupExact(ctx, sig.FPApp, sig.FPAll, sig.AlgoVersion, limit*candidateFactor, staleOpt)
		if err != nil {
			return nil, err
		}
		cards, err := s.rankCandidates(ctx, l, scoredCandidates(exact), req.IncludeStale, limit, nil)
		if err != nil {
			return nil, err
		}
		if len(cards) > 0 {
			return lookupResponse(model.StatusFound, l.ident.ID, cards, ""), nil
		}
	}

	if diag != "" {
		diags, err := l.st.LookupDiagnostic(ctx, diag, files, symbols, limit*candidateFactor, staleOpt)
		if err != nil {
			return nil, err
		}
		anchored := filterScored(diags, func(sc model.ScoredCard) bool { return len(sc.MatchedTokens) > 0 })
		cards, err := s.rankCandidates(ctx, l, scoredCandidates(anchored), req.IncludeStale, limit, nil)
		if err != nil {
			return nil, err
		}
		if len(cards) > 0 {
			return lookupResponse(model.StatusFound, l.ident.ID, cards, ""), nil
		}
	}

	tokens := signature.Tokenize(strings.Join(slices.Concat([]string{query, sig.ErrorPattern, diag}, files, symbols), " "))
	lexical, trigram, err := s.textTiers(ctx, l, query, tokens, files, symbols, limit, mode, req.IncludeStale)
	if err != nil {
		return nil, err
	}
	boost, err := s.coupledCards(ctx, l, files, req.IncludeStale, limit)
	if err != nil {
		return nil, err
	}
	cards, err := s.rankCandidates(ctx, l, fuse(lexical, trigram), req.IncludeStale, limit, boost)
	if err != nil {
		return nil, err
	}
	cards = slices.DeleteFunc(cards, func(rc model.RetrievedCard) bool { return rc.Match.Score <= 0 })
	if len(cards) == 0 {
		return lookupResponse(model.StatusNone, l.ident.ID, nil, noMatchReason), nil
	}
	return lookupResponse(model.StatusFound, l.ident.ID, cards, ""), nil
}

// textTiers runs the BM25F lexical tier and, only when that tier returned no row at all, the trigram tier.
// Each returned hit has cleared the strict relevance cutoff of its tier. The cutoff counts only the query terms
// that survived document-frequency pruning: a term that most cards contain neither earns a card a place nor
// stands as a shared anchor.
func (s *Service) textTiers(ctx context.Context, l *lease, query string, tokens, files, symbols []string, limit int, mode lookupMode, includeStale bool) ([]model.ScoredCard, []model.ScoredCard, error) {
	staleOpt := model.WithStaleCards(includeStale)
	var lexical []model.ScoredCard
	rows := 0
	if len(tokens) > 0 {
		stats, err := l.st.Stats(ctx)
		if err != nil {
			return nil, nil, err
		}
		dfMax := s.cfg.DFMaxRatio
		if stats.TotalCards < smallCorpusCards {
			dfMax = 1.0
		}
		lexicalMode := model.LexicalAndThenOr
		if mode == lookupObserved {
			lexicalMode = model.LexicalAndOnly
		}
		hits, qstats, err := l.st.LookupLexical(ctx, tokens, limit*candidateFactor, dfMax, lexicalMode, staleOpt)
		if err != nil {
			return nil, nil, err
		}
		rows = len(hits)
		surviving := tokenSet(qstats.SurvivingTokens)
		lexical = filterScored(hits, func(sc model.ScoredCard) bool {
			if !massCovered(sc.MatchedIDFMass, qstats, s.cfg.MinIDFMassRatio) {
				return false
			}
			return sharesAnchor(sc.Card, surviving) || (mode == lookupExplore && len(sc.MatchedTokens) >= 2)
		})
		if mode == lookupObserved && len(lexical) == 0 {
			lexical, err = s.rewordedLexical(ctx, l, qstats, files, symbols, limit, dfMax, includeStale)
			if err != nil {
				return nil, nil, err
			}
		}
	}

	var trigram []model.ScoredCard
	fields := trigramFields(query)
	if rows == 0 && len(fields) > 0 {
		hits, err := l.st.LookupTrigram(ctx, query, limit*candidateFactor, staleOpt)
		if err != nil {
			return nil, nil, err
		}
		// The trigram tier has no IDF statistics, so it gates on the share of query fields it matched.
		trigram = filterScored(hits, func(sc model.ScoredCard) bool {
			return len(sc.MatchedTokens) > 0 && float64(len(sc.MatchedTokens))/float64(len(fields)) >= s.cfg.MinIDFMassRatio
		})
	}
	return lexical, trigram, nil
}

// rewordedLexical finds the card of a failure that repeats a recorded one with a changed value, such as another type
// name in the same compiler message. Every term of such a failure appears in the card except the changed words,
// which no card contains. It runs only when those unseen words carry at most maxNovelMassRatio of the failure's
// distinctive IDF mass, and it asks for every other term, so a failure made mostly of unseen words stays silent. The
// card must also be anchored on a file or symbol that the failure names exactly, since matching words alone cannot say
// that the failure happened in the same place.
func (s *Service) rewordedLexical(ctx context.Context, l *lease, first model.QueryStats, files, symbols []string, limit int, dfMax float64, includeStale bool) ([]model.ScoredCard, error) {
	if len(first.NovelTokens) == 0 || first.TotalIDFMass <= 0 || first.NovelIDFMass > maxNovelMassRatio*first.TotalIDFMass {
		return nil, nil
	}
	known := slices.DeleteFunc(slices.Clone(first.SurvivingTokens), func(tok string) bool { return slices.Contains(first.NovelTokens, tok) })
	if len(known) == 0 || len(files)+len(symbols) == 0 {
		return nil, nil
	}
	hits, qstats, err := l.st.LookupLexical(ctx, known, limit*candidateFactor, dfMax, model.LexicalAndOnly, model.WithStaleCards(includeStale))
	if err != nil {
		return nil, err
	}
	return filterScored(hits, func(sc model.ScoredCard) bool {
		return massCovered(sc.MatchedIDFMass, qstats, s.cfg.MinIDFMassRatio) && namesAnchorOf(sc.Card, files, symbols)
	}), nil
}

// namesAnchorOf reports whether card names one of files or symbols exactly in its signature.
func namesAnchorOf(card model.Card, files, symbols []string) bool {
	for _, f := range files {
		if slices.Contains(card.Signature.Files, f) {
			return true
		}
	}
	for _, sym := range symbols {
		if slices.Contains(card.Signature.Symbols, sym) {
			return true
		}
	}
	return false
}

// massCovered reports whether a card whose matched tokens carry matched IDF mass covers at least ratio of the
// query's total IDF mass. A query without mass is not gated. The test runs per card, so a card that shares only a
// generic token with the query cannot ride along on another card's strong match.
func massCovered(matched float64, q model.QueryStats, ratio float64) bool {
	return q.TotalIDFMass <= 0 || matched >= ratio*q.TotalIDFMass
}

// sharesAnchor reports whether the signature, symbols, or files of card share a token with the query.
func sharesAnchor(card model.Card, query map[string]struct{}) bool {
	anchor := slices.Concat(
		[]string{card.Signature.ErrorPattern, card.Signature.DiagCode, card.Signature.Category},
		card.Signature.Symbols,
		card.Signature.Files,
	)
	for _, tok := range signature.Tokenize(strings.Join(anchor, " ")) {
		if _, ok := query[tok]; ok {
			return true
		}
	}
	return false
}

// coupledCards returns the IDs of cards anchored on files that co-change with files. It is the one-hop co-change
// expansion. A card reached only this way is never a candidate; it only receives a boost.
func (s *Service) coupledCards(ctx context.Context, l *lease, files []string, includeStale bool, limit int) (map[string]bool, error) {
	if len(files) == 0 {
		return nil, nil
	}
	edges, err := l.st.CoupledFiles(ctx, files, coupledMinConfidence, coupledMaxFiles)
	if err != nil {
		return nil, err
	}
	partners := make([]string, 0, len(edges))
	for _, e := range edges {
		partners = append(partners, e.FileB)
	}
	slices.Sort(partners)
	partners = slices.Compact(partners)
	if len(partners) == 0 {
		return nil, nil
	}
	cards, err := l.st.CardsByFile(ctx, partners, includeStale, limit*candidateFactor)
	if err != nil {
		return nil, err
	}
	boost := make(map[string]bool, len(cards))
	for _, c := range cards {
		boost[c.ID] = true
	}
	return boost, nil
}

// fuse merges the tier lists with reciprocal rank fusion, k = config.DefaultRRFK. A card's base relevance is the
// sum of 1/(k+rank) over every list that contains it. Cards keep their first-seen order.
func fuse(lists ...[]model.ScoredCard) []candidate {
	k := float64(config.DefaultRRFK)
	index := make(map[string]int)
	var out []candidate
	for _, list := range lists {
		for rank, sc := range list {
			i, ok := index[sc.Card.ID]
			if !ok {
				out = append(out, candidate{card: sc.Card, basis: sc.Basis, matched: sc.MatchedTokens})
				i = len(out) - 1
				index[sc.Card.ID] = i
			}
			out[i].base += 1 / (k + float64(rank+1))
		}
	}
	return out
}

// scoredCandidates wraps the hits of one authoritative tier, whose store score is the base relevance.
func scoredCandidates(hits []model.ScoredCard) []candidate {
	out := make([]candidate, 0, len(hits))
	for _, sc := range hits {
		out = append(out, candidate{card: sc.Card, basis: sc.Basis, base: sc.Score, matched: sc.MatchedTokens})
	}
	return out
}

// rankCandidates refreshes the live freshness of each candidate and scores it as base * trust, where trust is the
// Wilson lower bound times the tier prior times the freshness weight. boost multiplies the score of cards reached
// through co-change expansion. Stale cards are dropped unless includeStale is set. The best limit cards are returned
// in score order, with ties broken by card ID.
func (s *Service) rankCandidates(ctx context.Context, l *lease, cands []candidate, includeStale bool, limit int, boost map[string]bool) ([]model.RetrievedCard, error) {
	var out []model.RetrievedCard
	if len(cands) == 0 {
		return nil, nil
	}
	head := s.repoHead(ctx, l.ident.Root)
	for _, c := range cands {
		card, _, err := s.liveCheck(ctx, l, c.card, head)
		if err != nil {
			return nil, err
		}
		fresh := card.Provenance.Freshness
		if fresh == model.FreshnessStale && !includeStale {
			continue
		}
		wilson := model.WilsonLowerBound(card.Provenance.WorkedCount, card.Provenance.FailedCount)
		score := c.base * wilson * model.TierPrior(card.Tier) * model.FreshnessWeight(fresh)
		if boost[card.ID] {
			score *= coupledBoost
		}
		out = append(out, model.RetrievedCard{
			Card: card,
			Match: model.MatchInfo{
				Basis:         c.basis,
				Score:         score,
				WilsonScore:   wilson,
				Freshness:     fresh,
				DriftReason:   card.Provenance.DriftReason,
				MatchedTokens: c.matched,
			},
			Advisory:         true,
			ExecutedByServer: false,
		})
	}
	slices.SortStableFunc(out, func(a, b model.RetrievedCard) int {
		return cmp.Or(cmp.Compare(b.Match.Score, a.Match.Score), strings.Compare(a.Card.ID, b.Card.ID))
	})
	return out[:min(len(out), limit)], nil
}

// liveCheck recomputes the freshness of card from git history and anchor content, persists a change, and returns
// the updated card with its anchors. head is the commit HEAD names in the repository, as repoHead returns it.
func (s *Service) liveCheck(ctx context.Context, l *lease, card model.Card, head string) (model.Card, []model.Anchor, error) {
	_, anchors, _, err := l.st.GetCard(ctx, card.ID)
	if err != nil {
		return card, nil, err
	}
	fresh, drift := s.freshnessOf(ctx, l.ident.Root, head, card, anchors)
	if fresh != card.Provenance.Freshness || drift != card.Provenance.DriftReason {
		if err := l.st.UpdateFreshness(ctx, card.ID, fresh, drift); err != nil {
			return card, nil, err
		}
	}
	card.Provenance.Freshness = fresh
	card.Provenance.DriftReason = drift
	return card, anchors, nil
}

// lookupResponse assembles an advisory lookup response.
func lookupResponse(status model.LookupStatus, repoID string, cards []model.RetrievedCard, reason string) *model.LookupResponse {
	return &model.LookupResponse{
		Status:           status,
		RepoID:           repoID,
		Cards:            cards,
		Reason:           reason,
		Advisory:         true,
		ExecutedByServer: false,
	}
}

// filterScored returns the hits that keep accepts, in their original order.
func filterScored(hits []model.ScoredCard, keep func(model.ScoredCard) bool) []model.ScoredCard {
	return slices.DeleteFunc(slices.Clone(hits), func(sc model.ScoredCard) bool { return !keep(sc) })
}

// tokenSet returns the distinct tokens as a set.
func tokenSet(tokens []string) map[string]struct{} {
	set := make(map[string]struct{}, len(tokens))
	for _, tok := range tokens {
		set[tok] = struct{}{}
	}
	return set
}

// trigramFields returns the distinct whitespace-separated fields of query that have at least trigramMinRunes runes,
// at most maxTrigramFields of them. It mirrors the field selection of the store's trigram tier.
func trigramFields(query string) []string {
	seen := make(map[string]struct{})
	var out []string
	for field := range strings.FieldsSeq(query) {
		if utf8.RuneCountInString(field) < trigramMinRunes {
			continue
		}
		if _, dup := seen[field]; dup {
			continue
		}
		seen[field] = struct{}{}
		out = append(out, field)
		if len(out) == maxTrigramFields {
			break
		}
	}
	return out
}

// distinctTrimmed returns the distinct non-blank trimmed values of items in first-seen order, at most limit of them.
func distinctTrimmed(items []string, limit int) []string {
	var out []string
	for _, item := range items {
		v := strings.TrimSpace(item)
		if v == "" || slices.Contains(out, v) {
			continue
		}
		out = append(out, v)
		if len(out) == limit {
			break
		}
	}
	return out
}
