// Package store persists the open fail episodes of a repository, so that they outlive the process that opened them.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/webtile-oss/track/internal/model"
)

// SaveEpisode stores rec, replacing the episode of the same session and command. The body is opaque to the store.
func (s *SQLiteStore) SaveEpisode(ctx context.Context, rec model.EpisodeRecord) error {
	if s.schema < 2 {
		return nil
	}
	if _, err := s.writer.ExecContext(ctx,
		`INSERT INTO episodes (session_id, command, updated_at, body) VALUES (?, ?, ?, ?)
		ON CONFLICT (session_id, command) DO UPDATE SET updated_at = excluded.updated_at, body = excluded.body`,
		rec.SessionID, rec.Command, rec.UpdatedAt.UnixNano(), string(rec.Body)); err != nil {
		return classify("save episode", err)
	}
	return nil
}

// LoadEpisodes returns the episodes of one session that were updated at or after notBefore, oldest first.
func (s *SQLiteStore) LoadEpisodes(ctx context.Context, sessionID string, notBefore time.Time) ([]model.EpisodeRecord, error) {
	if s.schema < 2 {
		return nil, nil
	}
	rows, err := s.reader.QueryContext(ctx,
		`SELECT session_id, command, updated_at, body FROM episodes
		WHERE session_id = ? AND updated_at >= ? ORDER BY updated_at, command`,
		sessionID, notBefore.UnixNano())
	if err != nil {
		return nil, classify("load episodes", err)
	}
	defer closeRows(rows)
	var out []model.EpisodeRecord
	for rows.Next() {
		var rec model.EpisodeRecord
		var at int64
		var body string
		if err := rows.Scan(&rec.SessionID, &rec.Command, &at, &body); err != nil {
			return nil, classify("scan episode", err)
		}
		rec.UpdatedAt = time.Unix(0, at).UTC()
		rec.Body = []byte(body)
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, classify("iterate episodes", err)
	}
	return out, nil
}

// DeleteEpisode removes the episode of one session and command. A missing episode is not an error.
func (s *SQLiteStore) DeleteEpisode(ctx context.Context, sessionID, command string) error {
	if s.schema < 2 {
		return nil
	}
	if _, err := s.writer.ExecContext(ctx, `DELETE FROM episodes WHERE session_id = ? AND command = ?`, sessionID, command); err != nil {
		return classify("delete episode", err)
	}
	return nil
}

// PruneEpisodes removes the episodes that were last updated before notBefore, and then the oldest ones beyond keep.
func (s *SQLiteStore) PruneEpisodes(ctx context.Context, notBefore time.Time, keep int) error {
	if s.schema < 2 {
		return nil
	}
	if _, err := s.writer.ExecContext(ctx, `DELETE FROM episodes WHERE updated_at < ?`, notBefore.UnixNano()); err != nil {
		return classify("prune expired episodes", err)
	}
	if keep > 0 {
		if err := s.pruneEpisodeOverflow(ctx, keep); err != nil {
			return err
		}
	}
	return nil
}

// pruneEpisodeOverflow keeps the keep most recently updated episodes.
func (s *SQLiteStore) pruneEpisodeOverflow(ctx context.Context, keep int) error {
	var cutoff sql.NullInt64
	err := s.writer.QueryRowContext(ctx,
		`SELECT updated_at FROM episodes ORDER BY updated_at DESC LIMIT 1 OFFSET ?`, keep).Scan(&cutoff)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return classify("measure episode overflow", fmt.Errorf("read episode cutoff: %w", err))
	}
	if !cutoff.Valid {
		return nil
	}
	if _, err := s.writer.ExecContext(ctx, `DELETE FROM episodes WHERE updated_at <= ?`, cutoff.Int64); err != nil {
		return classify("prune surplus episodes", err)
	}
	return nil
}
