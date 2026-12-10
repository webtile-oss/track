package eval

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/webtile-oss/track/internal/model"
	"github.com/webtile-oss/track/internal/repoid"
)

// parseBefore and parseAfter are the two versions of internal/app/parse.go that the history fixture commits. The fix
// changes the same lines in the same way twice, so the two fix commits carry one patch identity.
const (
	parseBefore = "package app\n\nfunc parse(a []string) string {\n\treturn a[5]\n}\n"
	parseAfter  = "package app\n\nfunc parse(a []string) string {\n\tif len(a) < 6 {\n\t\treturn \"\"\n\t}\n\treturn a[5]\n}\n"
)

// newHistoryRepo creates a repository with five non-merge commits. The first and fourth commits carry the same fix to
// parse.go. The middle commits are an unrelated docs change and a restore of the unfixed parser, so the fix is applied
// again on top of the restore.
func newHistoryRepo(t *testing.T) string {
	t.Helper()
	requireGit(t)
	dir := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		if _, err := gitIn(t.Context(), dir, args...); err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
	}
	write := func(rel, content string) {
		t.Helper()
		full := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			t.Fatalf("mkdir %s: %v", rel, err)
		}
		if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
			t.Fatalf("write %s: %v", rel, err)
		}
	}
	commit := func(message string) {
		t.Helper()
		git("add", "-A")
		git("commit", "-q", "-m", message)
	}

	git("init", "-q")
	write("internal/app/parse.go", parseBefore)
	write("notes.txt", "start\n")
	commit("feat: initial parser")
	write("internal/app/parse.go", parseAfter)
	commit("fix: clamp index in parse")
	write("notes.txt", "second\n")
	commit("docs: update notes")
	write("internal/app/parse.go", parseBefore)
	commit("chore: restore parse")
	write("internal/app/parse.go", parseAfter)
	commit("fix: clamp index in parse again")
	return dir
}

// gitStatus returns the HEAD commit and the porcelain status of the repository at dir, so that a test can show that a
// run left the repository unchanged.
func gitStatus(t *testing.T, dir string) string {
	t.Helper()
	head, err := gitIn(t.Context(), dir, "rev-parse", "HEAD")
	if err != nil {
		t.Fatalf("rev-parse HEAD: %v", err)
	}
	status, err := gitIn(t.Context(), dir, "status", "--porcelain")
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	return strings.TrimSpace(head) + "|" + strings.TrimSpace(status)
}

// TestHistoryMinesRepeatedPatchWithoutMutatingRepo mines the fixture history. Both fix commits must be mined, the second
// must be merged into the first card by patch identity, and the two must form one repeated-patch group that collapses to
// one card. The repository must be byte-for-byte the same afterwards.
func TestHistoryMinesRepeatedPatchWithoutMutatingRepo(t *testing.T) {
	dir := newHistoryRepo(t)
	before := gitStatus(t, dir)

	ident, err := repoid.Resolve(t.Context(), dir)
	if err != nil {
		t.Fatalf("resolve fixture: %v", err)
	}
	h, err := runHistory(t.Context(), ident, t.TempDir())
	if err != nil {
		t.Fatalf("runHistory: %v", err)
	}
	if h.NotMeasured != "" {
		t.Fatalf("history not measured: %s", h.NotMeasured)
	}
	if h.Commits != 5 {
		t.Fatalf("commits scanned = %d, want 5", h.Commits)
	}
	if h.FixCommits != 2 || h.Deduplicated != 1 || h.Cards != 1 {
		t.Fatalf("mined fix=%d deduplicated=%d cards=%d, want 2, 1, 1", h.FixCommits, h.Deduplicated, h.Cards)
	}
	want := Repeats{Groups: 1, Commits: 2, Collapsed: 1}
	if h.Repeats.Groups != want.Groups || h.Repeats.Commits != want.Commits || h.Repeats.Collapsed != want.Collapsed ||
		h.Repeats.NoCard != 0 || h.Repeats.Split != 0 {
		t.Fatalf("repeats = %+v, want one group of two commits collapsed to one card", h.Repeats)
	}
	if !strings.Contains(h.RepeatRetrieval, "not measured") {
		t.Fatalf("repeated-patch retrieval = %q, want the not-measured reason", h.RepeatRetrieval)
	}
	if h.FieldCoverage.FixTemplate.Total != 1 {
		t.Fatalf("coverage total = %d, want 1 stored card", h.FieldCoverage.FixTemplate.Total)
	}

	if after := gitStatus(t, dir); after != before {
		t.Fatalf("history run changed the repository:\nbefore %q\nafter  %q", before, after)
	}
}

// TestHistoryNotGitReportsNotMeasured checks that a workspace outside git reports the history suite as not measured.
func TestHistoryNotGitReportsNotMeasured(t *testing.T) {
	h, err := runHistory(t.Context(), repoid.Identity{Root: t.TempDir()}, t.TempDir())
	if err != nil {
		t.Fatalf("runHistory: %v", err)
	}
	if !strings.Contains(h.NotMeasured, "not inside a git work tree") {
		t.Fatalf("NotMeasured = %q, want the git work tree reason", h.NotMeasured)
	}
}

// TestHistoryEmptyRepoReportsNotMeasured checks that a repository without commits reports no measurement.
func TestHistoryEmptyRepoReportsNotMeasured(t *testing.T) {
	requireGit(t)
	dir := t.TempDir()
	if _, err := gitIn(t.Context(), dir, "init", "-q"); err != nil {
		t.Fatalf("git init: %v", err)
	}
	ident, err := repoid.Resolve(t.Context(), dir)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	h, err := runHistory(t.Context(), ident, t.TempDir())
	if err != nil {
		t.Fatalf("runHistory: %v", err)
	}
	if h.NotMeasured != "the workspace has no non-merge commits" {
		t.Fatalf("NotMeasured = %q", h.NotMeasured)
	}
}

// TestLanguageOf checks the language attribution of cards from their first anchored file.
func TestLanguageOf(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"internal/app/parse.go": "go",
		"web/src/api.ts":        "typescript/javascript",
		"worker.py":             "python",
		"src/lib.rs":            "rust",
		"Makefile":              "other",
	}
	for file, want := range cases {
		c := recordWithFiles(file)
		if got := languageOf(c); got != want {
			t.Fatalf("languageOf(%s) = %q, want %q", file, got, want)
		}
	}
	if got := languageOf(recordWithFiles()); got != "none" {
		t.Fatalf("languageOf without files = %q, want none", got)
	}
}

// recordWithFiles returns a card whose signature anchors the given files.
func recordWithFiles(files ...string) model.Card {
	return model.Card{Signature: model.Signature{Files: files}}
}
