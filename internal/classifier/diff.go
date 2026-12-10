// Package classifier classifies fix diffs and tool-suggested fixes into deterministic categories,
// separates production from test changes, drops noise hunks, and computes a stable patch identity
// without spawning git. This file parses unified diffs and filters noise hunks.
package classifier

import (
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

// hunk is one @@ section of a unified diff.
type hunk struct {
	// header is the text after the second @@, usually the enclosing function signature.
	header string
	// removed holds the removed lines without their leading '-'.
	removed []string
	// added holds the added lines without their leading '+'.
	added []string
	// body holds every body line with its prefix character, for patch identity.
	body []string
}

// fileDiff is one file section of a unified diff.
type fileDiff struct {
	oldPath  string
	newPath  string
	renamed  bool
	plusSeen bool
	hunks    []hunk
}

// path returns the post-change path, or the pre-change path for deleted files.
func (f fileDiff) path() string {
	if f.newPath != "" {
		return f.newPath
	}
	return f.oldPath
}

var reHunkHeader = regexp.MustCompile(`^@@ -\d+(?:,(\d+))? \+\d+(?:,(\d+))? @@ ?(.*)$`)

// parseUnifiedDiff reads git-style and plain unified diffs. Hunk bodies are consumed by their
// declared line counts, so removed lines that begin with "--" are never mistaken for file headers.
func parseUnifiedDiff(text string) []fileDiff {
	var files []fileDiff
	lines := strings.Split(text, "\n")
	for i := 0; i < len(lines); i++ {
		line := strings.TrimSuffix(lines[i], "\r")
		switch {
		case strings.HasPrefix(line, "diff --git "):
			files = append(files, parseDiffGitHeader(strings.TrimPrefix(line, "diff --git ")))
		case strings.HasPrefix(line, "rename from "):
			f := currentFile(&files)
			f.renamed = true
			f.oldPath = strings.TrimPrefix(line, "rename from ")
		case strings.HasPrefix(line, "rename to "):
			f := currentFile(&files)
			f.renamed = true
			f.newPath = strings.TrimPrefix(line, "rename to ")
		case strings.HasPrefix(line, "--- "):
			if len(files) == 0 || files[len(files)-1].plusSeen {
				files = append(files, fileDiff{})
			}
			files[len(files)-1].oldPath = diffPath(strings.TrimPrefix(line, "--- "), "a/")
		case strings.HasPrefix(line, "+++ "):
			f := currentFile(&files)
			f.newPath = diffPath(strings.TrimPrefix(line, "+++ "), "b/")
			f.plusSeen = true
		case strings.HasPrefix(line, "@@"):
			match := reHunkHeader.FindStringSubmatch(line)
			if match == nil {
				continue
			}
			h, next := readHunkBody(lines, i+1, hunkCount(match[1]), hunkCount(match[2]))
			h.header = match[3]
			f := currentFile(&files)
			f.hunks = append(f.hunks, h)
			i = next - 1
		}
	}
	return files
}

// readHunkBody consumes body lines starting at start until the declared old and new counts are
// exhausted. It returns the hunk and the index of the first line after it.
func readHunkBody(lines []string, start, oldRem, newRem int) (hunk, int) {
	var h hunk
	i := start
	for ; i < len(lines) && (oldRem > 0 || newRem > 0); i++ {
		line := strings.TrimSuffix(lines[i], "\r")
		if line == "" {
			// Some tools strip the leading space of blank context lines.
			line = " "
		}
		switch line[0] {
		case ' ':
			oldRem--
			newRem--
			h.body = append(h.body, line)
		case '-':
			oldRem--
			h.removed = append(h.removed, line[1:])
			h.body = append(h.body, line)
		case '+':
			newRem--
			h.added = append(h.added, line[1:])
			h.body = append(h.body, line)
		case '\\':
			// "\ No newline at end of file" carries no content.
		default:
			return h, i
		}
	}
	for i < len(lines) && strings.HasPrefix(lines[i], `\`) {
		i++
	}
	return h, i
}

// hunkCount returns the line count from a hunk header, where an omitted count means one.
func hunkCount(s string) int {
	if s == "" {
		return 1
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0
	}
	return n
}

// parseDiffGitHeader reads "a/old b/new" from a diff --git line.
func parseDiffGitHeader(rest string) fileDiff {
	before, after, found := strings.Cut(rest, " b/")
	if !found {
		return fileDiff{}
	}
	return fileDiff{oldPath: strings.TrimPrefix(before, "a/"), newPath: after}
}

// diffPath strips a/ or b/ and any trailing timestamp, mapping /dev/null to an empty path.
func diffPath(p, prefix string) string {
	p, _, _ = strings.Cut(p, "\t")
	if p == "/dev/null" {
		return ""
	}
	return strings.TrimPrefix(p, prefix)
}

// currentFile returns the most recent file section, creating one when none exists yet.
func currentFile(files *[]fileDiff) *fileDiff {
	if len(*files) == 0 {
		*files = append(*files, fileDiff{})
	}
	return &(*files)[len(*files)-1]
}

// hashCommentExts are file extensions whose comments start with '#'.
var hashCommentExts = []string{".py", ".rb", ".sh", ".bash", ".yml", ".yaml", ".toml", ".pl", ".r", ".ps1", ".conf", ".cfg"}

// dashCommentExts are file extensions whose comments start with "--".
var dashCommentExts = []string{".sql", ".lua", ".hs"}

// isNoiseHunk reports whether a hunk only changes whitespace or comments.
func isNoiseHunk(p string, h hunk) bool {
	if isWhitespaceOnly(h.removed, h.added) {
		return true
	}
	return isCommentOnly(p, h.removed) && isCommentOnly(p, h.added)
}

// isWhitespaceOnly reports whether removed and added lines differ only in white space.
func isWhitespaceOnly(removed, added []string) bool {
	return stripSpace(strings.Join(removed, "")) == stripSpace(strings.Join(added, ""))
}

// isCommentOnly reports whether every non-blank line is a comment for the file's language.
func isCommentOnly(p string, lines []string) bool {
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if !isCommentLine(p, trimmed) {
			return false
		}
	}
	return true
}

// isCommentLine reports whether a trimmed line is a comment, judged by the file extension.
func isCommentLine(p, trimmed string) bool {
	ext := path.Ext(p)
	switch {
	case slices.Contains(hashCommentExts, ext):
		return strings.HasPrefix(trimmed, "#")
	case slices.Contains(dashCommentExts, ext):
		return strings.HasPrefix(trimmed, "--")
	default:
		return strings.HasPrefix(trimmed, "//") || strings.HasPrefix(trimmed, "/*") ||
			strings.HasPrefix(trimmed, "*/") || trimmed == "*" || strings.HasPrefix(trimmed, "* ")
	}
}

// testDirs are directory names whose contents are test files.
var testDirs = []string{"test", "tests", "__tests__", "spec", "testdata"}

// isTestPath reports whether a path names a test file by suffix, name pattern, or directory.
func isTestPath(p string) bool {
	base := path.Base(p)
	switch {
	case strings.HasSuffix(base, "_test.go"), strings.HasSuffix(base, "_test.rs"),
		strings.HasSuffix(base, "_test.py"), strings.HasPrefix(base, "test_") && strings.HasSuffix(base, ".py"),
		strings.Contains(base, ".test."), strings.Contains(base, ".spec."),
		strings.HasSuffix(base, "Test.java"), strings.HasSuffix(base, "_spec.rb"):
		return true
	}
	for dir := range strings.SplitSeq(path.Dir(p), "/") {
		if slices.Contains(testDirs, dir) {
			return true
		}
	}
	return false
}

// reFuncHeader matches a function, method, class, or type declaration in a hunk header.
var reFuncHeader = regexp.MustCompile(`\b(?:func|def|fn|function|class|struct|impl|interface|type)\s+(?:\(\s*\w+\s+\*?(\w+)[^)]*\)\s*)?(\w+)`)

// headerSymbol returns "Receiver.Name" or "Name" for the declaration in a hunk header, or empty.
func headerSymbol(header string) string {
	match := reFuncHeader.FindStringSubmatch(header)
	if match == nil {
		return ""
	}
	if match[1] != "" {
		return match[1] + "." + match[2]
	}
	return match[2]
}

// stripSpace removes every white-space rune.
func stripSpace(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return -1
		}
		return r
	}, s)
}
