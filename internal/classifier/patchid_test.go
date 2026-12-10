package classifier

import (
	"testing"
)

// storeOpenShifted is storeOpenDiff with hunk line numbers moved and the same content.
var storeOpenShifted = diffText(
	"diff --git a/internal/store/open.go b/internal/store/open.go",
	"index 3333333..4444444 100644",
	"--- a/internal/store/open.go",
	"+++ b/internal/store/open.go",
	"@@ -210,3 +210,6 @@ func (s *Store) Open(path string) error {",
	" \tdb := s.db",
	"-\treturn db.Ping()",
	"+\tif db == nil {",
	"+\t\treturn errNoDB",
	"+\t}",
	"+\treturn db.Ping()",
	" }",
)

func TestPatchIDIsSha256HexAndStableUnderLineShifts(t *testing.T) {
	t.Parallel()
	base := AnalyzeDiff(storeOpenDiff).PatchID
	if len(base) != 64 {
		t.Fatalf("PatchID length = %d, want 64 hex characters", len(base))
	}
	if shifted := AnalyzeDiff(storeOpenShifted).PatchID; shifted != base {
		t.Fatalf("PatchID changed under a line shift:\n got %s\nwant %s", shifted, base)
	}
}

func TestPatchIDIgnoresWhitespaceInChangedLines(t *testing.T) {
	t.Parallel()
	spaced := diffText(
		"diff --git a/internal/store/open.go b/internal/store/open.go",
		"--- a/internal/store/open.go",
		"+++ b/internal/store/open.go",
		"@@ -10,3 +10,6 @@ func (s *Store) Open(path string) error {",
		" \tdb := s.db",
		"-\treturn db.Ping()",
		"+\tif db==nil {",
		"+\t\treturn errNoDB",
		"+\t}",
		"+\treturn db.Ping()",
		" }",
	)
	if AnalyzeDiff(spaced).PatchID != AnalyzeDiff(storeOpenDiff).PatchID {
		t.Fatalf("PatchID must ignore white space inside changed lines, as git patch-id --stable does")
	}
}

func TestPatchIDChangesWithPathAndContent(t *testing.T) {
	t.Parallel()
	base := AnalyzeDiff(storeOpenDiff).PatchID

	moved := diffText(
		"diff --git a/internal/store/close.go b/internal/store/close.go",
		"--- a/internal/store/close.go",
		"+++ b/internal/store/close.go",
		"@@ -10,3 +10,6 @@ func (s *Store) Open(path string) error {",
		" \tdb := s.db",
		"-\treturn db.Ping()",
		"+\tif db == nil {",
		"+\t\treturn errNoDB",
		"+\t}",
		"+\treturn db.Ping()",
		" }",
	)
	if AnalyzeDiff(moved).PatchID == base {
		t.Fatalf("the same change in another file must have a different patch identity")
	}

	different := diffText(
		"diff --git a/internal/store/open.go b/internal/store/open.go",
		"--- a/internal/store/open.go",
		"+++ b/internal/store/open.go",
		"@@ -10,3 +10,6 @@ func (s *Store) Open(path string) error {",
		" \tdb := s.db",
		"-\treturn db.Ping()",
		"+\tif db == nil {",
		"+\t\treturn errClosed",
		"+\t}",
		"+\treturn db.Ping()",
		" }",
	)
	if AnalyzeDiff(different).PatchID == base {
		t.Fatalf("a different added line must change the patch identity")
	}
}

func TestPatchIDUnaffectedByFilteredNoise(t *testing.T) {
	t.Parallel()
	withNoise := AnalyzeDiff(storeOpenDiff + whitespaceOnlyDiff + commentOnlyDiff + pureRenameDiff)
	if withNoise.PatchID != AnalyzeDiff(storeOpenDiff).PatchID {
		t.Fatalf("filtered whitespace, comment, and rename hunks must not change the patch identity")
	}
}
