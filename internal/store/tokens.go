// Package store normalizes query text and computes document-frequency statistics for FTS5 lookups.
package store

import (
	"cmp"
	"math"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/webtile-oss/track/internal/model"
)

// maxLexicalTerms bounds the distinct query terms one lexical lookup considers.
const maxLexicalTerms = 64

// splitWords splits s into the lowercase letter and number runs that the unicode61 tokenizer indexes.
// Every other rune separates words. Diacritics are kept, so a term with diacritics can miss the
// document-frequency table even though its FTS5 MATCH still folds correctly.
func splitWords(s string) []string {
	var words []string
	var b strings.Builder
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			b.WriteRune(unicode.ToLower(r))
			continue
		}
		if b.Len() > 0 {
			words = append(words, b.String())
			b.Reset()
		}
	}
	if b.Len() > 0 {
		words = append(words, b.String())
	}
	return words
}

// normalizeTerms splits every token into words and returns the distinct words in first-seen order,
// capped at maxLexicalTerms. Splitting happens before quoting, so no punctuation or FTS5 operator
// can reach a MATCH expression.
func normalizeTerms(tokens []string) []string {
	seen := make(map[string]struct{})
	var terms []string
	for _, token := range tokens {
		for _, word := range splitWords(token) {
			if _, dup := seen[word]; dup {
				continue
			}
			seen[word] = struct{}{}
			terms = append(terms, word)
			if len(terms) == maxLexicalTerms {
				return terms
			}
		}
	}
	return terms
}

// quoteFTS returns s as one FTS5 string literal. Embedded double quotes are doubled, so the
// result is a literal phrase and never an operator, column filter, or NEAR group. Control characters are dropped: SQLite
// reads a MATCH expression as a C string, so a NUL byte would cut the literal short and fail the whole query.
func quoteFTS(s string) string {
	return `"` + strings.ReplaceAll(stripControl(s), `"`, `""`) + `"`
}

// stripControl returns s without its control characters.
func stripControl(s string) string {
	if !strings.ContainsFunc(s, unicode.IsControl) {
		return s
	}
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
}

// matchExpression joins the quoted form of each value with sep, producing one MATCH argument. A
// space makes FTS5 require every term (AND); " OR " accepts any of them.
func matchExpression(values []string, sep string) string {
	quoted := make([]string, len(values))
	for i, v := range values {
		quoted[i] = quoteFTS(v)
	}
	return strings.Join(quoted, sep)
}

// inverseDocFreq is the smoothed IDF ln((N+1)/(df+1)) + 1 used for query statistics.
func inverseDocFreq(df, total int) float64 {
	return math.Log(float64(total+1)/float64(df+1)) + 1
}

// pruneTerms splits terms into those kept for the FTS5 query and those dropped as too common. A term
// is dropped when it appears in more than dfMaxRatio of the total documents. The two rarest terms are
// always kept when at least two terms exist, so a multi-term query never prunes to nothing. A single
// term is pruned like any other. Kept and pruned keep the order of terms.
func pruneTerms(terms []string, df map[string]int, total int, dfMaxRatio float64) (kept, pruned []string) {
	byRarity := slices.Clone(terms)
	slices.SortStableFunc(byRarity, func(a, b string) int {
		return cmp.Compare(df[a], df[b])
	})
	exempt := make(map[string]struct{}, 2)
	if len(byRarity) >= 2 {
		exempt[byRarity[0]] = struct{}{}
		exempt[byRarity[1]] = struct{}{}
	}
	for _, term := range terms {
		_, rare := exempt[term]
		if rare || float64(df[term]) <= dfMaxRatio*float64(total) {
			kept = append(kept, term)
		} else {
			pruned = append(pruned, term)
		}
	}
	return kept, pruned
}

// matchedTerms returns the terms, in query order, that appear in doc's search words.
func matchedTerms(terms []string, doc searchDoc) []string {
	present := wordSet(doc)
	var out []string
	for _, term := range terms {
		if _, ok := present[term]; ok {
			out = append(out, term)
		}
	}
	return out
}

// wordSet returns the distinct words of every search field of doc.
func wordSet(doc searchDoc) map[string]struct{} {
	set := make(map[string]struct{})
	for _, field := range []string{doc.Signature, doc.Symbols, doc.Files, doc.Text} {
		for _, word := range splitWords(field) {
			set[word] = struct{}{}
		}
	}
	return set
}

// maxTrigramFields bounds the substrings one trigram lookup matches.
const maxTrigramFields = 8

// trigramFields returns the distinct whitespace-separated fields of query that have at least three
// runes, the shortest substring the trigram tokenizer can match. At most maxTrigramFields are returned.
func trigramFields(query string) []string {
	seen := make(map[string]struct{})
	var out []string
	// A control character separates fields like white space does, so "ab\x00cd" is two fields and never reaches SQLite.
	for field := range strings.FieldsFuncSeq(query, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
		if utf8.RuneCountInString(field) < 3 {
			continue
		}
		if _, dup := seen[field]; dup {
			continue
		}
		seen[field] = struct{}{}
		out = append(out, field)
		if len(out) == maxTrigramFields {
			break
		}
	}
	return out
}

// trigramMatches returns the fields that occur as case-insensitive substrings of doc's signature or symbols.
func trigramMatches(fields []string, doc searchDoc) []string {
	text := strings.ToLower(doc.Signature + "\n" + doc.Symbols)
	var out []string
	for _, field := range fields {
		if strings.Contains(text, strings.ToLower(field)) {
			out = append(out, field)
		}
	}
	return out
}

// deriveDoc builds the search document for a card that was stored without one. It uses the signature
// words, the symbols, the file paths from the signature and anchors, and the human-readable text fields.
func deriveDoc(card model.Card, anchors []model.Anchor) searchDoc {
	files := slices.Clone(card.Signature.Files)
	symbols := slices.Clone(card.Signature.Symbols)
	for _, a := range anchors {
		files = append(files, a.Path)
		if a.Symbol != "" {
			symbols = append(symbols, a.Symbol)
		}
	}
	text := []string{card.Title, card.RootCause, card.FixPattern}
	text = append(text, card.DeadEnds...)
	text = append(text, card.BlastRadius...)
	return searchDoc{
		Signature: joinNonEmpty(card.Signature.ErrorPattern, card.Signature.DiagCode, card.Signature.Category),
		Symbols:   joinNonEmpty(symbols...),
		Files:     joinNonEmpty(files...),
		Text:      joinNonEmpty(text...),
	}
}

// joinNonEmpty joins the non-empty parts with single spaces.
func joinNonEmpty(parts ...string) string {
	var kept []string
	for _, p := range parts {
		if p != "" {
			kept = append(kept, p)
		}
	}
	return strings.Join(kept, " ")
}
