// Package engine implements the Webtile Track backend. This file confines the export destinations and import
// sources that callers name to two directories: the repository root and the exports directory under the data
// root. The daemon listens on loopback TCP, so any local caller can name a path; the containment check keeps
// such a request from overwriting or reading files outside those two directories.
package engine

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/webtile-oss/track/internal/terr"
)

// exportsDirName names the directory under the data root that exports may write to and imports may read from.
const exportsDirName = "exports"

// exportsRoot returns the absolute exports directory under the data root. The directory need not exist yet.
func (s *Service) exportsRoot() (string, error) {
	dir, err := s.dataRoot()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, exportsDirName), nil
}

// resolveExportPath validates an export destination in the repository root and returns its absolute, symlink-resolved
// form. A relative path resolves against root. The destination must lie inside root or the exports directory, must
// not name a symbolic link, must not name a directory, and must have an existing parent directory. The exports
// directory is created when the destination lies inside it.
func (s *Service) resolveExportPath(root, raw string) (string, error) {
	abs, err := requestPath("export", root, raw)
	if err != nil {
		return "", err
	}
	exports, err := s.exportsRoot()
	if err != nil {
		return "", err
	}
	if within(exports, abs) {
		if err := os.MkdirAll(exports, 0o700); err != nil {
			return "", terr.Wrap(terr.CodeInternal, fmt.Sprintf("create exports directory %s", exports), err)
		}
	}
	if info, err := os.Lstat(abs); err == nil && info.Mode()&fs.ModeSymlink != 0 {
		return "", terr.New(terr.CodeInvalidRequest, fmt.Sprintf("export path %s is a symbolic link; refusing to overwrite it", abs))
	}
	target, err := containedPath("export", abs, root, exports)
	if err != nil {
		return "", err
	}
	if info, err := os.Stat(filepath.Dir(target)); err != nil || !info.IsDir() {
		return "", terr.New(terr.CodeInvalidRequest, fmt.Sprintf("export parent directory %s does not exist", filepath.Dir(target)))
	}
	if info, err := os.Lstat(target); err == nil && info.IsDir() {
		return "", terr.New(terr.CodeInvalidRequest, fmt.Sprintf("export path %s is a directory", target))
	}
	return target, nil
}

// resolveImportSource validates an import source in the repository root or the exports directory and returns its
// absolute, symlink-resolved form. A relative path resolves against root. A symbolic link at the path is followed,
// and its target must lie inside root or the exports directory. The source itself is checked by the importer.
func (s *Service) resolveImportSource(root, raw string) (string, error) {
	abs, err := requestPath("import", root, raw)
	if err != nil {
		return "", err
	}
	exports, err := s.exportsRoot()
	if err != nil {
		return "", err
	}
	return containedPath("import", abs, root, exports)
}

// requestPath returns raw as a clean absolute path. A relative raw path resolves against root. kind names the
// operation in error messages. A path that contains NUL or a ".." segment is refused.
func requestPath(kind, root, raw string) (string, error) {
	if strings.ContainsRune(raw, 0) {
		return "", terr.New(terr.CodeInvalidRequest, kind+" path must not contain NUL")
	}
	for seg := range strings.FieldsFuncSeq(raw, func(r rune) bool { return r == '/' || r == '\\' }) {
		if seg == ".." {
			return "", terr.New(terr.CodeInvalidRequest, kind+" path must not contain '..' segments")
		}
	}
	target := raw
	if !filepath.IsAbs(target) {
		target = filepath.Join(root, target)
	}
	return filepath.Clean(target), nil
}

// containedPath resolves the symbolic links in the existing part of abs and returns the result when it lies inside
// one of roots. A root that does not exist contains nothing. Otherwise it returns a CodeInvalidRequest error that
// names the operation kind.
func containedPath(kind, abs string, roots ...string) (string, error) {
	resolved, err := resolveExisting(abs)
	if err != nil {
		return "", err
	}
	for _, root := range roots {
		resolvedRoot, err := filepath.EvalSymlinks(root)
		if err != nil {
			continue
		}
		if within(resolvedRoot, resolved) {
			return resolved, nil
		}
	}
	return "", terr.New(terr.CodeInvalidRequest, fmt.Sprintf("%s path %s is outside the repository root and the exports directory", kind, abs))
}

// resolveExisting returns p with symbolic links resolved in its longest existing prefix. The part of p that does not
// exist yet is appended unchanged, so the result can be checked before anything is created.
func resolveExisting(p string) (string, error) {
	existing := p
	var rest []string
	for {
		if _, err := os.Lstat(existing); err == nil {
			break
		}
		parent := filepath.Dir(existing)
		if parent == existing {
			return "", terr.New(terr.CodeInvalidRequest, fmt.Sprintf("path %s has no existing ancestor", p))
		}
		rest = append([]string{filepath.Base(existing)}, rest...)
		existing = parent
	}
	resolvedAncestor, err := filepath.EvalSymlinks(existing)
	if err != nil {
		return "", terr.Wrap(terr.CodeInvalidRequest, fmt.Sprintf("resolve path %s", p), err)
	}
	return filepath.Join(append([]string{resolvedAncestor}, rest...)...), nil
}

// within reports whether p lies inside root or is root itself. Both paths must be absolute and cleaned.
func within(root, p string) bool {
	rel, err := filepath.Rel(root, p)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}
