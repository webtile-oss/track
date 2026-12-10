package miner

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/webtile-oss/track/internal/model"
	"github.com/webtile-oss/track/internal/store"
)

// requireGit skips the test when no git binary is installed.
func requireGit(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git binary not available")
	}
}

// runTestGit runs git in dir with a hermetic configuration and returns trimmed combined output.
func runTestGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", append([]string{"-c", "commit.gpgsign=false"}, args...)...) //nolint:gosec // G204: test runs git inside t.TempDir().
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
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

// writeRepoFile writes content to the repository-relative path rel under dir.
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

// commitAll stages every change in dir, commits it with message, and returns the new HEAD SHA.
func commitAll(t *testing.T, dir, message string) string {
	t.Helper()
	runTestGit(t, dir, "add", "-A")
	runTestGit(t, dir, "commit", "-q", "--allow-empty", "-m", message)
	return runTestGit(t, dir, "rev-parse", "HEAD")
}

// openTestStore opens a store in a fresh temporary directory and closes it when the test ends.
func openTestStore(t *testing.T) *store.SQLiteStore {
	t.Helper()
	st, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "repo.db"), store.Options{})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	})
	return st
}

// listAll returns every active card in st, including drafts, minded and verified.
func listAll(t *testing.T, st model.Store) []model.Card {
	t.Helper()
	cards, err := st.ListCards(t.Context(), model.CardFilter{Limit: 1000})
	if err != nil {
		t.Fatalf("ListCards: %v", err)
	}
	return cards
}

// cardForFix returns the mined card whose fix commit is sha.
func cardForFix(t *testing.T, st model.Store, sha string) model.Card {
	t.Helper()
	for _, c := range listAll(t, st) {
		if c.Provenance.FixCommit == sha {
			return c
		}
	}
	t.Fatalf("no card with fix commit %s", sha)
	return model.Card{}
}
