//go:build windows

package workdir

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/webtile-oss/track/internal/terr"
)

func TestResolveLongDirectoryUsesShortFormOrNamesTheCause(t *testing.T) {
	t.Parallel()

	// Build a directory of more than 260 characters under t.TempDir. The \\?\ prefix lets os.MkdirAll create it.
	long := t.TempDir()
	for unitLen(long) < 300 {
		long = filepath.Join(long, "segment-of-forty-characters-long-for-test")
	}
	if err := os.MkdirAll(`\\?\`+long, 0o700); err != nil {
		t.Fatalf("create long directory: %v", err)
	}

	got, err := Resolve("git", long)
	if err != nil {
		if !strings.Contains(err.Error(), "cannot start git in") || !strings.Contains(err.Error(), "subst") {
			t.Fatalf("Resolve error %q does not name the cause and the fix", err)
		}
		if code, ok := terr.CodeOf(err); !ok || code != terr.CodeInvalidRequest {
			t.Fatalf("Resolve error code = %q, want %s", code, terr.CodeInvalidRequest)
		}
		return
	}
	if unitLen(got) >= maxWorkingDirUnits {
		t.Fatalf("Resolve returned %d units, want fewer than %d", unitLen(got), maxWorkingDirUnits)
	}
	if info, statErr := os.Stat(got); statErr != nil || !info.IsDir() {
		t.Fatalf("short form %q is not a usable directory: %v", got, statErr)
	}
}

func TestResolveShortDirectoryIsUnchangedOnWindows(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	got, err := Resolve("git", dir)
	if err != nil || got != dir {
		t.Fatalf("Resolve(%q) = %q, %v; want the path unchanged", dir, got, err)
	}
}
