package store

import (
	"database/sql"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/webtile-oss/track/internal/model"
	"github.com/webtile-oss/track/internal/terr"
)

// openTestStore opens a store in a fresh temporary directory and closes it when the test ends.
func openTestStore(t *testing.T) *SQLiteStore {
	t.Helper()
	return openStoreAt(t, filepath.Join(t.TempDir(), "repo.db"))
}

// openStoreAt opens the store at path and closes it when the test ends.
func openStoreAt(t *testing.T, path string) *SQLiteStore {
	t.Helper()
	s, err := Open(t.Context(), path, Options{})
	if err != nil {
		t.Fatalf("Open(%s): %v", path, err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	return s
}

// requireCode fails the test unless err carries the terr code want.
func requireCode(t *testing.T, err error, want terr.Code) {
	t.Helper()
	got, ok := terr.CodeOf(err)
	if !ok || got != want {
		t.Fatalf("error code = %q (ok=%v), want %q; err = %v", got, ok, want, err)
	}
}

func TestOpenCreatesParentDirectoryWithPrivateMode(t *testing.T) {
	path := filepath.Join(t.TempDir(), "repos", "nested", "repo.db")
	s := openStoreAt(t, path)
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("database file not created: %v", err)
	}
	if runtime.GOOS == "windows" {
		return
	}
	info, err := os.Stat(filepath.Dir(path))
	if err != nil {
		t.Fatalf("stat parent directory: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o700 {
		t.Fatalf("parent directory mode = %v, want 0700", perm)
	}
	if got := s.RebuiltOnOpen(); got {
		t.Fatalf("RebuiltOnOpen() = true on a new store, want false")
	}
}

func TestOpenReportsDirectoryPathAsStoreUnavailable(t *testing.T) {
	// A directory is not a database file, so SQLite cannot open it.
	_, err := Open(t.Context(), t.TempDir(), Options{})
	requireCode(t, err, terr.CodeStoreUnavailable)
	if !strings.Contains(err.Error(), "SQLITE_CANTOPEN") {
		t.Fatalf("error lacks the SQLITE_CANTOPEN hint: %v", err)
	}
}

func TestOpenRejectsNonDatabaseFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "not-a-db.db")
	if err := os.WriteFile(path, []byte("this file is plain text, not an SQLite database\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := Open(t.Context(), path, Options{})
	requireCode(t, err, terr.CodeStoreUnavailable)
}

func TestOpenRejectsInvalidArguments(t *testing.T) {
	dir := t.TempDir()
	cases := map[string]struct {
		path string
		opts Options
	}{
		"empty path":          {path: "  ", opts: Options{}},
		"question mark":       {path: filepath.Join(dir, "a?b.db"), opts: Options{}},
		"too many read conns": {path: filepath.Join(dir, "x.db"), opts: Options{MaxReadConns: 17}},
		"negative busy":       {path: filepath.Join(dir, "y.db"), opts: Options{BusyTimeoutMs: -1}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := Open(t.Context(), tc.path, tc.opts)
			requireCode(t, err, terr.CodeInvalidRequest)
		})
	}
}

func TestOpenRejectsNewerSchema(t *testing.T) {
	path := filepath.Join(t.TempDir(), "repo.db")
	s := openStoreAt(t, path)
	if _, err := s.writer.ExecContext(t.Context(), "PRAGMA user_version = 99"); err != nil {
		t.Fatalf("set user_version: %v", err)
	}
	_, err := Open(t.Context(), path, Options{})
	requireCode(t, err, terr.CodeStoreUnavailable)
	if !strings.Contains(err.Error(), "newer") {
		t.Fatalf("error does not name the schema mismatch: %v", err)
	}
}

func TestSchemaVersionWALAndReadOnlyPool(t *testing.T) {
	s := openTestStore(t)
	ctx := t.Context()
	st, err := s.Stats(ctx)
	if err != nil {
		t.Fatalf("Stats: %v", err)
	}
	if st.SchemaVersion != SchemaVersion {
		t.Fatalf("SchemaVersion = %d, want %d", st.SchemaVersion, SchemaVersion)
	}
	if st.DBBytes <= 0 {
		t.Fatalf("DBBytes = %d, want > 0", st.DBBytes)
	}
	var mode string
	if err := s.reader.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&mode); err != nil {
		t.Fatalf("journal_mode: %v", err)
	}
	if mode != "wal" {
		t.Fatalf("journal_mode = %q, want wal", mode)
	}
	// The read pool is query_only, so a write through it must fail.
	if _, err := s.reader.ExecContext(ctx, "INSERT INTO quarantine (id, at, source, reasons, payload) VALUES ('x', 0, 'cli', '[]', '')"); err == nil {
		t.Fatalf("write through the read pool succeeded, want an error")
	}
}

// TestOpenRebuildsDamagedFTSIndexFromCards removes the index's segment rows, which the FTS5
// integrity-check reports as "database disk image is malformed". Open must then rebuild the index from
// the cards table. Zeroing the segment blobs instead is NOT detected: the integrity-check passes and MATCH
// silently returns nothing, so this test deliberately uses the damage pattern that SQLite reports.
func TestOpenRebuildsDamagedFTSIndexFromCards(t *testing.T) {
	path := filepath.Join(t.TempDir(), "repo.db")
	s := openStoreAt(t, path)
	seedDoc(t, s, "pat_corrupt_a", model.SearchDocument{Text: "alpha beta"})
	seedDoc(t, s, "pat_corrupt_b", model.SearchDocument{Text: "alpha gamma"})
	seedDoc(t, s, "pat_corrupt_c", model.SearchDocument{Text: "alpha delta"})
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// Remove the full-text index segments while the cards table stays intact.
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.ExecContext(t.Context(), "DELETE FROM cards_fts_data WHERE id > 1"); err != nil {
		t.Fatalf("damage cards_fts_data: %v", err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}

	reopened := openStoreAt(t, path)
	if !reopened.RebuiltOnOpen() {
		t.Fatalf("RebuiltOnOpen() = false, want true after index corruption")
	}
	got, _, err := reopened.LookupLexical(t.Context(), []string{"alpha", "gamma"}, 3, 0.25, model.LexicalAndThenOr)
	if err != nil {
		t.Fatalf("LookupLexical after rebuild: %v", err)
	}
	if ids := idsOf(got); !containsID(ids, "pat_corrupt_b") {
		t.Fatalf("lexical results after rebuild = %v, want pat_corrupt_b", ids)
	}
}

func TestRebuildIndexesRecoversDroppedTables(t *testing.T) {
	s := openTestStore(t)
	ctx := t.Context()
	seedDoc(t, s, "pat_r_a", model.SearchDocument{Text: "zephyr quark"})
	seedDoc(t, s, "pat_r_b", model.SearchDocument{Text: "zephyr"})
	seedDoc(t, s, "pat_r_c", model.SearchDocument{Text: "quark"})
	before, _, err := s.LookupLexical(ctx, []string{"zephyr", "quark"}, 5, 0.25, model.LexicalAndThenOr)
	if err != nil {
		t.Fatalf("lookup before drop: %v", err)
	}

	for _, stmt := range ftsDropStatements {
		if _, err := s.writer.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("drop: %v", err)
		}
	}
	if _, _, err := s.LookupLexical(ctx, []string{"zephyr", "quark"}, 5, 0.25, model.LexicalAndThenOr); err == nil {
		t.Fatalf("lookup succeeded with dropped FTS tables, want an error")
	}
	if err := s.CheckIntegrity(ctx); err == nil {
		t.Fatalf("CheckIntegrity passed with dropped FTS tables, want an error")
	}

	if err := s.RebuildIndexes(ctx); err != nil {
		t.Fatalf("RebuildIndexes: %v", err)
	}
	if err := s.CheckIntegrity(ctx); err != nil {
		t.Fatalf("CheckIntegrity after rebuild: %v", err)
	}
	after, _, err := s.LookupLexical(ctx, []string{"zephyr", "quark"}, 5, 0.25, model.LexicalAndThenOr)
	if err != nil {
		t.Fatalf("lookup after rebuild: %v", err)
	}
	if !slices.Equal(slices.Sorted(slices.Values(idsOf(before))), slices.Sorted(slices.Values(idsOf(after)))) {
		t.Fatalf("results changed across rebuild: before %v, after %v", idsOf(before), idsOf(after))
	}
}

func TestCheckIntegrityDetectsDriftAndRebuildRepairs(t *testing.T) {
	s := openTestStore(t)
	ctx := t.Context()
	seedDoc(t, s, "pat_drift_a", model.SearchDocument{Text: "alpha"})

	// Write a card row without its index rows, as a crash between two statements would leave it.
	orphan := storedCard{Card: prepareCard(testCard("pat_drift_orphan"), time.Now().UTC()), Doc: searchDoc{Text: "orphan"}}
	if err := putCard(ctx, s.writer, orphan); err != nil {
		t.Fatalf("putCard: %v", err)
	}
	requireCode(t, s.CheckIntegrity(ctx), terr.CodeInternal)

	if err := s.RebuildIndexes(ctx); err != nil {
		t.Fatalf("RebuildIndexes: %v", err)
	}
	if err := s.CheckIntegrity(ctx); err != nil {
		t.Fatalf("CheckIntegrity after rebuild: %v", err)
	}
	// Two terms are used because one term in a three-card corpus is pruned by the DF ratio.
	got, _, err := s.LookupLexical(ctx, []string{"orphan", "alpha"}, 5, 0.25, model.LexicalAndThenOr)
	if err != nil {
		t.Fatalf("LookupLexical: %v", err)
	}
	if !containsID(idsOf(got), "pat_drift_orphan") {
		t.Fatalf("rebuild did not index the orphan card: %v", idsOf(got))
	}
}
