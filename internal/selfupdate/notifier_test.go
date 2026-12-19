package selfupdate

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// notifierFixture returns a notifier backed by fg and a fixed clock, plus its cache path.
func notifierFixture(t *testing.T, fg *fakeGitHub, enabled bool, current string, now time.Time) (*Notifier, string) {
	t.Helper()
	cachePath := CachePathIn(t.TempDir())
	n := NewNotifier(NotifierOptions{
		Enabled:   enabled,
		Current:   current,
		Client:    newTestClient(fg, filepath.Join(t.TempDir(), "webtile-track")),
		CachePath: cachePath,
		Now:       func() time.Time { return now },
	})
	return n, cachePath
}

func TestNotifierDisabledMakesNoRequests(t *testing.T) {
	t.Parallel()
	fg := newFakeGitHub(t, standardRelease(t))
	n, _ := notifierFixture(t, fg, false, "v1.0.0", time.Now())

	n.Run(t.Context())
	if fg.Requests() != 0 {
		t.Fatalf("disabled check made %d requests, want 0", fg.Requests())
	}
	if n.Notice() != "" || n.Instructions() != "" {
		t.Fatal("disabled notifier must not produce a notice")
	}
}

func TestNotifierDevBuildMakesNoRequests(t *testing.T) {
	t.Parallel()
	fg := newFakeGitHub(t, standardRelease(t))
	n, _ := notifierFixture(t, fg, true, "dev", time.Now())

	n.Run(t.Context())
	if fg.Requests() != 0 {
		t.Fatalf("dev build made %d requests, want 0", fg.Requests())
	}
}

func TestNotifierFreshCacheMakesNoRequests(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 5, 2, 12, 0, 0, 0, time.UTC)
	fg := newFakeGitHub(t, standardRelease(t))
	n, cachePath := notifierFixture(t, fg, true, "v1.0.0", now)
	if err := WriteCache(cachePath, Cache{CheckedAt: now.Add(-time.Hour), Latest: "v1.0.0", URL: "https://github.com/webtile-oss/track/releases/tag/v1.0.0"}); err != nil {
		t.Fatalf("seed cache: %v", err)
	}

	n.Run(t.Context())
	if fg.Requests() != 0 {
		t.Fatalf("fresh cache made %d requests, want 0", fg.Requests())
	}
}

func TestNotifierStaleCacheChecksOnceAndKeepsTheOffer(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 5, 2, 12, 0, 0, 0, time.UTC)
	fg := newFakeGitHub(t, standardRelease(t))
	n, cachePath := notifierFixture(t, fg, true, "v1.0.0", now)
	if err := WriteCache(cachePath, Cache{CheckedAt: now.Add(-25 * time.Hour), Latest: "v1.0.0", URL: "https://github.com/webtile-oss/track/releases/tag/v1.0.0"}); err != nil {
		t.Fatalf("seed stale cache: %v", err)
	}

	n.Run(t.Context())
	if fg.Requests() != 1 {
		t.Fatalf("stale check made %d requests, want exactly 1 (the latest release lookup)", fg.Requests())
	}
	notice := n.Notice()
	if !strings.Contains(notice, "An update to webtile-track is available with bug fixes and new features.") || strings.ContainsAny(notice, "0123456789") {
		t.Fatalf("notice = %q", notice)
	}
	if !strings.Contains(notice, "run `webtile-track update`") {
		t.Fatalf("notice lacks the update step: %q", notice)
	}
	if again := n.Notice(); again != notice {
		t.Fatalf("second Notice() = %q, want the same offer: mcpserver decides when to repeat it", again)
	}
	cache, found, err := ReadCache(cachePath)
	if err != nil || !found || cache.Latest != "v1.2.3" {
		t.Fatalf("cache after check = %+v, %v, %v; want v1.2.3", cache, found, err)
	}
}

func TestNotifierCachedNewerReleaseSetsInstructionsAtStart(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 5, 2, 12, 0, 0, 0, time.UTC)
	fg := newFakeGitHub(t, standardRelease(t))
	cachePath := CachePathIn(t.TempDir())
	if err := WriteCache(cachePath, Cache{CheckedAt: now.Add(-time.Hour), Latest: "v2.0.0", URL: "https://github.com/webtile-oss/track/releases/tag/v2.0.0"}); err != nil {
		t.Fatalf("seed cache: %v", err)
	}
	n := NewNotifier(NotifierOptions{
		Enabled:   true,
		Current:   "v1.0.0",
		Client:    newTestClient(fg, ""),
		CachePath: cachePath,
		Now:       func() time.Time { return now },
	})
	if n.Instructions() != instructionText {
		t.Fatalf("Instructions() = %q, want the update instruction", n.Instructions())
	}
	if !strings.Contains(n.Notice(), "An update to webtile-track is available with bug fixes and new features.") {
		t.Fatal("cached newer release must produce a notice at start")
	}
	if fg.Requests() != 0 {
		t.Fatalf("constructing a notifier made %d requests, want 0", fg.Requests())
	}
}

func TestNotifierFailedCheckDoesNotNotify(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 5, 2, 12, 0, 0, 0, time.UTC)
	rel := standardRelease(t)
	rel.draft = true
	fg := newFakeGitHub(t, rel)
	n, _ := notifierFixture(t, fg, true, "v1.0.0", now)

	n.Run(t.Context())
	if fg.Requests() != 1 {
		t.Fatalf("failed check made %d requests, want 1", fg.Requests())
	}
	if n.Notice() != "" {
		t.Fatal("a draft release must not produce a notice")
	}
}
