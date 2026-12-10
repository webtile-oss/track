// Package store persists co-change coupling edges and quarantined inputs next to the Pattern Cards.
package store

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/webtile-oss/track/internal/model"
	"github.com/webtile-oss/track/internal/terr"
)

// UpsertCoChange inserts or replaces co-change edges in one write transaction. Each edge is stored
// as given, so callers store both orientations (file_a to file_b and file_b to file_a); CoupledFiles
// answers from the file_a index alone. A self-edge, a negative count, or a confidence outside [0, 1]
// is terr.CodeInvalidRequest.
func (s *SQLiteStore) UpsertCoChange(ctx context.Context, edges []model.CoChangeEdge) error {
	for _, e := range edges {
		if e.FileA == "" || e.FileB == "" || e.FileA == e.FileB {
			return terr.New(terr.CodeInvalidRequest, fmt.Sprintf("co-change edge needs two distinct files, got %q and %q", e.FileA, e.FileB))
		}
		if e.CoCount < 0 || e.RevCountA < 0 {
			return terr.New(terr.CodeInvalidRequest, fmt.Sprintf("co-change edge %s -> %s has a negative count", e.FileA, e.FileB))
		}
		if math.IsNaN(e.Confidence) || e.Confidence < 0 || e.Confidence > 1 {
			return terr.New(terr.CodeInvalidRequest, fmt.Sprintf("co-change edge %s -> %s confidence must be in [0, 1]", e.FileA, e.FileB))
		}
	}
	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return classify("begin co-change upsert", err)
	}
	defer rollback(tx)
	for _, e := range edges {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO cochange (file_a, file_b, co_count, rev_count_a, confidence) VALUES (?, ?, ?, ?, ?)
			ON CONFLICT (file_a, file_b) DO UPDATE SET
				co_count = excluded.co_count,
				rev_count_a = excluded.rev_count_a,
				confidence = excluded.confidence`,
			e.FileA, e.FileB, e.CoCount, e.RevCountA, e.Confidence); err != nil {
			return classify(fmt.Sprintf("upsert co-change edge %s -> %s", e.FileA, e.FileB), err)
		}
	}
	if err := tx.Commit(); err != nil {
		return classify("commit co-change upsert", err)
	}
	return nil
}

// CoupledFiles returns edges whose file_a is one of files, whose confidence is at least
// minConfidence, and whose file_b is not one of files. Results are ordered by confidence, then co-change
// count, then file names. The limit defaults and caps as in LookupExact.
func (s *SQLiteStore) CoupledFiles(ctx context.Context, files []string, minConfidence float64, limit int) ([]model.CoChangeEdge, error) {
	if math.IsNaN(minConfidence) || minConfidence < 0 || minConfidence > 1 {
		return nil, terr.New(terr.CodeInvalidRequest, fmt.Sprintf("min confidence must be in [0, 1], got %v", minConfidence))
	}
	if len(files) == 0 {
		return nil, nil
	}
	filesJSON, err := json.Marshal(files)
	if err != nil {
		return nil, terr.Wrap(terr.CodeInvalidRequest, "encode file list", err)
	}
	rows, err := s.reader.QueryContext(ctx,
		`SELECT file_a, file_b, co_count, rev_count_a, confidence FROM cochange
		WHERE file_a IN (SELECT value FROM json_each(?))
			AND file_b NOT IN (SELECT value FROM json_each(?))
			AND confidence >= ?
		ORDER BY confidence DESC, co_count DESC, file_a, file_b
		LIMIT ?`,
		string(filesJSON), string(filesJSON), minConfidence, normalizeLimit(limit))
	if err != nil {
		return nil, classify("query co-change edges", err)
	}
	defer closeRows(rows)
	var out []model.CoChangeEdge
	for rows.Next() {
		var e model.CoChangeEdge
		if err := rows.Scan(&e.FileA, &e.FileB, &e.CoCount, &e.RevCountA, &e.Confidence); err != nil {
			return nil, classify("scan co-change edge", err)
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, classify("iterate co-change edges", err)
	}
	return out, nil
}

// SaveQuarantine stores a blocked input, replacing any earlier item with the same ID. A zero At is
// set to now. An item needs an ID and a source.
func (s *SQLiteStore) SaveQuarantine(ctx context.Context, item model.QuarantineItem) error {
	if strings.TrimSpace(item.ID) == "" {
		return terr.New(terr.CodeInvalidRequest, "quarantine item id is required")
	}
	if strings.TrimSpace(string(item.Source)) == "" {
		return terr.New(terr.CodeInvalidRequest, fmt.Sprintf("quarantine item %s: source is required", item.ID))
	}
	at := item.At
	if at.IsZero() {
		at = time.Now()
	}
	reasons := item.Reasons
	if reasons == nil {
		reasons = []string{}
	}
	reasonsJSON, err := json.Marshal(reasons)
	if err != nil {
		return terr.Wrap(terr.CodeInvalidRequest, fmt.Sprintf("quarantine item %s: encode reasons", item.ID), err)
	}
	if _, err := s.writer.ExecContext(ctx,
		`INSERT INTO quarantine (id, at, source, reasons, payload, title_hint) VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT (id) DO UPDATE SET
			at = excluded.at,
			source = excluded.source,
			reasons = excluded.reasons,
			payload = excluded.payload,
			title_hint = excluded.title_hint`,
		item.ID, at.UTC().UnixNano(), string(item.Source), string(reasonsJSON), item.Payload, item.TitleHint); err != nil {
		return classify(fmt.Sprintf("save quarantine item %s", item.ID), err)
	}
	return nil
}

// ListQuarantine returns the newest quarantined items first, capped by limit as in LookupExact.
func (s *SQLiteStore) ListQuarantine(ctx context.Context, limit int) ([]model.QuarantineItem, error) {
	rows, err := s.reader.QueryContext(ctx,
		`SELECT id, at, source, reasons, payload, COALESCE(title_hint, '') FROM quarantine
		ORDER BY at DESC, id LIMIT ?`, normalizeLimit(limit))
	if err != nil {
		return nil, classify("list quarantine", err)
	}
	defer closeRows(rows)
	var out []model.QuarantineItem
	for rows.Next() {
		var item model.QuarantineItem
		var at int64
		var source, reasons string
		if err := rows.Scan(&item.ID, &at, &source, &reasons, &item.Payload, &item.TitleHint); err != nil {
			return nil, classify("scan quarantine item", err)
		}
		if err := json.Unmarshal([]byte(reasons), &item.Reasons); err != nil {
			return nil, classify(fmt.Sprintf("decode reasons of quarantine item %s", item.ID), err)
		}
		item.At = time.Unix(0, at).UTC()
		item.Source = model.Source(source)
		out = append(out, item)
	}
	if err := rows.Err(); err != nil {
		return nil, classify("iterate quarantine", err)
	}
	return out, nil
}
