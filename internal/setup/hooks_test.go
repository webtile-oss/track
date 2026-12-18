package setup

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

// mustJSON decodes a JSON object literal for tests.
func mustJSON(t *testing.T, literal string) map[string]any {
	t.Helper()
	doc, err := decodeJSONObject([]byte(literal))
	if err != nil {
		t.Fatalf("decode literal %s: %v", literal, err)
	}
	return doc
}

func TestOwnedHookCommandRecognisesOnlyWebtileTrack(t *testing.T) {
	t.Parallel()
	cases := map[string]bool{
		"webtile-track hook --harness claude --phase pre":                        true,
		"'/opt/bin/webtile-track' hook --harness codex --phase post":             true,
		`"C:\Program Files\webtile-track.exe" hook --harness claude --phase pre`: true,
		"/usr/bin/webtile-scrape hook --harness claude --phase pre":              false,
		"webtile-track-helper hook --harness claude --phase pre":                 false,
		"webtile-track serve":     false,
		"/usr/local/bin/audit.sh": false,
	}
	for command, want := range cases {
		if got := ownedHookCommand(command); got != want {
			t.Errorf("ownedHookCommand(%q) = %v, want %v", command, got, want)
		}
	}
}

func TestHookCommandIsOwnedAndExact(t *testing.T) {
	t.Parallel()
	got, err := hookCommand("webtile-track", "claude", "pre")
	if err != nil {
		t.Fatalf("hookCommand: %v", err)
	}
	if got != "webtile-track hook --harness claude --phase pre" {
		t.Fatalf("hookCommand = %q", got)
	}
	for _, program := range []string{"webtile-track", "/opt/my tools/webtile-track"} {
		command, err := hookCommand(program, "codex", "post")
		if err != nil {
			t.Fatalf("hookCommand(%q): %v", program, err)
		}
		if !ownedHookCommand(command) {
			t.Errorf("hookCommand(%q) = %q is not recognised as owned", program, command)
		}
	}
	if _, err := hookCommand(`C:\bad"dir\webtile-track.exe`, "claude", "pre"); err == nil && strings.Contains(`C:\bad"dir\webtile-track.exe`, `"`) {
		// Only Windows refuses double quotes; elsewhere quoting is safe and the call succeeds.
		if isWindowsHost() {
			t.Fatal("a double quote in a Windows path must be refused")
		}
	}
}

// isWindowsHost reports whether hook quoting uses Windows rules on this test host.
func isWindowsHost() bool {
	return os.PathSeparator == '\\'
}

func TestWithOwnedHooksKeepsUserEntriesAndRemovesOnlyOurs(t *testing.T) {
	t.Parallel()
	user := mustJSON(t, `{"theme":"dark","hooks":{"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"/usr/local/bin/audit.sh"}]}]}}`)
	desired := []hookEntry{{event: "PreToolUse", matcher: "Edit", command: "webtile-track hook --harness claude --phase pre"}}

	added, _, err := withOwnedHooks(user, desired)
	if err != nil {
		t.Fatalf("add: %v", err)
	}
	if added["theme"] != "dark" {
		t.Fatalf("unrelated key lost: %v", added["theme"])
	}
	if !reflect.DeepEqual(user, mustJSON(t, `{"theme":"dark","hooks":{"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"/usr/local/bin/audit.sh"}]}]}}`)) {
		t.Fatal("withOwnedHooks mutated its input document")
	}

	removed, _, err := withOwnedHooks(added, nil)
	if err != nil {
		t.Fatalf("remove: %v", err)
	}
	if !reflect.DeepEqual(removed, user) {
		t.Fatalf("removing our hooks did not restore the user document:\n got %v\nwant %v", removed, user)
	}
}

func TestWithOwnedHooksIsIdempotent(t *testing.T) {
	t.Parallel()
	desired := []hookEntry{
		{event: "PreToolUse", matcher: "Edit|Write", command: "webtile-track hook --harness claude --phase pre"},
		{event: "PostToolUse", matcher: "Bash", command: "webtile-track hook --harness claude --phase post"},
	}
	first, _, err := withOwnedHooks(mustJSON(t, `{}`), desired)
	if err != nil {
		t.Fatalf("first: %v", err)
	}
	second, _, err := withOwnedHooks(first, desired)
	if err != nil {
		t.Fatalf("second: %v", err)
	}
	if !reflect.DeepEqual(first, second) {
		t.Fatalf("second wiring changed the document:\n first %v\nsecond %v", first, second)
	}
	if n := len(hookEventGroups(t, second, "PreToolUse")); n != 1 {
		t.Fatalf("PreToolUse groups = %d, want exactly 1 (no duplicates)", n)
	}
}

func TestWithOwnedHooksDropsEmptyHooksOnlyWhenItRemovedOurs(t *testing.T) {
	t.Parallel()
	ours := mustJSON(t, `{"hooks":{"PostToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"webtile-track hook --harness claude --phase post"}]}]}}`)
	removed, _, err := withOwnedHooks(ours, nil)
	if err != nil {
		t.Fatalf("remove: %v", err)
	}
	if _, ok := removed["hooks"]; ok {
		t.Fatalf("hooks key left behind after removing our only entry: %v", removed)
	}

	empty := mustJSON(t, `{"hooks":{}}`)
	unchanged, _, err := withOwnedHooks(empty, nil)
	if err != nil {
		t.Fatalf("empty hooks: %v", err)
	}
	if !reflect.DeepEqual(unchanged, empty) {
		t.Fatalf("a user's empty hooks object must survive: %v", unchanged)
	}
}

func TestWithOwnedHooksRefusesNonArrayEvent(t *testing.T) {
	t.Parallel()
	_, _, err := withOwnedHooks(mustJSON(t, `{"hooks":{"PreToolUse":"oops"}}`), nil)
	requireErrContains(t, err, "hooks.PreToolUse is not a JSON array")
}

func TestWriteBackupFileNeverOverwrites(t *testing.T) {
	t.Parallel()
	base := filepath.Join(t.TempDir(), "settings.json.webtile-track-backup-20260503T090000Z")
	first, err := writeBackupFile(base, []byte("first"))
	if err != nil {
		t.Fatalf("first backup: %v", err)
	}
	second, err := writeBackupFile(base, []byte("second"))
	if err != nil {
		t.Fatalf("second backup: %v", err)
	}
	if first == second {
		t.Fatal("two backups in the same second must not share a name")
	}
	if readTestFile(t, first) != "first" || readTestFile(t, second) != "second" {
		t.Fatal("a backup was overwritten")
	}
}

func TestLoadJSONDocRefusesInvalidFileWithoutChangingIt(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "settings.json")
	writeTestFile(t, path, "not json")
	_, err := loadJSONDoc(path)
	requireErrContains(t, err, "is not a JSON object")
	if got := readTestFile(t, path); got != "not json" {
		t.Fatalf("invalid file was modified: %q", got)
	}
}

func TestJSONDocSaveKeepsNumbersExact(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "mcp.json")
	writeTestFile(t, path, `{"big": 12345678901234567890, "ratio": 1.50}`)
	file, err := loadJSONDoc(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if _, err := file.save(testNow(), false); err != nil {
		t.Fatalf("save: %v", err)
	}
	saved := readTestFile(t, path)
	for _, want := range []string{"12345678901234567890", "1.50"} {
		if !strings.Contains(saved, want) {
			t.Errorf("saved file lost the number %s:\n%s", want, saved)
		}
	}
}

func TestWithMCPServerKeepsSiblingsAndRemovesOnlyOurs(t *testing.T) {
	t.Parallel()
	doc := mustJSON(t, `{"mcpServers":{"webtile-search":{"command":"webtile-search"},"other":{"command":"x"}}}`)
	added, err := withMCPServer(doc, cursorEntry("webtile-track"))
	if err != nil {
		t.Fatalf("add: %v", err)
	}
	registered, err := serverRegistered(added)
	if err != nil || !registered {
		t.Fatalf("serverRegistered after add = %v, %v", registered, err)
	}
	removed, err := withMCPServer(added, nil)
	if err != nil {
		t.Fatalf("remove: %v", err)
	}
	if !reflect.DeepEqual(removed, doc) {
		t.Fatalf("removing webtile-track must restore the siblings:\n got %v\nwant %v", removed, doc)
	}
}

func TestWriteSkillRemovesOnlyManagedFiles(t *testing.T) {
	t.Parallel()
	t.Run("sibling skill folder untouched", func(t *testing.T) {
		t.Parallel()
		base := t.TempDir()
		writeTestFile(t, filepath.Join(base, ".claude", "skills", "webtile-focus", "SKILL.md"), "# focus\n")
		file, err := readSkillFile(base, claudeSkillsDir)
		if err != nil {
			t.Fatalf("readSkillFile: %v", err)
		}
		if file.state != skillAbsent {
			t.Fatalf("webtile-track skill state = %v, want absent (sibling must not count)", file.state)
		}
	})
}

func TestAgyNamedHooksPreserveSiblingsAndIdempotency(t *testing.T) {
	t.Parallel()
	doc := mustJSON(t, `{"custom-lint":{"PostToolUse":[{"matcher":"edit_file","hooks":[{"type":"command","command":"/usr/local/bin/user-lint"}]}]}}`)
	desired, err := jsonHookHarnesses[1].entries("webtile-track")
	if err != nil {
		t.Fatalf("entries: %v", err)
	}
	added, err := withOwnedNamedHooks(doc, "webtile-track", desired, 10)
	if err != nil {
		t.Fatalf("add: %v", err)
	}
	if _, ok := added["custom-lint"]; !ok {
		t.Fatal("custom-lint was removed")
	}
	trackEntry, ok := added["webtile-track"].(map[string]any)
	if !ok {
		t.Fatal("webtile-track named hook missing")
	}
	preInvokeList, ok := trackEntry["PreInvocation"].([]any)
	if !ok || len(preInvokeList) != 1 {
		t.Fatalf("PreInvocation missing or malformed: %#v", trackEntry["PreInvocation"])
	}
	preInvokeHandler, ok := preInvokeList[0].(map[string]any)
	if !ok || preInvokeHandler["type"] != "command" || preInvokeHandler["matcher"] != nil {
		t.Fatalf("PreInvocation must be a flat handler object (no matcher): %#v", preInvokeList[0])
	}
	// Round-trip through JSON encode/decode (with UseNumber) to verify exact idempotency.
	encoded, err := encodeJSONObject(added)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	reloaded, err := decodeJSONObject(encoded)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	again, err := withOwnedNamedHooks(reloaded, "webtile-track", desired, 10)
	if err != nil {
		t.Fatalf("re-add: %v", err)
	}
	if !reflect.DeepEqual(reloaded, again) {
		t.Fatalf("re-applying agy named hooks was not idempotent:\n got %#v\nwant %#v", again, reloaded)
	}
	removed, err := withOwnedNamedHooks(reloaded, "webtile-track", nil, 10)
	if err != nil {
		t.Fatalf("remove: %v", err)
	}
	if !reflect.DeepEqual(removed, doc) {
		t.Fatalf("removing agy hooks did not restore original doc:\n got %#v\nwant %#v", removed, doc)
	}
}

func TestHooksClaudeNullTimeoutNotebookEditAndAgyUndoOrphan(t *testing.T) {
	t.Parallel()
	// Claude settings.json with "hooks": null must be accepted and receive NotebookEdit + explicit timeout: 10.
	ts := newTestSetup(t, "claude", "agy")
	claudeSettings := filepath.Join(ts.home, ".claude", "settings.json")
	writeTestFile(t, claudeSettings, `{"hooks":null,"theme":"dark"}`)

	code, stdout, stderr := ts.runSetup(t, Options{Yes: true, Harness: "claude,agy", Hooks: "on", Skill: SkillScopeOff})
	if code != ExitOK {
		t.Fatalf("apply exit = %d (stderr=%q)\nstdout:\n%s", code, stderr, stdout)
	}
	doc := readTestJSON(t, claudeSettings)
	for _, ev := range []string{"PreToolUse", "PostToolUse", "PostToolUseFailure"} {
		groups := hookEventGroups(t, doc, ev)
		if len(groups) != 1 {
			t.Fatalf("claude %s groups = %d, want 1", ev, len(groups))
		}
		matcher, _ := groups[0]["matcher"].(string)
		if ev != "PostToolUseFailure" && !strings.Contains(matcher, "NotebookEdit") {
			t.Fatalf("claude %s matcher missing NotebookEdit: %v", ev, groups[0]["matcher"])
		}
		handlers, ok := groups[0]["hooks"].([]any)
		if !ok || len(handlers) == 0 {
			t.Fatalf("claude %s missing handlers: %#v", ev, groups[0]["hooks"])
		}
		handler, ok := handlers[0].(map[string]any)
		if !ok {
			t.Fatalf("claude %s handler not object: %#v", ev, handlers[0])
		}
		if handler["timeout"] != json.Number("10") {
			t.Fatalf("claude %s timeout = %#v, want 10", ev, handler["timeout"])
		}
	}

	// Antigravity hooks.json carries expanded edit matchers and removes orphan {"enabled": true} shell on --undo.
	agyPath := filepath.Join(ts.home, ".gemini", "config", "hooks.json")
	agyDoc := readTestJSON(t, agyPath)
	trackObj, ok := agyDoc["webtile-track"].(map[string]any)
	if !ok {
		t.Fatalf("agy webtile-track entry missing: %v", agyDoc)
	}
	preList, ok := trackObj["PreToolUse"].([]any)
	if !ok || len(preList) == 0 {
		t.Fatalf("agy PreToolUse missing: %v", trackObj)
	}
	preGroup, ok := preList[0].(map[string]any)
	if !ok {
		t.Fatalf("agy PreToolUse[0] not object: %#v", preList[0])
	}
	agyMatcher, _ := preGroup["matcher"].(string)
	for _, tool := range []string{"edit_file", "write_file", "edit_notebook", "write_to_file", "replace_file_content", "multi_replace_file_content"} {
		if !strings.Contains(agyMatcher, tool) {
			t.Fatalf("agy PreToolUse matcher missing %q: %v", tool, preGroup["matcher"])
		}
	}
	// Add an "enabled": true flag (as Antigravity UI does) and verify --undo deletes the whole webtile-track key.
	trackObj["enabled"] = true
	raw, err := encodeJSONObject(agyDoc)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(agyPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	code, _, stderr = ts.runSetup(t, Options{Yes: true, Undo: true, Harness: "agy", Skill: SkillScopeOff})
	if code != ExitOK {
		t.Fatalf("agy undo exit = %d (stderr=%q)", code, stderr)
	}
	if _, err := os.Stat(agyPath); err == nil {
		afterAgy := readTestJSON(t, agyPath)
		if _, exists := afterAgy["webtile-track"]; exists {
			t.Fatalf("agy --undo left orphan webtile-track shell behind: %v", afterAgy)
		}
	} else if !os.IsNotExist(err) {
		t.Fatalf("stat agy hooks file: %v", err)
	}
}

func TestCodexHooksSlotPreservingAndUndoShiftWarning(t *testing.T) {
	t.Parallel()
	// Track at slot 0, Focus at slot 1: updating Track must keep Track at slot 0 and Focus at slot 1!
	doc := mustJSON(t, `{
		"hooks": {
			"PreToolUse": [
				{"matcher": "Edit", "hooks": [{"type": "command", "command": "webtile-track hook --harness codex --phase pre"}]},
				{"matcher": "Edit", "hooks": [{"type": "command", "command": "webtile-focus hook --harness codex --phase pre"}]}
			]
		}
	}`)
	desired := []hookEntry{{event: "PreToolUse", matcher: "apply_patch|Edit|Write", command: "/opt/bin/webtile-track hook --harness codex --phase pre"}}
	updated, shifted, err := withOwnedHooks(doc, desired)
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	if shifted {
		t.Fatal("in-place update reported shifted=true")
	}
	groups := hookEventGroups(t, updated, "PreToolUse")
	if len(groups) != 2 {
		t.Fatalf("groups = %d, want 2", len(groups))
	}
	if got := groupCommands(t, groups[0])[0]; !strings.Contains(got, "webtile-track") {
		t.Fatalf("slot 0 = %q, want webtile-track preserved in place", got)
	}
	if got := groupCommands(t, groups[1])[0]; !strings.Contains(got, "webtile-focus") {
		t.Fatalf("slot 1 = %q, want webtile-focus preserved at index 1", got)
	}

	// Removing Track at slot 0 shifts Focus (1 -> 0) and must set shifted=true AND emit [hooks.state] warning on --undo.
	ts := newTestSetup(t, "codex")
	hooksPath := filepath.Join(ts.home, ".codex", "hooks.json")
	raw, err := encodeJSONObject(updated)
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, hooksPath, string(raw))
	code, stdout, stderr := ts.runSetup(t, Options{Yes: true, Undo: true, Harness: "codex", Skill: SkillScopeOff})
	if code != ExitOK {
		t.Fatalf("codex undo exit = %d (stderr=%q)", code, stderr)
	}
	if !strings.Contains(stdout, "[hooks.state]") {
		t.Fatalf("codex --undo missing [hooks.state] index-shift warning:\n%s", stdout)
	}
	after := readTestJSON(t, hooksPath)
	afterGroups := hookEventGroups(t, after, "PreToolUse")
	if len(afterGroups) != 1 || !strings.Contains(groupCommands(t, afterGroups[0])[0], "webtile-focus") {
		t.Fatalf("codex --undo disturbed webtile-focus hook: %v", afterGroups)
	}
}

func TestPiManagedExtensionInstallIdempotentUndoAndForeignSafety(t *testing.T) {
	t.Parallel()
	ts := newTestSetup(t, "pi")
	extPath := filepath.Join(ts.home, ".pi", "agent", "extensions", "webtile-track.ts")

	// Install via --hooks=on.
	code, stdout, stderr := ts.runSetup(t, Options{Yes: true, Harness: "pi", Hooks: "on", Skill: SkillScopeOff})
	if code != ExitOK {
		t.Fatalf("pi hooks install exit = %d (stderr=%q)\nstdout:\n%s", code, stderr, stdout)
	}
	info, err := os.Stat(extPath)
	if err != nil {
		t.Fatalf("expected managed Pi extension at %s: %v", extPath, err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != piExtensionMode {
		t.Fatalf("Pi extension mode = %o, want %o", info.Mode().Perm(), piExtensionMode)
	}
	body := readTestFile(t, extPath)
	for _, want := range []string{piExtensionMarker, `"tool_call"`, `"tool_result"`, `structuredContent`, `details`, `POST_TOOLS`} {
		if !strings.Contains(body, want) {
			t.Errorf("webtile-track.ts missing %q", want)
		}
	}

	// Second run is idempotent.
	code, stdout, stderr = ts.runSetup(t, Options{Yes: true, Harness: "pi", Hooks: "on", Skill: SkillScopeOff})
	if code != ExitOK {
		t.Fatalf("second run exit = %d (stderr=%q)", code, stderr)
	}
	if !strings.Contains(stdout, "already wired in "+extPath) {
		t.Fatalf("expected idempotent extension line:\n%s", stdout)
	}

	// Undo removes managed extension cleanly.
	code, _, stderr = ts.runSetup(t, Options{Yes: true, Undo: true, Harness: "pi", Skill: SkillScopeOff})
	if code != ExitOK {
		t.Fatalf("undo exit = %d (stderr=%q)", code, stderr)
	}
	if fileExists(extPath) {
		t.Fatalf("undo left managed Pi extension behind at %s", extPath)
	}

	// Foreign extension without marker is never overwritten or deleted.
	writeTestFile(t, extPath, "// user custom extension\nexport default function() {}\n")
	code, stdout, stderr = ts.runSetup(t, Options{Yes: true, Harness: "pi", Hooks: "on", Skill: SkillScopeOff})
	if code != ExitOK {
		t.Fatalf("foreign install exit = %d (stderr=%q)", code, stderr)
	}
	if !strings.Contains(stdout, "was not written by setup") {
		t.Fatalf("foreign extension not reported as skipped:\n%s", stdout)
	}
	if got := readTestFile(t, extPath); !strings.Contains(got, "user custom extension") {
		t.Fatalf("foreign extension was modified: %q", got)
	}
}
