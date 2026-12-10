package daemon

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

// socketDirFiles lists every file a daemon test may create inside a shortSocketDir.
var socketDirFiles = []string{"d.sock", "t.sock", "daemon.lock", "daemon.log"}

// shortSocketDir returns a 0700 directory whose socket paths stay below the 104/108-byte sockaddr_un sun_path
// limit. It uses t.TempDir when that path is short enough. Otherwise it creates a short directory under
// GOTMPDIR or TMPDIR, the disk-backed scratch roots, and skips the test when neither is set, so no test writes
// to the system temporary directory.
func shortSocketDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if len(dir)+len("/d.sock")+24 < 100 {
		privateSocketDir(t, dir)
		return dir
	}
	root := os.Getenv("GOTMPDIR")
	if root == "" {
		root = os.Getenv("TMPDIR")
	}
	if root == "" {
		t.Skip("set GOTMPDIR or TMPDIR so Unix socket paths fit the sun_path limit")
	}
	//nolint:usetesting // shortSocketDir needs a path shorter than t.TempDir allows for Unix socket sun_path limits.
	short, err := os.MkdirTemp(root, "f")
	if err != nil {
		t.Fatalf("MkdirTemp(%q): %v", root, err)
	}
	privateSocketDir(t, short)
	cleanupSocketDir(t, short)
	return short
}

// privateSocketDir sets dir to owner-only permissions.
func privateSocketDir(t *testing.T, dir string) {
	t.Helper()
	if err := os.Chmod(dir, 0o700); err != nil { //nolint:gosec // G302: 0700 is the owner-only private mode for socket directories.
		t.Fatalf("Chmod(%s): %v", dir, err)
	}
}

// cleanupSocketDir removes the known test files and then the directory itself. It never removes recursively.
func cleanupSocketDir(t *testing.T, dir string) {
	t.Helper()
	t.Cleanup(func() {
		for _, name := range socketDirFiles {
			removeIfPresent(t, filepath.Join(dir, name))
		}
		removeIfPresent(t, dir)
	})
}

// removeIfPresent removes path, ignoring a missing file.
func removeIfPresent(t *testing.T, path string) {
	t.Helper()
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) { //nolint:gosec // G703: test removes exact files inside its own scratch directory.
		t.Errorf("remove %s: %v", path, err)
	}
}
