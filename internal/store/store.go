// Package store implements the per-repository Pattern Card database for webtile-track: a
// single-writer and bounded-reader database/sql pool over modernc.org/sqlite, the authoritative
// cards table, and the derived contentless FTS5 indexes used for tiered retrieval.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/webtile-oss/track/internal/config"
	"github.com/webtile-oss/track/internal/model"
	"github.com/webtile-oss/track/internal/terr"

	// Registers the pure-Go "sqlite" database/sql driver used when Options.DriverName is empty.
	_ "modernc.org/sqlite"
)

// SchemaVersion is the schema revision this build writes to PRAGMA user_version. Version 2 added the outcome note
// column and the episodes table.
const SchemaVersion = 2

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
	// ReadOnly opens an existing database for reading only, so that a process that may not write to the store
	// directory, such as one inside a read-only sandbox, can still look cards up. The database is neither migrated nor
	// checked by a write, and every write method fails. A database that does not exist yet is created as usual.
	ReadOnly bool
}

// SQLiteStore implements model.Store over one SQLite database file. Writes go through a single
// connection in an immediate transaction; reads go through a bounded pool of query-only connections.
type SQLiteStore struct {
	path    string
	writer  *sql.DB // opens the file read-only when the store was opened read-only
	reader  *sql.DB
	rebuilt bool
	// schema is the PRAGMA user_version of the database. A read-only open can see an older version than SchemaVersion.
	schema int
}

var _ model.Store = (*SQLiteStore)(nil)

// Open opens or creates the repository database at path. It creates the parent directory with
// mode 0700, applies the schema, runs PRAGMA quick_check, and verifies the derived FTS5 indexes. When
// the index check fails, the indexes are rebuilt from the cards table and RebuiltOnOpen reports true.
// Opening a database that is already at SchemaVersion and consistent takes no write lock, so a lookup is not held up
// by a process that is writing. A file that cannot be opened is returned as terr.CodeStoreUnavailable with an
// actionable hint.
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

	readOnly := opts.ReadOnly && fileExists(path)
	if !readOnly {
		dir := filepath.Dir(path)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, terr.Wrap(terr.CodeStoreUnavailable,
				fmt.Sprintf("create store directory %s: check that its parent exists and is writable", dir), err)
		}
	}

	s := &SQLiteStore{path: path}
	var err error
	if readOnly {
		err = s.openReadOnly(ctx, driver, maxReads, busyMs)
	} else {
		err = s.open(ctx, driver, maxReads, busyMs)
	}
	if err != nil {
		_ = s.Close()
		return nil, err
	}
	return s, nil
}

// fileExists reports whether path names an existing file.
func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

// open creates both pools, brings the schema up to date, and runs the open-time integrity checks. Only a database that
// is new or older than SchemaVersion, or whose derived indexes are damaged, takes the write lock.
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
		if !isDamage(err) {
			return openError(s.path, err)
		}
		if rebuildErr := s.RebuildIndexes(ctx); rebuildErr != nil {
			return openError(s.path, errors.Join(err, rebuildErr))
		}
		if err := s.checkQuick(ctx); err != nil {
			return err
		}
		s.rebuilt = true
	}
	if err := s.checkIndexCounts(ctx); err != nil {
		if !isDamage(err) {
			return openError(s.path, err)
		}
		if rebuildErr := s.RebuildIndexes(ctx); rebuildErr != nil {
			return openError(s.path, fmt.Errorf("rebuild derived indexes after integrity failure: %w; rebuild: %w", err, rebuildErr))
		}
		s.rebuilt = true
	}
	return nil
}

// openReadOnly opens an existing database for reading. The reader pool opens the file with mode=ro. A read-only
// directory that holds no write-ahead log yet cannot host the shared-memory file that a WAL database needs, so the open
// is retried as an immutable file, which is safe because no process can be writing a database that has no log.
func (s *SQLiteStore) openReadOnly(ctx context.Context, driver string, maxReads, busyMs int) error {
	err := s.openReadPool(ctx, driver, maxReads, busyMs, false)
	if err != nil && !fileExists(s.path+"-wal") {
		_ = s.Close()
		s.reader, s.writer = nil, nil
		if retryErr := s.openReadPool(ctx, driver, maxReads, busyMs, true); retryErr == nil {
			return nil
		}
	}
	return err
}

// openReadPool opens the read-only pool and reads the schema version and the derived index counts through it.
func (s *SQLiteStore) openReadPool(ctx context.Context, driver string, maxReads, busyMs int, immutable bool) error {
	reader, err := sql.Open(driver, readOnlyDSN(s.path, busyMs, immutable))
	if err != nil {
		return terr.Wrap(terr.CodeStoreUnavailable, fmt.Sprintf("open database driver %q", driver), err)
	}
	reader.SetMaxOpenConns(maxReads)
	reader.SetMaxIdleConns(maxReads)
	s.reader = reader
	// The write pool of a read-only store opens the same read-only file, so a write fails in SQLite with a read-only
	// error instead of dereferencing a missing pool.
	writer, err := sql.Open(driver, readOnlyDSN(s.path, busyMs, immutable))
	if err != nil {
		return terr.Wrap(terr.CodeStoreUnavailable, fmt.Sprintf("open database driver %q", driver), err)
	}
	writer.SetMaxOpenConns(1)
	writer.SetMaxIdleConns(1)
	s.writer = writer

	version, err := schemaVersion(ctx, reader)
	if err != nil {
		return openError(s.path, err)
	}
	if version > SchemaVersion {
		return newerSchemaError(version)
	}
	s.schema = version
	return nil
}

// isDamage reports whether err says that the database content is inconsistent, as opposed to a lock that could not be
// taken, a canceled call, or a file that cannot be read. Only damage justifies rebuilding the derived indexes.
func isDamage(err error) bool {
	if code, ok := sqliteCode(err); ok {
		return code == sqliteCorrupt || code == sqliteNotADB
	}
	return errors.Is(err, errIndexDamage)
}

// errIndexDamage marks a failed quick_check or a derived index that disagrees with the cards table.
var errIndexDamage = errors.New("derived index damage")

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

// readOnlyDSN returns the DSN of a pool that can only read: SQLite opens the file with mode=ro, and query_only guards
// the connection as well. immutable=1 additionally tells SQLite that the file cannot change, so that it needs no
// shared-memory file.
func readOnlyDSN(path string, busyMs int, immutable bool) string {
	u := url.URL{Scheme: "file", Path: filepath.ToSlash(path)}
	if !strings.HasPrefix(u.Path, "/") {
		u.Path = "/" + u.Path
	}
	params := []string{
		"mode=ro",
		fmt.Sprintf("_pragma=busy_timeout(%d)", busyMs),
		"_pragma=query_only(ON)",
	}
	if immutable {
		params = append(params, "immutable=1")
	}
	return u.String() + "?" + strings.Join(params, "&")
}

// schemaVersion reads PRAGMA user_version through q.
func schemaVersion(ctx context.Context, q dbtx) (int, error) {
	var version int
	if err := q.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return 0, fmt.Errorf("read schema version: %w", err)
	}
	return version, nil
}

// newerSchemaError reports a database that a newer build wrote.
func newerSchemaError(version int) error {
	return terr.New(terr.CodeStoreUnavailable,
		fmt.Sprintf("store schema version %d is newer than this build supports (%d): upgrade webtile-track", version, SchemaVersion))
}

// migrate brings the schema to SchemaVersion: it creates it on a new database, upgrades an older one, and refuses a
// database that a newer schema wrote. The version is read first through the reader pool, so a database that is already
// current is never locked for writing.
func (s *SQLiteStore) migrate(ctx context.Context) error {
	version, err := schemaVersion(ctx, s.reader)
	if err != nil {
		return err
	}
	if version > SchemaVersion {
		return newerSchemaError(version)
	}
	if version == SchemaVersion {
		s.schema = version
		return nil
	}
	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin schema transaction: %w", err)
	}
	defer rollback(tx)

	// Another process can have migrated the database between the read above and the lock.
	version, err = schemaVersion(ctx, tx)
	if err != nil {
		return err
	}
	statements := schemaStatements
	switch {
	case version > SchemaVersion:
		return newerSchemaError(version)
	case version == SchemaVersion:
		s.schema = version
		return nil
	case version == 1:
		statements = upgradeV1Statements
	}
	for _, stmt := range statements {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("create schema: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit schema: %w", err)
	}
	s.schema = SchemaVersion
	return nil
}

// checkQuick runs PRAGMA quick_check during Open through the reader pool, so it holds no write lock. Corruption of
// the authoritative tables cannot be repaired from the derived indexes, so it reports STORE_UNAVAILABLE with recovery
// guidance.
func (s *SQLiteStore) checkQuick(ctx context.Context) error {
	if err := quickCheck(ctx, s.reader); err != nil {
		return terr.Wrap(terr.CodeStoreUnavailable,
			"database failed PRAGMA quick_check: restore the store from a JSONL export, or move the damaged file aside to start empty", err)
	}
	return nil
}

// checkIndexCounts verifies, with reads only, that the derived indexes hold exactly the active cards. The structural
// FTS5 integrity-check command is an INSERT and therefore runs in CheckIntegrity, not here.
func (s *SQLiteStore) checkIndexCounts(ctx context.Context) error {
	return verifyIndexCounts(ctx, s.reader)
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
