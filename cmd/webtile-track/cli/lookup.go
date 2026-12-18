package cli

import (
	"context"
	"fmt"
	"io"
	"time"

	"github.com/webtile-oss/track/internal/model"
	"github.com/webtile-oss/track/internal/safety"
)

// runLookup implements "webtile-track lookup": it finds Pattern Cards for a failure and prints the honest 3-state
// verdict with every returned card framed as untrusted advisory data.
func runLookup(ctx context.Context, args []string, e runEnv) int {
	fs := newFlagSet("lookup", "lookup [flags]", e.stderr)
	cf := bindConnectFlags(fs, true)
	workspace := fs.String("workspace", "", "repository directory (default: current directory)")
	errorOutput := fs.String("error", "", "failing command output or error text")
	query := fs.String("query", "", "symptom or free-text query")
	diagCode := fs.String("diag-code", "", "structured diagnostic code, for example TS2345 or E0382")
	var files csvStringList
	fs.Var(&files, "file", "repository file the failure involves (repeatable or comma-separated)")
	var symbols csvStringList
	fs.Var(&symbols, "symbol", "function, method, or type the failure involves (repeatable or comma-separated)")
	includeStale := fs.Bool("include-stale", false, "include cards whose anchored code has gone stale")
	limit := fs.Int("limit", 0, "maximum cards to return (0 uses the server default)")
	asJSON := fs.Bool("json", false, "print the response as JSON")
	if code, done := parseFlags(fs, args); done {
		return code
	}
	if *limit < 0 {
		return usageFailure(e.stdout, e.stderr, *asJSON, fmt.Errorf("--limit must be >= 0, got %d", *limit))
	}
	ws, err := resolveWorkspace(*workspace)
	if err != nil {
		return reportFailure(e.stdout, e.stderr, *asJSON, err)
	}
	b, done, code := openReadOnlyBackend(ctx, e, cf, fs, *asJSON)
	if b == nil {
		return code
	}
	defer func() { _ = done() }()

	resp, err := b.Lookup(ctx, model.LookupRequest{
		Workspace:    ws,
		ErrorOutput:  *errorOutput,
		Query:        *query,
		DiagCode:     *diagCode,
		Files:        []string(files),
		Symbols:      []string(symbols),
		IncludeStale: *includeStale,
		Limit:        *limit,
	})
	if err != nil {
		return reportFailure(e.stdout, e.stderr, *asJSON, err)
	}
	if *asJSON {
		return writeJSONResult(e.stdout, e.stderr, resp)
	}
	writeLookupText(e.stdout, resp)
	return exitOK
}

// writeLookupText prints the verdict, its reason, and each card in its untrusted framing.
func writeLookupText(w io.Writer, resp *model.LookupResponse) {
	_, _ = fmt.Fprintf(w, "status: %s\n", resp.Status)
	if resp.Reason != "" {
		_, _ = fmt.Fprintf(w, "reason: %s\n", resp.Reason)
	}
	for _, rc := range resp.Cards {
		_, _ = fmt.Fprintln(w, safety.FormatUntrustedCard(rc))
	}
}

// runPrecheck implements "webtile-track precheck": it lists recorded dead ends and blast-radius warnings for files
// before an edit.
func runPrecheck(ctx context.Context, args []string, e runEnv) int {
	fs := newFlagSet("precheck", "precheck --file <path> [flags]", e.stderr)
	cf := bindConnectFlags(fs, true)
	workspace := fs.String("workspace", "", "repository directory (default: current directory)")
	var files csvStringList
	fs.Var(&files, "file", "repository file about to be edited (repeatable or comma-separated; required)")
	includeStale := fs.Bool("include-stale", false, "include warnings from cards whose anchored code has gone stale")
	limit := fs.Int("limit", 0, "maximum warnings to return (0 uses the server default)")
	asJSON := fs.Bool("json", false, "print the response as JSON")
	if code, done := parseFlags(fs, args); done {
		return code
	}
	if len(files) == 0 {
		return usageFailure(e.stdout, e.stderr, *asJSON, fmt.Errorf("--file is required"))
	}
	if *limit < 0 {
		return usageFailure(e.stdout, e.stderr, *asJSON, fmt.Errorf("--limit must be >= 0, got %d", *limit))
	}
	ws, err := resolveWorkspace(*workspace)
	if err != nil {
		return reportFailure(e.stdout, e.stderr, *asJSON, err)
	}
	b, done, code := openReadOnlyBackend(ctx, e, cf, fs, *asJSON)
	if b == nil {
		return code
	}
	defer func() { _ = done() }()

	resp, err := b.Precheck(ctx, model.PrecheckRequest{
		Workspace:    ws,
		Files:        []string(files),
		IncludeStale: *includeStale,
		Limit:        *limit,
	})
	if err != nil {
		return reportFailure(e.stdout, e.stderr, *asJSON, err)
	}
	if *asJSON {
		return writeJSONResult(e.stdout, e.stderr, resp)
	}
	writePrecheckText(e.stdout, resp)
	return exitOK
}

// writePrecheckText prints the verdict and each warning. Warning text is untrusted advisory data, so every
// rendered field collapses line breaks and escapes "<" to prevent tag breakout.
func writePrecheckText(w io.Writer, resp *model.PrecheckResponse) {
	_, _ = fmt.Fprintf(w, "status: %s (advisory, untrusted data: verify against the live code)\n", resp.Status)
	for _, warn := range resp.Warnings {
		_, _ = fmt.Fprintf(w, "%s: %s [%s, %s] card %s\n",
			safety.EscapeUntrustedText(warn.File),
			safety.EscapeUntrustedText(warn.Title),
			warn.Tier, warn.Freshness,
			safety.EscapeUntrustedText(warn.CardID))
		for _, de := range warn.DeadEnds {
			_, _ = fmt.Fprintf(w, "  dead end: %s\n", safety.EscapeUntrustedText(de))
		}
		for _, br := range warn.BlastRadius {
			_, _ = fmt.Fprintf(w, "  blast radius: %s\n", safety.EscapeUntrustedText(br))
		}
		for _, co := range warn.Coupled {
			_, _ = fmt.Fprintf(w, "  coupled: %s\n", safety.EscapeUntrustedText(co))
		}
	}
}

// runInspect implements "webtile-track inspect": one card, the drafts, store statistics, or the quarantine list.
func runInspect(ctx context.Context, args []string, e runEnv) int {
	fs := newFlagSet("inspect", "inspect [flags]", e.stderr)
	cf := bindConnectFlags(fs, true)
	workspace := fs.String("workspace", "", "repository directory (default: current directory)")
	id := fs.String("id", "", "card identifier for card mode, for example pat_0123abcd")
	mode := fs.String("mode", "", "card, drafts, stats, or quarantine (default: card with --id, otherwise stats)")
	limit := fs.Int("limit", 0, "maximum items for drafts or quarantine (0 uses the server default)")
	asJSON := fs.Bool("json", false, "print the response as JSON")
	if code, done := parseFlags(fs, args); done {
		return code
	}
	modeName := *mode
	if modeName == "" {
		modeName = "stats"
		if *id != "" {
			modeName = "card"
		}
	}
	switch modeName {
	case "card", "drafts", "stats", "quarantine":
	default:
		return usageFailure(e.stdout, e.stderr, *asJSON, fmt.Errorf("--mode must be card, drafts, stats, or quarantine, got %q", modeName))
	}
	if modeName == "card" && *id == "" {
		return usageFailure(e.stdout, e.stderr, *asJSON, fmt.Errorf("--id is required in card mode"))
	}
	if *limit < 0 {
		return usageFailure(e.stdout, e.stderr, *asJSON, fmt.Errorf("--limit must be >= 0, got %d", *limit))
	}
	ws, err := resolveWorkspace(*workspace)
	if err != nil {
		return reportFailure(e.stdout, e.stderr, *asJSON, err)
	}
	b, done, code := openReadOnlyBackend(ctx, e, cf, fs, *asJSON)
	if b == nil {
		return code
	}
	defer func() { _ = done() }()

	resp, err := b.Inspect(ctx, model.InspectRequest{Workspace: ws, ID: *id, Mode: modeName, Limit: *limit})
	if err != nil {
		return reportFailure(e.stdout, e.stderr, *asJSON, err)
	}
	if *asJSON {
		return writeJSONResult(e.stdout, e.stderr, resp)
	}
	writeInspectText(e.stdout, modeName, resp)
	return exitOK
}

// writeInspectText prints the inspect response for mode in human-readable form.
func writeInspectText(w io.Writer, mode string, resp *model.InspectResponse) {
	switch mode {
	case "card":
		if resp.Card == nil {
			_, _ = fmt.Fprintln(w, "no card returned")
			return
		}
		_, _ = fmt.Fprintln(w, safety.FormatUntrustedCard(model.RetrievedCard{Card: *resp.Card, Advisory: true}))
		for _, a := range resp.Anchors {
			_, _ = fmt.Fprintf(w, "anchor %s %s %s\n", a.Role, a.Path, a.Symbol)
		}
		for _, o := range resp.Outcomes {
			_, _ = fmt.Fprintf(w, "outcome %s %s %s\n", o.Result, o.At.Format(time.RFC3339), o.RunRef)
		}
	case "drafts":
		for _, d := range resp.Drafts {
			_, _ = fmt.Fprintf(w, "%s %s\n", d.ID, d.Title)
		}
	case "quarantine":
		for _, q := range resp.Quarantine {
			_, _ = fmt.Fprintf(w, "%s %s %s reasons: %v\n", q.ID, q.At.Format(time.RFC3339), q.Source, q.Reasons)
		}
	case "stats":
		if resp.Stats == nil {
			_, _ = fmt.Fprintln(w, "no statistics returned")
			return
		}
		writeStatsText(w, resp.Stats)
	}
}

// writeStatsText prints store statistics as short lines.
func writeStatsText(w io.Writer, s *model.StoreStats) {
	_, _ = fmt.Fprintf(w, "cards: %d total (%d verified, %d draft, %d mined, %d stale)\n",
		s.TotalCards, s.VerifiedCards, s.DraftCards, s.MinedCards, s.StaleCards)
	_, _ = fmt.Fprintf(w, "quarantined: %d; co-change edges: %d; store: %d bytes; schema v%d\n",
		s.QuarantineCount, s.CoChangeEdges, s.DBBytes, s.SchemaVersion)
}
