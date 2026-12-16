package repoid

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/webtile-oss/track/internal/terr"
)

var repoIDPattern = regexp.MustCompile(`^[0-9a-f]{16}$`)

// requireGit skips the test when no git executable is available.
func requireGit(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skipf("git not installed: %v", err)
	}
}

// isolateGit points git at empty configuration and stops discovery at the test's temporary root,
// so results never depend on the developer's real git or home configuration.
func isolateGit(t *testing.T, base string) {
	t.Helper()
	t.Setenv("HOME", base)
	t.Setenv("XDG_CONFIG_HOME", base)
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(base, "gitconfig-global"))
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(base))
}

// runGit runs git with args inside dir and fails the test on error.
func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", args...) //nolint:gosec // G204: test fixture runs fixed git subcommands with test-owned paths.
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
}

// canonical returns path with symlinks evaluated, which is the form Resolve reports.
func canonical(t *testing.T, path string) string {
	t.Helper()
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatalf("EvalSymlinks(%q): %v", path, err)
	}
	return resolved
}

// newRepo creates a git repository with one commit at base/repo and returns its path.
func newRepo(t *testing.T, base string) string {
	t.Helper()
	repo := filepath.Join(base, "repo")
	if err := os.MkdirAll(repo, 0o700); err != nil {
		t.Fatal(err)
	}
	runGit(t, repo, "init", "-q", "-b", "main")
	runGit(t, repo, "-c", "user.name=test", "-c", "user.email=test@example.com", "commit", "--allow-empty", "-q", "-m", "init")
	return repo
}

func TestResolveSharesIdentityAcrossCheckoutSubdirectorySymlinkAndWorktree(t *testing.T) {
	requireGit(t)
	base := t.TempDir()
	isolateGit(t, base)
	repo := newRepo(t, base)
	inner := filepath.Join(repo, "pkg", "inner")
	if err := os.MkdirAll(inner, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "repo-link")
	if err := os.Symlink(repo, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	linked := filepath.Join(base, "linked")
	runGit(t, repo, "worktree", "add", "-q", "-b", "feature", linked)
	linkedInner := filepath.Join(linked, "pkg", "inner")
	if err := os.MkdirAll(linkedInner, 0o700); err != nil {
		t.Fatal(err)
	}

	ctx := t.Context()
	mainID, err := Resolve(ctx, repo)
	if err != nil {
		t.Fatalf("Resolve(main): %v", err)
	}
	if !mainID.IsGit || mainID.IsWorktree {
		t.Fatalf("main checkout IsGit=%v IsWorktree=%v, want true/false", mainID.IsGit, mainID.IsWorktree)
	}
	if !repoIDPattern.MatchString(mainID.ID) {
		t.Fatalf("ID %q is not 16 lowercase hex characters", mainID.ID)
	}
	wantCommon := filepath.Join(canonical(t, repo), ".git")
	if mainID.CommonDir != wantCommon {
		t.Fatalf("CommonDir = %q, want %q", mainID.CommonDir, wantCommon)
	}
	if mainID.Root != canonical(t, repo) {
		t.Fatalf("Root = %q, want %q", mainID.Root, canonical(t, repo))
	}

	cases := []struct {
		name     string
		workdir  string
		wantRoot string
		worktree bool
	}{
		{name: "subdirectory", workdir: inner, wantRoot: canonical(t, repo)},
		{name: "symlinked root", workdir: link, wantRoot: canonical(t, repo)},
		{name: "linked worktree root", workdir: linked, wantRoot: canonical(t, linked), worktree: true},
		{name: "linked worktree subdirectory", workdir: linkedInner, wantRoot: canonical(t, linked), worktree: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Resolve(t.Context(), tc.workdir)
			if err != nil {
				t.Fatalf("Resolve(%q): %v", tc.workdir, err)
			}
			if got.ID != mainID.ID {
				t.Fatalf("ID = %q, want main checkout ID %q", got.ID, mainID.ID)
			}
			if got.CommonDir != mainID.CommonDir {
				t.Fatalf("CommonDir = %q, want %q", got.CommonDir, mainID.CommonDir)
			}
			if got.Root != tc.wantRoot {
				t.Fatalf("Root = %q, want %q", got.Root, tc.wantRoot)
			}
			if got.IsWorktree != tc.worktree {
				t.Fatalf("IsWorktree = %v, want %v", got.IsWorktree, tc.worktree)
			}
			if !got.IsGit {
				t.Fatalf("IsGit = false inside a repository")
			}
		})
	}
}

func TestResolveOutsideGitFallsBackToWorkspacePath(t *testing.T) {
	base := t.TempDir()
	isolateGit(t, base)
	dir := filepath.Join(base, "plain")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}

	got, err := Resolve(t.Context(), dir)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if got.IsGit || got.IsWorktree || got.CommonDir != "" {
		t.Fatalf("outside git: IsGit=%v IsWorktree=%v CommonDir=%q, want false/false/empty", got.IsGit, got.IsWorktree, got.CommonDir)
	}
	if got.Root != canonical(t, dir) {
		t.Fatalf("Root = %q, want %q", got.Root, canonical(t, dir))
	}
	if !repoIDPattern.MatchString(got.ID) {
		t.Fatalf("ID %q is not 16 lowercase hex characters", got.ID)
	}
	if got.ID != idFor(canonical(t, dir)) {
		t.Fatalf("ID = %q, want hash of canonical workspace path", got.ID)
	}
}

func TestResolveEmptyWorkspaceUsesWorkingDirectory(t *testing.T) {
	requireGit(t)
	base := t.TempDir()
	isolateGit(t, base)
	repo := newRepo(t, base)
	inner := filepath.Join(repo, "nested")
	if err := os.MkdirAll(inner, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(inner)

	got, err := Resolve(t.Context(), "")
	if err != nil {
		t.Fatalf("Resolve(empty): %v", err)
	}
	want, err := Resolve(t.Context(), repo)
	if err != nil {
		t.Fatalf("Resolve(repo): %v", err)
	}
	if got.ID != want.ID || got.Root != want.Root || got.CommonDir != want.CommonDir || got.GitDir != want.GitDir || got.IsGit != want.IsGit {
		t.Fatalf("Resolve(empty) = %+v, want the repository identity of %+v", got, want)
	}
	if got.Dir != canonical(t, inner) {
		t.Fatalf("Resolve(empty).Dir = %q, want the working directory %q", got.Dir, canonical(t, inner))
	}
}

func TestResolveRejectsMissingAndFileWorkspaces(t *testing.T) {
	base := t.TempDir()
	isolateGit(t, base)
	file := filepath.Join(base, "note.txt")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, workspace := range []string{filepath.Join(base, "missing"), file} {
		_, err := Resolve(t.Context(), workspace)
		code, ok := terr.CodeOf(err)
		if !ok || code != terr.CodeInvalidRequest {
			t.Fatalf("Resolve(%q) error = %v, want %s", workspace, err, terr.CodeInvalidRequest)
		}
	}
}

func TestResolveReturnsCallerCancellationInsteadOfFallback(t *testing.T) {
	requireGit(t)
	base := t.TempDir()
	isolateGit(t, base)
	repo := newRepo(t, base)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	_, err := Resolve(ctx, repo)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Resolve with canceled context error = %v, want context.Canceled", err)
	}
}

func TestScrubbedEnvRemovesWebtileAndGitRedirectVariables(t *testing.T) {
	environ := []string{
		"PATH=/usr/bin",
		"WEBTILE_TRACK_DATA_DIR=/data",
		"webtile_track_log_level=debug",
		"GIT_DIR=/elsewhere/.git",
		"git_work_tree=/elsewhere",
		"GIT_COMMON_DIR=/common",
		"GIT_TRACE=1",
		"HOME=/home/user",
	}

	got := scrubbedEnv(environ)
	want := []string{"PATH=/usr/bin", "GIT_TRACE=1", "HOME=/home/user"}
	if !slices.Equal(got, want) {
		t.Fatalf("scrubbedEnv = %q, want %q", got, want)
	}
}
