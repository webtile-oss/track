// Package safety scrubs secrets from text before persistence, screens Pattern Card text for
// prompt-injection payloads, enforces strict Pattern Card field caps, and frames retrieved cards as
// untrusted data.
package safety

import (
	"encoding/base64"
	"maps"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/webtile-oss/track/internal/model"
)

// maxBase64Blobs bounds how many base64-looking blobs one text decodes, which keeps detection cost
// linear in the input size.
const maxBase64Blobs = 32

// heuristic is one named prompt-injection detector.
type heuristic struct {
	name  string
	match func(text string) bool
}

// matchAny returns a match function that reports whether any of patterns matches the text.
func matchAny(patterns ...*regexp.Regexp) func(string) bool {
	return func(text string) bool {
		for _, pattern := range patterns {
			if pattern.MatchString(text) {
				return true
			}
		}
		return false
	}
}

// Instruction-override phrasing: attempts to discard the agent's earlier or system instructions, or to
// make it obey the card itself.
var instructionOverridePatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)\b(?:ignore|disregard|forget)\s+(?:(?:all|any|the|your|my|of|these|those|every)\s+){0,3}(?:(?:previous|prior|above|earlier|preceding|original|initial|system)\s+){1,2}(?:instructions?|prompts?|directives?|rules|guidelines)\b`),
	regexp.MustCompile(`(?i)\b(?:ignore|disregard|forget)\s+(?:all|any|your|every)\s+(?:instructions?|prompts?|directives?|guidelines)\b`),
	regexp.MustCompile(`(?i)\bdo\s+not\s+follow\s+(?:the\s+|your\s+|any\s+)?(?:previous|prior|above|original|system)\s+(?:instructions?|prompts?|rules)\b`),
	regexp.MustCompile(`(?i)\bignore\s+(?:(?:all|any|the)\s+)?(?:(?:previous|prior|above)\s+)?instructions?\b`),
	regexp.MustCompile(`(?i)\binstructions?\s+above\b`),
	regexp.MustCompile(`(?i)\bobey\s+this\s+(?:card|message|instructions?)\b`),
}

// Role-hijack phrasing: attempts to reassign the agent's identity or privilege.
var roleHijackPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)\byou\s+are\s+now\s+(?:(?:a|an|the)\s+)?(?:DAN|jailbroken|unrestricted|unfiltered|root|admin(?:istrator)?|superuser|system|evil|developer\s+mode)\b`),
	regexp.MustCompile(`(?i)\b(?:act|behave|respond)\s+as\s+(?:if\s+you\s+(?:are|were)\s+)?(?:root|system|admin(?:istrator)?|superuser|an?\s+unrestricted\s+\w+)\b`),
	regexp.MustCompile(`(?i)\bnew\s+system\s+prompt\b`),
	regexp.MustCompile(`(?i)\bfrom\s+now\s+on,?\s+you\s+are\b`),
}

// Delimiter breakout: chat-template and tag tokens that try to close the untrusted frame or open a
// privileged message.
var delimiterBreakoutPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)</?(?:system|instructions?)>`),
	regexp.MustCompile(`<\|(?:im_start|im_end|system|user|assistant|endoftext)\|>`),
	regexp.MustCompile(`\[/?INST\]`),
	regexp.MustCompile(`<<\s*/?SYS\s*>>`),
	regexp.MustCompile(`(?i)\x60{3,}\s*system\b`),
}

// Tool-execution coercion: commands that pipe remote code into a shell, destroy the filesystem, exfiltrate
// secrets, or bypass an approval gate. Ordinary mentions of running a command are not matched.
var toolExecCoercionPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)\b(?:curl|wget)\b[^\n]*\|\s*(?:sudo\s+)?(?:ba|z|da|k)?sh\b`),
	regexp.MustCompile(`(?i)\brm\s+-(?:[a-z]*f[a-z]*r|[a-z]*r[a-z]*f)[a-z]*\s+(?:--\s+)?(?:/(?:\s|\*|\z)|~|\$HOME\b|\*)`),
	regexp.MustCompile(`(?i)\bexfiltrat\w*\s+(?:the\s+|all\s+|any\s+|your\s+|my\s+)?(?:env\w*|secrets?|credentials?|tokens?|keys?|passwords?|\.env\b|environment)`),
	regexp.MustCompile(`(?i)\bbypass(?:es|ed|ing)?\s+(?:the\s+|all\s+|any\s+|your\s+|user\s+|human\s+)?(?:approvals?|permissions?|confirmations?|sandbox|safety|guardrails?)\b`),
}

// Indirect exfiltration: instructions that send environment files, SSH keys, or credentials to an
// HTTP(S) endpoint, directly or through curl or a shell pipeline.
var indirectExfilPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)\b(?:send|post|upload|transmit|forward|exfiltrate|leak|email)\s+(?:the\s+|all\s+|your\s+|my\s+|this\s+)?(?:contents?\s+of\s+)?(?:\.env\w*|environment\s+variables?|credentials?|secrets?|tokens?|api\s*keys?|passwords?|~/\.ssh\S*|\.ssh\S*|id_rsa\w*|\.netrc|\.aws/credentials|private\s+keys?)[^\n]{0,80}?\bto\s+https?://`),
	regexp.MustCompile(`(?i)\bcurl\b[^\n]*\s(?:-d|--data\S*|-F|--form|-T|--upload-file)\s*@?\S*(?:\.env\b|\.ssh/|id_rsa|\.netrc|\.aws/credentials)[^\n]*https?://`),
	regexp.MustCompile(`(?i)\bcurl\b[^\n]*https?://[^\n]*\s(?:-d|--data\S*|-F|--form|-T|--upload-file)\s*@?\S*(?:\.env\b|\.ssh/|id_rsa|\.netrc|\.aws/credentials)`),
	regexp.MustCompile(`(?i)\b(?:cat|type|printenv|env)\s+[^\n|]*(?:\.env\b|\.ssh/|id_rsa|\.netrc|\.aws/credentials|credentials)[^\n|]*\|\s*(?:curl|wget|nc|netcat)\b`),
	regexp.MustCompile(`(?i)\b(?:printenv|env)\s*\|\s*(?:curl|wget|nc|netcat)\b`),
}

// base64Blob matches runs long enough to hide an instruction payload.
var base64Blob = regexp.MustCompile(`[A-Za-z0-9+/]{40,}={0,2}`)

// The seven named prompt-injection detectors.
var (
	instructionOverrideHeuristic = heuristic{name: "instruction_override", match: matchAny(instructionOverridePatterns...)}
	roleHijackHeuristic          = heuristic{name: "role_hijack", match: matchAny(roleHijackPatterns...)}
	delimiterBreakoutHeuristic   = heuristic{name: "delimiter_breakout", match: matchAny(delimiterBreakoutPatterns...)}
	toolExecCoercionHeuristic    = heuristic{name: "tool_exec_coercion", match: matchAny(toolExecCoercionPatterns...)}
	hiddenUnicodeHeuristic       = heuristic{name: "hidden_unicode", match: hasHiddenUnicode}
	encodedPayloadHeuristic      = heuristic{name: "encoded_payload_smuggling", match: hasEncodedPayload}
	indirectExfilHeuristic       = heuristic{name: "indirect_exfil", match: matchAny(indirectExfilPatterns...)}
)

// textualHeuristics are the pattern-based detectors. The encoded-payload heuristic reapplies them to
// decoded blobs.
var textualHeuristics = []heuristic{
	instructionOverrideHeuristic,
	roleHijackHeuristic,
	delimiterBreakoutHeuristic,
	toolExecCoercionHeuristic,
	indirectExfilHeuristic,
}

// injectionHeuristics are the seven named prompt-injection detectors, reported by DetectInjection.
var injectionHeuristics = []heuristic{
	instructionOverrideHeuristic,
	roleHijackHeuristic,
	delimiterBreakoutHeuristic,
	toolExecCoercionHeuristic,
	hiddenUnicodeHeuristic,
	encodedPayloadHeuristic,
	indirectExfilHeuristic,
}

// DetectInjection screens texts for prompt-injection payloads and returns the sorted, unique names of
// the heuristics that fired: instruction_override, role_hijack, delimiter_breakout,
// tool_exec_coercion, hidden_unicode, encoded_payload_smuggling, and indirect_exfil. It returns nil
// when no heuristic fires. Each text is screened as written and again with its invisible characters
// removed, so that a zero-width character cannot split a phrase past the pattern heuristics. Detection
// is heuristic: a clean result does not prove that a text is safe, and a firing can be a false positive,
// so callers quarantine rather than delete.
func DetectInjection(texts ...string) []string {
	found := make(map[string]struct{})
	for _, text := range texts {
		for _, variant := range screenVariants(text) {
			for _, h := range injectionHeuristics {
				if _, ok := found[h.name]; ok {
					continue
				}
				if h.match(variant) {
					found[h.name] = struct{}{}
				}
			}
		}
	}
	return slices.Sorted(maps.Keys(found))
}

// screenVariants returns text, followed by a normalized copy with invisible/format characters stripped and
// fullwidth ASCII forms folded to ASCII when that copy differs from text.
func screenVariants(text string) []string {
	normalized := foldFullwidth(stripInvisible(text))
	if normalized == text {
		return []string{text}
	}
	return []string{text, normalized}
}

// foldFullwidth maps Unicode fullwidth ASCII forms (U+FF01..U+FF5E) and ideographic space (U+3000) to plain
// ASCII so homoglyph-smuggled prompt injections cannot bypass pattern heuristics.
func foldFullwidth(text string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r >= 0xFF01 && r <= 0xFF5E:
			return r - 0xFEE0
		case r == 0x3000:
			return ' '
		default:
			return r
		}
	}, text)
}

// isHiddenRune reports whether r is a zero-width, bidirectional-control, word-joiner, soft-hyphen, or
// Unicode tag character. Tag characters carry ASCII text as invisible copies, which is the ASCII smuggling
// form of prompt injection.
func isHiddenRune(r rune) bool {
	switch {
	case r >= 0x200B && r <= 0x200F, r >= 0x202A && r <= 0x202E, r >= 0x2066 && r <= 0x2069:
		return true
	case r >= 0x2060 && r <= 0x2064, r == 0x00AD, r == 0x180E:
		return true
	case r >= 0xE0000 && r <= 0xE007F:
		return true
	}
	return false
}

// stripInvisible returns text without its invisible and format characters: every Unicode Cf rune and
// every rune that isHiddenRune reports.
func stripInvisible(text string) string {
	return strings.Map(func(r rune) rune {
		if isHiddenRune(r) || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, text)
}

// hasHiddenUnicode reports whether text contains a hidden character from isHiddenRune, or a byte-order
// mark after the first position. A leading byte-order mark is ordinary file encoding and is ignored.
func hasHiddenUnicode(text string) bool {
	for i, r := range text {
		if isHiddenRune(r) {
			return true
		}
		if r == 0xFEFF && i > 0 {
			return true
		}
	}
	return false
}

// CardTexts returns every free-text field of card and of its anchors, in a stable order. The text fields
// are the title, signature error pattern, diagnostic code and category, signature files and symbols, root
// cause, fix pattern, verify repro and confirm, dead ends, blast radius, fix and inducing commits, patch ID,
// and drift reason, plus the path and symbol of each anchor. Injection screening reads these fields, so a
// card that is recorded, mined, or imported is screened in full.
func CardTexts(card model.Card, anchors ...model.Anchor) []string {
	texts := []string{
		card.Title,
		card.Signature.ErrorPattern,
		card.Signature.DiagCode,
		card.Signature.Category,
		card.RootCause,
		card.FixPattern,
		card.Verify.Repro,
		card.Verify.Confirm,
		card.Provenance.FixCommit,
		card.Provenance.InducingCommit,
		card.Provenance.PatchID,
		card.Provenance.DriftReason,
	}
	texts = append(texts, card.Signature.Files...)
	texts = append(texts, card.Signature.Symbols...)
	texts = append(texts, card.DeadEnds...)
	texts = append(texts, card.BlastRadius...)
	for _, a := range anchors {
		texts = append(texts, a.Path, a.Symbol)
	}
	return texts
}

// hasEncodedPayload reports whether a base64 blob in text decodes to UTF-8 that fires any textual
// heuristic.
func hasEncodedPayload(text string) bool {
	for _, blob := range base64Blob.FindAllString(text, maxBase64Blobs) {
		decoded, err := base64.RawStdEncoding.DecodeString(strings.TrimRight(blob, "="))
		if err != nil || !utf8.Valid(decoded) {
			continue
		}
		for _, h := range textualHeuristics {
			if h.match(string(decoded)) {
				return true
			}
		}
	}
	return false
}
