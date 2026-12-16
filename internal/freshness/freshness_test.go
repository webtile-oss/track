package freshness

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/webtile-oss/track/internal/config"
	"github.com/webtile-oss/track/internal/model"
)

// requireGit skips the test when no git binary is installed.
func requireGit(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git binary not available")
	}
}

// runTestGit runs git in dir with a hermetic configuration and returns trimmed stdout.
func runTestGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", append([]string{"-c", "commit.gpgsign=false"}, args...)...) //nolint:gosec // G204: test runs git inside t.TempDir().
	cmd.Dir = dir
	cmd.Env = append(gitEnv(os.Environ()),
		"GIT_CONFIG_GLOBAL="+os.DevNull,
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=Track Test",
		"GIT_AUTHOR_EMAIL=test@webtile.local",
		"GIT_COMMITTER_NAME=Track Test",
		"GIT_COMMITTER_EMAIL=test@webtile.local",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// newRepo creates an empty git repository in a fresh temporary directory.
func newRepo(t *testing.T) string {
	t.Helper()
	requireGit(t)
	dir := t.TempDir()
	runTestGit(t, dir, "init", "-q")
	return dir
}

// writeRepoFile writes content to the repository-relative path under dir.
func writeRepoFile(t *testing.T, dir, rel, content string) {
	t.Helper()
	full := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
		t.Fatalf("mkdir for %s: %v", rel, err)
	}
	if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", rel, err)
	}
}

// commitAll stages every change in dir and commits it, returning the new HEAD SHA.
func commitAll(t *testing.T, dir, message string) string {
	t.Helper()
	runTestGit(t, dir, "add", "-A")
	runTestGit(t, dir, "commit", "-q", "-m", message)
	return runTestGit(t, dir, "rev-parse", "HEAD")
}

// fixCard returns a card that records fix as its fix commit.
func fixCard(fix string) model.Card {
	return model.Card{
		ID:         "pat_fresh",
		Tier:       model.TierMined,
		Source:     model.SourceGitMine,
		Provenance: model.Provenance{FixCommit: fix, Freshness: model.FreshnessFresh},
	}
}

// fixAnchor returns a fix-role anchor for path with an optional content hash.
func fixAnchor(path, lineHash string) model.Anchor {
	return model.Anchor{CardID: "pat_fresh", Role: model.AnchorFix, Path: path, LineHash: lineHash}
}

// newTestChecker returns a Checker with the default configuration.
func newTestChecker(t *testing.T) *Checker {
	t.Helper()
	return NewChecker(config.Default())
}

func TestCheckCardFreshWhenAnchoredFileUnchangedSinceFix(t *testing.T) {
	dir := newRepo(t)
	writeRepoFile(t, dir, "pkg/parse.go", "package pkg\n")
	fix := commitAll(t, dir, "fix: parse")
	writeRepoFile(t, dir, "other/unrelated.go", "package other\n")
	commitAll(t, dir, "feat: unrelated change")

	got, reason := newTestChecker(t).CheckCard(t.Context(), dir, fixCard(fix), []model.Anchor{fixAnchor("pkg/parse.go", "")})
	if got != model.FreshnessFresh || reason != "" {
		t.Fatalf("CheckCard = (%q, %q), want (fresh, \"\")", got, reason)
	}
}

func TestCheckCardFreshWhenFixIsHead(t *testing.T) {
	dir := newRepo(t)
	writeRepoFile(t, dir, "pkg/parse.go", "package pkg\n")
	fix := commitAll(t, dir, "fix: parse")

	got, _ := newTestChecker(t).CheckCard(t.Context(), dir, fixCard(fix), []model.Anchor{fixAnchor("pkg/parse.go", "")})
	if got != model.FreshnessFresh {
		t.Fatalf("freshness = %q, want fresh", got)
	}
}

func TestCheckCardDriftedWhenAnchoredFileChangedAfterFix(t *testing.T) {
	dir := newRepo(t)
	writeRepoFile(t, dir, "pkg/parse.go", "package pkg\n")
	writeRepoFile(t, dir, "pkg/other.go", "package pkg\n")
	fix := commitAll(t, dir, "fix: parse")
	writeRepoFile(t, dir, "pkg/parse.go", "package pkg\n\nfunc Parse() {}\n")
	commitAll(t, dir, "refactor parse")

	got, reason := newTestChecker(t).CheckCard(t.Context(), dir, fixCard(fix), []model.Anchor{fixAnchor("pkg/parse.go", ""), fixAnchor("pkg/other.go", "")})
	if got != model.FreshnessDrifted {
		t.Fatalf("freshness = %q, want drifted (reason %q)", got, reason)
	}
	if !strings.Contains(reason, "1 of 2 anchored file(s) changed") || !strings.Contains(reason, "pkg/parse.go") {
		t.Fatalf("drift reason = %q, want count and changed file", reason)
	}
	if strings.Contains(reason, "pkg/other.go") {
		t.Fatalf("drift reason %q lists an unchanged file", reason)
	}
}

func TestCheckCardStaleWhenEveryAnchoredFileDeleted(t *testing.T) {
	dir := newRepo(t)
	writeRepoFile(t, dir, "pkg/parse.go", "package pkg\n")
	fix := commitAll(t, dir, "fix: parse")
	if err := os.Remove(filepath.Join(dir, "pkg", "parse.go")); err != nil {
		t.Fatalf("remove: %v", err)
	}
	commitAll(t, dir, "delete parse")

	got, reason := newTestChecker(t).CheckCard(t.Context(), dir, fixCard(fix), []model.Anchor{fixAnchor("pkg/parse.go", "")})
	if got != model.FreshnessStale {
		t.Fatalf("freshness = %q, want stale (reason %q)", got, reason)
	}
	if !strings.Contains(reason, "deleted") || !strings.Contains(reason, "pkg/parse.go") {
		t.Fatalf("stale reason = %q, want deletion and file", reason)
	}
}

func TestCheckCardDriftedWhenOnlySomeAnchoredFilesDeleted(t *testing.T) {
	dir := newRepo(t)
	writeRepoFile(t, dir, "pkg/parse.go", "package pkg\n")
	writeRepoFile(t, dir, "pkg/keep.go", "package pkg\n")
	fix := commitAll(t, dir, "fix: parse")
	if err := os.Remove(filepath.Join(dir, "pkg", "parse.go")); err != nil {
		t.Fatalf("remove: %v", err)
	}
	commitAll(t, dir, "delete parse")

	got, _ := newTestChecker(t).CheckCard(t.Context(), dir, fixCard(fix), []model.Anchor{fixAnchor("pkg/parse.go", ""), fixAnchor("pkg/keep.go", "")})
	if got != model.FreshnessDrifted {
		t.Fatalf("freshness = %q, want drifted", got)
	}
}

func TestCheckCardDriftedWhenAnchorLineHashChangedWithoutCommit(t *testing.T) {
	dir := newRepo(t)
	writeRepoFile(t, dir, "pkg/parse.go", "package pkg\n")
	fix := commitAll(t, dir, "fix: parse")
	recorded := ContentHash(filepath.Join(dir, "pkg", "parse.go"))

	got, _ := newTestChecker(t).CheckCard(t.Context(), dir, fixCard(fix), []model.Anchor{fixAnchor("pkg/parse.go", recorded)})
	if got != model.FreshnessFresh {
		t.Fatalf("unchanged content: freshness = %q, want fresh", got)
	}

	writeRepoFile(t, dir, "pkg/parse.go", "package pkg\n// edited in the working tree\n")
	got, reason := newTestChecker(t).CheckCard(t.Context(), dir, fixCard(fix), []model.Anchor{fixAnchor("pkg/parse.go", recorded)})
	if got != model.FreshnessDrifted || !strings.Contains(reason, "pkg/parse.go") {
		t.Fatalf("edited content: CheckCard = (%q, %q), want drifted naming the file", got, reason)
	}
}

func TestCheckCardExistenceFallbackOutsideGit(t *testing.T) {
	dir := t.TempDir()
	writeRepoFile(t, dir, "pkg/parse.go", "package pkg\n")
	checker := newTestChecker(t)

	got, reason := checker.CheckCard(t.Context(), dir, fixCard(""), []model.Anchor{fixAnchor("pkg/parse.go", "")})
	if got != model.FreshnessFresh || reason != "" {
		t.Fatalf("all present: CheckCard = (%q, %q), want fresh", got, reason)
	}

	if err := os.Remove(filepath.Join(dir, "pkg", "parse.go")); err != nil {
		t.Fatalf("remove: %v", err)
	}
	got, reason = checker.CheckCard(t.Context(), dir, fixCard(""), []model.Anchor{fixAnchor("pkg/parse.go", "")})
	if got != model.FreshnessStale || !strings.Contains(reason, "missing") {
		t.Fatalf("all missing: CheckCard = (%q, %q), want stale naming missing files", got, reason)
	}
}

func TestCheckCardExistenceFallbackWhenFixCommitUnknown(t *testing.T) {
	dir := newRepo(t)
	writeRepoFile(t, dir, "pkg/parse.go", "package pkg\n")
	commitAll(t, dir, "initial")

	got, _ := newTestChecker(t).CheckCard(t.Context(), dir, fixCard("0123456789abcdef0123456789abcdef01234567"), []model.Anchor{fixAnchor("pkg/parse.go", "")})
	if got != model.FreshnessFresh {
		t.Fatalf("unknown fix commit with present file: freshness = %q, want fresh", got)
	}
}

func TestCheckCardKeepsExplicitStale(t *testing.T) {
	card := fixCard("")
	card.Provenance.Freshness = model.FreshnessStale
	card.Provenance.DriftReason = "reported stale via feedback"

	got, reason := newTestChecker(t).CheckCard(t.Context(), t.TempDir(), card, []model.Anchor{fixAnchor("pkg/parse.go", "")})
	if got != model.FreshnessStale || reason != "reported stale via feedback" {
		t.Fatalf("CheckCard = (%q, %q), want explicit stale kept", got, reason)
	}
}

func TestCheckCardFreshWithoutWatchedAnchors(t *testing.T) {
	coupledOnly := []model.Anchor{{CardID: "pat_fresh", Role: model.AnchorCoupled, Path: "pkg/parse.go"}}
	got, reason := newTestChecker(t).CheckCard(t.Context(), t.TempDir(), fixCard(""), coupledOnly)
	if got != model.FreshnessFresh || reason != "" {
		t.Fatalf("no raise/fix anchors: CheckCard = (%q, %q), want fresh", got, reason)
	}
}

func TestCheckCardRejectsEscapingAnchorPaths(t *testing.T) {
	got, _ := newTestChecker(t).CheckCard(t.Context(), t.TempDir(), fixCard(""), []model.Anchor{fixAnchor("../outside.go", "")})
	if got != model.FreshnessFresh {
		t.Fatalf("escaping anchor counted as watched: freshness = %q, want fresh", got)
	}
}

// countingRunner wraps the production runner and counts invocations per git subcommand.
type countingRunner struct {
	calls map[string]int
}

func (r *countingRunner) run(ctx context.Context, dir string, maxBytes int64, args ...string) ([]byte, error) {
	r.calls[args[0]]++
	return RunGit(ctx, dir, 0, maxBytes, args...)
}

func TestCheckCardHEADCacheHit(t *testing.T) {
	dir := newRepo(t)
	writeRepoFile(t, dir, "pkg/parse.go", "package pkg\n")
	fix := commitAll(t, dir, "fix: parse")

	checker := newTestChecker(t)
	counter := &countingRunner{calls: map[string]int{}}
	checker.run = counter.run
	headReads := 0
	checker.readHead = func(repoRoot string) (string, bool) {
		headReads++
		return readHeadFiles(repoRoot)
	}

	for range 3 {
		if got, _ := checker.CheckCard(t.Context(), dir, fixCard(fix), []model.Anchor{fixAnchor("pkg/parse.go", "")}); got != model.FreshnessFresh {
			t.Fatalf("freshness = %q, want fresh", got)
		}
	}
	if headReads != 1 {
		t.Fatalf("HEAD file read ran %d times for three checks in one repository, want 1 (cache hit)", headReads)
	}
	if counter.calls["rev-parse"] != 0 {
		t.Fatalf("rev-parse ran %d times when HEAD files were readable, want 0", counter.calls["rev-parse"])
	}

	// When the file reader declines, rev-parse runs once and is cached across repeated checks.
	fallback := newTestChecker(t)
	fbCounter := &countingRunner{calls: map[string]int{}}
	fallback.run = fbCounter.run
	fallback.readHead = func(string) (string, bool) { return "", false }
	for range 3 {
		if got, _ := fallback.CheckCard(t.Context(), dir, fixCard(fix), []model.Anchor{fixAnchor("pkg/parse.go", "")}); got != model.FreshnessFresh {
			t.Fatalf("fallback freshness = %q, want fresh", got)
		}
	}
	if fbCounter.calls["rev-parse"] != 1 {
		t.Fatalf("fallback rev-parse ran %d times for three checks, want 1 (cache hit)", fbCounter.calls["rev-parse"])
	}
}

func TestCheckCardHEADCacheExpires(t *testing.T) {
	dir := newRepo(t)
	writeRepoFile(t, dir, "pkg/parse.go", "package pkg\n")
	fix := commitAll(t, dir, "fix: parse")

	checker := newTestChecker(t)
	counter := &countingRunner{calls: map[string]int{}}
	checker.run = counter.run
	headReads := 0
	checker.readHead = func(repoRoot string) (string, bool) {
		headReads++
		return readHeadFiles(repoRoot)
	}
	now := checker.now()
	checker.now = func() time.Time { return now }

	checker.CheckCard(t.Context(), dir, fixCard(fix), []model.Anchor{fixAnchor("pkg/parse.go", "")})
	checker.now = func() time.Time { return now.Add(headCacheTTL + time.Second) }
	checker.CheckCard(t.Context(), dir, fixCard(fix), []model.Anchor{fixAnchor("pkg/parse.go", "")})
	if headReads != 2 {
		t.Fatalf("HEAD file read ran %d times after TTL expiry, want 2", headReads)
	}
	if counter.calls["rev-parse"] != 0 {
		t.Fatalf("rev-parse ran %d times when HEAD files were readable, want 0", counter.calls["rev-parse"])
	}

	// Verify TTL expiry on the git rev-parse fallback path as well.
	fallback := newTestChecker(t)
	fbCounter := &countingRunner{calls: map[string]int{}}
	fallback.run = fbCounter.run
	fallback.readHead = func(string) (string, bool) { return "", false }
	fallback.now = func() time.Time { return now }
	fallback.CheckCard(t.Context(), dir, fixCard(fix), []model.Anchor{fixAnchor("pkg/parse.go", "")})
	fallback.now = func() time.Time { return now.Add(headCacheTTL + time.Second) }
	fallback.CheckCard(t.Context(), dir, fixCard(fix), []model.Anchor{fixAnchor("pkg/parse.go", "")})
	if fbCounter.calls["rev-parse"] != 2 {
		t.Fatalf("fallback rev-parse ran %d times after TTL expiry, want 2", fbCounter.calls["rev-parse"])
	}
}

func TestCheckCardExistenceDetectsLineHashDriftWithoutFixCommit(t *testing.T) {
	dir := t.TempDir()
	writeRepoFile(t, dir, "pkg/f.go", "package pkg\nfunc Old() {}\n")
	recorded := ContentHash(filepath.Join(dir, "pkg", "f.go"))
	checker := newTestChecker(t)

	if got, _ := checker.CheckCard(t.Context(), dir, fixCard(""), []model.Anchor{fixAnchor("pkg/f.go", recorded)}); got != model.FreshnessFresh {
		t.Fatalf("unchanged content: freshness = %q, want fresh", got)
	}
	writeRepoFile(t, dir, "pkg/f.go", "package pkg\nfunc BrandNew() {}\n")
	got, reason := checker.CheckCard(t.Context(), dir, fixCard(""), []model.Anchor{fixAnchor("pkg/f.go", recorded)})
	if got != model.FreshnessDrifted || !strings.Contains(reason, "pkg/f.go") {
		t.Fatalf("rewritten content without fix commit: CheckCard = (%q, %q), want drifted naming pkg/f.go", got, reason)
	}
}

func TestHEADCacheIsBounded(t *testing.T) {
	checker := newTestChecker(t)
	for i := range maxHeadEntries + 10 {
		checker.evictHeadsLocked("")
		checker.heads[filepath.Join("repo", string(rune('a'+i%26)), string(rune('A'+i/26)))] = headEntry{sha: "x", ok: true, at: checker.now()}
	}
	if len(checker.heads) > maxHeadEntries {
		t.Fatalf("cache holds %d entries, want at most %d", len(checker.heads), maxHeadEntries)
	}
}

func TestContentHashNormalizesLineEndings(t *testing.T) {
	dir := t.TempDir()
	lf := filepath.Join(dir, "lf.go")
	crlf := filepath.Join(dir, "crlf.go")
	writeRepoFile(t, dir, "lf.go", "package a\n\nfunc A() {}\n")
	writeRepoFile(t, dir, "crlf.go", "package a\r\n\r\nfunc A() {}\r\n")

	if ContentHash(lf) == "" || ContentHash(lf) != ContentHash(crlf) {
		t.Fatalf("ContentHash differs between LF and CRLF: %q vs %q", ContentHash(lf), ContentHash(crlf))
	}
	if ContentHash(filepath.Join(dir, "missing.go")) != "" {
		t.Fatal("ContentHash of a missing file is not empty")
	}
}

func TestRunGitRejectsOversizedOutput(t *testing.T) {
	dir := newRepo(t)
	writeRepoFile(t, dir, "big.txt", strings.Repeat("x", 4096))
	commitAll(t, dir, "big")

	_, err := RunGit(t.Context(), dir, 0, 64, "show", "HEAD:big.txt")
	if !errors.Is(err, ErrOutputTooLarge) {
		t.Fatalf("RunGit error = %v, want ErrOutputTooLarge", err)
	}
}

func TestGitEnvScrubsWebtileAndRedirectVariables(t *testing.T) {
	env := gitEnv([]string{
		"WEBTILE_TRACK_DATA_DIR=/x",
		"webtile_search_token=secret",
		"GIT_DIR=/elsewhere",
		"git_common_dir=/elsewhere",
		"PATH=/usr/bin",
	})
	for _, kv := range env {
		key, _, _ := strings.Cut(kv, "=")
		if strings.EqualFold(key, "WEBTILE_TRACK_DATA_DIR") || strings.EqualFold(key, "webtile_search_token") ||
			strings.EqualFold(key, "GIT_DIR") || strings.EqualFold(key, "git_common_dir") {
			t.Fatalf("gitEnv kept %q", kv)
		}
	}
	if !slices.Contains(env, "PATH=/usr/bin") {
		t.Fatal("gitEnv dropped an ordinary variable")
	}
}
