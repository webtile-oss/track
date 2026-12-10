package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/webtile-oss/track/cmd/webtile-track/cli"
	"github.com/webtile-oss/track/internal/model"
)

func TestEndToEndStandaloneRecordLookupFeedbackHook(t *testing.T) {
	workspace := t.TempDir()
	dataDir := t.TempDir()
	t.Setenv("WEBTILE_TRACK_DATA_DIR", dataDir)

	srcFile := filepath.Join(workspace, "auth.go")
	if err := os.WriteFile(srcFile, []byte("package app\n\nfunc Refresh() error { return nil }\n"), 0o600); err != nil {
		t.Fatalf("write auth.go: %v", err)
	}

	run := func(stdin string, args ...string) (int, string, string) {
		t.Helper()
		var out, errOut bytes.Buffer
		code := cli.Run(args, strings.NewReader(stdin), &out, &errOut, defaultDeps())
		return code, out.String(), errOut.String()
	}

	// Record a verified Pattern Card through the real CLI -> engine -> SQLite pipeline.
	code, out, errOut := run("", "record", "--standalone", "--json",
		"--workspace", workspace,
		"--title", "Refresh token race under parallel requests",
		"--error-pattern", "ERR_REFRESH_RACE: token already rotated",
		"--file", "auth.go",
		"--symbol", "Refresh",
		"--root-cause", "Two concurrent requests rotated the same refresh token without singleflight.",
		"--dead-end", "Retrying the HTTP call masks the race and drops valid sessions.",
		"--fix-pattern", "Deduplicate concurrent refresh calls per user ID with singleflight.",
		"--verify-confirm", "go test -race ./...",
	)
	if code != 0 {
		t.Fatalf("record exit=%d stdout=%q stderr=%q", code, out, errOut)
	}
	var rec model.RecordResponse
	if err := json.Unmarshal([]byte(out), &rec); err != nil {
		t.Fatalf("decode record response: %v (raw=%q)", err, out)
	}
	if rec.ID == "" || rec.Quarantined {
		t.Fatalf("unexpected record response: %+v", rec)
	}

	// Lookup by error output must return StatusFound with advisory=true, executed_by_server=false.
	code, out, errOut = run("", "lookup", "--standalone", "--json",
		"--workspace", workspace,
		"--error", "ERR_REFRESH_RACE: token already rotated",
	)
	if code != 0 {
		t.Fatalf("lookup exit=%d stdout=%q stderr=%q", code, out, errOut)
	}
	var lkp model.LookupResponse
	if err := json.Unmarshal([]byte(out), &lkp); err != nil {
		t.Fatalf("decode lookup response: %v (raw=%q)", err, out)
	}
	if lkp.Status != model.StatusFound || len(lkp.Cards) == 0 || lkp.Cards[0].Card.ID != rec.ID {
		t.Fatalf("unexpected lookup response: %+v", lkp)
	}
	if !lkp.Advisory || lkp.ExecutedByServer {
		t.Fatalf("expected advisory=true executed_by_server=false, got %+v", lkp)
	}

	// Feedback increments worked count cleanly.
	code, out, errOut = run("", "feedback", "--standalone", "--json",
		"--workspace", workspace,
		"--id", rec.ID,
		"--result", "worked",
	)
	if code != 0 {
		t.Fatalf("feedback exit=%d stdout=%q stderr=%q", code, out, errOut)
	}
	var fb model.FeedbackResponse
	if err := json.Unmarshal([]byte(out), &fb); err != nil {
		t.Fatalf("decode feedback response: %v", err)
	}
	if fb.WorkedCount != 1 {
		t.Fatalf("WorkedCount = %d, want 1", fb.WorkedCount)
	}

	// PreToolUse hook on auth.go must emit compact additionalContext with the dead end.
	hookPayload, err := json.Marshal(map[string]any{
		"cwd":        workspace,
		"tool_name":  "Edit",
		"tool_input": map[string]any{"file_path": srcFile},
	})
	if err != nil {
		t.Fatalf("marshal hook payload: %v", err)
	}
	code, out, errOut = run(string(hookPayload), "hook", "--standalone", "--harness", "claude", "--phase", "pre")
	if code != 0 {
		t.Fatalf("hook pre exit=%d stdout=%q stderr=%q", code, out, errOut)
	}
	if !strings.Contains(out, "additionalContext") || !strings.Contains(out, "Retrying the HTTP call") {
		t.Fatalf("expected precheck hook additionalContext with dead end, got %q", out)
	}

	// PreToolUse hook on an unrelated file must be completely silent (0 bytes stdout).
	otherFile := filepath.Join(workspace, "unrelated.go")
	hookClean, _ := json.Marshal(map[string]any{
		"cwd":        workspace,
		"tool_name":  "Edit",
		"tool_input": map[string]any{"file_path": otherFile},
	})
	code, out, errOut = run(string(hookClean), "hook", "--standalone", "--harness", "claude", "--phase", "pre")
	if code != 0 || out != "" {
		t.Fatalf("expected silent clean hook (code=0, stdout=\"\"), got code=%d stdout=%q stderr=%q", code, out, errOut)
	}
}
