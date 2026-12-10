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
