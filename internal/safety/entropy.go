// Package safety scrubs secrets from text before persistence, screens Pattern Card text for
// prompt-injection payloads, enforces strict Pattern Card field caps, and frames retrieved cards as
// untrusted data.
package safety

import (
	"math"
	"regexp"
	"strings"
)

// minEntropyTokenLen is the shortest contiguous token that the entropy detector considers.
const minEntropyTokenLen = 24

// entropyThreshold is the Shannon entropy, in bits per byte, at or above which a token is treated as
// a random secret.
const entropyThreshold = 4.2

// minCharClasses is the number of character classes (lowercase, uppercase, digit, base64 symbol) a
// candidate must mix. Identifiers and prose use fewer classes, so this removes most false positives.
const minCharClasses = 3

var (
	uuidPattern        = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	hexDigestPattern   = regexp.MustCompile(`^(?:[0-9a-fA-F]{40}|[0-9a-fA-F]{64})$`)
	pathSegmentPattern = regexp.MustCompile(`^[a-z][a-z0-9_-]*$`)
)

// isHighEntropyToken reports whether the candidate token captured by group 2 of loc looks like a
// random secret. Group 1 holds an optional "sha256:" prefix, and a token carrying it is a digest, not
// a secret. It matches the accept signature of redactRule.
func isHighEntropyToken(text string, loc []int) bool {
	if loc[2] >= 0 {
		return false
	}
	return looksLikeSecretToken(text[loc[4]:loc[5]])
}

// looksLikeSecretToken reports whether tok is long, mixes enough character classes, is not mostly
// lowercase, has high Shannon entropy, and is not a file path, UUID, or hexadecimal digest.
func looksLikeSecretToken(tok string) bool {
	if len(tok) < minEntropyTokenLen || isPathLike(tok) || uuidPattern.MatchString(tok) || hexDigestPattern.MatchString(tok) {
		return false
	}
	if charClassCount(tok) < minCharClasses || isMostlyLowercase(tok) {
		return false
	}
	return shannonEntropy(tok) >= entropyThreshold
}

// isMostlyLowercase reports whether more than 60% of the bytes of tok are lowercase letters. Camel-case
// identifiers with digits clear the class and entropy checks but are dominated by lowercase letters,
// whereas random base64 tokens hold lowercase letters at roughly 40%.
func isMostlyLowercase(tok string) bool {
	lower := 0
	for i := range len(tok) {
		if tok[i] >= 'a' && tok[i] <= 'z' {
			lower++
		}
	}
	return lower*5 > len(tok)*3
}

// isPathLike reports whether tok is an absolute path (leading "/" with at least two slashes) or a
// relative path whose every segment is a lowercase word. Random base64 tokens rarely meet either form.
func isPathLike(tok string) bool {
	if strings.HasPrefix(tok, "/") && strings.Count(tok, "/") >= 2 {
		return true
	}
	if !strings.Contains(tok, "/") {
		return false
	}
	for segment := range strings.SplitSeq(tok, "/") {
		if segment != "" && !pathSegmentPattern.MatchString(segment) {
			return false
		}
	}
	return true
}

// charClassCount returns how many of the classes lowercase, uppercase, digit, and symbol tok contains.
// The symbol class covers every byte that is neither a letter nor a digit.
func charClassCount(tok string) int {
	var lower, upper, digit, symbol bool
	for i := range len(tok) {
		c := tok[i]
		switch {
		case c >= 'a' && c <= 'z':
			lower = true
		case c >= 'A' && c <= 'Z':
			upper = true
		case c >= '0' && c <= '9':
			digit = true
		default:
			symbol = true
		}
	}
	count := 0
	for _, present := range []bool{lower, upper, digit, symbol} {
		if present {
			count++
		}
	}
	return count
}

// shannonEntropy returns the Shannon entropy of s in bits per byte.
func shannonEntropy(s string) float64 {
	var counts [256]int
	for i := range len(s) {
		counts[s[i]]++
	}
	n := float64(len(s))
	entropy := 0.0
	for _, count := range counts {
		if count == 0 {
			continue
		}
		p := float64(count) / n
		entropy -= p * math.Log2(p)
	}
	return entropy
}
