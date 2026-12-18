package workdir

import (
	"runtime"
	"strings"
	"testing"
)

func TestResolveKeepsShortAndNonWindowsPaths(t *testing.T) {
	t.Parallel()

	short := `C:\repo`
	if runtime.GOOS != "windows" {
		short = "/repo"
	}
	got, err := Resolve("git", short)
	if err != nil || got != short {
		t.Fatalf("Resolve(short) = %q, %v; want %q, nil", got, err, short)
	}
}

func TestResolvePassesLongPathThroughOutsideWindows(t *testing.T) {
	t.Parallel()

	if runtime.GOOS == "windows" {
		t.Skip("Windows enforces the working directory limit; see workdir_windows_test.go")
	}
	long := "/" + strings.Repeat("segment-of-forty-characters-long-for-test/", 8) + "repo"
	got, err := Resolve("git", long)
	if err != nil || got != long {
		t.Fatalf("Resolve(long) on %s = %q, %v; want the path unchanged", runtime.GOOS, got, err)
	}
}
