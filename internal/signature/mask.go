// Package signature derives deterministic failure fingerprints, anchors, and normalized signature
// lines from raw command output. This file masks run-specific tokens such as checkout roots,
// temp directories, addresses, timestamps, goroutine IDs, and line numbers.
package signature

import (
	"regexp"
	"runtime"
	"slices"
	"strings"
)

var (
	reUUID      = regexp.MustCompile(`[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`)
	reTimestamp = regexp.MustCompile(`\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:?\d{2})?`)
	reClock     = regexp.MustCompile(`\b\d{2}:\d{2}:\d{2}(?:\.\d+)?\b`)
	reAbsPath   = regexp.MustCompile(`(?:^|[\s"'(\[=,])(?:[A-Za-z]:)?[/\\]+[^/\\\s"'()\[\]<>,][^\s"'()\[\]<>,]*`)
	reHex       = regexp.MustCompile(`\b0x[0-9a-fA-F]+`)
	reGoroutine = regexp.MustCompile(`(?i)\bgoroutine \d+`)
	rePID       = regexp.MustCompile(`(?i)\bpid[ =:]\d+`)
	reDuration  = regexp.MustCompile(`\b\d+(?:\.\d+)?(?:ns|µs|us|ms|s)\b`)
	reLineRef   = regexp.MustCompile(`(\.[A-Za-z0-9_]+):\d+(?::\d+)*`)
	rePyLine    = regexp.MustCompile(`\bline \d+\b`)
	reTSPos     = regexp.MustCompile(`\(\d+,\d+\)`)
	reLocSuffix = regexp.MustCompile(`(?::\d+)+:*$`)
	reDigits    = regexp.MustCompile(`\d+`)

	// reGenericExitLine matches a line that holds nothing but a process exit status, such as the "exit status 1" trailer
	// that go run and make print after any failure. It says that a command failed, never why, so it must not stand in
	// for the line that names the error.
	reGenericExitLine = regexp.MustCompile(`(?i)^(?:\w+\s+)?exit(?:ed)?(?:\s+with)?\s+(?:status|code)\s*[:=]?\s*-?\d+\.?$`)

	// reSignatureLine selects the lines that describe a failure: failure vocabulary, diagnostic codes, and file:line references.
	reSignatureLine = regexp.MustCompile(`(?i)\b(?:error|fail(?:ed|ure|s)?|panic|fatal|exception|traceback|undefined|cannot|invalid|unexpected|not found|no such|denied|warning|assert\w*|expected|timed out|timeout|segmentation|signal|killed|exit status|exited|overflow|refused|unresolved|missing|mismatch|race)\b|[A-Za-z]*(?:Error|Exception)\b|\bTS\d{4}\b|\b[A-Z]\d{4}\b|\.[A-Za-z0-9]+:<n>`)
)

// masker replaces checkout roots, temp directories, addresses, timestamps, goroutine IDs, and
// line numbers with stable placeholders.
type masker struct {
	// roots are the spellings of the checkout root with forward slashes and no trailing slash; empty disables root
	// masking. The first is the canonical root; the rest are paths that tools print for the same directory.
	roots []string
	// fold compares paths under a root without regard to letter case, as the default macOS volumes do.
	fold bool
}

// privateLinks are the top-level directories of macOS that are links into /private, so that /var/folders/x and
// /private/var/folders/x are one directory.
var privateLinks = []string{"var", "tmp", "etc"}

func newMasker(repoRoot string, aliases ...string) masker {
	return newMaskerFor(repoRoot, runtime.GOOS, aliases...)
}

// newMaskerFor returns the masker of a checkout root on the operating system goos. On macOS the canonical root of a
// checkout under $TMPDIR starts with /private, which tools usually do not print, so the root without /private is
// registered as well, and paths are matched without regard to case. Any extra aliases (such as a symlink leading to
// the checkout) are registered alongside the canonical root.
func newMaskerFor(repoRoot, goos string, aliases ...string) masker {
	m := masker{fold: goos == "darwin"}
	addRoot := func(raw string) {
		r := strings.TrimRight(strings.ReplaceAll(raw, `\`, "/"), "/")
		if r == "" || slices.Contains(m.roots, r) {
			return
		}
		m.roots = append(m.roots, r)
		if goos == "darwin" {
			if rest, ok := strings.CutPrefix(r, "/private/"); ok {
				if first, _, _ := strings.Cut(rest, "/"); slices.Contains(privateLinks, first) {
					alias := "/" + rest
					if !slices.Contains(m.roots, alias) {
						m.roots = append(m.roots, alias)
					}
				}
			}
		}
	}
	addRoot(repoRoot)
	for _, a := range aliases {
		addRoot(a)
	}
	return m
}

// under returns the part of the slash-separated path base below one of the roots, and whether base lies at or below
// a root at all. The part is empty for the root itself.
func (m masker) under(base string) (string, bool) {
	for _, root := range m.roots {
		if len(base) < len(root) {
			continue
		}
		head := base[:len(root)]
		same := head == root || (m.fold && strings.EqualFold(head, root))
		if !same || (len(base) > len(root) && base[len(root)] != '/') {
			continue
		}
		return strings.TrimPrefix(base[len(root):], "/"), true
	}
	return "", false
}

// line returns s with every volatile token replaced by its placeholder.
func (m masker) line(s string) string {
	s = reUUID.ReplaceAllString(s, "<uuid>")
	s = reTimestamp.ReplaceAllString(s, "<ts>")
	s = reClock.ReplaceAllString(s, "<time>")
	s = reAbsPath.ReplaceAllStringFunc(s, m.maskAbsolute)
	s = reHex.ReplaceAllString(s, "0x<hex>")
	s = reGoroutine.ReplaceAllString(s, "goroutine <gid>")
	s = rePID.ReplaceAllString(s, "pid <pid>")
	s = reDuration.ReplaceAllString(s, "<dur>")
	s = reLineRef.ReplaceAllString(s, "${1}:<n>")
	s = rePyLine.ReplaceAllString(s, "line <n>")
	return reTSPos.ReplaceAllString(s, "(<n>,<n>)")
}

// file masks a file token. Absolute tokens return their display form and repository-relative form;
// relative tokens are cleaned and returned unchanged in both positions.
func (m masker) file(tok string) (masked, rel string) {
	if startsPath(tok) {
		return m.pathToken(tok)
	}
	rel = strings.TrimPrefix(strings.ReplaceAll(tok, `\`, "/"), "./")
	return rel, rel
}

// maskAbsolute masks one absolute-path match, keeping the boundary character that the match captured before it.
func (m masker) maskAbsolute(match string) string {
	if startsPath(match) {
		masked, _ := m.pathToken(match)
		return masked
	}
	masked, _ := m.pathToken(match[1:])
	return match[:1] + masked
}

// pathToken masks an absolute path token. Paths under the checkout root become <repo>/rel, temp
// paths become <tmp>/basename, and all other paths keep only their last two segments as <abs>/.
func (m masker) pathToken(tok string) (masked, rel string) {
	base := strings.ReplaceAll(tok, `\`, "/")
	suffix := ""
	if loc := reLocSuffix.FindString(base); loc != "" {
		base, suffix = base[:len(base)-len(loc)], loc
	}
	suffix = reDigits.ReplaceAllString(suffix, "<n>")
	rel, inRepo := m.under(base)
	switch {
	case inRepo:
		if rel == "" {
			return "<repo>" + suffix, ""
		}
		return "<repo>/" + rel + suffix, rel
	case isTempPath(base):
		rel = lastSegments(base, 1)
		return "<tmp>/" + rel + suffix, rel
	default:
		rel = lastSegments(base, 2)
		return "<abs>/" + rel + suffix, rel
	}
}

// startsPath reports whether s begins with a POSIX or Windows absolute path marker.
func startsPath(s string) bool {
	return s != "" && (s[0] == '/' || s[0] == '\\' || isDriveStart(s))
}

func isDriveStart(s string) bool {
	return len(s) >= 3 && isASCIILetter(s[0]) && s[1] == ':' && (s[2] == '/' || s[2] == '\\')
}

func isASCIILetter(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func isTempPath(p string) bool {
	lower := strings.ToLower(p)
	for _, prefix := range []string{"/tmp/", "/var/tmp/", "/private/tmp/"} {
		if strings.HasPrefix(lower, prefix) {
			return true
		}
	}
	for _, part := range []string{"/var/folders/", "/go-build", "/appdata/local/temp/"} {
		if strings.Contains(lower, part) {
			return true
		}
	}
	return false
}

// lastSegments returns the final n non-empty segments of a slash-separated path.
func lastSegments(p string, n int) string {
	parts := strings.Split(strings.Trim(p, "/"), "/")
	if len(parts) > n {
		parts = parts[len(parts)-n:]
	}
	return strings.Join(parts, "/")
}
