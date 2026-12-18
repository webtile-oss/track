package cli

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/webtile-oss/track/internal/model"
)

// runRecord implements "webtile-track record": it saves a Pattern Card for a bug confirmed fixed. The backend runs
// secret scrubbing, injection screening, and file-anchor validation; the CLI only passes the fields through.
func runRecord(ctx context.Context, args []string, e runEnv) int {
	fs := newFlagSet("record", "record --title <text> [flags]", e.stderr)
	cf := bindConnectFlags(fs, true)
	workspace := fs.String("workspace", "", "repository directory (default: current directory)")
	title := fs.String("title", "", "concise card title, 120 characters or fewer (required)")
	errorPattern := fs.String("error-pattern", "", "canonical error line the card matches")
	errorOutput := fs.String("error-output", "", "raw failing output the signature is derived from")
	diagCode := fs.String("diag-code", "", "structured diagnostic code, for example TS6305 or E0382")
	category := fs.String("category", "", "fix category, for example nil_check_added")
	var files csvStringList
	fs.Var(&files, "file", "repository file the fix involves (repeatable or comma-separated)")
	var symbols csvStringList
	fs.Var(&symbols, "symbol", "function, method, or type the fix involves (repeatable or comma-separated)")
	rootCause := fs.String("root-cause", "", "causal explanation of the bug")
	var deadEnds stringList
	fs.Var(&deadEnds, "dead-end", "ruled-out hypothesis (repeatable)")
	fixPattern := fs.String("fix-pattern", "", "generalized fix recipe")
	verifyRepro := fs.String("verify-repro", "", "advisory reproduction command; never executed by the server")
	verifyConfirm := fs.String("verify-confirm", "", "advisory fix-verification command; never executed by the server")
	var blastRadius stringList
	fs.Var(&blastRadius, "blast-radius", "coupled file or side-effect warning (repeatable)")
	fixCommit := fs.String("fix-commit", "", "git commit that fixed the bug")
	supersedes := fs.String("supersedes", "", "identifier of the card this one replaces")
	asJSON := fs.Bool("json", false, "print the response as JSON")
	if code, done := parseFlags(fs, args); done {
		return code
	}
	if strings.TrimSpace(*title) == "" {
		return usageFailure(e.stdout, e.stderr, *asJSON, fmt.Errorf("--title is required"))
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

	resp, err := b.Record(ctx, model.RecordRequest{
		Workspace:     ws,
		Title:         *title,
		ErrorPattern:  *errorPattern,
		ErrorOutput:   *errorOutput,
		DiagCode:      *diagCode,
		Category:      *category,
		Files:         []string(files),
		Symbols:       []string(symbols),
		RootCause:     *rootCause,
		DeadEnds:      []string(deadEnds),
		FixPattern:    *fixPattern,
		VerifyRepro:   *verifyRepro,
		VerifyConfirm: *verifyConfirm,
		BlastRadius:   []string(blastRadius),
		FixCommit:     *fixCommit,
		Supersedes:    *supersedes,
		Source:        model.SourceCLI,
	})
	if err != nil {
		return reportFailure(e.stdout, e.stderr, *asJSON, err)
	}
	code = exitOK
	if resp.Quarantined {
		// A quarantined record was not saved, so the command reports failure.
		code = exitFailure
	}
	if *asJSON {
		if out := writeJSONResult(e.stdout, e.stderr, resp); out != exitOK {
			return out
		}
		return code
	}
	writeRecordText(e.stdout, resp)
	return code
}

// writeRecordText prints the outcome of one record call.
func writeRecordText(w io.Writer, resp *model.RecordResponse) {
	switch {
	case resp.Quarantined:
		_, _ = fmt.Fprintf(w, "quarantined; the record was not saved. reasons: %s\n", strings.Join(resp.Reasons, "; "))
	case resp.Deduplicated:
		_, _ = fmt.Fprintf(w, "deduplicated into %s (tier %s)\n", resp.ID, resp.Tier)
	default:
		_, _ = fmt.Fprintf(w, "recorded %s (tier %s)\n", resp.ID, resp.Tier)
	}
	if resp.Redactions > 0 {
		_, _ = fmt.Fprintf(w, "redacted %d secret value(s)\n", resp.Redactions)
	}
	if len(resp.DroppedPaths) > 0 {
		_, _ = fmt.Fprintf(w, "dropped file anchors: %s\n", strings.Join(resp.DroppedPaths, ", "))
	}
}

// runFeedback implements "webtile-track feedback": it records whether a card worked, failed, is stale, or did not apply.
func runFeedback(ctx context.Context, args []string, e runEnv) int {
	fs := newFlagSet("feedback", "feedback --id <card> --result <outcome> [flags]", e.stderr)
	cf := bindConnectFlags(fs, true)
	workspace := fs.String("workspace", "", "repository directory (default: current directory)")
	id := fs.String("id", "", "card identifier the outcome applies to (required)")
	result := fs.String("result", "", "worked, failed, stale, or did_not_apply (required)")
	runRef := fs.String("run-ref", "", "reference to the run or session that produced the outcome")
	note := fs.String("note", "", "short free-text note")
	asJSON := fs.Bool("json", false, "print the response as JSON")
	if code, done := parseFlags(fs, args); done {
		return code
	}
	if *id == "" {
		return usageFailure(e.stdout, e.stderr, *asJSON, fmt.Errorf("--id is required"))
	}
	outcome := model.OutcomeResult(strings.ToLower(strings.TrimSpace(*result)))
	switch outcome {
	case model.OutcomeWorked, model.OutcomeFailed, model.OutcomeStale, model.OutcomeDidNotApply:
	default:
		return usageFailure(e.stdout, e.stderr, *asJSON, fmt.Errorf("--result must be worked, failed, stale, or did_not_apply, got %q", *result))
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

	resp, err := b.Feedback(ctx, model.FeedbackRequest{
		Workspace: ws,
		CardID:    *id,
		Result:    outcome,
		RunRef:    *runRef,
		Note:      *note,
	})
	if err != nil {
		return reportFailure(e.stdout, e.stderr, *asJSON, err)
	}
	if *asJSON {
		return writeJSONResult(e.stdout, e.stderr, resp)
	}
	_, _ = fmt.Fprintf(e.stdout, "feedback recorded for %s: worked %d, failed %d, wilson %.3f, freshness %s, tier %s\n",
		resp.CardID, resp.WorkedCount, resp.FailedCount, resp.WilsonScore, resp.Freshness, resp.Tier)
	return exitOK
}
