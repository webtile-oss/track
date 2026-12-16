package setup

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSetupApplyIdempotentHooksAndUndo(t *testing.T) {
	t.Parallel()
	ts := newTestSetup(t, "claude", "codex", "pi", "opencode")
	// Seed sibling Webtile MCP entries to verify coexistence.
	ts.fake.seed("claude", "webtile-focus", "webtile-focus")
	ts.fake.seed("codex", "webtile-search", "webtile-search")

	// Dry-run must perform zero mutations and touch no files.
	code, out, errOut := ts.runSetup(t, Options{DryRun: true, Hooks: "on"})
	if code != ExitOK {
		t.Fatalf("dry-run exit = %d, stdout=%q stderr=%q", code, out, errOut)
	}
	if ts.fake.mutations() != 0 {
		t.Fatalf("dry-run performed %d mutations, want 0", ts.fake.mutations())
	}

	// Real apply with --yes --hooks=on --update-check=off.
	code, out, errOut = ts.runSetup(t, Options{Yes: true, Hooks: "on", UpdateCheck: "off"})
	if code != ExitOK {
		t.Fatalf("apply exit = %d, stdout=%q stderr=%q", code, out, errOut)
	}
	for _, cli := range []string{"claude", "codex", "pi", "opencode"} {
		if !ts.fake.has(cli, setupServerName) {
			t.Fatalf("expected %s to register %s", cli, setupServerName)
		}
	}
	if !ts.fake.has("claude", "webtile-focus") || !ts.fake.has("codex", "webtile-search") {
		t.Fatal("sibling Webtile MCP entries were disturbed")
	}

	claudeSettings := filepath.Join(ts.home, ".claude", "settings.json")
	if !fileExists(claudeSettings) {
		t.Fatalf("expected %s to be written with hooks", claudeSettings)
	}
	doc := readTestJSON(t, claudeSettings)
	preGroups := hookEventGroups(t, doc, "PreToolUse")
	if len(preGroups) == 0 {
		t.Fatalf("expected PreToolUse hook group in %v", doc)
	}
	cmds := groupCommands(t, preGroups[0])
	if len(cmds) == 0 || !strings.Contains(cmds[0], "webtile-track") {
		t.Fatalf("expected webtile-track PreToolUse command, got %v", cmds)
	}

	// Second apply must be idempotent (no additional MCP mutations).
	mutsAfterFirst := ts.fake.mutations()
	code, _, errOut = ts.runSetup(t, Options{Yes: true, Hooks: "on", UpdateCheck: "off"})
	if code != ExitOK {
		t.Fatalf("second apply exit = %d, stderr=%q", code, errOut)
	}
	if ts.fake.mutations() != mutsAfterFirst {
		t.Fatalf("second apply mutated MCP registrations: %d -> %d", mutsAfterFirst, ts.fake.mutations())
	}

	// Undo removes webtile-track and its hooks while preserving siblings.
	code, undoOut, errOut := ts.runSetup(t, Options{Yes: true, Undo: true})
	if code != ExitOK {
		t.Fatalf("undo exit = %d, stderr=%q", code, errOut)
	}
	for _, cli := range []string{"claude", "codex", "pi"} {
		if ts.fake.has(cli, setupServerName) {
			t.Fatalf("undo left %s registered in %s", setupServerName, cli)
		}
	}
	if !strings.Contains(undoOut, "opencode.json") {
		t.Fatalf("expected manual removal instruction for opencode, got %q", undoOut)
	}
	if !ts.fake.has("claude", "webtile-focus") || !ts.fake.has("codex", "webtile-search") {
		t.Fatal("undo removed sibling Webtile MCP entries")
	}
}

func TestSetupInteractiveDeclineChangesNothing(t *testing.T) {
	t.Parallel()
	ts := newTestSetup(t, "claude")
	ts.answer("n")
	code, _, errOut := ts.runSetup(t, Options{Harness: "claude"})
	if code != ExitOK {
		t.Fatalf("declined interactive setup exit = %d, stderr=%q", code, errOut)
	}
	if ts.fake.mutations() != 0 {
		t.Fatalf("declined setup performed %d mutations, want 0", ts.fake.mutations())
	}
}

func TestSetupGrokCLIAndCursorFallbackAlias(t *testing.T) {
	t.Parallel()

	t.Run("grok CLI on PATH via --harness grok and cursor alias deduplication", func(t *testing.T) {
		t.Parallel()
		ts := newTestSetup(t, "grok")
		code, out, errOut := ts.runSetup(t, Options{Yes: true, Harness: "grok,cursor", UpdateCheck: "off"})
		if code != ExitOK {
			t.Fatalf("apply exit = %d, stdout=%q stderr=%q", code, out, errOut)
		}
		if !ts.fake.has("grok", setupServerName) {
			t.Fatalf("expected grok CLI to register %s", setupServerName)
		}
		if ts.fake.mutations() != 1 {
			t.Fatalf("grok,cursor mutations = %d, want 1 (deduplicated)", ts.fake.mutations())
		}
		code, _, errOut = ts.runSetup(t, Options{Yes: true, Undo: true, Harness: "grok"})
		if code != ExitOK {
			t.Fatalf("undo exit = %d, stderr=%q", code, errOut)
		}
		if ts.fake.has("grok", setupServerName) {
			t.Fatalf("undo left %s registered in grok", setupServerName)
		}
	})

	t.Run("cursor fallback when grok CLI is absent via --harness cursor and --harness grok", func(t *testing.T) {
		t.Parallel()
		ts := newTestSetup(t) // grok is NOT on PATH
		cursorDir := filepath.Join(ts.home, ".cursor")
		if err := os.MkdirAll(cursorDir, 0o700); err != nil {
			t.Fatalf("mkdir .cursor: %v", err)
		}
		code, out, errOut := ts.runSetup(t, Options{Yes: true, Harness: "cursor", UpdateCheck: "off"})
		if code != ExitOK {
			t.Fatalf("cursor fallback apply exit = %d, stdout=%q stderr=%q", code, out, errOut)
		}
		mcpPath := filepath.Join(cursorDir, "mcp.json")
		doc := readTestJSON(t, mcpPath)
		servers, _ := doc["mcpServers"].(map[string]any)
		if _, ok := servers[setupServerName]; !ok {
			t.Fatalf("cursor mcp.json missing %s: %v", setupServerName, doc)
		}
		code, _, errOut = ts.runSetup(t, Options{Yes: true, Undo: true, Harness: "grok"})
		if code != ExitOK {
			t.Fatalf("grok-alias undo of cursor mcp.json exit = %d, stderr=%q", code, errOut)
		}
		doc = readTestJSON(t, mcpPath)
		servers, _ = doc["mcpServers"].(map[string]any)
		if _, ok := servers[setupServerName]; ok {
			t.Fatalf("undo left %s in cursor mcp.json: %v", setupServerName, doc)
		}
	})
}

func TestSetupWiresClaudePostToolUseFailureForBashAndUndoRemovesIt(t *testing.T) {
	t.Parallel()
	ts := newTestSetup(t, "claude")
	userHook := `{"hooks":{"PostToolUseFailure":[{"matcher":"Bash","hooks":[{"type":"command","command":"/usr/local/bin/notify-failure.sh"}]}]}}`
	settings := filepath.Join(ts.home, ".claude", "settings.json")
	if err := os.MkdirAll(filepath.Dir(settings), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(settings, []byte(userHook), 0o600); err != nil {
		t.Fatalf("write settings: %v", err)
	}

	code, out, errOut := ts.runSetup(t, Options{Yes: true, Harness: "claude", Hooks: "on", UpdateCheck: "off"})
	if code != ExitOK {
		t.Fatalf("apply exit = %d, stdout=%q stderr=%q", code, out, errOut)
	}
	doc := readTestJSON(t, settings)
	groups := hookEventGroups(t, doc, "PostToolUseFailure")
	var ours map[string]any
	for _, group := range groups {
		for _, command := range groupCommands(t, group) {
			if strings.Contains(command, "webtile-track") {
				ours = group
			}
		}
	}
	if ours == nil || ours["matcher"] != "Bash" {
		t.Fatalf("PostToolUseFailure groups = %v, want a Bash group that runs webtile-track", groups)
	}
	if command := groupCommands(t, ours)[0]; !strings.HasSuffix(command, "hook --harness claude --phase post") {
		t.Fatalf("PostToolUseFailure command = %q, want the post phase of the claude hook", command)
	}
	if len(groups) != 2 {
		t.Fatalf("PostToolUseFailure groups = %d, want the user's group kept beside ours", len(groups))
	}

	code, _, errOut = ts.runSetup(t, Options{Yes: true, Harness: "claude", Undo: true})
	if code != ExitOK {
		t.Fatalf("undo exit = %d, stderr=%q", code, errOut)
	}
	after := readTestJSON(t, settings)
	if got := hookEventGroups(t, after, "PostToolUseFailure"); len(got) != 1 || groupCommands(t, got[0])[0] != "/usr/local/bin/notify-failure.sh" {
		t.Fatalf("after undo PostToolUseFailure groups = %v, want only the user's group", got)
	}
}

func TestStripANSIAndRelayedCLIOutput(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		in   string
		want string
	}{
		{name: "plain text unchanged", in: "Error: config invalid", want: "Error: config invalid"},
		{name: "SGR colors and bold", in: "\x1b[91m\x1b[1mError: \x1b[0mConfig file is invalid", want: "Error: Config file is invalid"},
		{name: "24-bit color and colon subparams", in: "\x1b[38;2;255;0;0mred\x1b[0m \x1b[38:2:0:255:0mgreen\x1b[0m", want: "red green"},
		{name: "OSC hyperlink with BEL and ST", in: "\x1b]8;;https://example.com\x07docs\x1b]8;;\x07 and \x1b]0;title\x1b\\body", want: "docs and body"},
		{name: "short ESC charset sequence", in: "\x1b(Bplain\x1bM", want: "plain"},
		{name: "literal brackets without ESC kept", in: "see [91m] and [mcp]", want: "see [91m] and [mcp]"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := stripANSI(tt.in); got != tt.want {
				t.Fatalf("stripANSI(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}

	err := CommandResult{Stderr: "\x1b[91m\x1b[1mError: \x1b[0mConfig file is invalid\n"}.describe("opencode exited with status 1")
	if err == nil || err.Error() != "opencode exited with status 1: Error: Config file is invalid" {
		t.Fatalf("describe() = %v, want ANSI stripped", err)
	}
	err = CommandResult{Stderr: "\x1b[0m   \n", Stdout: "\x1b[31mfallback\x1b[0m\n"}.describe("reason")
	if err == nil || err.Error() != "reason: fallback" {
		t.Fatalf("describe() fallback stdout = %v, want ANSI stripped", err)
	}
	if got := firstLines("\x1b[91m\x1b[1mError: \x1b[0mConfig file is invalid\n\x1b[33mInvalid input mcp.servers.type\x1b[0m\nextra line\n", 2); got != "Error: Config file is invalid; Invalid input mcp.servers.type" {
		t.Fatalf("firstLines() = %q", got)
	}
}

func TestSetupStripsANSIFromRelayedOpencodeError(t *testing.T) {
	t.Parallel()
	ts := newTestSetup(t, "opencode")
	ts.fake.opencodeRejects = func(string) string {
		return "\x1b[91m\x1b[1mError: \x1b[0mConfig file is invalid\n\x1b[33mInvalid input\x1b[0m"
	}

	code, stdout, stderr := ts.runSetup(t, Options{Yes: true, Harness: "opencode", Skill: SkillScopeOff})
	if code != ExitFailure {
		t.Fatalf("expected ExitFailure when active opencode rejects config, got %d (stdout=%q stderr=%q)", code, stdout, stderr)
	}
	if strings.Contains(stdout+stderr, "\x1b") {
		t.Fatalf("relayed output still contains ANSI escape bytes:\nstdout=%q\nstderr=%q", stdout, stderr)
	}
	if !strings.Contains(stderr, "Error: Config file is invalid; Invalid input") {
		t.Fatalf("stderr missing plain error text: %q", stderr)
	}
}
