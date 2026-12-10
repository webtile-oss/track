// Package store implements the per-repository Pattern Card database for webtile-track: a
// single-writer and bounded-reader database/sql pool over modernc.org/sqlite, the authoritative
// cards table, and the derived contentless FTS5 indexes used for tiered retrieval.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/webtile-oss/track/internal/config"
	"github.com/webtile-oss/track/internal/model"
	"github.com/webtile-oss/track/internal/terr"

	// Registers the pure-Go "sqlite" database/sql driver used when Options.DriverName is empty.
	_ "modernc.org/sqlite"
)

// SchemaVersion is the schema revision this build writes to PRAGMA user_version.
const SchemaVersion = 1

// defaultDriverName is the database/sql driver registered by modernc.org/sqlite.
const defaultDriverName = "sqlite"

// Options configures Open. The zero value selects every default.
type Options struct {
	// DriverName is the database/sql driver name. Empty selects "sqlite", the modernc.org/sqlite driver.
	DriverName string
	// MaxReadConns bounds the read-only connection pool. Zero selects config.DefaultMaxReadConns.
	MaxReadConns int
	// BusyTimeoutMs sets SQLite's busy_timeout in milliseconds. Zero selects config.DefaultBusyTimeoutMs.
	BusyTimeoutMs int
}

// SQLiteStore implements model.Store over one SQLite database file. Writes go through a single
// connection in an immediate transaction; reads go through a bounded pool of query-only connections.
type SQLiteStore struct {
	path    string
	writer  *sql.DB
	reader  *sql.DB
	rebuilt bool
}

var _ model.Store = (*SQLiteStore)(nil)

// Open opens or creates the repository database at path. It creates the parent directory with
// mode 0700, applies the schema, runs PRAGMA quick_check, and verifies the derived FTS5 indexes. When
// the index check fails, the indexes are rebuilt from the cards table and RebuiltOnOpen reports true.
// A file that cannot be opened is returned as terr.CodeStoreUnavailable with an actionable hint.
func Open(ctx context.Context, path string, opts Options) (*SQLiteStore, error) {
	if strings.TrimSpace(path) == "" {
		return nil, terr.New(terr.CodeInvalidRequest, "store path is required")
	}
	// The modernc driver drops everything after the first '?' of a plain file name, which would
	// silently open a different file.
	if strings.Contains(path, "?") {
		return nil, terr.New(terr.CodeInvalidRequest, fmt.Sprintf("store path %q must not contain '?'", path))
	}
	driver := opts.DriverName
	if driver == "" {
		driver = defaultDriverName
	}
	maxReads := opts.MaxReadConns
	if maxReads == 0 {
		maxReads = config.DefaultMaxReadConns
	}
	if maxReads < 1 || maxReads > 16 {
		return nil, terr.New(terr.CodeInvalidRequest, fmt.Sprintf("max read conns must be in [1, 16], got %d", maxReads))
	}
	busyMs := opts.BusyTimeoutMs
	if busyMs == 0 {
		busyMs = config.DefaultBusyTimeoutMs
	}
	if busyMs < 0 {
		return nil, terr.New(terr.CodeInvalidRequest, fmt.Sprintf("busy timeout ms must be >= 0, got %d", busyMs))
	}

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, terr.Wrap(terr.CodeStoreUnavailable,
			fmt.Sprintf("create store directory %s: check that its parent exists and is writable", dir), err)
	}

	s := &SQLiteStore{path: path}
	if err := s.open(ctx, driver, maxReads, busyMs); err != nil {
		_ = s.Close()
		return nil, err
	}
	return s, nil
}

// open creates both pools, applies the schema, and runs the open-time integrity checks.
func (s *SQLiteStore) open(ctx context.Context, driver string, maxReads, busyMs int) error {
	writer, err := sql.Open(driver, writerDSN(s.path, busyMs))
	if err != nil {
		return terr.Wrap(terr.CodeStoreUnavailable, fmt.Sprintf("open database driver %q", driver), err)
	}
	writer.SetMaxOpenConns(1)
	writer.SetMaxIdleConns(1)
	s.writer = writer

	reader, err := sql.Open(driver, readerDSN(s.path, busyMs))
	if err != nil {
		return terr.Wrap(terr.CodeStoreUnavailable, fmt.Sprintf("open database driver %q", driver), err)
	}
	reader.SetMaxOpenConns(maxReads)
	reader.SetMaxIdleConns(maxReads)
	s.reader = reader

	if err := s.migrate(ctx); err != nil {
		return openError(s.path, err)
	}
	// quick_check also reads the derived FTS5 shadow tables, so damage there surfaces here as well.
	// A rebuild replaces those tables from cards, and quick_check runs again: if it still fails, the
	// authoritative tables are damaged, which stays fatal.
	if err := s.checkQuick(ctx); err != nil {
		if rebuildErr := s.RebuildIndexes(ctx); rebuildErr != nil {
			return openError(s.path, errors.Join(err, rebuildErr))
		}
		if err := s.checkQuick(ctx); err != nil {
			return err
		}
		s.rebuilt = true
	}
	if err := s.checkIndexes(ctx); err != nil {
		if rebuildErr := s.RebuildIndexes(ctx); rebuildErr != nil {
			return openError(s.path, fmt.Errorf("rebuild derived indexes after integrity failure: %w; rebuild: %w", err, rebuildErr))
		}
		s.rebuilt = true
	}
	return nil
}

// writerDSN returns the DSN for the single write connection. _txlock=immediate makes every write
// transaction take the write lock at BEGIN, which avoids SQLITE_BUSY upgrades mid-transaction.
func writerDSN(path string, busyMs int) string {
	return path + "?" + strings.Join([]string{
		"_txlock=immediate",
		fmt.Sprintf("_pragma=busy_timeout(%d)", busyMs),
		"_pragma=journal_mode(WAL)",
		"_pragma=synchronous(NORMAL)",
		"_pragma=foreign_keys(ON)",
	}, "&")
}

// readerDSN returns the DSN for the read-only pool. query_only makes any write on a reader fail.
func readerDSN(path string, busyMs int) string {
	return path + "?" + strings.Join([]string{
		fmt.Sprintf("_pragma=busy_timeout(%d)", busyMs),
		"_pragma=query_only(ON)",
	}, "&")
}

// migrate creates the schema on a new database and refuses databases written by a newer schema.
func (s *SQLiteStore) migrate(ctx context.Context) error {
	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin schema transaction: %w", err)
	}
	defer rollback(tx)

	var version int
	if err := tx.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return fmt.Errorf("read schema version: %w", err)
	}
	switch {
	case version > SchemaVersion:
		return terr.New(terr.CodeStoreUnavailable,
			fmt.Sprintf("store schema version %d is newer than this build supports (%d): upgrade webtile-track", version, SchemaVersion))
	case version == SchemaVersion:
		return nil
	}
	for _, stmt := range schemaStatements {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("create schema: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit schema: %w", err)
	}
	return nil
}

// checkQuick runs PRAGMA quick_check during Open. Corruption of the authoritative tables cannot be
// repaired from the derived indexes, so it reports STORE_UNAVAILABLE with recovery guidance.
func (s *SQLiteStore) checkQuick(ctx context.Context) error {
	if err := quickCheck(ctx, s.writer); err != nil {
		return terr.Wrap(terr.CodeStoreUnavailable,
			"database failed PRAGMA quick_check: restore the store from a JSONL export, or move the damaged file aside to start empty", err)
	}
	return nil
}

// checkIndexes verifies the derived FTS5 indexes inside a write transaction, because the FTS5
// integrity-check command is an INSERT.
func (s *SQLiteStore) checkIndexes(ctx context.Context) error {
	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin index check: %w", err)
	}
	defer rollback(tx)
	return verifyIndexes(ctx, tx)
}

// openError reports a failure to open the store at path as STORE_UNAVAILABLE. SQLITE_CANTOPEN
// (error 14) gets an operator hint because it hides permission, directory, and lock problems.
func openError(path string, err error) error {
	if _, ok := terr.CodeOf(err); ok {
		return err
	}
	if code, ok := sqliteCode(err); ok && code == sqliteCantOpen {
		return terr.Wrap(terr.CodeStoreUnavailable,
			fmt.Sprintf("open store %s: SQLite cannot open the database file (SQLITE_CANTOPEN, error 14): check that the path names a file in an existing, writable directory, that no other process holds it open, and that the directory is on a local disk", path), err)
	}
	return terr.Wrap(terr.CodeStoreUnavailable, fmt.Sprintf("open store %s", path), err)
}

// RebuiltOnOpen reports whether Open found the derived FTS5 indexes inconsistent with the cards
// table and rebuilt them from the cards table.
func (s *SQLiteStore) RebuiltOnOpen() bool {
	return s.rebuilt
}

// Close releases the write and read pools. Closing an already closed store is a no-op.
func (s *SQLiteStore) Close() error {
	var errs []error
	if s.reader != nil {
		errs = append(errs, s.reader.Close())
	}
	if s.writer != nil {
		errs = append(errs, s.writer.Close())
	}
	return errors.Join(errs...)
}
