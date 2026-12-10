// Package store exports and imports Pattern Cards as deterministic JSON Lines.
package store

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"time"

	"github.com/webtile-oss/track/internal/model"
	"github.com/webtile-oss/track/internal/terr"
)

// maxJSONLLine bounds one JSONL record during import. Records carry a full card, so the limit is
// generous, and a longer line fails the whole import rather than being truncated.
const maxJSONLLine = 8 << 20

// jsonlRecord is one exported card: the Pattern Card, its anchors, and the search document it was indexed with.
type jsonlRecord struct {
	Card    model.Card     `json:"card"`
	Anchors []model.Anchor `json:"anchors,omitempty"`
	Doc     searchDoc      `json:"doc"`
}

// importOutcome classifies one imported record.
type importOutcome int

const (
	importedRecord importOutcome = iota
	duplicateRecord
	skippedRecord
)

// ExportJSONL writes every card, including superseded cards, as one JSON object per line, ordered by
// card ID. Each line holds the card, its anchors ordered by role, path, symbol, and line hash, and its
// search document. Outcome history is not exported. The output is byte-stable for an unchanged store,
// so export, import, and export again reproduce the same bytes. It returns the number of cards written.
func (s *SQLiteStore) ExportJSONL(ctx context.Context, w io.Writer) (int, error) {
	tx, err := s.reader.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return 0, classify("begin export", err)
	}
	defer rollback(tx)

	anchors, err := loadAllAnchors(ctx, tx)
	if err != nil {
		return 0, classify("read anchors for export", err)
	}
	rows, err := tx.QueryContext(ctx, "SELECT body FROM cards ORDER BY id")
	if err != nil {
		return 0, classify("query cards for export", err)
	}
	defer closeRows(rows)

	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	count := 0
	for rows.Next() {
		var body string
		if err := rows.Scan(&body); err != nil {
			return count, classify("scan card for export", err)
		}
		var sc storedCard
		if err := json.Unmarshal([]byte(body), &sc); err != nil {
			return count, classify("decode card for export", err)
		}
		rec := jsonlRecord{Card: sc.Card, Anchors: anchors[sc.Card.ID], Doc: sc.Doc}
		if err := enc.Encode(rec); err != nil {
			return count, fmt.Errorf("write card %s: %w", sc.Card.ID, err)
		}
		count++
	}
	if err := rows.Err(); err != nil {
		return count, classify("iterate cards for export", err)
	}
	return count, nil
}

// loadAllAnchors returns the anchors of every card keyed by card ID, each list ordered by role, path,
// symbol, and line hash.
func loadAllAnchors(ctx context.Context, q dbtx) (map[string][]model.Anchor, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT card_id, role, path, symbol, line_hash FROM anchors
		ORDER BY card_id, role, path, symbol, line_hash`)
	if err != nil {
		return nil, fmt.Errorf("query anchors: %w", err)
	}
	defer closeRows(rows)
	out := make(map[string][]model.Anchor)
	for rows.Next() {
		var a model.Anchor
		var role string
		if err := rows.Scan(&a.CardID, &role, &a.Path, &a.Symbol, &a.LineHash); err != nil {
			return nil, fmt.Errorf("scan anchor: %w", err)
		}
		a.Role = model.AnchorRole(role)
		out[a.CardID] = append(out[a.CardID], a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate anchors: %w", err)
	}
	return out, nil
}

// ImportJSONL reads JSON Lines produced by ExportJSONL and stores the cards in one write transaction.
// Blank lines are ignored. A line that does not parse, or that fails card validation, is counted as
// skipped. A record is counted as deduplicated when its ID already exists, or when its patch ID belongs
// to an active card. The existing card is kept in both cases, so re-importing the same file changes
// nothing. Missing timestamps are set to now and a missing search document is derived. A line longer
// than 8 MiB, or a read failure, fails the whole import and stores nothing.
func (s *SQLiteStore) ImportJSONL(ctx context.Context, r io.Reader) (model.ImportStats, error) {
	var stats model.ImportStats
	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return stats, classify("begin import", err)
	}
	defer rollback(tx)

	now := time.Now().UTC()
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64<<10), maxJSONLLine)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var rec jsonlRecord
		if err := json.Unmarshal(line, &rec); err != nil {
			stats.Skipped++
			continue
		}
		outcome, err := importRecord(ctx, tx, rec, now)
		if err != nil {
			return model.ImportStats{}, classify(fmt.Sprintf("import card %s", rec.Card.ID), err)
		}
		switch outcome {
		case importedRecord:
			stats.Imported++
		case duplicateRecord:
			stats.Deduplicated++
		case skippedRecord:
			stats.Skipped++
		}
	}
	if err := scanner.Err(); err != nil {
		return model.ImportStats{}, terr.Wrap(terr.CodeInvalidRequest, "read JSONL import (each line is limited to 8 MiB)", err)
	}
	if err := tx.Commit(); err != nil {
		return model.ImportStats{}, classify("commit import", err)
	}
	return stats, nil
}

// recordIsValid reports whether rec's card and anchors pass validation.
func recordIsValid(rec jsonlRecord) bool {
	return validateCard(rec.Card) == nil && validateAnchors(rec.Card.ID, rec.Anchors) == nil
}

// untrustedImportCard returns card with every trust field that an imported file may not assert reset to its
// untrusted state. The source becomes import, a verified tier is clamped to draft, the outcome counters and
// last_verified_at are zeroed, and freshness becomes fresh with no drift reason. An imported file is teammate
// input, so trust is earned in this store by feedback, never claimed by the file. Supersession is kept as written.
func untrustedImportCard(card model.Card) model.Card {
	out := card
	out.Source = model.SourceImport
	if out.Tier == model.TierVerified {
		out.Tier = model.TierDraft
	}
	out.Provenance.WorkedCount = 0
	out.Provenance.FailedCount = 0
	out.Provenance.LastVerifiedAt = time.Time{}
	out.Provenance.Freshness = model.FreshnessFresh
	out.Provenance.DriftReason = ""
	return out
}

// importRecord stores one record inside tx and reports what happened to it. Validation failures are
// skipped, not errors. Only database failures are returned as errors.
func importRecord(ctx context.Context, tx *sql.Tx, rec jsonlRecord, now time.Time) (importOutcome, error) {
	if !recordIsValid(rec) {
		return skippedRecord, nil
	}
	var exists int
	err := tx.QueryRowContext(ctx, "SELECT 1 FROM cards WHERE id = ?", rec.Card.ID).Scan(&exists)
	switch {
	case err == nil:
		return duplicateRecord, nil
	case err != sql.ErrNoRows:
		return skippedRecord, fmt.Errorf("check card %s: %w", rec.Card.ID, err)
	}
	if rec.Card.Provenance.SupersededBy == "" && rec.Card.Provenance.PatchID != "" {
		_, taken, err := findActiveByPatch(ctx, tx, rec.Card.Provenance.PatchID)
		if err != nil {
			return skippedRecord, err
		}
		if taken {
			return duplicateRecord, nil
		}
	}
	card := prepareCard(untrustedImportCard(rec.Card), now)
	anchors := anchorsFor(card.ID, rec.Anchors)
	next := storedCard{Card: card, Doc: resolveDoc(model.SearchDocument(rec.Doc), card, anchors)}
	if err := writeCard(ctx, tx, next, anchors); err != nil {
		return skippedRecord, err
	}
	return importedRecord, nil
}
