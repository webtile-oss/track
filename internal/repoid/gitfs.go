// Package repoid resolves a workspace directory to the stable repository identity that keys its
// SQLite store, so the main checkout, every linked git worktree, and every subdirectory or symlinked
// path of one repository share a single store. This file finds the git layout of a work tree by reading
// files, which costs microseconds, where starting git costs milliseconds on every hook call.
package repoid

import (
	"bufio"
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
)

// maxGitFileBytes bounds how much of a small git metadata file (.git, HEAD, commondir, config) is read.
const maxGitFileBytes = 64 << 10

// gitLayout holds the paths of one work tree as the files on disk spell them, before they are made canonical.
type gitLayout struct {
	root      string
	gitDir    string
	commonDir string
}

// discovery is the outcome of looking for a git work tree by reading files.
type discovery int

const (
	// discoveryNone means the walk reached the top of the file system without meeting a .git entry.
	discoveryNone discovery = iota
	// discoveryFound means a work tree was found and its layout is complete.
	discoveryFound
	// discoveryUnsure means a layout was met that only git itself can interpret, so git must be asked.
	discoveryUnsure
)

// reCoreWorktree matches a core.worktree setting, which moves the work tree away from the directory that holds .git.
var reCoreWorktree = regexp.MustCompile(`(?mi)^\s*worktree\s*=`)

// discoverGit looks for a work tree that contains dir by walking up from dir and reading the .git entry of each
// directory: a directory is a main checkout, and a file that holds "gitdir: <path>" names a linked worktree or a
// submodule. It never starts a process. Layouts that git alone can interpret, such as a core.worktree setting or a
// .git entry that is neither a directory nor a gitdir file, report discoveryUnsure.
func discoverGit(dir string) (gitLayout, discovery) {
	for cur := dir; ; {
		entry := filepath.Join(cur, ".git")
		info, err := os.Stat(entry)
		switch {
		case err == nil:
			lay, ok := layoutOf(cur, entry, info)
			if !ok {
				return gitLayout{}, discoveryUnsure
			}
			if insideGitDir(cur, dir) || hasCoreWorktree(lay) {
				return gitLayout{}, discoveryUnsure
			}
			return lay, discoveryFound
		case !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, fs.ErrPermission) && !isNotDir(err):
			return gitLayout{}, discoveryUnsure
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return gitLayout{}, discoveryNone
		}
		cur = parent
	}
}

// isNotDir reports whether err says that a path component is not a directory.
func isNotDir(err error) bool {
	var pathErr *fs.PathError
	return errors.As(err, &pathErr) && strings.Contains(pathErr.Err.Error(), "not a directory")
}

// layoutOf builds the layout of the work tree rooted at root from its .git entry.
func layoutOf(root, entry string, info fs.FileInfo) (gitLayout, bool) {
	if info.IsDir() {
		if _, err := os.Stat(filepath.Join(entry, "HEAD")); err != nil {
			return gitLayout{}, false
		}
		return gitLayout{root: root, gitDir: entry, commonDir: entry}, true
	}
	if !info.Mode().IsRegular() {
		return gitLayout{}, false
	}
	data, ok := readSmallFile(entry)
	if !ok {
		return gitLayout{}, false
	}
	target, found := strings.CutPrefix(strings.TrimSpace(firstLine(string(data))), "gitdir:")
	if !found {
		return gitLayout{}, false
	}
	gitDir := strings.TrimSpace(target)
	if gitDir == "" {
		return gitLayout{}, false
	}
	if !filepath.IsAbs(gitDir) {
		gitDir = filepath.Join(root, gitDir)
	}
	common := gitDir
	if data, ok := readSmallFile(filepath.Join(gitDir, "commondir")); ok {
		rel := strings.TrimSpace(firstLine(string(data)))
		if rel == "" {
			return gitLayout{}, false
		}
		common = rel
		if !filepath.IsAbs(common) {
			common = filepath.Join(gitDir, rel)
		}
	}
	if _, err := os.Stat(filepath.Join(gitDir, "HEAD")); err != nil {
		return gitLayout{}, false
	}
	return gitLayout{root: root, gitDir: gitDir, commonDir: common}, true
}

// insideGitDir reports whether dir lies inside the .git directory of the work tree at root, where git itself says that
// there is no work tree.
func insideGitDir(root, dir string) bool {
	rel, err := filepath.Rel(root, dir)
	if err != nil {
		return false
	}
	first, _, _ := strings.Cut(filepath.ToSlash(rel), "/")
	return first == ".git"
}

// hasCoreWorktree reports whether the repository configuration moves the work tree.
func hasCoreWorktree(lay gitLayout) bool {
	for _, cfg := range []string{filepath.Join(lay.commonDir, "config"), filepath.Join(lay.gitDir, "config.worktree")} {
		if data, ok := readSmallFile(cfg); ok && reCoreWorktree.Match(data) {
			return true
		}
	}
	return false
}

// readSmallFile returns the first maxGitFileBytes bytes of the file at path.
func readSmallFile(path string) ([]byte, bool) {
	f, err := os.Open(path) //nolint:gosec // G304: the path names git metadata below a directory that the caller resolved.
	if err != nil {
		return nil, false
	}
	defer func() { _ = f.Close() }()
	buf := make([]byte, maxGitFileBytes)
	n, err := f.Read(buf)
	if err != nil && n == 0 {
		return nil, false
	}
	return buf[:n], true
}

// firstLine returns s up to its first line break.
func firstLine(s string) string {
	line, _, _ := strings.Cut(s, "\n")
	return strings.TrimRight(line, "\r")
}

// ReadHead returns the commit that HEAD names in the work tree whose git directory is gitDir and whose shared
// directory is commonDir, reading files only. ok is false when the answer needs git itself: an unborn branch, a ref
// that is not a plain file or a packed-refs entry, or a repository format that this reader does not know.
func ReadHead(gitDir, commonDir string) (sha string, ok bool) {
	data, found := readSmallFile(filepath.Join(gitDir, "HEAD"))
	if !found {
		return "", false
	}
	head := strings.TrimSpace(firstLine(string(data)))
	if sha, isSHA := commitName(head); isSHA {
		return sha, true
	}
	ref, symbolic := strings.CutPrefix(head, "ref:")
	if !symbolic {
		return "", false
	}
	return resolveRef(gitDir, commonDir, strings.TrimSpace(ref), 0)
}

// maxRefDepth bounds the symbolic references that ReadHead follows.
const maxRefDepth = 5

// resolveRef returns the commit that ref names. Per-worktree refs live in gitDir and every other ref in commonDir; a
// loose ref file wins over packed-refs.
func resolveRef(gitDir, commonDir, ref string, depth int) (string, bool) {
	if depth > maxRefDepth || ref == "" || strings.Contains(ref, "..") || !strings.HasPrefix(ref, "refs/") {
		return "", false
	}
	base := commonDir
	if strings.HasPrefix(ref, "refs/bisect/") || strings.HasPrefix(ref, "refs/worktree/") || strings.HasPrefix(ref, "refs/rewritten/") {
		base = gitDir
	}
	if data, found := readSmallFile(filepath.Join(base, filepath.FromSlash(ref))); found {
		value := strings.TrimSpace(firstLine(string(data)))
		if sha, isSHA := commitName(value); isSHA {
			return sha, true
		}
		if target, symbolic := strings.CutPrefix(value, "ref:"); symbolic {
			return resolveRef(gitDir, commonDir, strings.TrimSpace(target), depth+1)
		}
		return "", false
	}
	return packedRef(filepath.Join(commonDir, "packed-refs"), ref)
}

// commitName returns s when it is a full SHA-1 or SHA-256 object name in lower-case hexadecimal.
func commitName(s string) (string, bool) {
	if len(s) != 40 && len(s) != 64 {
		return "", false
	}
	for i := range len(s) {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return "", false
		}
	}
	return s, true
}

// packedCache remembers the answer of one packed-refs lookup until the file changes, because a large repository can
// pack tens of thousands of refs and every hook call asks for the same one.
var packedCache = struct {
	sync.Mutex
	entries map[string]packedAnswer
}{entries: make(map[string]packedAnswer)}

// maxPackedCache bounds packedCache.
const maxPackedCache = 64

type packedAnswer struct {
	size    int64
	modNano int64
	sha     string
	ok      bool
}

// packedRef looks ref up in the packed-refs file at path.
func packedRef(path, ref string) (string, bool) {
	info, err := os.Stat(path)
	if err != nil {
		return "", false
	}
	key := path + "\x00" + ref
	packedCache.Lock()
	if a, hit := packedCache.entries[key]; hit && a.size == info.Size() && a.modNano == info.ModTime().UnixNano() {
		packedCache.Unlock()
		return a.sha, a.ok
	}
	packedCache.Unlock()

	sha, ok := scanPackedRefs(path, ref)
	packedCache.Lock()
	defer packedCache.Unlock()
	if len(packedCache.entries) >= maxPackedCache {
		clear(packedCache.entries)
	}
	packedCache.entries[key] = packedAnswer{size: info.Size(), modNano: info.ModTime().UnixNano(), sha: sha, ok: ok}
	return sha, ok
}

// scanPackedRefs reads packed-refs line by line for the entry "<sha> <ref>".
func scanPackedRefs(path, ref string) (string, bool) {
	f, err := os.Open(path) //nolint:gosec // G304: the path names packed-refs inside the git directory of a resolved work tree.
	if err != nil {
		return "", false
	}
	defer func() { _ = f.Close() }()
	suffix := []byte(" " + ref)
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 || line[0] == '#' || line[0] == '^' || !bytes.HasSuffix(line, suffix) {
			continue
		}
		return commitName(string(line[:len(line)-len(suffix)]))
	}
	return "", false
}
