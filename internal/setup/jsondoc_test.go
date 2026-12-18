package setup

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// backupsIn returns the names of the setup backup files that sit beside path.
func backupsIn(t *testing.T, path string) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatalf("read dir: %v", err)
	}
	var names []string
	for _, e := range entries {
		if strings.Contains(e.Name(), "-backup-") {
			names = append(names, e.Name())
		}
	}
	return names
}

func TestJSONDocSaveWritesNoBackupWhenOnlyOwnedEntriesExisted(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "hooks.json")
	writeTestFile(t, path, `{"hooks":{"PreToolUse":[]}}`)
	file, err := loadJSONDoc(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	file.doc = map[string]any{"owned": true}
	backup, err := file.save(testNow(), true)
	if err != nil {
		t.Fatalf("save: %v", err)
	}
	if backup != "" || len(backupsIn(t, path)) != 0 {
		t.Fatalf("save wrote a backup (%q, %v) for a file that held only setup's entries", backup, backupsIn(t, path))
	}
}

func TestJSONDocSaveBacksUpUserContent(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "hooks.json")
	writeTestFile(t, path, `{"userSetting":true}`)
	file, err := loadJSONDoc(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	file.doc = map[string]any{"userSetting": true, "owned": true}
	backup, err := file.save(testNow(), false)
	if err != nil {
		t.Fatalf("save: %v", err)
	}
	if backup == "" || len(backupsIn(t, path)) != 1 {
		t.Fatalf("save wrote no backup for a file holding user content (backup %q)", backup)
	}
}

func TestJSONDocSaveDeletesFileThatOnlyOwnedEntriesLeftEmpty(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "hooks.json")
	writeTestFile(t, path, `{"hooks":{"PreToolUse":[{"matcher":"","hooks":[]}]}}`)
	file, err := loadJSONDoc(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	file.doc = map[string]any{}
	if _, err := file.save(testNow(), true); err != nil {
		t.Fatalf("save: %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("file left after undo: stat error %v", err)
	}
	if len(backupsIn(t, path)) != 0 {
		t.Fatalf("undo wrote a backup: %v", backupsIn(t, path))
	}
}

func TestSameFileModeIgnoresBitsOnlyWhereTheyAreNotStored(t *testing.T) {
	saved := modeBitsStored
	t.Cleanup(func() { modeBitsStored = saved })

	modeBitsStored = false
	if !sameFileMode(0o666, skillFileMode) {
		t.Fatal("without stored mode bits, sameFileMode must accept a 0666 report")
	}
	modeBitsStored = true
	if sameFileMode(0o666, skillFileMode) {
		t.Fatal("with stored mode bits, sameFileMode must reject a 0666 file for a 0644 want")
	}
	if !sameFileMode(skillFileMode, skillFileMode) {
		t.Fatal("sameFileMode must accept the wanted mode")
	}
}
