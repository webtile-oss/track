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
	"github.com/webtile-oss/track/internal/workdir"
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
	// directory, or of the canonical project root outside git.
	ID string
	// Root is the canonical absolute work-tree root of the repository, or the canonical project root outside git.
	Root string
	// Dir is the canonical absolute workspace directory that the caller named. It is Root itself or a directory
	// below it, and a relative path in the caller's command output is relative to it.
	Dir string
	// Aliases are other spellings of Root that a tool can print for the same directory, such as the path of a symbolic
	// link that leads to it. They are never empty strings and never equal Root.
	Aliases []string
	// GitDir is the canonical absolute git directory of this work tree: the common directory for the main checkout and
	// the per-worktree directory for a linked worktree. Empty outside git.
	GitDir string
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
// directory, and subdirectories resolve to the same Root. Outside a git work tree the identity is the
// nearest directory above the workspace that holds a project marker file such as go.mod or package.json, or
// the workspace itself when none does, so that a subdirectory of a project shares the project's store. When git is
// not installed the identity is found the same way.
//
// The git layout is read from the files of the work tree, which starts no process. Only a layout that those files
// cannot explain, such as a work tree moved by core.worktree, starts git, with stdin on the null device, a bounded
// deadline, and WEBTILE_* and git directory-redirection variables removed from its environment. A context canceled
// by the caller is returned as an error rather than as a fallback identity, because a fallback would split the store.
func Resolve(ctx context.Context, workspace string) (Identity, error) {
	if err := ctx.Err(); err != nil {
		return Identity{}, fmt.Errorf("locate git repository: %w", err)
	}
	dir, err := canonicalWorkspace(workspace)
	if err != nil {
		return Identity{}, err
	}
	loc, inWorkTree, err := locateGit(ctx, dir)
	if err != nil {
		return Identity{}, err
	}
	if !inWorkTree {
		root := projectRoot(dir)
		return Identity{ID: idFor(root), Root: root, Dir: dir, Aliases: aliasesOf(workspace, root, dir)}, nil
	}
	return Identity{
		ID:         idFor(loc.commonDir),
		Root:       loc.root,
		Dir:        dir,
		Aliases:    aliasesOf(workspace, loc.root, dir),
		GitDir:     loc.gitDir,
		CommonDir:  loc.commonDir,
		IsGit:      true,
		IsWorktree: loc.gitDir != loc.commonDir,
	}, nil
}

// aliasesOf returns the spelling of root that the caller's own path to the workspace implies, when it differs from the
// canonical root. A workspace reached through a symbolic link is printed by tools under the link, so the link
// spelling of the root has to be recognized as the root.
func aliasesOf(workspace, root, dir string) []string {
	if strings.TrimSpace(workspace) == "" {
		return nil
	}
	given, err := filepath.Abs(workspace)
	if err != nil || given == dir {
		return nil
	}
	rel, err := filepath.Rel(root, dir)
	if err != nil {
		return nil
	}
	alias := given
	if rel != "." {
		trimmed, ok := strings.CutSuffix(filepath.ToSlash(given), "/"+filepath.ToSlash(rel))
		if !ok {
			return nil
		}
		alias = filepath.FromSlash(trimmed)
	}
	if alias == "" || alias == root {
		return nil
	}
	return []string{alias}
}

// projectMarkers are the files and directories whose presence marks the root of a project that is not under git.
var projectMarkers = []string{
	"go.mod", "go.work", "package.json", "pyproject.toml", "setup.py", "setup.cfg", "Cargo.toml", "pom.xml",
	"build.gradle", "build.gradle.kts", "settings.gradle", "Gemfile", "composer.json", "mix.exs", "deno.json",
	"CMakeLists.txt", "Package.swift", ".hg", ".svn",
}

// projectRoot returns the nearest directory at or above dir that holds a project marker, or dir itself when there is
// none. The search never reaches the home directory, the temporary directory, or the root of the file system, because
// a marker there belongs to no single project.
func projectRoot(dir string) string {
	stop := map[string]struct{}{string(filepath.Separator): {}}
	if home, err := os.UserHomeDir(); err == nil {
		stop[canonicalOrSelf(home)] = struct{}{}
	}
	stop[canonicalOrSelf(os.TempDir())] = struct{}{}
	for cur := dir; ; {
		if _, barred := stop[cur]; barred {
			return dir
		}
		for _, marker := range projectMarkers {
			if _, err := os.Stat(filepath.Join(cur, marker)); err == nil {
				return cur
			}
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return dir
		}
		cur = parent
	}
}

// canonicalOrSelf returns p with symbolic links resolved and spelled as the file system stores it, or p when that
// fails.
func canonicalOrSelf(p string) string {
	if resolved, err := filepath.EvalSymlinks(p); err == nil {
		return CanonicalDiskPath(resolved)
	}
	return p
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

// locateGit finds the git work tree that contains dir. It reads the files of the work tree first and starts git only for
// a layout that the files cannot explain. It reports false without error when dir is outside a git work tree.
func locateGit(ctx context.Context, dir string) (gitLocation, bool, error) {
	lay, found := discoverGit(dir)
	switch found {
	case discoveryNone:
		return gitLocation{}, false, nil
	case discoveryFound:
		loc, err := canonicalLocation(lay, dir)
		if err == nil {
			return loc, true, nil
		}
		// A layout that cannot be made canonical, such as a gitdir file that names a missing directory, is left to git.
	}
	return locateGitProcess(ctx, dir)
}

// canonicalLocation makes the paths of lay canonical.
func canonicalLocation(lay gitLayout, base string) (gitLocation, error) {
	root, err := canonicalPath(lay.root, base)
	if err != nil {
		return gitLocation{}, err
	}
	gitDir, err := canonicalPath(lay.gitDir, base)
	if err != nil {
		return gitLocation{}, err
	}
	commonDir, err := canonicalPath(lay.commonDir, base)
	if err != nil {
		return gitLocation{}, err
	}
	return gitLocation{root: root, gitDir: gitDir, commonDir: commonDir}, nil
}

// locateGitProcess runs one git rev-parse in dir. It reports false without error when dir is outside a git
// work tree or git is not installed, and it returns an error for a deadline, a canceled context, or
// unexpected git output.
func locateGitProcess(ctx context.Context, dir string) (gitLocation, bool, error) {
	gitCtx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	workDir, err := workdir.Resolve("git", dir)
	if err != nil {
		return gitLocation{}, false, err
	}
	cmd := exec.CommandContext(gitCtx, "git", "rev-parse", "--show-toplevel", "--git-dir", "--git-common-dir")
	cmd.Dir = workDir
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
