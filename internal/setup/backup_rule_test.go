package setup

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// backupFilesBeside returns the paths of the setup backup files in the directory of path.
func backupFilesBeside(t *testing.T, path string) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil && !os.IsNotExist(err) {
		t.Fatalf("read dir: %v", err)
	}
	var found []string
	for _, e := range entries {
		if strings.Contains(e.Name(), "-backup-") {
			found = append(found, filepath.Join(filepath.Dir(path), e.Name()))
		}
	}
	return found
}

// TestAgyHooksSetupTwiceThenUndoLeavesNoFile runs the sequence of F-38: setup, an identical second setup, and undo, for
// the Antigravity hooks file that setup creates. Nothing of the user's is ever in that file, so no backup may be
// written, and undo must remove the file instead of leaving {}.
func TestAgyHooksSetupTwiceThenUndoLeavesNoFile(t *testing.T) {
	t.Parallel()

	ts := newTestSetup(t, "agy")
	hooksPath := filepath.Join(ts.home, ".gemini", "config", "hooks.json")
	opts := Options{Yes: true, Harness: "agy", Hooks: "on", Skill: SkillScopeOff, UpdateCheck: "off"}
	for run := 1; run <= 2; run++ {
		if code, out, errOut := ts.runSetup(t, opts); code != ExitOK {
			t.Fatalf("setup %d exit = %d, stdout=%q stderr=%q", run, code, out, errOut)
		}
	}
	if code, out, errOut := ts.runSetup(t, Options{Yes: true, Undo: true, Harness: "agy", Skill: SkillScopeOff}); code != ExitOK {
		t.Fatalf("undo exit = %d, stdout=%q stderr=%q", code, out, errOut)
	}
	if _, err := os.Stat(hooksPath); !os.IsNotExist(err) {
		t.Fatalf("undo left %s behind (stat error %v); content: %s", hooksPath, err, readFileOrEmpty(hooksPath))
	}
	if backups := backupFilesBeside(t, hooksPath); len(backups) != 0 {
		t.Fatalf("setup, setup and undo wrote backups %v for a file that only setup wrote", backups)
	}
}

// TestUndoBacksUpAHookEntryTheUserChanged checks that an owned hook entry that differs from what setup writes is
// treated as the user's content: the user added a key to the group setup wrote. Undo removes the entry, so the file
// must be backed up first, and the backup must hold the user's key.
func TestUndoBacksUpAHookEntryTheUserChanged(t *testing.T) {
	t.Parallel()

	ts := newTestSetup(t, "agy")
	hooksPath := filepath.Join(ts.home, ".gemini", "config", "hooks.json")
	if code, out, errOut := ts.runSetup(t, Options{Yes: true, Harness: "agy", Hooks: "on", Skill: SkillScopeOff, UpdateCheck: "off"}); code != ExitOK {
		t.Fatalf("setup exit = %d, stdout=%q stderr=%q", code, out, errOut)
	}
	doc := readTestJSON(t, hooksPath)
	owned, _ := doc[setupServerName].(map[string]any)
	pre, _ := owned["PreToolUse"].([]any)
	if len(pre) == 0 {
		t.Fatalf("setup wrote no PreToolUse entry: %v", doc)
	}
	group, ok := pre[0].(map[string]any)
	if !ok {
		t.Fatalf("PreToolUse[0] is not an object: %#v", pre[0])
	}
	group["description"] = "my note on this hook"
	raw, err := encodeJSONObject(doc)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(hooksPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	if code, out, errOut := ts.runSetup(t, Options{Yes: true, Undo: true, Harness: "agy", Skill: SkillScopeOff}); code != ExitOK {
		t.Fatalf("undo exit = %d, stdout=%q stderr=%q", code, out, errOut)
	}
	backups := backupFilesBeside(t, hooksPath)
	if len(backups) != 1 {
		t.Fatalf("undo wrote backups %v, want one for a file that held the user's change", backups)
	}
	if content := readFileOrEmpty(backups[0]); !strings.Contains(content, "my note on this hook") {
		t.Fatalf("backup %s does not hold the user's change:\n%s", backups[0], content)
	}
}

// TestCursorUndoBacksUpAServerEntryTheUserChanged checks the same rule for the Cursor mcp.json entry: a user who
// added an env setting to the entry setup wrote keeps a backup when undo removes it.
func TestCursorUndoBacksUpAServerEntryTheUserChanged(t *testing.T) {
	t.Parallel()

	ts := newTestSetup(t)
	cursorDir := filepath.Join(ts.home, ".cursor")
	if err := os.MkdirAll(cursorDir, 0o700); err != nil {
		t.Fatalf("mkdir .cursor: %v", err)
	}
	if code, out, errOut := ts.runSetup(t, Options{Yes: true, Harness: "cursor", Skill: SkillScopeOff, UpdateCheck: "off"}); code != ExitOK {
		t.Fatalf("setup exit = %d, stdout=%q stderr=%q", code, out, errOut)
	}
	mcpPath := filepath.Join(cursorDir, "mcp.json")
	doc := readTestJSON(t, mcpPath)
	servers, _ := doc["mcpServers"].(map[string]any)
	entry, ok := servers[setupServerName].(map[string]any)
	if !ok {
		t.Fatalf("setup did not register %s: %v", setupServerName, doc)
	}
	entry["env"] = map[string]any{"WEBTILE_TRACK_DATA_DIR": "/data/mine"}
	raw, err := encodeJSONObject(doc)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(mcpPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	if code, out, errOut := ts.runSetup(t, Options{Yes: true, Undo: true, Harness: "cursor", Skill: SkillScopeOff}); code != ExitOK {
		t.Fatalf("undo exit = %d, stdout=%q stderr=%q", code, out, errOut)
	}
	backups := backupFilesBeside(t, mcpPath)
	if len(backups) != 1 || !strings.Contains(readFileOrEmpty(backups[0]), "/data/mine") {
		t.Fatalf("undo wrote backups %v, want one that holds the user's env setting", backups)
	}
}

// readFileOrEmpty returns the content of path, or "" when it cannot be read.
func readFileOrEmpty(path string) string {
	data, err := os.ReadFile(path) //nolint:gosec // G304: test file under t.TempDir.
	if err != nil {
		return ""
	}
	return string(data)
}
