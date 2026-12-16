package signature

import (
	"slices"
	"strings"
	"testing"

	"github.com/webtile-oss/track/internal/model"
)

func TestTokenizeExpandsIdentifiersAndPaths(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, in string
		want     []string
	}{
		{"camelCase with acronym", "ParseHTTPHeader", []string{"parsehttpheader", "parse", "http", "header"}},
		{"snake_case", "snake_case_name", []string{"snake_case_name", "snake", "case", "name"}},
		{"kebab-case", "kebab-case", []string{"kebab-case", "kebab", "case"}},
		{"slashed path", "internal/store/open.go", []string{"internal/store/open.go", "internal", "store", "open", "go"}},
		{"dotted identifier", "foo.Bar", []string{"foo.bar", "foo", "bar"}},
		{"error codes stay whole", "TS6305 and e0382", []string{"ts6305", "and", "e0382"}},
		{"digits alone are dropped", "line 12 42", []string{"line"}},
		{"redaction placeholder is dropped", "KeyError: '[REDACTED]' redacted", []string{"keyerror", "key", "error"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := Tokenize(tc.in)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("Tokenize(%q) = %v, want %v", tc.in, got, tc.want)
			}
		})
	}
}

func TestTokenizeDeduplicatesInFirstOccurrenceOrder(t *testing.T) {
	t.Parallel()
	// "parse_x" keeps its original form and splits into "parse" and "x"; "x" is one character and is dropped.
	got := Tokenize("parse Parse PARSE parse_x parse")
	if !slices.Equal(got, []string{"parse", "parse_x"}) {
		t.Fatalf("Tokenize deduplication = %v, want [parse parse_x]", got)
	}
}

func TestBuildSearchDocTokenizesEveryField(t *testing.T) {
	t.Parallel()
	card := model.Card{
		Title:       "Fix HTTP header parsing",
		RootCause:   "ParseHTTPHeader trimmed a value",
		FixPattern:  "guard the empty header",
		DeadEnds:    []string{"retry the request"},
		BlastRadius: []string{"internal/store/open.go coupled"},
		Signature: model.Signature{
			ErrorPattern: "TS6305: Output file not in project",
			DiagCode:     "TS6305",
			Category:     "compile_error",
			Symbols:      []string{"ParseHTTPHeader"},
			Files:        []string{"internal/store/open.go"},
		},
	}
	doc := BuildSearchDoc(card)

	assertContains := func(field, haystack string, wants ...string) {
		t.Helper()
		tokens := strings.Fields(haystack)
		for _, want := range wants {
			if !slices.Contains(tokens, want) {
				t.Fatalf("%s tokens %v missing %q", field, tokens, want)
			}
		}
	}
	assertContains("Signature", doc.Signature, "ts6305", "output", "compile_error")
	assertContains("Symbols", doc.Symbols, "parse", "http", "header", "parsehttpheader")
	assertContains("Files", doc.Files, "internal/store/open.go", "internal", "store", "open")
	assertContains("Text", doc.Text, "fix", "http", "retry", "guard")
}
