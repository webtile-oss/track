// Package miner mines Pattern Cards deterministically from git history, local agent transcripts,
// and existing memory exports, and runs every candidate card through the shared ingest pipeline.
// This file dispatches ImportFiles to the format readers and reads webtile-track JSONL exports.
package miner

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/webtile-oss/track/internal/model"
	"github.com/webtile-oss/track/internal/safety"
	"github.com/webtile-oss/track/internal/terr"
)

// Import formats accepted by ImportFiles.
const (
	FormatAuto       = "auto"
	FormatJSONL      = "jsonl"
	FormatSolutions  = "solutions"
	FormatProjectMem = "projectmem"
	FormatComemor    = "comemor"
)

// maxJSONLLine bounds one JSONL import record, matching the store's import limit.
const maxJSONLLine = 8 << 20

// ImportFiles imports Pattern Cards from path in one of the accepted formats. A relative path is resolved
// against repoRoot. The auto format chooses by name and shape: events.jsonl is projectmem, records.jsonl
// is comemor, a .md file or a directory of markdown is solutions, and any other .jsonl file is a
// webtile-track export. Every candidate passes the ingest pipeline; JSONL lines are screened for injection
// and scrubbed before the store's own import reads them. Anything that cannot be parsed is counted as skipped.
func ImportFiles(ctx context.Context, repoRoot string, st model.Store, format, path string) (model.ImportStats, error) {
	if strings.TrimSpace(path) == "" {
		return model.ImportStats{}, terr.New(terr.CodeInvalidRequest, "import path is required")
	}
	resolved := path
	if !filepath.IsAbs(resolved) {
		resolved = filepath.Join(repoRoot, resolved)
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return model.ImportStats{}, terr.Wrap(terr.CodeInvalidRequest, fmt.Sprintf("import path %s is not readable", path), err)
	}
	if format == "" || format == FormatAuto {
		format = detectFormat(resolved, info.IsDir())
		if format == "" {
			return model.ImportStats{}, terr.New(terr.CodeInvalidRequest, fmt.Sprintf("cannot detect the import format of %s; pass one of jsonl, solutions, projectmem, comemor", path))
		}
	}

	switch format {
	case FormatJSONL:
		return importJSONLPaths(ctx, st, resolved, info.IsDir())
	case FormatSolutions:
		return importSolutions(ctx, repoRoot, st, resolved)
	case FormatProjectMem:
		return importProjectMem(ctx, repoRoot, st, resolved)
	case FormatComemor:
		return importComemor(ctx, repoRoot, st, resolved)
	default:
		return model.ImportStats{}, terr.New(terr.CodeInvalidRequest, fmt.Sprintf("unknown import format %q; use auto, jsonl, solutions, projectmem, or comemor", format))
	}
}

// detectFormat chooses the import format of a file or directory from its name, or returns "" when the
// shape is not recognized.
func detectFormat(p string, isDir bool) string {
	if isDir {
		switch {
		case fileExists(filepath.Join(p, "events.jsonl")) || filepath.Base(p) == ".projectmem":
			return FormatProjectMem
		case fileExists(filepath.Join(p, "records.jsonl")) || filepath.Base(p) == ".agent-memory":
			return FormatComemor
		default:
			return FormatSolutions
		}
	}
	switch filepath.Base(p) {
	case "events.jsonl":
		return FormatProjectMem
	case "records.jsonl":
		return FormatComemor
	}
	switch strings.ToLower(filepath.Ext(p)) {
	case ".md":
		return FormatSolutions
	case ".jsonl":
		return FormatJSONL
	}
	return ""
}

// fileExists reports whether p names an existing regular file.
func fileExists(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.Mode().IsRegular()
}

// importJSONLPaths imports one JSONL export file, or every *.jsonl file directly inside a directory.
func importJSONLPaths(ctx context.Context, st model.Store, p string, isDir bool) (model.ImportStats, error) {
	files := []string{p}
	if isDir {
		entries, err := os.ReadDir(p)
		if err != nil {
			return model.ImportStats{}, terr.Wrap(terr.CodeInvalidRequest, fmt.Sprintf("read import directory %s", p), err)
		}
		files = files[:0]
		for _, e := range entries {
			if e.Type().IsRegular() && strings.HasSuffix(e.Name(), ".jsonl") {
				files = append(files, filepath.Join(p, e.Name()))
			}
		}
	}
	var total model.ImportStats
	for _, f := range files {
		stats, err := importJSONLFile(ctx, st, f)
		if err != nil {
			return total, err
		}
		total = addStats(total, stats)
	}
	return total, nil
}

// importJSONLFile screens each line of one webtile-track export, rewrites the surviving lines without their
// search documents (the store derives them from the scrubbed cards), and imports them in one store call.
func importJSONLFile(ctx context.Context, st model.Store, p string) (model.ImportStats, error) {
	f, err := os.Open(p) //nolint:gosec // G304: the operator names the export file to import.
	if err != nil {
		return model.ImportStats{}, terr.Wrap(terr.CodeInvalidRequest, fmt.Sprintf("open JSONL import %s", p), err)
	}
	defer func() { _ = f.Close() }()

	var stats model.ImportStats
	var kept bytes.Buffer
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64<<10), maxJSONLLine)
	for scanner.Scan() {
		if err := ctx.Err(); err != nil {
			return model.ImportStats{}, err
		}
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var rec exportRecord
		if err := json.Unmarshal(line, &rec); err != nil || rec.Card.ID == "" {
			stats.Skipped++
			continue
		}
		if reasons := safety.DetectInjection(safety.CardTexts(rec.Card, rec.Anchors...)...); len(reasons) > 0 {
			if _, err := quarantine(ctx, st, rec.Card, reasons); err != nil {
				return model.ImportStats{}, err
			}
			stats.Quarantined++
			continue
		}
		safety.ScrubCard(&rec.Card)
		safety.EnforceCaps(&rec.Card)
		for i := range rec.Anchors {
			rec.Anchors[i].Path, _ = safety.ScrubText(rec.Anchors[i].Path)
			rec.Anchors[i].Symbol, _ = safety.ScrubText(rec.Anchors[i].Symbol)
		}
		encoded, err := json.Marshal(rec)
		if err != nil {
			stats.Skipped++
			continue
		}
		kept.Write(encoded)
		kept.WriteByte('\n')
	}
	if err := scanner.Err(); err != nil {
		return model.ImportStats{}, terr.Wrap(terr.CodeInvalidRequest, fmt.Sprintf("read JSONL import %s (each line is limited to 8 MiB)", p), err)
	}
	stored, err := st.ImportJSONL(ctx, &kept)
	if err != nil {
		return model.ImportStats{}, fmt.Errorf("store JSONL import %s: %w", p, err)
	}
	return addStats(stats, stored), nil
}

// exportRecord is one line of a webtile-track JSONL export. The search document is not decoded, so the
// store derives it from the scrubbed card.
type exportRecord struct {
	Card    model.Card     `json:"card"`
	Anchors []model.Anchor `json:"anchors,omitempty"`
}

// addStats sums two import summaries.
func addStats(a, b model.ImportStats) model.ImportStats {
	return model.ImportStats{
		Imported:     a.Imported + b.Imported,
		Deduplicated: a.Deduplicated + b.Deduplicated,
		Quarantined:  a.Quarantined + b.Quarantined,
		Skipped:      a.Skipped + b.Skipped,
	}
}

// recordOutcome adds one ingested candidate to an import summary.
func recordOutcome(stats model.ImportStats, outcome Outcome) model.ImportStats {
	switch {
	case outcome.Quarantined:
		stats.Quarantined++
	case outcome.Deduplicated:
		stats.Deduplicated++
	default:
		stats.Imported++
	}
	return stats
}
