package cli

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/webtile-oss/track/internal/model"
)

// mineModes and importFormats list the values accepted by mine --mode and import --format.
var (
	mineModes     = []string{"git", "sessions", "all"}
	importFormats = []string{"auto", "jsonl", "solutions", "projectmem", "comemor"}
)

// runMine implements "webtile-track mine": deterministic cold-start mining of git history and, when asked, session
// transcripts.
func runMine(ctx context.Context, args []string, e runEnv) int {
	fs := newFlagSet("mine", "mine [flags]", e.stderr)
	cf := bindConnectFlags(fs, true)
	workspace := fs.String("workspace", "", "repository directory (default: current directory)")
	mode := fs.String("mode", "git", "git, sessions, or all; sessions and all read agent transcripts")
	maxCommits := fs.Int("max-commits", 0, "newest commits to scan (0 uses the server default)")
	since := fs.String("since", "", "only scan commits after this git date, for example 2026-01-01")
	var sessionPaths stringList
	fs.Var(&sessionPaths, "session-path", "transcript file or directory to scan (repeatable)")
	asJSON := fs.Bool("json", false, "print the response as JSON")
	if code, done := parseFlags(fs, args); done {
		return code
	}
	modeName := strings.ToLower(strings.TrimSpace(*mode))
	if !slices.Contains(mineModes, modeName) {
		return usageFailure(e.stdout, e.stderr, *asJSON, fmt.Errorf("--mode must be git, sessions, or all, got %q", *mode))
	}
	if *maxCommits < 0 {
		return usageFailure(e.stdout, e.stderr, *asJSON, fmt.Errorf("--max-commits must be >= 0, got %d", *maxCommits))
	}
	ws, err := resolveWorkspace(*workspace)
	if err != nil {
		return reportFailure(e.stdout, e.stderr, *asJSON, err)
	}
	b, done, code := openBackend(ctx, e, cf, fs, *asJSON)
	if b == nil {
		return code
	}
	defer func() { _ = done() }()

	resp, err := b.Mine(ctx, model.MineRequest{
		Workspace:    ws,
		Mode:         modeName,
		MaxCommits:   *maxCommits,
		Since:        *since,
		SessionPaths: []string(sessionPaths),
	})
	if err != nil {
		return reportFailure(e.stdout, e.stderr, *asJSON, err)
	}
	if *asJSON {
		return writeJSONResult(e.stdout, e.stderr, resp)
	}
	_, _ = fmt.Fprintf(e.stdout, "mined %s: commits scanned %d, sessions scanned %d, cards created %d, deduplicated %d, co-change edges %d\n",
		resp.RepoID, resp.CommitsScanned, resp.SessionsScanned, resp.CardsCreated, resp.CardsDeduped, resp.CoChangeEdges)
	return exitOK
}

// runExport implements "webtile-track export": it writes the repository's cards as JSONL to --out, or to stdout when
// --out is empty.
func runExport(ctx context.Context, args []string, e runEnv) int {
	fs := newFlagSet("export", "export [flags]", e.stderr)
	cf := bindConnectFlags(fs, true)
	workspace := fs.String("workspace", "", "repository directory (default: current directory)")
	out := fs.String("out", "", "file to write the JSONL export to (default: stdout)")
	if code, done := parseFlags(fs, args); done {
		return code
	}
	ws, err := resolveWorkspace(*workspace)
	if err != nil {
		return reportError(e.stderr, err)
	}
	outPath := ""
	if strings.TrimSpace(*out) != "" {
		if outPath, err = filepath.Abs(*out); err != nil {
			return reportError(e.stderr, fmt.Errorf("resolve --out %q: %w", *out, err))
		}
	}
	b, done, code := openReadOnlyBackend(ctx, e, cf, fs, false)
	if b == nil {
		return code
	}
	defer func() { _ = done() }()

	resp, err := b.Export(ctx, model.ExportRequest{Workspace: ws, Path: outPath})
	if err != nil {
		return reportError(e.stderr, err)
	}
	if resp.Path != "" {
		_, _ = fmt.Fprintf(e.stdout, "exported %d cards to %s\n", resp.Count, resp.Path)
		return exitOK
	}
	_, _ = fmt.Fprint(e.stdout, resp.Data)
	return exitOK
}

// runImport implements "webtile-track import": it reads JSONL, docs/solutions, .projectmem, or .agent-memory records
// into the repository's store. Quarantined records stay out of active recall.
func runImport(ctx context.Context, args []string, e runEnv) int {
	fs := newFlagSet("import", "import --path <file-or-dir> [flags]", e.stderr)
	cf := bindConnectFlags(fs, true)
	workspace := fs.String("workspace", "", "repository directory (default: current directory)")
	format := fs.String("format", "auto", "auto, jsonl, solutions, projectmem, or comemor")
	path := fs.String("path", "", "file or directory to import (required)")
	if code, done := parseFlags(fs, args); done {
		return code
	}
	formatName := strings.ToLower(strings.TrimSpace(*format))
	if !slices.Contains(importFormats, formatName) {
		return usageError(e.stderr, fmt.Errorf("--format must be auto, jsonl, solutions, projectmem, or comemor, got %q", *format))
	}
	if strings.TrimSpace(*path) == "" {
		return usageError(e.stderr, fmt.Errorf("--path is required"))
	}
	ws, err := resolveWorkspace(*workspace)
	if err != nil {
		return reportError(e.stderr, err)
	}
	importPath, err := filepath.Abs(*path)
	if err != nil {
		return reportError(e.stderr, fmt.Errorf("resolve --path %q: %w", *path, err))
	}
	b, done, code := openBackend(ctx, e, cf, fs, false)
	if b == nil {
		return code
	}
	defer func() { _ = done() }()

	resp, err := b.Import(ctx, model.ImportRequest{Workspace: ws, Format: formatName, Path: importPath})
	if err != nil {
		return reportError(e.stderr, err)
	}
	_, _ = fmt.Fprintf(e.stdout, "imported %d, deduplicated %d, quarantined %d, skipped %d into %s\n",
		resp.Stats.Imported, resp.Stats.Deduplicated, resp.Stats.Quarantined, resp.Stats.Skipped, resp.RepoID)
	return exitOK
}
