// Package classifier classifies fix diffs and tool-suggested fixes into deterministic categories,
// separates production from test changes, drops noise hunks, and computes a stable patch identity
// without spawning git.
package classifier

import (
	"fmt"
	"slices"
)

// Fix categories assigned by the classifier catalog.
const (
	// CategoryNilCheckAdded marks a new nil comparison guarding a condition.
	CategoryNilCheckAdded = "nil_check_added"
	// CategoryBoundsCheckAdded marks a new len-based bounds comparison.
	CategoryBoundsCheckAdded = "bounds_check_added"
	// CategoryErrorCheckAdded marks a new "err != nil" style check. It takes precedence over CategoryNilCheckAdded.
	CategoryErrorCheckAdded = "error_check_added"
	// CategoryDeferCleanupAdded marks a new defer statement.
	CategoryDeferCleanupAdded = "defer_cleanup_added"
	// CategoryLockGuardAdded marks a new Lock or RLock call.
	CategoryLockGuardAdded = "lock_guard_added"
	// CategoryContextCheckAdded marks a new ctx.Err or ctx.Done check.
	CategoryContextCheckAdded = "context_check_added"
	// CategoryComparisonOpChanged marks a comparison operator replaced over the same operands.
	CategoryComparisonOpChanged = "comparison_op_changed"
	// CategoryBooleanOpChanged marks a && or || replaced over the same operands.
	CategoryBooleanOpChanged = "boolean_op_changed"
	// CategoryLiteralChanged marks a literal value replaced.
	CategoryLiteralChanged = "literal_changed"
	// CategoryCalleeOrArgsChanged marks a call replaced, or its arguments changed.
	CategoryCalleeOrArgsChanged = "callee_or_args_changed"
	// CategoryGeneralFix is the fallback when no catalog template matches.
	CategoryGeneralFix = "general_fix"
	// CategoryTestOnly marks a diff whose kept hunks touch only test files.
	CategoryTestOnly = "test_only"
)

const maxDiffSymbols = 16

// DiffAnalysis summarizes one unified diff after noise removal.
type DiffAnalysis struct {
	// Category is one of the Category constants, or empty when no hunk survives noise removal.
	Category string
	// ToolFix is never set by AnalyzeDiff. Callers fill it from ExtractToolFixes, which holds the verbatim tool suggestion.
	ToolFix string
	// ProdFiles lists production files with at least one kept hunk, in diff order.
	ProdFiles []string
	// TestFiles lists test files with at least one kept hunk, in diff order.
	TestFiles []string
	// ProdSummary is a one-line description of the production change.
	ProdSummary string
	// Symbols lists the enclosing function or type names from kept hunk headers, at most 16.
	Symbols []string
	// PatchID is the 64-character SHA-256 patch identity over the kept hunks.
	PatchID string
	// FilteredHunks counts dropped hunks (whitespace-only, comment-only) and pure renames.
	FilteredHunks int
}

// AnalyzeDiff parses a unified git diff. It drops whitespace-only, comment-only, and pure-rename
// hunks, splits production from test files, derives symbols and a heuristic fix category, and
// computes a patch identity that ignores line numbers, hunk headers, and whitespace.
func AnalyzeDiff(diffText string) DiffAnalysis {
	var out DiffAnalysis
	var kept []keptFile
	var prodHunks []hunk
	var symbols []string
	prodAdded, prodRemoved := 0, 0

	for _, f := range parseUnifiedDiff(diffText) {
		p := f.path()
		if len(f.hunks) == 0 {
			if f.renamed {
				out.FilteredHunks++
			}
			continue
		}
		var survivors []hunk
		for _, h := range f.hunks {
			if isNoiseHunk(p, h) {
				out.FilteredHunks++
				continue
			}
			survivors = append(survivors, h)
		}
		if len(survivors) == 0 {
			continue
		}

		test := isTestPath(p)
		kept = append(kept, keptFile{path: p, hunks: survivors})
		if test {
			out.TestFiles = appendUnique(out.TestFiles, p)
		} else {
			out.ProdFiles = appendUnique(out.ProdFiles, p)
		}
		for _, h := range survivors {
			symbols = appendUnique(symbols, headerSymbol(h.header))
			if !test {
				prodHunks = append(prodHunks, h)
				prodAdded += len(h.added)
				prodRemoved += len(h.removed)
			}
		}
	}

	out.Symbols = symbols[:min(len(symbols), maxDiffSymbols)]
	out.PatchID = stablePatchID(kept)
	switch {
	case len(prodHunks) > 0:
		out.Category = lineCategory(prodHunks)
	case len(kept) > 0:
		out.Category = CategoryTestOnly
	}
	out.ProdSummary = fmt.Sprintf("%d production file(s), +%d/-%d lines", len(out.ProdFiles), prodAdded, prodRemoved)
	return out
}

// keptFile is one file with the hunks that survived noise removal.
type keptFile struct {
	path  string
	hunks []hunk
}

// appendUnique appends item unless it is empty or already present.
func appendUnique(list []string, item string) []string {
	if item == "" || slices.Contains(list, item) {
		return list
	}
	return append(list, item)
}
