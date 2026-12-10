package safety

import (
	"math"
	"testing"
)

func TestShannonEntropyMatchesDistribution(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want float64
	}{
		{name: "single symbol", in: "aaaaaaaa", want: 0},
		{name: "two equal symbols", in: "abab", want: 1},
		{name: "four equal symbols", in: "abcd", want: 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := shannonEntropy(tc.in); math.Abs(got-tc.want) > 1e-9 {
				t.Fatalf("shannonEntropy(%q) = %v, want %v", tc.in, got, tc.want)
			}
		})
	}
}

func TestCharClassCountCountsDistinctClasses(t *testing.T) {
	cases := []struct {
		in   string
		want int
	}{
		{in: "abcdef", want: 1},
		{in: "abcDEF", want: 2},
		{in: "abcDEF123", want: 3},
		{in: "abcDEF12+/", want: 4},
	}
	for _, tc := range cases {
		if got := charClassCount(tc.in); got != tc.want {
			t.Fatalf("charClassCount(%q) = %d, want %d", tc.in, got, tc.want)
		}
	}
}

func TestIsPathLikeRecognizesPathsOnly(t *testing.T) {
	paths := []string{
		"/home/bokroxy/Documents/GitHub/webtile/internal/safety/scrub",
		"internal/safety/scrub",
		"github/com/webtile-oss/track",
	}
	for _, p := range paths {
		if !isPathLike(p) {
			t.Fatalf("isPathLike(%q) = false, want true", p)
		}
	}
	notPaths := []string{
		"q8Zr2TkLmN4xVb7WcYp3HjQs",
		"/Zr2TkLmN4xVb7WcYp3HjQ",
		"abc+def/ghi=jkl",
	}
	for _, p := range notPaths {
		if isPathLike(p) {
			t.Fatalf("isPathLike(%q) = true, want false", p)
		}
	}
}

func TestLooksLikeSecretTokenSeparatesSecretsFromIdentifiers(t *testing.T) {
	secrets := []string{
		"q8Zr2TkLmN4xVb7WcYp3HjQs",
		"4eC39HqLyjWDarjtT1zdp7dc",
	}
	for _, tok := range secrets {
		if !looksLikeSecretToken(tok) {
			t.Fatalf("looksLikeSecretToken(%q) = false, want true", tok)
		}
	}
	notSecrets := []string{
		"short1Token",
		"getUserAccountByIdentifierFromDatabase2",
		"0123456789abcdef0123456789abcdef01234567",
		"123e4567-e89b-12d3-a456-426614174000",
		"/home/bokroxy/Documents/GitHub/webtile/internal/safety/scrub",
	}
	for _, tok := range notSecrets {
		if looksLikeSecretToken(tok) {
			t.Fatalf("looksLikeSecretToken(%q) = true, want false", tok)
		}
	}
}
