package classifier

import (
	"slices"
	"strings"
	"testing"
)

// diffText joins diff lines into text with trailing newline.
func diffText(lines ...string) string {
	return strings.Join(lines, "\n") + "\n"
}

// storeOpenDiff changes internal/store/open.go by adding a nil check before Ping.
var storeOpenDiff = diffText(
	"diff --git a/internal/store/open.go b/internal/store/open.go",
	"index 1111111..2222222 100644",
	"--- a/internal/store/open.go",
	"+++ b/internal/store/open.go",
	"@@ -10,3 +10,6 @@ func (s *Store) Open(path string) error {",
	" \tdb := s.db",
	"-\treturn db.Ping()",
	"+\tif db == nil {",
	"+\t\treturn errNoDB",
	"+\t}",
	"+\treturn db.Ping()",
	" }",
)

// openTestDiff changes a literal in a test file.
var openTestDiff = diffText(
	"diff --git a/internal/store/open_test.go b/internal/store/open_test.go",
	"--- a/internal/store/open_test.go",
	"+++ b/internal/store/open_test.go",
	"@@ -3,3 +3,3 @@ func TestOpen(t *testing.T) {",
	" \tx := 1",
	"-\twant := 2",
	"+\twant := 3",
	" \t_ = x",
)

// whitespaceOnlyDiff changes spacing inside one statement.
var whitespaceOnlyDiff = diffText(
	"diff --git a/internal/fmt/fmt.go b/internal/fmt/fmt.go",
	"--- a/internal/fmt/fmt.go",
	"+++ b/internal/fmt/fmt.go",
	"@@ -1,3 +1,3 @@ func A() {",
	" func A() {",
	"-\tx  :=  1",
	"+\tx := 1",
	" }",
)

// commentOnlyDiff changes only a Go comment.
var commentOnlyDiff = diffText(
	"diff --git a/internal/doc/doc.go b/internal/doc/doc.go",
	"--- a/internal/doc/doc.go",
	"+++ b/internal/doc/doc.go",
	"@@ -1,3 +1,3 @@ func A() {",
	" func A() {",
	"-\t// old comment",
	"+\t// new comment",
	" }",
)

// pureRenameDiff renames a file without changing its content.
var pureRenameDiff = diffText(
	"diff --git a/old/name.go b/new/name.go",
	"similarity index 100%",
	"rename from old/name.go",
	"rename to new/name.go",
)

func TestAnalyzeDiffSplitsProductionFromTestAndDropsNoise(t *testing.T) {
	t.Parallel()
	combined := storeOpenDiff + openTestDiff + whitespaceOnlyDiff + commentOnlyDiff + pureRenameDiff
	got := AnalyzeDiff(combined)

	if !slices.Equal(got.ProdFiles, []string{"internal/store/open.go"}) {
		t.Fatalf("ProdFiles = %v", got.ProdFiles)
	}
	if !slices.Equal(got.TestFiles, []string{"internal/store/open_test.go"}) {
		t.Fatalf("TestFiles = %v", got.TestFiles)
	}
	if got.FilteredHunks != 3 {
		t.Fatalf("FilteredHunks = %d, want 3 (whitespace-only, comment-only, pure rename)", got.FilteredHunks)
	}
	if got.Category != CategoryNilCheckAdded {
		t.Fatalf("Category = %q, want %q", got.Category, CategoryNilCheckAdded)
	}
	if !slices.Equal(got.Symbols, []string{"Store.Open", "TestOpen"}) {
		t.Fatalf("Symbols = %v, want [Store.Open TestOpen]", got.Symbols)
	}
	if got.ProdSummary != "1 production file(s), +4/-1 lines" {
		t.Fatalf("ProdSummary = %q", got.ProdSummary)
	}
	if got.ToolFix != "" {
		t.Fatalf("ToolFix = %q, want empty: AnalyzeDiff never guesses tool suggestions", got.ToolFix)
	}
}

func TestAnalyzeDiffTestOnlyDiffHasTestOnlyCategory(t *testing.T) {
	t.Parallel()
	got := AnalyzeDiff(openTestDiff)
	if got.Category != CategoryTestOnly {
		t.Fatalf("Category = %q, want %q", got.Category, CategoryTestOnly)
	}
	if len(got.ProdFiles) != 0 {
		t.Fatalf("ProdFiles = %v, want none", got.ProdFiles)
	}
}

func TestAnalyzeDiffNoiseOnlyDiffIsEmpty(t *testing.T) {
	t.Parallel()
	got := AnalyzeDiff(whitespaceOnlyDiff + commentOnlyDiff + pureRenameDiff)
	if got.Category != "" || len(got.ProdFiles) != 0 || len(got.TestFiles) != 0 {
		t.Fatalf("noise-only diff must keep nothing: %+v", got)
	}
	if got.FilteredHunks != 3 {
		t.Fatalf("FilteredHunks = %d, want 3", got.FilteredHunks)
	}
	if got.PatchID != AnalyzeDiff("").PatchID {
		t.Fatalf("a diff with no kept hunks must have the empty-diff patch identity")
	}
}

func TestAnalyzeDiffHandlesCRLFAndDeletedFiles(t *testing.T) {
	t.Parallel()
	deleted := diffText(
		"diff --git a/internal/old/gone.go b/internal/old/gone.go",
		"deleted file mode 100644",
		"--- a/internal/old/gone.go",
		"+++ /dev/null",
		"@@ -1,2 +0,0 @@",
		"-package old",
		"-func Gone() {}",
	)
	got := AnalyzeDiff(strings.ReplaceAll(deleted, "\n", "\r\n"))
	if !slices.Equal(got.ProdFiles, []string{"internal/old/gone.go"}) {
		t.Fatalf("ProdFiles = %v, want the deleted file's old path", got.ProdFiles)
	}
	if got.ProdSummary != "1 production file(s), +0/-2 lines" {
		t.Fatalf("ProdSummary = %q", got.ProdSummary)
	}
}

func TestIsTestPath(t *testing.T) {
	t.Parallel()
	cases := map[string]bool{
		"internal/store/open_test.go": true,
		"web/app.test.ts":             true,
		"web/app.spec.tsx":            true,
		"tools/test_utils.py":         true,
		"crates/core/tests/parse.rs":  true,
		"internal/testdata/input.go":  true,
		"src/app.ts":                  false,
		"src/contest.go":              false,
		"internal/store/open.go":      false,
	}
	for p, want := range cases {
		if got := isTestPath(p); got != want {
			t.Errorf("isTestPath(%q) = %v, want %v", p, got, want)
		}
	}
}

func TestHeaderSymbol(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		" func (s *Store) Open(ctx context.Context) error {": "Store.Open",
		"func TestOpen(t *testing.T) {":                      "TestOpen",
		"def load(path):":                                    "load",
		"fn parse(input: &str)":                              "parse",
		"":                                                   "",
	}
	for header, want := range cases {
		if got := headerSymbol(header); got != want {
			t.Errorf("headerSymbol(%q) = %q, want %q", header, got, want)
		}
	}
}
