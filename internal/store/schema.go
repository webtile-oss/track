// Package store holds the SQLite schema for webtile-track Pattern Card databases.
package store

import (
	"slices"

	"github.com/webtile-oss/track/internal/model"
)

// tableStatements create the authoritative tables and their secondary indexes. The cards table is
// the single source of truth; every other index is derived from it.
var tableStatements = []string{
	`CREATE TABLE IF NOT EXISTS cards (
	id TEXT PRIMARY KEY,
	tier TEXT NOT NULL,
	source TEXT NOT NULL,
	algo_version INTEGER NOT NULL,
	fp_app TEXT NOT NULL,
	fp_all TEXT NOT NULL,
	diag_code TEXT,
	category TEXT,
	patch_id TEXT,
	fix_commit TEXT,
	inducing TEXT,
	superseded_by TEXT,
	worked INTEGER NOT NULL DEFAULT 0,
	failed INTEGER NOT NULL DEFAULT 0,
	freshness TEXT NOT NULL DEFAULT 'fresh',
	drift_reason TEXT,
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL,
	body TEXT NOT NULL
)`,
	`CREATE UNIQUE INDEX IF NOT EXISTS cards_patch_id_active ON cards(patch_id)
	WHERE patch_id IS NOT NULL AND patch_id != '' AND (superseded_by IS NULL OR superseded_by = '')`,
	`CREATE INDEX IF NOT EXISTS cards_fp_app ON cards(fp_app)`,
	`CREATE INDEX IF NOT EXISTS cards_fp_all ON cards(fp_all)`,
	`CREATE INDEX IF NOT EXISTS cards_diag_code ON cards(diag_code)`,
	`CREATE INDEX IF NOT EXISTS cards_tier ON cards(tier)`,
	`CREATE INDEX IF NOT EXISTS cards_freshness ON cards(freshness)`,
	`CREATE TABLE IF NOT EXISTS anchors (
	card_id TEXT NOT NULL REFERENCES cards(id) ON DELETE CASCADE,
	role TEXT NOT NULL,
	path TEXT NOT NULL,
	symbol TEXT,
	line_hash TEXT
)`,
	`CREATE INDEX IF NOT EXISTS anchors_path ON anchors(path)`,
	`CREATE INDEX IF NOT EXISTS anchors_symbol ON anchors(symbol)`,
	// Beyond the specified index list: card lookups and ON DELETE CASCADE need an index on card_id.
	`CREATE INDEX IF NOT EXISTS anchors_card_id ON anchors(card_id)`,
	`CREATE TABLE IF NOT EXISTS outcomes (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	card_id TEXT NOT NULL REFERENCES cards(id) ON DELETE CASCADE,
	at INTEGER NOT NULL,
	result TEXT NOT NULL,
	run_ref TEXT,
	note TEXT
)`,
	// Beyond the specified index list: GetCard reads outcomes by card_id.
	`CREATE INDEX IF NOT EXISTS outcomes_card_id ON outcomes(card_id)`,
	`CREATE TABLE IF NOT EXISTS cochange (
	file_a TEXT NOT NULL,
	file_b TEXT NOT NULL,
	co_count INTEGER NOT NULL,
	rev_count_a INTEGER NOT NULL,
	confidence REAL NOT NULL,
	PRIMARY KEY(file_a, file_b)
)`,
	`CREATE INDEX IF NOT EXISTS cochange_file_a ON cochange(file_a)`,
	`CREATE TABLE IF NOT EXISTS quarantine (
	id TEXT PRIMARY KEY,
	at INTEGER NOT NULL,
	source TEXT NOT NULL,
	reasons TEXT NOT NULL,
	payload TEXT NOT NULL,
	title_hint TEXT
)`,
	// episodes holds the open fail episodes of this repository, so that a daemon restart, or a hook that runs in its own
	// process, still finds the failing run that a later passing run closes. body is JSON that only the engine reads.
	`CREATE TABLE IF NOT EXISTS episodes (
	session_id TEXT NOT NULL,
	command TEXT NOT NULL,
	updated_at INTEGER NOT NULL,
	body TEXT NOT NULL,
	PRIMARY KEY (session_id, command)
)`,
	`CREATE INDEX IF NOT EXISTS episodes_updated_at ON episodes(updated_at)`,
	// card_fts_map gives each active card a stable int64 rowid for the contentless FTS5 tables.
	// Only active (non-superseded) cards have a row here, so the row count equals the indexed document count.
	`CREATE TABLE IF NOT EXISTS card_fts_map (
	rowid INTEGER PRIMARY KEY AUTOINCREMENT,
	card_id TEXT NOT NULL UNIQUE REFERENCES cards(id) ON DELETE CASCADE
)`,
}

// ftsCreateStatements create the derived FTS5 tables. cards_fts and cards_tri are contentless: they
// store only the index, so cards.body is the single stored copy of each card's text. contentless_delete=1
// allows stale rows to be deleted by rowid. The FTS5 'rebuild' command is rejected on contentless tables,
// so RebuildIndexes drops and recreates these tables instead. cards_fts_vocab exposes per-term document
// frequencies for query-time IDF and DF pruning.
var ftsCreateStatements = []string{
	`CREATE VIRTUAL TABLE IF NOT EXISTS cards_fts USING fts5(signature, symbols, files, text, content='', contentless_delete=1, tokenize='unicode61')`,
	`CREATE VIRTUAL TABLE IF NOT EXISTS cards_fts_vocab USING fts5vocab(cards_fts, row)`,
	`CREATE VIRTUAL TABLE IF NOT EXISTS cards_tri USING fts5(signature, symbols, content='', contentless_delete=1, tokenize='trigram')`,
}

// ftsDropStatements remove the derived FTS5 tables. cards_fts_vocab must be dropped before cards_fts,
// because fts5vocab reads the table it names.
var ftsDropStatements = []string{
	`DROP TABLE IF EXISTS cards_fts_vocab`,
	`DROP TABLE IF EXISTS cards_fts`,
	`DROP TABLE IF EXISTS cards_tri`,
}

// schemaStatements is the complete schema applied to a new database. It must stay consistent with
// SchemaVersion: the final statement records SchemaVersion 2 in PRAGMA user_version.
var schemaStatements = slices.Concat(tableStatements, ftsCreateStatements, []string{"PRAGMA user_version = 2"})

// upgradeV1Statements bring a version 1 database to version 2. They add the outcome note column and the episodes table,
// and they reset the freshness that version 1 wrote back after computing it for one checkout. Only a report that a card
// is stale stays: the files of one worktree say nothing about the same card in another worktree of the repository.
var upgradeV1Statements = []string{
	`ALTER TABLE outcomes ADD COLUMN note TEXT`,
	`CREATE TABLE IF NOT EXISTS episodes (
	session_id TEXT NOT NULL,
	command TEXT NOT NULL,
	updated_at INTEGER NOT NULL,
	body TEXT NOT NULL,
	PRIMARY KEY (session_id, command)
)`,
	`CREATE INDEX IF NOT EXISTS episodes_updated_at ON episodes(updated_at)`,
	`UPDATE cards SET freshness = 'fresh', drift_reason = '',
		body = json_remove(json_set(body, '$.card.provenance.freshness', 'fresh'), '$.card.provenance.drift_reason')
		WHERE freshness IN ('stale', 'drifted') AND COALESCE(drift_reason, '') != '` + model.ManualStaleReason + `'`,
	`PRAGMA user_version = 2`,
}
