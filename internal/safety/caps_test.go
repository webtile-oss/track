package safety

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/webtile-oss/track/internal/model"
)

func TestEnforceCapsTruncatesTextAtRuneCaps(t *testing.T) {
	// 1000 runes exceed every text cap, including the 800-rune fix pattern cap.
	long := strings.Repeat("é", 1000)
	card := model.Card{
		Title:      long,
		RootCause:  long,
		FixPattern: long,
		Signature:  model.Signature{ErrorPattern: long},
		Verify:     model.Verify{Repro: long, Confirm: long},
	}
	EnforceCaps(&card)

	cases := []struct {
		name string
		got  string
		max  int
	}{
		{name: "title", got: card.Title, max: 120},
		{name: "error pattern", got: card.Signature.ErrorPattern, max: 400},
		{name: "root cause", got: card.RootCause, max: 600},
		{name: "fix pattern", got: card.FixPattern, max: 800},
		{name: "verify repro", got: card.Verify.Repro, max: 240},
		{name: "verify confirm", got: card.Verify.Confirm, max: 240},
	}
	for _, tc := range cases {
		if !utf8.ValidString(tc.got) {
			t.Fatalf("%s is not valid UTF-8 after truncation", tc.name)
		}
		if n := utf8.RuneCountInString(tc.got); n != tc.max {
			t.Fatalf("%s has %d runes, want exactly %d", tc.name, n, tc.max)
		}
		if !strings.HasSuffix(tc.got, "...") {
			t.Fatalf("%s = %q, want a trailing \"...\" marker", tc.name, tc.got)
		}
	}
}

func TestEnforceCapsCutsAtRuneBoundaryWithMarker(t *testing.T) {
	card := model.Card{Title: strings.Repeat("é", 200)}
	EnforceCaps(&card)
	want := strings.Repeat("é", 117) + "..."
	if card.Title != want {
		t.Fatalf("Title = %q, want %q", card.Title, want)
	}
}

func TestEnforceCapsTrimsWhitespaceBeforeMarker(t *testing.T) {
	card := model.Card{Title: strings.Repeat("a", 116) + "  " + strings.Repeat("b", 10)}
	EnforceCaps(&card)
	want := strings.Repeat("a", 116) + "..."
	if card.Title != want {
		t.Fatalf("Title = %q, want %q", card.Title, want)
	}
}

func TestEnforceCapsKeepsShortTextUnchanged(t *testing.T) {
	card := model.Card{
		Title:     "short title",
		RootCause: "short cause",
		Verify:    model.Verify{Repro: "go test ./...", Confirm: "go vet ./..."},
	}
	EnforceCaps(&card)
	if card.Title != "short title" || card.RootCause != "short cause" || card.Verify.Repro != "go test ./..." || card.Verify.Confirm != "go vet ./..." {
		t.Fatalf("short fields changed: %+v", card)
	}
}

func TestEnforceCapsLimitsListCountsAndDeduplicates(t *testing.T) {
	var files, symbols []string
	for i := range 20 {
		files = append(files, fmt.Sprintf("internal/pkg%d/file.go", i%15))
		symbols = append(symbols, fmt.Sprintf("Symbol%d", i))
	}
	files = append([]string{"", "   "}, files...)
	card := model.Card{Signature: model.Signature{Files: files, Symbols: symbols}}
	EnforceCaps(&card)

	if len(card.Signature.Files) != maxFiles {
		t.Fatalf("Files has %d entries, want %d", len(card.Signature.Files), maxFiles)
	}
	if !slices.Equal(card.Signature.Files[:3], []string{"internal/pkg0/file.go", "internal/pkg1/file.go", "internal/pkg2/file.go"}) {
		t.Fatalf("Files = %q, want first-occurrence order with blanks dropped", card.Signature.Files)
	}
	if slices.Contains(card.Signature.Files, "") {
		t.Fatal("blank file entry was kept")
	}
	if len(card.Signature.Symbols) != maxSymbols {
		t.Fatalf("Symbols has %d entries, want %d", len(card.Signature.Symbols), maxSymbols)
	}
}

func TestEnforceCapsBoundsDeadEndsAndBlastRadius(t *testing.T) {
	long := strings.Repeat("x", 300)
	card := model.Card{
		DeadEnds:    []string{long, "tried retry", "tried retry", "  ", "a", "b", "c", "d"},
		BlastRadius: []string{"one", "two", "three", "four", "five", "six", "seven", "eight", "nine", "ten"},
	}
	EnforceCaps(&card)

	if len(card.DeadEnds) != maxDeadEnds {
		t.Fatalf("DeadEnds has %d entries, want %d", len(card.DeadEnds), maxDeadEnds)
	}
	if utf8.RuneCountInString(card.DeadEnds[0]) != maxDeadEndRunes || !strings.HasSuffix(card.DeadEnds[0], "...") {
		t.Fatalf("oversized dead end has %d runes, want %d with marker", utf8.RuneCountInString(card.DeadEnds[0]), maxDeadEndRunes)
	}
	if !slices.Equal(card.DeadEnds[1:3], []string{"tried retry", "a"}) {
		t.Fatalf("DeadEnds = %q, want duplicates and blanks removed", card.DeadEnds)
	}
	if len(card.BlastRadius) != maxBlastRadius {
		t.Fatalf("BlastRadius has %d entries, want %d", len(card.BlastRadius), maxBlastRadius)
	}
}

func TestEnforceCapsIgnoresNilCard(_ *testing.T) {
	EnforceCaps(nil)
}
