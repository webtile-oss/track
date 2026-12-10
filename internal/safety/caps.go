// Package safety scrubs secrets from text before persistence, screens Pattern Card text for
// prompt-injection payloads, enforces strict Pattern Card field caps, and frames retrieved cards as
// untrusted data.
package safety

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/webtile-oss/track/internal/model"
)

// Pattern Card field caps. Text caps count runes; list caps count entries.
const (
	maxTitleRunes        = 120
	maxErrorPatternRunes = 400
	maxRootCauseRunes    = 600
	maxFixPatternRunes   = 800
	maxVerifyRunes       = 240
	maxFiles             = 12
	maxSymbols           = 16
	maxDeadEnds          = 6
	maxDeadEndRunes      = 200
	maxBlastRadius       = 8
	maxBlastRadiusRunes  = 200
	maxDiagCodeRunes     = 64
	maxCategoryRunes     = 64
	maxSymbolRunes       = 200
)

// truncationMarker is appended to any text that EnforceCaps cuts to fit its rune cap.
const truncationMarker = "..."

// EnforceCaps enforces the Pattern Card field caps on card in place. Text fields are cut at a rune
// boundary so that they, including the "..." marker, fit their caps. The diagnostic code and category
// are cut to their rune caps, and each symbol to its own cap. The lists dead_ends and blast_radius are
// capped per entry and by count. The list symbols is capped per entry and by count, and files by count
// only. Every list drops blank entries and duplicates, keeping first occurrences. A nil card is ignored.
func EnforceCaps(card *model.Card) {
	if card == nil {
		return
	}
	card.Title = truncateRunes(card.Title, maxTitleRunes)
	card.Signature.ErrorPattern = truncateRunes(card.Signature.ErrorPattern, maxErrorPatternRunes)
	card.Signature.DiagCode = truncateRunes(card.Signature.DiagCode, maxDiagCodeRunes)
	card.Signature.Category = truncateRunes(card.Signature.Category, maxCategoryRunes)
	card.RootCause = truncateRunes(card.RootCause, maxRootCauseRunes)
	card.FixPattern = truncateRunes(card.FixPattern, maxFixPatternRunes)
	card.Verify.Repro = truncateRunes(card.Verify.Repro, maxVerifyRunes)
	card.Verify.Confirm = truncateRunes(card.Verify.Confirm, maxVerifyRunes)
	card.Signature.Files = capItems(card.Signature.Files, maxFiles)
	card.Signature.Symbols = capTextItems(card.Signature.Symbols, maxSymbols, maxSymbolRunes)
	card.DeadEnds = capTextItems(card.DeadEnds, maxDeadEnds, maxDeadEndRunes)
	card.BlastRadius = capTextItems(card.BlastRadius, maxBlastRadius, maxBlastRadiusRunes)
}

// truncateRunes returns s unchanged when it has at most limit runes. Otherwise it keeps the first
// limit-3 runes, trims trailing whitespace, and appends "...", so the result has at most limit runes.
func truncateRunes(s string, limit int) string {
	if utf8.RuneCountInString(s) <= limit {
		return s
	}
	keep := limit - len(truncationMarker)
	cut := len(s)
	kept := 0
	for i := range s {
		if kept == keep {
			cut = i
			break
		}
		kept++
	}
	return strings.TrimRightFunc(s[:cut], unicode.IsSpace) + truncationMarker
}

// capItems trims each item, drops blank items and duplicates, and keeps at most maxItems entries in
// their original order. It returns nil when no item remains.
func capItems(items []string, maxItems int) []string {
	seen := make(map[string]struct{}, len(items))
	var kept []string
	for _, item := range items {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		if _, dup := seen[item]; dup {
			continue
		}
		if len(kept) == maxItems {
			break
		}
		seen[item] = struct{}{}
		kept = append(kept, item)
	}
	return kept
}

// capTextItems truncates each item to maxRunes runes before applying capItems, so that items which
// become identical after truncation are deduplicated too.
func capTextItems(items []string, maxItems, maxRunes int) []string {
	truncated := make([]string, 0, len(items))
	for _, item := range items {
		truncated = append(truncated, truncateRunes(strings.TrimSpace(item), maxRunes))
	}
	return capItems(truncated, maxItems)
}
