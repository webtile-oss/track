// Package safety scrubs secrets from text before persistence, screens Pattern Card text for
// prompt-injection payloads, enforces strict Pattern Card field caps, and frames retrieved cards as
// untrusted data.
package safety

import (
	"regexp"
	"strings"

	"github.com/webtile-oss/track/internal/model"
)

// redactedMarker replaces every secret span that ScrubText removes.
const redactedMarker = "[REDACTED]"

// redactRule replaces capture group group of every match of re with redactedMarker. When accept is
// set, a match is replaced only if accept returns true for it.
type redactRule struct {
	re     *regexp.Regexp
	group  int
	accept func(text string, loc []int) bool
}

// apply returns text with every accepted match's group replaced, and the number of replacements.
// The loc slice holds the submatch byte offsets of one match, as returned by FindAllStringSubmatchIndex.
func (r redactRule) apply(text string) (string, int) {
	var b strings.Builder
	last, count := 0, 0
	for _, loc := range r.re.FindAllStringSubmatchIndex(text, -1) {
		lo, hi := loc[2*r.group], loc[2*r.group+1]
		if lo < 0 || (r.accept != nil && !r.accept(text, loc)) {
			continue
		}
		b.WriteString(text[last:lo])
		b.WriteString(redactedMarker)
		last = hi
		count++
	}
	if count == 0 {
		return text, 0
	}
	b.WriteString(text[last:])
	return b.String(), count
}

// secretRules run in order. Prefixed credentials and structural secrets run first so that the
// generic assignment and entropy rules see their replacement marker instead of the raw secret.
var secretRules = []redactRule{
	{re: regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY(?: BLOCK)?-----[\s\S]*?(?:-----END [A-Z0-9 ]*PRIVATE KEY(?: BLOCK)?-----|\z)`), group: 0},
	{re: regexp.MustCompile(`\b[a-zA-Z][a-zA-Z0-9+.-]*://([^\s/@:]+:[^\s/@]+)@`), group: 1},
	{re: regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`), group: 0},
	{re: regexp.MustCompile(`\b(gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,})`), group: 1},
	{re: regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{35}`), group: 0},
	{re: regexp.MustCompile(`\bglpat-[A-Za-z0-9_-]{20,}`), group: 0},
	{re: regexp.MustCompile(`\bxox[abposr]-[A-Za-z0-9-]{10,}`), group: 0},
	{re: regexp.MustCompile(`\b(?:sk|rk|pk)_(?:live|test)_[A-Za-z0-9]{10,}`), group: 0},
	{re: regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{20,}`), group: 0},
	{re: regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}`), group: 0},
	{re: regexp.MustCompile(`(?i)\bbearer\s+([A-Za-z0-9._~+/-]{16,}=*)`), group: 1},
	{re: regexp.MustCompile(`(?i)\bauthorization\s*[:=]\s*basic\s+([A-Za-z0-9+/]{4,}={0,2})`), group: 1},
	{re: regexp.MustCompile(`(?i)\bbasic\s+([A-Za-z0-9+/]{16,}={0,2})`), group: 1, accept: hasBase64Signal},
	{re: regexp.MustCompile(`(?i)\b([A-Za-z0-9_.-]*(?:key|token|secret|passw(?:or)?d)[A-Za-z0-9_.-]*)(["']?\s*[:=]\s*["']?)([^\s"'\x60=(){}\[\]<>$;,&][^\s"'\x60(){}\[\]<>;,&]{5,})`), group: 3, accept: isCredentialAssignment},
	{re: regexp.MustCompile(`(sha256:)?([A-Za-z0-9+/_=-]{24,})`), group: 2, accept: isHighEntropyToken},
}

// hasBase64Signal reports whether the credential captured by group 1 of loc contains a digit or a
// base64 symbol, which separates a credential from ordinary prose such as "Basic configuration".
func hasBase64Signal(text string, loc []int) bool {
	for _, c := range text[loc[2]:loc[3]] {
		if (c >= '0' && c <= '9') || c == '+' || c == '/' || c == '=' {
			return true
		}
	}
	return false
}

// nonSecretKeySuffixes are diagnostic and exception type suffixes (such as Python's KeyError or TokenException)
// whose message names a missing key or error detail rather than a literal credential.
var nonSecretKeySuffixes = []string{"error", "exception", "warning", "violation"}

// isCredentialAssignment rejects calls such as token = os.Getenv("X") and exception headers such as
// KeyError: 'tenant_id', which are code or error diagnostics rather than literal secret assignments.
func isCredentialAssignment(text string, loc []int) bool {
	if !notCallExpression(text, loc) {
		return false
	}
	keyName := strings.ToLower(text[loc[2]:loc[3]])
	for _, suffix := range nonSecretKeySuffixes {
		if strings.HasSuffix(keyName, suffix) {
			return false
		}
	}
	return true
}

// notCallExpression rejects an assignment whose value is directly followed by "(", such as
// token = os.Getenv("X"), because the value is then code rather than a literal secret.
func notCallExpression(text string, loc []int) bool {
	end := loc[7]
	return end >= len(text) || text[end] != '('
}

// ScrubText returns text with secrets replaced by "[REDACTED]" and the number of replacements. It
// covers PEM private key blocks (including truncated ones), URL-embedded credentials, AWS, GitHub,
// Google, GitLab, Slack, Stripe, and OpenAI/Anthropic keys, JSON Web Tokens, Bearer and Basic
// authorization values, KEY/TOKEN/SECRET/PASSWORD assignments, and high-entropy tokens.
//
// Detection is best effort. A zero count means no known pattern matched, not that the text is free
// of secrets.
func ScrubText(text string) (string, int) {
	total := 0
	for _, rule := range secretRules {
		var n int
		text, n = rule.apply(text)
		total += n
	}
	return text, total
}

// ScrubCard redacts secrets in place from the free-text fields of card and returns the total number
// of replacements. Scrubbed fields are Title, Signature.ErrorPattern, Signature.Files,
// Signature.Symbols, RootCause, DeadEnds, FixPattern, Verify.Repro, Verify.Confirm, BlastRadius, and
// Provenance.DriftReason. Hashes, identifiers, enum fields, and timestamps are not scrubbed. A nil
// card returns 0.
func ScrubCard(card *model.Card) int {
	if card == nil {
		return 0
	}
	total := scrubField(&card.Title) +
		scrubField(&card.Signature.ErrorPattern) +
		scrubField(&card.RootCause) +
		scrubField(&card.FixPattern) +
		scrubField(&card.Verify.Repro) +
		scrubField(&card.Verify.Confirm) +
		scrubField(&card.Provenance.DriftReason)
	for _, list := range [][]string{card.Signature.Files, card.Signature.Symbols, card.DeadEnds, card.BlastRadius} {
		for i := range list {
			total += scrubField(&list[i])
		}
	}
	return total
}

// scrubField scrubs *field in place and returns the number of replacements.
func scrubField(field *string) int {
	scrubbed, n := ScrubText(*field)
	*field = scrubbed
	return n
}
