// Package repoid resolves a workspace directory to the stable repository identity that keys its
// SQLite store, so the main checkout, every linked git worktree, and every subdirectory or symlinked
// path of one repository share a single store.
package repoid

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/webtile-oss/track/internal/config"
	"github.com/webtile-oss/track/internal/terr"
)

// gitTimeout bounds each git rev-parse subprocess started by Resolve.
const gitTimeout = config.DefaultGitTimeout

// gitWaitDelay bounds how long Resolve waits for git's output pipe to close after git exits.
const gitWaitDelay = time.Second

// webtileEnvPrefix marks environment variables that Resolve removes before running git.
const webtileEnvPrefix = "WEBTILE_"

// gitRedirectVars are git environment variables that move repository discovery away from the
// workspace, so Resolve removes them before running git.
var gitRedirectVars = []string{"GIT_DIR", "GIT_COMMON_DIR", "GIT_WORK_TREE"}

// Identity is the canonical repository identity of a workspace directory.
type Identity struct {
	// ID is the first 16 lowercase hex characters of the SHA-256 digest of the canonical git common
	// directory, or of the canonical workspace path outside git.
	ID string
	// Root is the canonical absolute work-tree root of the repository, or the canonical workspace path
	// outside git.
	Root string
	// CommonDir is the canonical absolute git common directory shared by all worktrees; empty outside git.
	CommonDir string
	// IsGit reports whether the workspace lies inside a git work tree.
	IsGit bool
	// IsWorktree reports whether the workspace belongs to a linked worktree rather than the main checkout.
	IsWorktree bool
}

// gitLocation holds the canonical absolute paths that git reports for a work tree.
type gitLocation struct {
	root      string
	gitDir    string
	commonDir string
}

// Resolve returns the repository identity of workspace, or of the current working directory when
// workspace is empty. The workspace must be an existing directory. Subdirectories, symlinked paths,
// the main checkout, and linked git worktrees of one repository resolve to the same ID and common
// directory, and subdirectories resolve to the same Root. Outside a git work tree, or when git is not
// installed, the identity falls back to the canonical workspace path.
//
// Git runs with stdin on the null device, a bounded deadline, and WEBTILE_* and git
// directory-redirection variables removed from its environment. A context canceled by the caller is
// returned as an error rather than as a fallback identity, because a fallback would split the store.
func Resolve(ctx context.Context, workspace string) (Identity, error) {
	dir, err := canonicalWorkspace(workspace)
	if err != nil {
		return Identity{}, err
	}
	loc, inWorkTree, err := locateGit(ctx, dir)
	if err != nil {
		return Identity{}, err
	}
	if !inWorkTree {
		return Identity{ID: idFor(dir), Root: dir}, nil
	}
	return Identity{
		ID:         idFor(loc.commonDir),
		Root:       loc.root,
		CommonDir:  loc.commonDir,
		IsGit:      true,
		IsWorktree: loc.gitDir != loc.commonDir,
	}, nil
}

// canonicalWorkspace returns the absolute, symlink-resolved path of an existing workspace directory.
func canonicalWorkspace(workspace string) (string, error) {
	if workspace == "" {
		cwd, err := os.Getwd()
		if err != nil {
			return "", terr.Wrap(terr.CodeInternal, "resolve working directory", err)
		}
		workspace = cwd
	}
	abs, err := filepath.Abs(workspace)
	if err != nil {
		return "", terr.Wrap(terr.CodeInvalidRequest, fmt.Sprintf("resolve workspace path %q", workspace), err)
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", terr.Wrap(terr.CodeInvalidRequest, fmt.Sprintf("resolve workspace path %q", workspace), err)
	}
	resolved = CanonicalDiskPath(resolved)
	info, err := os.Stat(resolved)
	if err != nil {
		return "", terr.Wrap(terr.CodeInvalidRequest, fmt.Sprintf("stat workspace %q", resolved), err)
	}
	if !info.IsDir() {
		return "", terr.New(terr.CodeInvalidRequest, fmt.Sprintf("workspace is not a directory: %q", resolved))
	}
	return resolved, nil
}

// locateGit runs one git rev-parse in dir. It reports false without error when dir is outside a git
// work tree or git is not installed, and it returns an error for a deadline, a canceled context, or
// unexpected git output.
func locateGit(ctx context.Context, dir string) (gitLocation, bool, error) {
	gitCtx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	cmd := exec.CommandContext(gitCtx, "git", "rev-parse", "--show-toplevel", "--git-dir", "--git-common-dir")
	cmd.Dir = dir
	// GIT_OPTIONAL_LOCKS=0 keeps this read-only probe from writing the index or taking optional locks.
	cmd.Env = append(scrubbedEnv(os.Environ()), "GIT_OPTIONAL_LOCKS=0")
	cmd.WaitDelay = gitWaitDelay
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := cmd.Run(); err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return gitLocation{}, false, fmt.Errorf("locate git repository: %w", ctxErr)
		}
		if gitCtx.Err() != nil {
			return gitLocation{}, false, terr.Wrap(terr.CodeTimeout, "git rev-parse exceeded its deadline", err)
		}
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) || errors.Is(err, exec.ErrNotFound) {
			return gitLocation{}, false, nil
		}
		return gitLocation{}, false, terr.Wrap(terr.CodeInternal, "run git rev-parse", err)
	}
	lines := strings.Split(strings.TrimRight(stdout.String(), "\r\n"), "\n")
	if len(lines) != 3 {
		return gitLocation{}, false, terr.New(terr.CodeInternal, fmt.Sprintf("git rev-parse printed %d lines, want 3", len(lines)))
	}
	root, err := canonicalPath(strings.TrimRight(lines[0], "\r"), dir)
	if err != nil {
		return gitLocation{}, false, err
	}
	gitDir, err := canonicalPath(strings.TrimRight(lines[1], "\r"), dir)
	if err != nil {
		return gitLocation{}, false, err
	}
	commonDir, err := canonicalPath(strings.TrimRight(lines[2], "\r"), dir)
	if err != nil {
		return gitLocation{}, false, err
	}
	return gitLocation{root: root, gitDir: gitDir, commonDir: commonDir}, true, nil
}

// canonicalPath returns p with symlinks evaluated and spelled as the file system stores it. Git prints some paths
// relative to the directory it ran in, so a relative p is joined onto base first, which is that directory in its
// canonical spelling. Otherwise the same repository reached through another spelling of its path would get another
// identity.
func canonicalPath(p, base string) (string, error) {
	if !filepath.IsAbs(p) {
		p = filepath.Join(base, p)
	}
	resolved, err := filepath.EvalSymlinks(p)
	if err != nil {
		return "", terr.Wrap(terr.CodeInternal, fmt.Sprintf("canonicalize git path %q", p), err)
	}
	return CanonicalDiskPath(resolved), nil
}

// idFor returns the repository ID for a canonical path: the first 16 hex characters of its SHA-256
// digest, computed over the slash-separated path.
func idFor(canonical string) string {
	sum := sha256.Sum256([]byte(filepath.ToSlash(canonical)))
	return hex.EncodeToString(sum[:8])
}

// scrubbedEnv returns environ without WEBTILE_* variables and without git directory-redirection
// variables. Keys are matched case-insensitively because Windows environment names are.
func scrubbedEnv(environ []string) []string {
	kept := make([]string, 0, len(environ))
	for _, kv := range environ {
		key, _, _ := strings.Cut(kv, "=")
		if isScrubbedEnvKey(key) {
			continue
		}
		kept = append(kept, kv)
	}
	return kept
}

// isScrubbedEnvKey reports whether key is a WEBTILE_* or git directory-redirection variable name.
func isScrubbedEnvKey(key string) bool {
	if len(key) >= len(webtileEnvPrefix) && strings.EqualFold(key[:len(webtileEnvPrefix)], webtileEnvPrefix) {
		return true
	}
	return slices.ContainsFunc(gitRedirectVars, func(name string) bool {
		return strings.EqualFold(key, name)
	})
}
