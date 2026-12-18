package workdir

import (
	"errors"
	"fmt"
	"runtime"
	"strings"
	"testing"

	"github.com/webtile-oss/track/internal/terr"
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

// TestTooLongErrorReachesTheCaller checks that the error for a too-long Windows working directory is a typed
// INVALID_REQUEST error that names the cause and the fix, also when a caller wraps it. The daemon and the MCP tools
// replace the message of an untyped or INTERNAL_ERROR error with "internal error", so an untyped error would hide the
// cause from every caller that goes through them.
func TestTooLongErrorReachesTheCaller(t *testing.T) {
	t.Parallel()

	dir := `C:\` + strings.Repeat("a", 300)
	err := fmt.Errorf("read git history of %s: %w", dir, tooLongError("git", dir, 303))
	te, ok := errors.AsType[*terr.Error](err)
	if !ok || te.Code != terr.CodeInvalidRequest {
		t.Fatalf("error %v is not an INVALID_REQUEST terr error", err)
	}
	for _, want := range []string{"cannot start git in " + dir, "the path is 303 characters", "longer than 247 characters", "subst"} {
		if !strings.Contains(te.Message, want) {
			t.Fatalf("message %q does not contain %q", te.Message, want)
		}
	}
}
