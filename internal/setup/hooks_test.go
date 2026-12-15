package setup

import (
	"os"
	"path/filepath"
	"reflect"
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

	added, err := withOwnedHooks(user, desired)
	if err != nil {
		t.Fatalf("add: %v", err)
	}
	if added["theme"] != "dark" {
		t.Fatalf("unrelated key lost: %v", added["theme"])
	}
	if !reflect.DeepEqual(user, mustJSON(t, `{"theme":"dark","hooks":{"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"/usr/local/bin/audit.sh"}]}]}}`)) {
		t.Fatal("withOwnedHooks mutated its input document")
	}

	removed, err := withOwnedHooks(added, nil)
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
	first, err := withOwnedHooks(mustJSON(t, `{}`), desired)
	if err != nil {
		t.Fatalf("first: %v", err)
	}
	second, err := withOwnedHooks(first, desired)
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
	removed, err := withOwnedHooks(ours, nil)
	if err != nil {
		t.Fatalf("remove: %v", err)
	}
	if _, ok := removed["hooks"]; ok {
		t.Fatalf("hooks key left behind after removing our only entry: %v", removed)
	}

	empty := mustJSON(t, `{"hooks":{}}`)
	unchanged, err := withOwnedHooks(empty, nil)
	if err != nil {
		t.Fatalf("empty hooks: %v", err)
	}
	if !reflect.DeepEqual(unchanged, empty) {
		t.Fatalf("a user's empty hooks object must survive: %v", unchanged)
	}
}

func TestWithOwnedHooksRefusesNonArrayEvent(t *testing.T) {
	t.Parallel()
	_, err := withOwnedHooks(mustJSON(t, `{"hooks":{"PreToolUse":"oops"}}`), nil)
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
	if _, err := file.save(testNow()); err != nil {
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
