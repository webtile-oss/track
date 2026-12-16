// Package store implements the per-repository Pattern Card database for webtile-track.
package store

import (
	"context"
	"database/sql"
	"errors"

	"github.com/webtile-oss/track/internal/terr"
)

// SQLite primary result codes the store reacts to.
const (
	sqliteReadOnly   = 8
	sqliteCorrupt    = 11
	sqliteCantOpen   = 14
	sqliteConstraint = 19
	sqliteNotADB     = 26
)

// dbtx is the statement surface shared by *sql.DB and *sql.Tx.
type dbtx interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// sqliteCoder is implemented by driver errors that expose a SQLite result code, such as
// modernc.org/sqlite's *sqlite.Error and the equivalent error type of other SQLite drivers.
// It embeds error because errors.AsType requires its type parameter to implement error.
type sqliteCoder interface {
	error
	Code() int
}

// sqliteCode returns the primary SQLite result code (the low eight bits) carried by err.
func sqliteCode(err error) (int, bool) {
	coder, ok := errors.AsType[sqliteCoder](err)
	if !ok {
		return 0, false
	}
	return coder.Code() & 0xff, true
}

// classify returns err unchanged when it already carries a terr code. Otherwise it wraps err as
// CONFLICT for SQLite constraint violations, TIMEOUT for expired deadlines, and INTERNAL_ERROR for
// every other failure.
func classify(msg string, err error) error {
	if _, ok := terr.CodeOf(err); ok {
		return err
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return terr.Wrap(terr.CodeTimeout, msg, err)
	}
	if code, ok := sqliteCode(err); ok && code == sqliteConstraint {
		return terr.Wrap(terr.CodeConflict, msg, err)
	}
	if code, ok := sqliteCode(err); ok && code == sqliteReadOnly {
		return terr.Wrap(terr.CodeStoreUnavailable, msg+": the store is read-only here, so nothing can be written", err)
	}
	return terr.Wrap(terr.CodeInternal, msg, err)
}

// rollback aborts tx when it is still open. Deferring it after a successful Commit is harmless.
func rollback(tx *sql.Tx) {
	_ = tx.Rollback()
}

// closeRows releases rows. Its close error is ignored because rows.Err reports every read failure,
// and callers check it before returning.
func closeRows(rows *sql.Rows) {
	_ = rows.Close()
}

// boolInt converts v to the 0 or 1 integer SQLite uses for boolean parameters.
func boolInt(v bool) int {
	if v {
		return 1
	}
	return 0
}
