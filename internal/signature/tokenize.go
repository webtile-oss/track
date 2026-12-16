// Package signature derives deterministic failure fingerprints, anchors, and normalized signature
// lines from raw command output. This file provides the code-aware tokenizer used for search
// documents: identifiers, paths, and error codes become lowercase search tokens.
package signature

import (
	"regexp"
	"strings"
	"unicode"

	"github.com/webtile-oss/track/internal/model"
)

// pathSeparators are the characters that join the parts of a compound identifier or path.
const pathSeparators = "./\\-"

// reErrorCode matches diagnostic codes such as TS6305, E0382, or SA1019, which stay whole.
var reErrorCode = regexp.MustCompile(`(?i)^[a-z]{1,6}\d{2,6}$`)

// Tokenize splits text into lowercase search tokens. camelCase, snake_case, kebab-case, dotted
// paths, and slashed paths are expanded into their parts, and the original identifier is kept
// alongside its parts. Error codes such as TS6305 and E0382 stay whole. Tokens are deduplicated in
// first-occurrence order, and tokens shorter than two characters or made only of digits are dropped.
func Tokenize(text string) []string {
	var out []string
	seen := make(map[string]struct{})
	add := func(tok string) {
		if len(tok) < 2 || isAllDigits(tok) || tok == "redacted" {
			return
		}
		if _, dup := seen[tok]; dup {
			return
		}
		seen[tok] = struct{}{}
		out = append(out, tok)
	}
	for _, chunk := range strings.FieldsFunc(text, isTokenBoundary) {
		if !strings.ContainsAny(chunk, pathSeparators) {
			addWord(chunk, add)
			continue
		}
		if trimmed := strings.Trim(chunk, pathSeparators); strings.ContainsAny(trimmed, pathSeparators) {
			add(strings.ToLower(trimmed))
		}
		for part := range strings.FieldsFuncSeq(chunk, isPathSeparator) {
			addWord(part, add)
		}
	}
	return out
}

// BuildSearchDoc renders a Pattern Card into the four tokenized FTS fields: signature, symbols,
// files, and free text.
func BuildSearchDoc(card model.Card) model.SearchDocument {
	sig := card.Signature
	return model.SearchDocument{
		Signature: joinTokens(sig.ErrorPattern, sig.DiagCode, sig.Category),
		Symbols:   joinTokens(strings.Join(sig.Symbols, " ")),
		Files:     joinTokens(strings.Join(sig.Files, " ")),
		Text: joinTokens(
			card.Title,
			card.RootCause,
			card.FixPattern,
			strings.Join(card.DeadEnds, " "),
			strings.Join(card.BlastRadius, " "),
		),
	}
}

// joinTokens tokenizes the parts together and returns the tokens separated by single spaces.
func joinTokens(parts ...string) string {
	return strings.Join(Tokenize(strings.Join(parts, " ")), " ")
}

// addWord emits a word's lowercase form, its camelCase and snake_case pieces, and the original
// identifier when it was split. Error codes are emitted whole.
func addWord(word string, add func(string)) {
	if reErrorCode.MatchString(word) {
		add(strings.ToLower(word))
		return
	}
	pieces := splitIdentifier(word)
	if len(pieces) > 1 {
		add(strings.ToLower(word))
	}
	for _, piece := range pieces {
		add(strings.ToLower(piece))
	}
}

// splitIdentifier splits an identifier on underscores and camelCase boundaries.
// "ParseHTTPHeader" yields "Parse", "HTTP", "Header"; "snake_case" yields "snake", "case".
func splitIdentifier(word string) []string {
	var out []string
	for segment := range strings.SplitSeq(word, "_") {
		out = append(out, camelPieces(segment)...)
	}
	return out
}

// camelPieces splits s at lower-to-upper and digit-to-upper boundaries, and inside runs of capitals
// before a lowercase letter, so "HTTPHeader" splits into "HTTP" and "Header".
func camelPieces(s string) []string {
	runes := []rune(s)
	var out []string
	start := 0
	for i := 1; i < len(runes); i++ {
		prev, cur := runes[i-1], runes[i]
		boundary := (unicode.IsLower(prev) || unicode.IsDigit(prev)) && unicode.IsUpper(cur)
		if !boundary && unicode.IsUpper(prev) && unicode.IsUpper(cur) && i+1 < len(runes) && unicode.IsLower(runes[i+1]) {
			boundary = true
		}
		if boundary {
			out = append(out, string(runes[start:i]))
			start = i
		}
	}
	if start < len(runes) {
		out = append(out, string(runes[start:]))
	}
	return out
}

// isTokenBoundary reports whether r separates two tokens. Letters, digits, underscore, and the path
// separators stay inside a token.
func isTokenBoundary(r rune) bool {
	return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_' && !isPathSeparator(r)
}

// isPathSeparator reports whether r joins the parts of a compound identifier or path.
func isPathSeparator(r rune) bool {
	return strings.ContainsRune(pathSeparators, r)
}

func isAllDigits(s string) bool {
	for _, r := range s {
		if !unicode.IsDigit(r) {
			return false
		}
	}
	return s != ""
}
