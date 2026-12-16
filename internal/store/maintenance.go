// Package store maintains the derived FTS5 indexes: integrity verification, rebuilds from the
// authoritative cards table, and store statistics.
package store

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/webtile-oss/track/internal/model"
	"github.com/webtile-oss/track/internal/terr"
)

// CheckIntegrity runs PRAGMA quick_check and verifies the derived indexes: the FTS5 integrity-check on
// cards_fts and cards_tri, and that each table holds exactly one row per active card. It returns
// terr.CodeInternal on failure. Open runs the same checks and rebuilds the indexes when they fail.
func (s *SQLiteStore) CheckIntegrity(ctx context.Context) error {
	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return classify("begin integrity check", err)
	}
	defer rollback(tx)
	if err := quickCheck(ctx, tx); err != nil {
		return terr.Wrap(terr.CodeInternal, "PRAGMA quick_check failed", err)
	}
	if err := verifyIndexes(ctx, tx); err != nil {
		return terr.Wrap(terr.CodeInternal, "derived index check failed", err)
	}
	return nil
}

// RebuildIndexes drops the derived FTS5 tables and recreates them from the cards table in one write
// transaction. The card_fts_map rows of active cards keep their rowids, and rows for superseded cards
// are removed. The FTS5 'rebuild' command cannot be used because it is rejected on contentless tables.
func (s *SQLiteStore) RebuildIndexes(ctx context.Context) error {
	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return classify("begin index rebuild", err)
	}
	defer rollback(tx)

	for _, stmt := range ftsDropStatements {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return classify("drop derived index", err)
		}
	}
	for _, stmt := range ftsCreateStatements {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return classify("create derived index", err)
		}
	}
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM card_fts_map WHERE card_id NOT IN (
			SELECT id FROM cards WHERE superseded_by IS NULL OR superseded_by = ''
		)`); err != nil {
		return classify("prune index map", err)
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT OR IGNORE INTO card_fts_map (card_id)
		SELECT id FROM cards WHERE superseded_by IS NULL OR superseded_by = '' ORDER BY id`); err != nil {
		return classify("allocate index map", err)
	}

	indexed, err := loadIndexedBodies(ctx, tx)
	if err != nil {
		return classify("read cards for index rebuild", err)
	}
	for _, row := range indexed {
		if err := insertSearchRows(ctx, tx, row.rowid, row.stored.Doc); err != nil {
			return classify("index card for rebuild", err)
		}
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO cards_fts (cards_fts) VALUES ('optimize')"); err != nil {
		return classify("optimize full-text index", err)
	}
	if err := tx.Commit(); err != nil {
		return classify("commit index rebuild", err)
	}
	return nil
}

// indexedRow pairs an active card's index rowid with its stored document.
type indexedRow struct {
	rowid  int64
	stored storedCard
}

// loadIndexedBodies reads every mapped card in rowid order. The rows are collected before any index
// insert, so the read cursor is closed before writes begin on the same transaction.
func loadIndexedBodies(ctx context.Context, q dbtx) ([]indexedRow, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT m.rowid, c.body FROM card_fts_map AS m
		JOIN cards AS c ON c.id = m.card_id
		ORDER BY m.rowid`)
	if err != nil {
		return nil, fmt.Errorf("query indexed cards: %w", err)
	}
	defer closeRows(rows)
	var out []indexedRow
	for rows.Next() {
		var row indexedRow
		var body string
		if err := rows.Scan(&row.rowid, &body); err != nil {
			return nil, fmt.Errorf("scan indexed card: %w", err)
		}
		if err := json.Unmarshal([]byte(body), &row.stored); err != nil {
			return nil, fmt.Errorf("decode indexed card: %w", err)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate indexed cards: %w", err)
	}
	return out, nil
}

// Stats reports card counts by tier and freshness over active cards, quarantine and co-change counts,
// the database size in bytes (page_count times page_size), and the schema version.
func (s *SQLiteStore) Stats(ctx context.Context) (model.StoreStats, error) {
	var st model.StoreStats
	if err := s.reader.QueryRowContext(ctx,
		`SELECT COUNT(*),
			COALESCE(SUM(tier = 'verified'), 0),
			COALESCE(SUM(tier = 'draft'), 0),
			COALESCE(SUM(tier = 'mined'), 0),
			COALESCE(SUM(freshness = 'stale'), 0)
		FROM cards WHERE superseded_by IS NULL OR superseded_by = ''`,
	).Scan(&st.TotalCards, &st.VerifiedCards, &st.DraftCards, &st.MinedCards, &st.StaleCards); err != nil {
		return model.StoreStats{}, classify("count cards", err)
	}
	if err := s.reader.QueryRowContext(ctx, "SELECT COUNT(*) FROM quarantine").Scan(&st.QuarantineCount); err != nil {
		return model.StoreStats{}, classify("count quarantine", err)
	}
	if err := s.reader.QueryRowContext(ctx, "SELECT COUNT(*) FROM cochange").Scan(&st.CoChangeEdges); err != nil {
		return model.StoreStats{}, classify("count co-change edges", err)
	}
	var pages, pageSize int64
	if err := s.reader.QueryRowContext(ctx, "PRAGMA page_count").Scan(&pages); err != nil {
		return model.StoreStats{}, classify("read page count", err)
	}
	if err := s.reader.QueryRowContext(ctx, "PRAGMA page_size").Scan(&pageSize); err != nil {
		return model.StoreStats{}, classify("read page size", err)
	}
	st.DBBytes = pages * pageSize
	if err := s.reader.QueryRowContext(ctx, "PRAGMA user_version").Scan(&st.SchemaVersion); err != nil {
		return model.StoreStats{}, classify("read schema version", err)
	}
	return st, nil
}

// quickCheck runs PRAGMA quick_check and fails unless its first result is "ok".
func quickCheck(ctx context.Context, q dbtx) error {
	var result string
	if err := q.QueryRowContext(ctx, "PRAGMA quick_check").Scan(&result); err != nil {
		return fmt.Errorf("run quick_check: %w", err)
	}
	if result != "ok" {
		return fmt.Errorf("%w: quick_check reported %q", errIndexDamage, result)
	}
	return nil
}

// verifyIndexes checks the derived indexes against the cards table. The FTS5 integrity-check
// command is an INSERT, so q must be a write transaction. The command verifies the index structure only:
// a contentless table has no stored text to compare against. Row counts then confirm that each
// index holds exactly the active cards, which catches rows lost or added outside the write path.
func verifyIndexes(ctx context.Context, q dbtx) error {
	if _, err := q.ExecContext(ctx, "INSERT INTO cards_fts (cards_fts) VALUES ('integrity-check')"); err != nil {
		return fmt.Errorf("FTS5 integrity-check on cards_fts: %w", err)
	}
	if _, err := q.ExecContext(ctx, "INSERT INTO cards_tri (cards_tri) VALUES ('integrity-check')"); err != nil {
		return fmt.Errorf("FTS5 integrity-check on cards_tri: %w", err)
	}
	return verifyIndexCounts(ctx, q)
}

// verifyIndexCounts checks with reads only that each derived index holds exactly the active cards.
func verifyIndexCounts(ctx context.Context, q dbtx) error {
	var active, mapped, mappedActive, fts, tri int
	counts := []struct {
		query string
		dst   *int
	}{
		{`SELECT COUNT(*) FROM cards WHERE superseded_by IS NULL OR superseded_by = ''`, &active},
		{`SELECT COUNT(*) FROM card_fts_map`, &mapped},
		{`SELECT COUNT(*) FROM card_fts_map AS m JOIN cards AS c ON c.id = m.card_id
			WHERE c.superseded_by IS NULL OR c.superseded_by = ''`, &mappedActive},
		{`SELECT COUNT(*) FROM cards_fts`, &fts},
		{`SELECT COUNT(*) FROM cards_tri`, &tri},
	}
	for _, c := range counts {
		if err := q.QueryRowContext(ctx, c.query).Scan(c.dst); err != nil {
			return fmt.Errorf("count derived index rows: %w", err)
		}
	}
	if active != mapped || mapped != mappedActive || fts != mapped || tri != mapped {
		return fmt.Errorf("%w: derived index drift: %d active cards, %d mapped, %d mapped active, %d full-text rows, %d trigram rows",
			errIndexDamage, active, mapped, mappedActive, fts, tri)
	}
	return nil
}
