// Package store implements Pattern Card persistence: upsert with deduplication, lookup by ID,
// supersession, outcome and freshness updates, and listing.
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/webtile-oss/track/internal/model"
	"github.com/webtile-oss/track/internal/safety"
	"github.com/webtile-oss/track/internal/terr"
)

// staleOutcomeReason is the drift_reason recorded when feedback marks a card stale.
const staleOutcomeReason = model.ManualStaleReason

// maxNoteRunes caps the note that feedback attaches to an outcome.
const maxNoteRunes = 240

// Page sizes for ListCards.
const (
	listLimitDefault = 100
	listLimitMax     = 1000
)

// searchDoc is the text indexed for one card. cards_fts indexes all four fields and cards_tri
// indexes signature and symbols.
type searchDoc struct {
	Signature string `json:"signature"`
	Symbols   string `json:"symbols"`
	Files     string `json:"files"`
	Text      string `json:"text"`
}

// storedCard is the document kept in cards.body: the full Pattern Card plus the search document it
// was indexed with, so RebuildIndexes reproduces the derived indexes exactly.
type storedCard struct {
	Card model.Card `json:"card"`
	Doc  searchDoc  `json:"doc"`
}

// active reports whether the card is still recallable, that is, not superseded.
func (sc storedCard) active() bool {
	return sc.Card.Provenance.SupersededBy == ""
}

// upsertCardSQL writes every column of a card row. The conflict clause keeps created_at, and
// superseded_by is written from the stored card so that supersession only changes through SupersedeCard.
const upsertCardSQL = `INSERT INTO cards (id, tier, source, algo_version, fp_app, fp_all, diag_code, category,
	patch_id, fix_commit, inducing, superseded_by, worked, failed, freshness, drift_reason, created_at, updated_at, body)
	VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	ON CONFLICT (id) DO UPDATE SET
		tier = excluded.tier,
		source = excluded.source,
		algo_version = excluded.algo_version,
		fp_app = excluded.fp_app,
		fp_all = excluded.fp_all,
		diag_code = excluded.diag_code,
		category = excluded.category,
		patch_id = excluded.patch_id,
		fix_commit = excluded.fix_commit,
		inducing = excluded.inducing,
		superseded_by = excluded.superseded_by,
		worked = excluded.worked,
		failed = excluded.failed,
		freshness = excluded.freshness,
		drift_reason = excluded.drift_reason,
		updated_at = excluded.updated_at,
		body = excluded.body`

// UpsertCard stores card with its anchors and indexes doc in one write transaction, and returns the
// ID of the card that now holds the record. The resolution order is:
//   - A card with the same ID is replaced. Its created_at and supersession marker are kept, and
//     deduplicated is false.
//   - Otherwise an active card with the same non-empty PatchID, or with the same non-empty FPApp, tier,
//     and source, absorbs the new record. The absorbing card gets worked_count incremented, non-empty
//     fields from the record replace stored ones, list fields are unioned, the higher-prior tier is kept,
//     and its stored PatchID is kept. deduplicated is true and the returned ID is the absorbing card's.
//   - Otherwise the card is inserted.
//
// An empty doc is derived from the card and its anchors. The anchors list replaces the stored anchors
// of a replaced card, and extends those of a card that absorbs a record.
func (s *SQLiteStore) UpsertCard(ctx context.Context, card model.Card, anchors []model.Anchor, doc model.SearchDocument) (string, bool, error) {
	if err := validateCard(card); err != nil {
		return "", false, err
	}
	if err := validateAnchors(card.ID, anchors); err != nil {
		return "", false, err
	}
	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return "", false, classify("begin card upsert", err)
	}
	defer rollback(tx)

	id, deduplicated, err := upsertInTx(ctx, tx, card, anchors, doc, time.Now().UTC())
	if err != nil {
		return "", false, classify(fmt.Sprintf("upsert card %s", card.ID), err)
	}
	if err := tx.Commit(); err != nil {
		return "", false, classify("commit card upsert", err)
	}
	return id, deduplicated, nil
}

// upsertInTx applies UpsertCard's resolution order inside tx.
func upsertInTx(ctx context.Context, tx *sql.Tx, card model.Card, anchors []model.Anchor, doc model.SearchDocument, now time.Time) (string, bool, error) {
	incoming := prepareCard(card, now)
	incoming.Provenance.UpdatedAt = now

	existing, found, err := loadStored(ctx, tx, card.ID)
	if err != nil {
		return "", false, err
	}
	if found {
		next := storedCard{Card: incoming, Doc: resolveDoc(doc, incoming, anchors)}
		next.Card.Provenance.CreatedAt = existing.Card.Provenance.CreatedAt
		next.Card.Provenance.SupersededBy = existing.Card.Provenance.SupersededBy
		if err := writeCard(ctx, tx, next, anchorsFor(card.ID, anchors)); err != nil {
			return "", false, err
		}
		return card.ID, false, nil
	}

	match, matched, err := findDuplicate(ctx, tx, incoming)
	if err != nil {
		return "", false, err
	}
	if matched {
		current, err := loadAnchors(ctx, tx, match.Card.ID)
		if err != nil {
			return "", false, err
		}
		merged := storedCard{
			Card: mergeCard(match.Card, incoming, now),
			Doc:  mergeDoc(match.Doc, resolveDoc(doc, incoming, anchors)),
		}
		all := uniqueAnchors(append(current, anchorsFor(match.Card.ID, anchors)...))
		if err := writeCard(ctx, tx, merged, all); err != nil {
			return "", false, err
		}
		return match.Card.ID, true, nil
	}

	next := storedCard{Card: incoming, Doc: resolveDoc(doc, incoming, anchors)}
	if err := writeCard(ctx, tx, next, anchorsFor(card.ID, anchors)); err != nil {
		return "", false, err
	}
	return card.ID, false, nil
}

// GetCard returns the card with id, including superseded cards, together with its anchors and outcome
// history in recording order. A missing card is terr.CodeNotFound.
func (s *SQLiteStore) GetCard(ctx context.Context, id string) (*model.Card, []model.Anchor, []model.Outcome, error) {
	tx, err := s.reader.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, nil, nil, classify("begin card read", err)
	}
	defer rollback(tx)

	sc, found, err := loadStored(ctx, tx, id)
	if err != nil {
		return nil, nil, nil, classify("read card", err)
	}
	if !found {
		return nil, nil, nil, terr.New(terr.CodeNotFound, fmt.Sprintf("card %s not found", id))
	}
	anchors, err := loadAnchors(ctx, tx, id)
	if err != nil {
		return nil, nil, nil, classify("read card anchors", err)
	}
	outcomes, err := loadOutcomes(ctx, tx, id, s.schema >= 2)
	if err != nil {
		return nil, nil, nil, classify("read card outcomes", err)
	}
	card := sc.Card
	return &card, anchors, outcomes, nil
}

// SupersedeCard marks oldID as superseded by newID and removes it from the lookup indexes. Repeating
// the same supersession is a no-op. Superseding with a different replacement, or with a replacement
// that is itself superseded, is terr.CodeConflict. Superseded cards keep their anchors and outcomes.
func (s *SQLiteStore) SupersedeCard(ctx context.Context, oldID, newID string) error {
	if oldID == "" || newID == "" {
		return terr.New(terr.CodeInvalidRequest, "supersede requires both card IDs")
	}
	if oldID == newID {
		return terr.New(terr.CodeInvalidRequest, fmt.Sprintf("card %s cannot supersede itself", oldID))
	}
	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return classify("begin supersede", err)
	}
	defer rollback(tx)

	old, found, err := loadStored(ctx, tx, oldID)
	if err != nil {
		return classify("load superseded card", err)
	}
	if !found {
		return terr.New(terr.CodeNotFound, fmt.Sprintf("card %s not found", oldID))
	}
	replacement, found, err := loadStored(ctx, tx, newID)
	if err != nil {
		return classify("load replacement card", err)
	}
	if !found {
		return terr.New(terr.CodeNotFound, fmt.Sprintf("replacement card %s not found", newID))
	}
	if !replacement.active() {
		return terr.New(terr.CodeConflict, fmt.Sprintf("replacement card %s is itself superseded by %s", newID, replacement.Card.Provenance.SupersededBy))
	}
	switch current := old.Card.Provenance.SupersededBy; {
	case current == newID:
		return nil
	case current != "":
		return terr.New(terr.CodeConflict, fmt.Sprintf("card %s is already superseded by %s", oldID, current))
	}

	old.Card.Provenance.SupersededBy = newID
	old.Card.Provenance.UpdatedAt = time.Now().UTC()
	if err := putCard(ctx, tx, old); err != nil {
		return classify(fmt.Sprintf("write superseded card %s", oldID), err)
	}
	if err := syncIndex(ctx, tx, old); err != nil {
		return classify(fmt.Sprintf("remove superseded card %s from indexes", oldID), err)
	}
	if err := tx.Commit(); err != nil {
		return classify("commit supersede", err)
	}
	return nil
}

// RecordOutcome appends an outcome for cardID and updates its counters and trust state in one write
// transaction. worked increments worked_count, sets last_verified_at, and promotes a draft to verified.
// failed increments failed_count. stale sets freshness to stale immediately. did_not_apply only appends
// the outcome. The note is scrubbed of secrets and cut to 240 runes before it is stored with the outcome. The returned
// card is the updated card. A missing card is terr.CodeNotFound.
func (s *SQLiteStore) RecordOutcome(ctx context.Context, cardID string, result model.OutcomeResult, runRef, note string) (*model.Card, error) {
	if cardID == "" {
		return nil, terr.New(terr.CodeInvalidRequest, "outcome requires a card ID")
	}
	if !validOutcome(result) {
		return nil, terr.New(terr.CodeInvalidRequest, fmt.Sprintf("unknown outcome result %q", result))
	}
	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return nil, classify("begin outcome", err)
	}
	defer rollback(tx)

	now := time.Now().UTC()
	sc, found, err := loadStored(ctx, tx, cardID)
	if err != nil {
		return nil, classify("load card for outcome", err)
	}
	if !found {
		return nil, terr.New(terr.CodeNotFound, fmt.Sprintf("card %s not found", cardID))
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO outcomes (card_id, at, result, run_ref, note) VALUES (?, ?, ?, ?, ?)",
		cardID, now.UnixNano(), string(result), runRef, cleanNote(note)); err != nil {
		return nil, classify(fmt.Sprintf("append outcome for card %s", cardID), err)
	}
	applyOutcome(&sc.Card, result, now)
	sc.Card.Provenance.UpdatedAt = now
	if err := putCard(ctx, tx, sc); err != nil {
		return nil, classify(fmt.Sprintf("write card %s after outcome", cardID), err)
	}
	if err := tx.Commit(); err != nil {
		return nil, classify("commit outcome", err)
	}
	card := sc.Card
	return &card, nil
}

// cleanNote returns note scrubbed of secrets, flattened to one line, and cut to maxNoteRunes runes.
func cleanNote(note string) string {
	scrubbed, _ := safety.ScrubText(note)
	flat := strings.Join(strings.Fields(stripControl(scrubbed)), " ")
	if utf8.RuneCountInString(flat) <= maxNoteRunes {
		return flat
	}
	return string([]rune(flat)[:maxNoteRunes])
}

// applyOutcome updates the trust counters and freshness of card for one recorded outcome.
func applyOutcome(card *model.Card, result model.OutcomeResult, now time.Time) {
	switch result {
	case model.OutcomeWorked:
		card.Provenance.WorkedCount++
		card.Provenance.LastVerifiedAt = now
		if card.Tier == model.TierDraft {
			card.Tier = model.TierVerified
		}
	case model.OutcomeFailed:
		card.Provenance.FailedCount++
	case model.OutcomeStale:
		card.Provenance.Freshness = model.FreshnessStale
		card.Provenance.DriftReason = staleOutcomeReason
	case model.OutcomeDidNotApply:
		// Recorded in the outcome history only; it changes no counter.
	}
}

// UpdateFreshness sets the git-anchored freshness and drift reason of cardID. A missing card is
// terr.CodeNotFound.
func (s *SQLiteStore) UpdateFreshness(ctx context.Context, cardID string, freshness model.Freshness, driftReason string) error {
	if cardID == "" {
		return terr.New(terr.CodeInvalidRequest, "freshness update requires a card ID")
	}
	if !validFreshness(freshness) {
		return terr.New(terr.CodeInvalidRequest, fmt.Sprintf("unknown freshness %q", freshness))
	}
	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return classify("begin freshness update", err)
	}
	defer rollback(tx)

	sc, found, err := loadStored(ctx, tx, cardID)
	if err != nil {
		return classify("load card for freshness", err)
	}
	if !found {
		return terr.New(terr.CodeNotFound, fmt.Sprintf("card %s not found", cardID))
	}
	sc.Card.Provenance.Freshness = freshness
	sc.Card.Provenance.DriftReason = driftReason
	sc.Card.Provenance.UpdatedAt = time.Now().UTC()
	if err := putCard(ctx, tx, sc); err != nil {
		return classify(fmt.Sprintf("write freshness for card %s", cardID), err)
	}
	if err := tx.Commit(); err != nil {
		return classify("commit freshness update", err)
	}
	return nil
}

// ListCards returns active (non-superseded) cards, most recently updated first. A non-empty
// filter.Tier restricts the result to that tier. Stale cards are omitted unless filter.IncludeStale is
// set. Limit defaults to 100 and is capped at 1000. Offset skips that many rows.
func (s *SQLiteStore) ListCards(ctx context.Context, filter model.CardFilter) ([]model.Card, error) {
	if filter.Tier != "" && !validTier(filter.Tier) {
		return nil, terr.New(terr.CodeInvalidRequest, fmt.Sprintf("unknown tier %q", filter.Tier))
	}
	limit := filter.Limit
	switch {
	case limit <= 0:
		limit = listLimitDefault
	case limit > listLimitMax:
		limit = listLimitMax
	}
	offset := max(filter.Offset, 0)

	stored, err := s.queryStored(ctx,
		`SELECT body FROM cards
		WHERE (superseded_by IS NULL OR superseded_by = '')
			AND (? = '' OR tier = ?)
			AND (? = 1 OR freshness != 'stale')
		ORDER BY updated_at DESC, id
		LIMIT ? OFFSET ?`,
		string(filter.Tier), string(filter.Tier), boolInt(filter.IncludeStale), limit, offset)
	if err != nil {
		return nil, classify("list cards", err)
	}
	return cardsOf(stored), nil
}

// validateCard rejects cards that cannot be stored: an empty ID, an unknown tier or freshness, an empty
// source, or negative counters.
func validateCard(card model.Card) error {
	if strings.TrimSpace(card.ID) == "" {
		return terr.New(terr.CodeInvalidRequest, "card id is required")
	}
	if !validTier(card.Tier) {
		return terr.New(terr.CodeInvalidRequest, fmt.Sprintf("card %s: tier must be verified, draft, or mined, got %q", card.ID, card.Tier))
	}
	if strings.TrimSpace(string(card.Source)) == "" {
		return terr.New(terr.CodeInvalidRequest, fmt.Sprintf("card %s: source is required", card.ID))
	}
	if card.Provenance.Freshness != "" && !validFreshness(card.Provenance.Freshness) {
		return terr.New(terr.CodeInvalidRequest, fmt.Sprintf("card %s: unknown freshness %q", card.ID, card.Provenance.Freshness))
	}
	if card.Provenance.WorkedCount < 0 || card.Provenance.FailedCount < 0 {
		return terr.New(terr.CodeInvalidRequest, fmt.Sprintf("card %s: outcome counters must be >= 0", card.ID))
	}
	return nil
}

// validateAnchors rejects anchors without a role or path, and anchors that name a different card.
func validateAnchors(cardID string, anchors []model.Anchor) error {
	for i, a := range anchors {
		if a.CardID != "" && a.CardID != cardID {
			return terr.New(terr.CodeInvalidRequest, fmt.Sprintf("anchor %d belongs to card %s, not %s", i, a.CardID, cardID))
		}
		if strings.TrimSpace(string(a.Role)) == "" || strings.TrimSpace(a.Path) == "" {
			return terr.New(terr.CodeInvalidRequest, fmt.Sprintf("anchor %d of card %s needs a role and a path", i, cardID))
		}
	}
	return nil
}

// validTier reports whether t is one of the three trust tiers.
func validTier(t model.Tier) bool {
	switch t {
	case model.TierVerified, model.TierDraft, model.TierMined:
		return true
	}
	return false
}

// validFreshness reports whether f is one of the three freshness states.
func validFreshness(f model.Freshness) bool {
	switch f {
	case model.FreshnessFresh, model.FreshnessDrifted, model.FreshnessStale:
		return true
	}
	return false
}

// validOutcome reports whether r is one of the four recordable outcomes.
func validOutcome(r model.OutcomeResult) bool {
	switch r {
	case model.OutcomeWorked, model.OutcomeFailed, model.OutcomeStale, model.OutcomeDidNotApply:
		return true
	}
	return false
}

// prepareCard returns a copy of card with freshness defaulted to fresh, zero timestamps replaced by
// now, and every timestamp converted to UTC.
func prepareCard(card model.Card, now time.Time) model.Card {
	out := card
	if out.Provenance.Freshness == "" {
		out.Provenance.Freshness = model.FreshnessFresh
	}
	out.Provenance.CreatedAt = utcOr(out.Provenance.CreatedAt, now)
	out.Provenance.UpdatedAt = utcOr(out.Provenance.UpdatedAt, now)
	if !out.Provenance.LastVerifiedAt.IsZero() {
		out.Provenance.LastVerifiedAt = out.Provenance.LastVerifiedAt.UTC()
	}
	return out
}

// utcOr returns t in UTC, or fallback when t is the zero time.
func utcOr(t, fallback time.Time) time.Time {
	if t.IsZero() {
		return fallback
	}
	return t.UTC()
}

// resolveDoc returns doc as a searchDoc, or the document derived from card and anchors when doc is empty.
func resolveDoc(doc model.SearchDocument, card model.Card, anchors []model.Anchor) searchDoc {
	if doc == (model.SearchDocument{}) {
		return deriveDoc(card, anchors)
	}
	return searchDoc(doc)
}

// anchorsFor returns copies of anchors bound to cardID.
func anchorsFor(cardID string, anchors []model.Anchor) []model.Anchor {
	out := make([]model.Anchor, 0, len(anchors))
	for _, a := range anchors {
		a.CardID = cardID
		out = append(out, a)
	}
	return out
}

// uniqueAnchors drops repeated (role, path, symbol) anchors and keeps the first occurrence.
func uniqueAnchors(anchors []model.Anchor) []model.Anchor {
	type anchorKey struct {
		role   model.AnchorRole
		path   string
		symbol string
	}
	seen := make(map[anchorKey]struct{}, len(anchors))
	out := make([]model.Anchor, 0, len(anchors))
	for _, a := range anchors {
		key := anchorKey{role: a.Role, path: a.Path, symbol: a.Symbol}
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, a)
	}
	return out
}

// findDuplicate returns the active card that an incoming record should be merged into, if any. A
// non-empty PatchID matches first. Failing that, an exact FPApp matches when the tier and source also match.
func findDuplicate(ctx context.Context, q dbtx, card model.Card) (storedCard, bool, error) {
	if card.Provenance.PatchID != "" {
		id, found, err := findActiveByPatch(ctx, q, card.Provenance.PatchID)
		if err != nil {
			return storedCard{}, false, err
		}
		if found {
			return loadStored(ctx, q, id)
		}
	}
	if card.Signature.FPApp == "" {
		return storedCard{}, false, nil
	}
	var id string
	err := q.QueryRowContext(ctx,
		`SELECT id FROM cards
		WHERE fp_app = ? AND tier = ? AND source = ? AND (superseded_by IS NULL OR superseded_by = '')
		ORDER BY updated_at DESC, id LIMIT 1`,
		card.Signature.FPApp, string(card.Tier), string(card.Source)).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return storedCard{}, false, nil
	}
	if err != nil {
		return storedCard{}, false, fmt.Errorf("find card by fingerprint: %w", err)
	}
	return loadStored(ctx, q, id)
}

// findActiveByPatch returns the ID of the active card that holds patchID, if any.
func findActiveByPatch(ctx context.Context, q dbtx, patchID string) (string, bool, error) {
	var id string
	err := q.QueryRowContext(ctx,
		`SELECT id FROM cards
		WHERE patch_id = ? AND patch_id != '' AND (superseded_by IS NULL OR superseded_by = '')
		LIMIT 1`, patchID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("find card by patch id: %w", err)
	}
	return id, true, nil
}

// mergeCard applies a deduplicated record to the stored card it matched. The stored PatchID and
// created_at win. The merged lists are capped by safety.EnforceCaps, so repeated merges cannot grow a card past
// its field caps. worked_count is never raised by a merge: only feedback that a card worked raises trust, so the
// count keeps the larger of the stored and incoming values. last_verified_at becomes now.
func mergeCard(stored, incoming model.Card, now time.Time) model.Card {
	out := stored
	out.Tier = higherTier(stored.Tier, incoming.Tier)
	out.Title = firstNonEmpty(incoming.Title, stored.Title)
	out.RootCause = firstNonEmpty(incoming.RootCause, stored.RootCause)
	out.FixPattern = firstNonEmpty(incoming.FixPattern, stored.FixPattern)
	out.Verify = model.Verify{
		Repro:   firstNonEmpty(incoming.Verify.Repro, stored.Verify.Repro),
		Confirm: firstNonEmpty(incoming.Verify.Confirm, stored.Verify.Confirm),
	}
	out.DeadEnds = unionStrings(stored.DeadEnds, incoming.DeadEnds)
	out.BlastRadius = unionStrings(stored.BlastRadius, incoming.BlastRadius)
	out.Signature = mergeSignature(stored.Signature, incoming.Signature)
	out.Provenance.FixCommit = firstNonEmpty(incoming.Provenance.FixCommit, stored.Provenance.FixCommit)
	out.Provenance.InducingCommit = firstNonEmpty(incoming.Provenance.InducingCommit, stored.Provenance.InducingCommit)
	out.Provenance.WorkedCount = max(stored.Provenance.WorkedCount, incoming.Provenance.WorkedCount)
	out.Provenance.LastVerifiedAt = now
	out.Provenance.UpdatedAt = now
	safety.EnforceCaps(&out)
	return out
}

// mergeSignature keeps the stored fingerprints and fills the rest from the incoming signature.
func mergeSignature(stored, incoming model.Signature) model.Signature {
	out := stored
	if out.AlgoVersion == 0 {
		out.AlgoVersion = incoming.AlgoVersion
	}
	out.FPApp = firstNonEmpty(stored.FPApp, incoming.FPApp)
	out.FPAll = firstNonEmpty(stored.FPAll, incoming.FPAll)
	out.DiagCode = firstNonEmpty(incoming.DiagCode, stored.DiagCode)
	out.ErrorPattern = firstNonEmpty(incoming.ErrorPattern, stored.ErrorPattern)
	out.Category = firstNonEmpty(incoming.Category, stored.Category)
	out.Files = unionStrings(stored.Files, incoming.Files)
	out.Symbols = unionStrings(stored.Symbols, incoming.Symbols)
	return out
}

// mergeDoc replaces each stored search field that the incoming document fills.
func mergeDoc(stored, incoming searchDoc) searchDoc {
	return searchDoc{
		Signature: firstNonEmpty(incoming.Signature, stored.Signature),
		Symbols:   firstNonEmpty(incoming.Symbols, stored.Symbols),
		Files:     firstNonEmpty(incoming.Files, stored.Files),
		Text:      firstNonEmpty(incoming.Text, stored.Text),
	}
}

// higherTier returns whichever of a and b has the larger trust prior.
func higherTier(a, b model.Tier) model.Tier {
	if model.TierPrior(b) > model.TierPrior(a) {
		return b
	}
	return a
}

// firstNonEmpty returns a when it is non-empty, otherwise b.
func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// unionStrings returns the non-empty values of a followed by the values of b that a lacks, keeping order.
func unionStrings(a, b []string) []string {
	seen := make(map[string]struct{}, len(a)+len(b))
	var out []string
	for _, v := range slices.Concat(a, b) {
		if v == "" {
			continue
		}
		if _, dup := seen[v]; dup {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	return out
}

// writeCard stores sc, replaces its anchors with the given set, and syncs its search indexes.
func writeCard(ctx context.Context, q dbtx, sc storedCard, anchors []model.Anchor) error {
	if err := putCard(ctx, q, sc); err != nil {
		return err
	}
	if err := replaceAnchors(ctx, q, sc.Card.ID, anchors); err != nil {
		return err
	}
	return syncIndex(ctx, q, sc)
}

// putCard writes the cards row for sc. The indexed columns mirror the body and are written from it.
func putCard(ctx context.Context, q dbtx, sc storedCard) error {
	body, err := json.Marshal(sc)
	if err != nil {
		return fmt.Errorf("encode card %s: %w", sc.Card.ID, err)
	}
	c := sc.Card
	if _, err := q.ExecContext(ctx, upsertCardSQL,
		c.ID, string(c.Tier), string(c.Source), c.Signature.AlgoVersion, c.Signature.FPApp, c.Signature.FPAll,
		c.Signature.DiagCode, c.Signature.Category, c.Provenance.PatchID, c.Provenance.FixCommit,
		c.Provenance.InducingCommit, c.Provenance.SupersededBy, c.Provenance.WorkedCount, c.Provenance.FailedCount,
		string(c.Provenance.Freshness), c.Provenance.DriftReason, c.Provenance.CreatedAt.UnixNano(),
		c.Provenance.UpdatedAt.UnixNano(), string(body)); err != nil {
		return fmt.Errorf("write card %s: %w", c.ID, err)
	}
	return nil
}

// replaceAnchors deletes the anchors of cardID and inserts anchors in their place.
func replaceAnchors(ctx context.Context, q dbtx, cardID string, anchors []model.Anchor) error {
	if _, err := q.ExecContext(ctx, "DELETE FROM anchors WHERE card_id = ?", cardID); err != nil {
		return fmt.Errorf("clear anchors of card %s: %w", cardID, err)
	}
	for _, a := range uniqueAnchors(anchors) {
		if _, err := q.ExecContext(ctx,
			"INSERT INTO anchors (card_id, role, path, symbol, line_hash) VALUES (?, ?, ?, ?, ?)",
			cardID, string(a.Role), a.Path, a.Symbol, a.LineHash); err != nil {
			return fmt.Errorf("insert anchor for card %s: %w", cardID, err)
		}
	}
	return nil
}

// syncIndex makes the derived index rows of sc match its state. The card's stable rowid comes from
// card_fts_map. Index rows are deleted and reinserted, so a superseded card loses its rows and its
// card_fts_map entry, and an active card gets fresh rows from its search document.
func syncIndex(ctx context.Context, q dbtx, sc storedCard) error {
	id := sc.Card.ID
	var rowid int64
	mapped := true
	err := q.QueryRowContext(ctx, "SELECT rowid FROM card_fts_map WHERE card_id = ?", id).Scan(&rowid)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		mapped = false
	case err != nil:
		return fmt.Errorf("look up index row for card %s: %w", id, err)
	}
	if mapped {
		if _, err := q.ExecContext(ctx, "DELETE FROM cards_fts WHERE rowid = ?", rowid); err != nil {
			return fmt.Errorf("delete full-text row for card %s: %w", id, err)
		}
		if _, err := q.ExecContext(ctx, "DELETE FROM cards_tri WHERE rowid = ?", rowid); err != nil {
			return fmt.Errorf("delete trigram row for card %s: %w", id, err)
		}
	}
	if !sc.active() {
		if mapped {
			if _, err := q.ExecContext(ctx, "DELETE FROM card_fts_map WHERE rowid = ?", rowid); err != nil {
				return fmt.Errorf("delete index map row for card %s: %w", id, err)
			}
		}
		return nil
	}
	if !mapped {
		res, err := q.ExecContext(ctx, "INSERT INTO card_fts_map (card_id) VALUES (?)", id)
		if err != nil {
			return fmt.Errorf("allocate index row for card %s: %w", id, err)
		}
		rowid, err = res.LastInsertId()
		if err != nil {
			return fmt.Errorf("read index row for card %s: %w", id, err)
		}
	}
	return insertSearchRows(ctx, q, rowid, sc.Doc)
}

// insertSearchRows inserts one document into the contentless FTS5 table and the trigram table under rowid.
func insertSearchRows(ctx context.Context, q dbtx, rowid int64, doc searchDoc) error {
	if _, err := q.ExecContext(ctx,
		"INSERT INTO cards_fts (rowid, signature, symbols, files, text) VALUES (?, ?, ?, ?, ?)",
		rowid, doc.Signature, doc.Symbols, doc.Files, doc.Text); err != nil {
		return fmt.Errorf("index card %d for full-text search: %w", rowid, err)
	}
	if _, err := q.ExecContext(ctx,
		"INSERT INTO cards_tri (rowid, signature, symbols) VALUES (?, ?, ?)",
		rowid, doc.Signature, doc.Symbols); err != nil {
		return fmt.Errorf("index card %d for trigram search: %w", rowid, err)
	}
	return nil
}

// loadStored reads and decodes the card with id. found is false when no such card exists.
func loadStored(ctx context.Context, q dbtx, id string) (storedCard, bool, error) {
	var body string
	err := q.QueryRowContext(ctx, "SELECT body FROM cards WHERE id = ?", id).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return storedCard{}, false, nil
	}
	if err != nil {
		return storedCard{}, false, fmt.Errorf("read card %s: %w", id, err)
	}
	var sc storedCard
	if err := json.Unmarshal([]byte(body), &sc); err != nil {
		return storedCard{}, false, fmt.Errorf("decode card %s: %w", id, err)
	}
	return sc, true, nil
}

// loadAnchors returns the anchors of cardID in a stable order.
func loadAnchors(ctx context.Context, q dbtx, cardID string) ([]model.Anchor, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT card_id, role, path, symbol, line_hash FROM anchors
		WHERE card_id = ? ORDER BY role, path, symbol, line_hash`, cardID)
	if err != nil {
		return nil, fmt.Errorf("query anchors of card %s: %w", cardID, err)
	}
	defer closeRows(rows)
	var out []model.Anchor
	for rows.Next() {
		var a model.Anchor
		var role string
		if err := rows.Scan(&a.CardID, &role, &a.Path, &a.Symbol, &a.LineHash); err != nil {
			return nil, fmt.Errorf("scan anchor of card %s: %w", cardID, err)
		}
		a.Role = model.AnchorRole(role)
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate anchors of card %s: %w", cardID, err)
	}
	return out, nil
}

// loadOutcomes returns the outcome history of cardID in recording order. A database older than schema version 2 has no
// note column, which a read-only open can still meet.
func loadOutcomes(ctx context.Context, q dbtx, cardID string, withNote bool) ([]model.Outcome, error) {
	noteColumn := "NULL"
	if withNote {
		noteColumn = "note"
	}
	rows, err := q.QueryContext(ctx,
		"SELECT card_id, at, result, run_ref, COALESCE("+noteColumn+", '') FROM outcomes WHERE card_id = ? ORDER BY id", cardID)
	if err != nil {
		return nil, fmt.Errorf("query outcomes of card %s: %w", cardID, err)
	}
	defer closeRows(rows)
	var out []model.Outcome
	for rows.Next() {
		var o model.Outcome
		var at int64
		var result string
		if err := rows.Scan(&o.CardID, &at, &result, &o.RunRef, &o.Note); err != nil {
			return nil, fmt.Errorf("scan outcome of card %s: %w", cardID, err)
		}
		o.At = time.Unix(0, at).UTC()
		o.Result = model.OutcomeResult(result)
		out = append(out, o)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate outcomes of card %s: %w", cardID, err)
	}
	return out, nil
}
