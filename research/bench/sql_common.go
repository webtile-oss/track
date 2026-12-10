//go:build modernc || ncruces

package main

import (
	"database/sql"
	"encoding/json"
	"path/filepath"
	"strings"
)

var driverName string

type sqlStore struct {
	db                   *sql.DB
	and                  bool
	ins1, ins2, qry, exq *sql.Stmt
}

func dsn(dir string) string {
	return "file:" + filepath.Join(dir, "cards.db") +
		"?_pragma=busy_timeout(5000)&_pragma=journal_mode(wal)&_pragma=synchronous(normal)"
}

func (s *sqlStore) Open(dir string) error {
	db, err := sql.Open(driverName, dsn(dir))
	if err != nil {
		return err
	}
	s.db = db
	for _, q := range []string{
		`CREATE TABLE IF NOT EXISTS cards(id INTEGER PRIMARY KEY, fingerprint TEXT NOT NULL UNIQUE, body TEXT NOT NULL)`,
		`CREATE VIRTUAL TABLE IF NOT EXISTS cards_fts USING fts5(signature, symbols, files, text, tokenize='unicode61')`,
	} {
		if _, err := db.Exec(q); err != nil {
			return err
		}
	}
	if s.ins1, err = db.Prepare(`INSERT INTO cards(id, fingerprint, body) VALUES(?,?,?)`); err != nil {
		return err
	}
	if s.ins2, err = db.Prepare(`INSERT INTO cards_fts(rowid, signature, symbols, files, text) VALUES(?,?,?,?,?)`); err != nil {
		return err
	}
	if s.qry, err = db.Prepare(`SELECT rowid, bm25(cards_fts, 8.0, 4.0, 2.0, 1.0) AS s FROM cards_fts WHERE cards_fts MATCH ? ORDER BY s LIMIT ?`); err != nil {
		return err
	}
	if s.exq, err = db.Prepare(`SELECT id FROM cards WHERE fingerprint = ?`); err != nil {
		return err
	}
	return nil
}

func (s *sqlStore) InsertBatch(cards []Card) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	a, b := tx.Stmt(s.ins1), tx.Stmt(s.ins2)
	for _, c := range cards {
		body, _ := json.Marshal(c)
		if _, err := a.Exec(c.ID, c.Fingerprint, string(body)); err != nil {
			tx.Rollback()
			return err
		}
		if _, err := b.Exec(c.ID, c.Signature, c.Symbols, c.Files, c.Text); err != nil {
			tx.Rollback()
			return err
		}
	}
	return tx.Commit()
}

func (s *sqlStore) Search(tokens []string, limit int) (int, error) {
	q := make([]string, len(tokens))
	for i, t := range tokens {
		q[i] = `"` + strings.ReplaceAll(t, `"`, `""`) + `"`
	}
	op := " OR "
	if s.and {
		op = " AND "
	}
	rows, err := s.qry.Query(strings.Join(q, op), limit)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var id int
		var score float64
		if err := rows.Scan(&id, &score); err != nil {
			return n, err
		}
		n++
	}
	return n, rows.Err()
}

func (s *sqlStore) Exact(fp string) (int, error) {
	var id int
	err := s.exq.QueryRow(fp).Scan(&id)
	if err == sql.ErrNoRows {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return 1, nil
}

func (s *sqlStore) SetAnd(and bool) { s.and = and }

func (s *sqlStore) Close() error { return s.db.Close() }

func sqlInfo(st Store) map[string]string {
	s := st.(*sqlStore)
	out := map[string]string{"driver": driverName}
	var v string
	if err := s.db.QueryRow(`SELECT sqlite_version()`).Scan(&v); err == nil {
		out["sqlite_version"] = v
	}
	if err := s.db.QueryRow(`PRAGMA journal_mode`).Scan(&v); err == nil {
		out["journal_mode"] = v
	}
	if err := s.db.QueryRow(`PRAGMA synchronous`).Scan(&v); err == nil {
		out["synchronous"] = v
	}
	return out
}
