package eval

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"

	"github.com/webtile-oss/track/internal/freshness"
)

// gitOutputLimit bounds the stdout of one fixture git command.
const gitOutputLimit = 32 << 20

// fixture is a git repository with one linked worktree. Both paths are canonical, so that the paths printed in
// rendered traces match the paths that the engine canonicalizes.
type fixture struct {
	checkout string
	worktree string
}

// gitIn runs git in dir with a fixed commit identity and signing turned off, and returns its standard output.
func gitIn(ctx context.Context, dir string, args ...string) (string, error) {
	full := append([]string{
		"-c", "user.name=webtile eval",
		"-c", "user.email=eval@webtile.invalid",
		"-c", "commit.gpgsign=false",
	}, args...)
	out, err := freshness.RunGit(ctx, dir, 0, gitOutputLimit, full...)
	return string(out), err
}

// buildFixture creates a repository with files committed on its only branch, plus one linked worktree at a
// detached HEAD, both under dir. Files are written in sorted path order.
func buildFixture(ctx context.Context, dir string, files map[string]string) (fixture, error) {
	checkout := filepath.Join(dir, "checkout")
	if err := os.MkdirAll(checkout, 0o700); err != nil {
		return fixture{}, fmt.Errorf("create fixture checkout: %w", err)
	}
	if _, err := gitIn(ctx, checkout, "init", "-q"); err != nil {
		return fixture{}, fmt.Errorf("git init fixture: %w", err)
	}
	for _, rel := range slices.Sorted(maps.Keys(files)) {
		full := filepath.Join(checkout, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			return fixture{}, fmt.Errorf("create fixture directory for %s: %w", rel, err)
		}
		if err := os.WriteFile(full, []byte(files[rel]), 0o600); err != nil {
			return fixture{}, fmt.Errorf("write fixture file %s: %w", rel, err)
		}
	}
	if _, err := gitIn(ctx, checkout, "add", "-A"); err != nil {
		return fixture{}, fmt.Errorf("git add fixture: %w", err)
	}
	if _, err := gitIn(ctx, checkout, "commit", "-q", "--allow-empty", "-m", "fixture: recorded failure sources"); err != nil {
		return fixture{}, fmt.Errorf("git commit fixture: %w", err)
	}

	worktree := filepath.Join(dir, "worktrees", "feature-x")
	if err := os.MkdirAll(filepath.Dir(worktree), 0o700); err != nil {
		return fixture{}, fmt.Errorf("create worktree parent: %w", err)
	}
	if _, err := gitIn(ctx, checkout, "worktree", "add", "--detach", worktree, "HEAD"); err != nil {
		return fixture{}, fmt.Errorf("git worktree add: %w", err)
	}

	canonicalCheckout, err := filepath.EvalSymlinks(checkout)
	if err != nil {
		return fixture{}, fmt.Errorf("resolve fixture checkout: %w", err)
	}
	canonicalWorktree, err := filepath.EvalSymlinks(worktree)
	if err != nil {
		return fixture{}, fmt.Errorf("resolve fixture worktree: %w", err)
	}
	return fixture{checkout: canonicalCheckout, worktree: canonicalWorktree}, nil
}
