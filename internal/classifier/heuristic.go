// Package classifier classifies fix diffs and tool-suggested fixes into deterministic categories,
// separates production from test changes, drops noise hunks, and computes a stable patch identity
// without spawning git. This file assigns categories to diff hunks with line-level heuristics.
package classifier

import (
	"regexp"
)

var (
	reErrNilCheck   = regexp.MustCompile(`(?i)\berr\w*\s*[!=]=\s*nil\b`)
	reNilCompare    = regexp.MustCompile(`[!=]=\s*nil\b|\bnil\s*[!=]=`)
	reBoundsCompare = regexp.MustCompile(`\blen\(.*(?:<=?|>=?)|(?:<=?|>=?).*\blen\(`)
	reDeferStmt     = regexp.MustCompile(`^\s*defer\s`)
	reLockCall      = regexp.MustCompile(`\.R?Lock\(\)`)
	reContextCall   = regexp.MustCompile(`(?i)\bctx\w*\.(?:Err|Done)\(\)`)
	// reToken splits a line into strings, numbers, identifiers, multi-character operators, and single characters.
	reToken = regexp.MustCompile(`"(?:[^"\\]|\\.)*"|'(?:[^'\\]|\\.)*'|\d+(?:\.\d+)?|[A-Za-z_]\w*|==|!=|<=|>=|&&|\|\||\S`)
)

// lineCategory returns the category of a set of production hunks. Added-line patterns win first, in
// the same precedence as ClassifyGoEdit. Then the first hunk with a changed line pair decides.
func lineCategory(hunks []hunk) string {
	var added, removed []string
	for _, h := range hunks {
		added = append(added, h.added...)
		removed = append(removed, h.removed...)
	}
	delta := func(re *regexp.Regexp) int {
		return countMatches(added, re) - countMatches(removed, re)
	}
	switch {
	case delta(reErrNilCheck) > 0:
		return CategoryErrorCheckAdded
	case delta(reNilCompare) > 0:
		return CategoryNilCheckAdded
	case delta(reBoundsCompare) > 0:
		return CategoryBoundsCheckAdded
	case delta(reDeferStmt) > 0:
		return CategoryDeferCleanupAdded
	case delta(reLockCall) > 0:
		return CategoryLockGuardAdded
	case delta(reContextCall) > 0:
		return CategoryContextCheckAdded
	}
	for _, h := range hunks {
		if cat := pairCategory(h.removed, h.added); cat != "" {
			return cat
		}
	}
	return CategoryGeneralFix
}

// countMatches counts lines that match re.
func countMatches(lines []string, re *regexp.Regexp) int {
	n := 0
	for _, line := range lines {
		if re.MatchString(line) {
			n++
		}
	}
	return n
}

// pairCategory compares removed and added lines pairwise by position and returns the first category found.
func pairCategory(removed, added []string) string {
	for i := range min(len(removed), len(added)) {
		if cat := tokenCategory(removed[i], added[i]); cat != "" {
			return cat
		}
	}
	return ""
}

// tokenCategory compares two lines token by token. It returns the kind of the first differing token pair,
// or CategoryCalleeOrArgsChanged when the token counts differ.
func tokenCategory(before, after string) string {
	a := reToken.FindAllString(before, -1)
	b := reToken.FindAllString(after, -1)
	if len(a) == 0 || len(b) == 0 {
		return ""
	}
	if len(a) != len(b) {
		return CategoryCalleeOrArgsChanged
	}
	for i := range a {
		if a[i] != b[i] {
			return tokenKind(a[i], b[i])
		}
	}
	return ""
}

// tokenKind names the category of one replaced token pair.
func tokenKind(x, y string) string {
	switch {
	case isCompareOp(x) && isCompareOp(y):
		return CategoryComparisonOpChanged
	case isBoolOp(x) && isBoolOp(y):
		return CategoryBooleanOpChanged
	case isLiteralToken(x) && isLiteralToken(y):
		return CategoryLiteralChanged
	default:
		return CategoryCalleeOrArgsChanged
	}
}

func isCompareOp(tok string) bool {
	switch tok {
	case "==", "!=", "<", "<=", ">", ">=":
		return true
	default:
		return false
	}
}

func isBoolOp(tok string) bool {
	return tok == "&&" || tok == "||"
}

// isLiteralToken reports whether tok is a number or a quoted string.
func isLiteralToken(tok string) bool {
	return tok != "" && (tok[0] == '"' || tok[0] == '\'' || (tok[0] >= '0' && tok[0] <= '9'))
}
