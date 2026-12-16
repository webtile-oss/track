// Package signature derives deterministic failure fingerprints, anchors, and normalized signature
// lines from raw command output. Extraction is pure: identical logical failures produce identical
// FPApp and FPAll values regardless of checkout location, line numbers, timestamps, memory
// addresses, or goroutine IDs.
package signature

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/webtile-oss/track/internal/model"
)

// Failure categories reported in Extracted.Category, from most to least specific.
const (
	// CategoryPanic marks a Go panic trace.
	CategoryPanic = "panic"
	// CategoryDataRace marks a Go race detector report.
	CategoryDataRace = "data_race"
	// CategoryRuntimeException marks a Python traceback or a Node.js stack.
	CategoryRuntimeException = "runtime_exception"
	// CategoryTestFailure marks failing `go test -json` tests.
	CategoryTestFailure = "test_failure"
	// CategoryCompileError marks Go, TypeScript, or rustc compiler diagnostics.
	CategoryCompileError = "compile_error"
	// CategoryToolFinding marks SARIF results.
	CategoryToolFinding = "tool_finding"
	// CategoryUnstructured marks output without a recognized structure.
	CategoryUnstructured = "unstructured"
)

const (
	maxFiles           = 12
	maxSymbols         = 16
	maxNormalizedLines = 32
	maxErrorRunes      = 400
)

// Input describes one failing command run and its optional passing baseline.
type Input struct {
	// RawOutput is the captured output of the failing run: plain text or structured JSON.
	RawOutput string
	// PassOutput is captured output of an earlier passing run of the same command; lines it shares with RawOutput are subtracted.
	PassOutput string
	// RepoRoot is the checkout root. Absolute paths under it are masked as <repo>/; an empty value disables root masking and Go source resolution.
	RepoRoot string
	// RepoAliases lists alternative absolute spellings of RepoRoot (such as a symlink leading to the checkout) that should also mask to <repo>/.
	RepoAliases []string
	// SkipGoRaiseSite disables the fallback Go AST source walk (used on latency-critical hook paths).
	SkipGoRaiseSite bool
	// SourceFiles lists repository-relative Go files for source template resolution; when empty, RepoRoot is walked with bounds.
	SourceFiles []string
	// IrrelevantFrames adds stack-frame skip patterns to the defaults. Each entry matches a function-name prefix or a source-path substring.
	IrrelevantFrames []string
}

// Extracted is the deterministic signature of one failing run.
type Extracted struct {
	// AlgoVersion is model.SignatureAlgoVersion for every extraction.
	AlgoVersion int
	// FPApp hashes the app-level identity: test identities, in-app frames, or structured diagnostics.
	FPApp string
	// FPAll hashes every normalized frame (including skipped runtime frames) and every masked signature line.
	FPAll string
	// DiagCode is the first structured diagnostic code (for example TS6305, E0382, or a SARIF ruleId), or empty.
	DiagCode string
	// ErrorPattern is the masked canonical error line, at most 400 runes.
	ErrorPattern string
	// Category is one of the Category constants.
	Category string
	// Files lists anchored repository-relative file paths, at most 12.
	Files []string
	// Symbols lists anchored function and test names, at most 16.
	Symbols []string
	// RaiseSite is "file:symbol" for the innermost in-app frame, "file" when no symbol is known, or the Go source raise site resolved from the error template.
	RaiseSite string
	// NormalizedLines holds the masked signature lines after pass/fail differencing, at most 32.
	NormalizedLines []string
}

// Extract derives the fingerprints, anchors, and normalized signature lines for one failing run.
func Extract(in Input) Extracted {
	m := newMasker(in.RepoRoot, in.RepoAliases...)
	sk := newSkipper(in.IrrelevantFrames)
	cur := analyze(in.RawOutput, m, sk)

	focus := cur.focus
	if in.PassOutput != "" {
		pass := analyze(in.PassOutput, m, sk)
		focus = cur.all
		if kept := subtractLines(cur.focus, pass.all); len(kept) > 0 {
			focus = kept
		}
	}

	sig := signatureLines(focus)
	app, all := cur.identities(sig)
	fpApp, fpAll := fingerprint("app", cur.category, app), fingerprint("all", cur.category, all)
	if cur.identityless(sig) {
		// The only thing known about this failure is that a command exited non-zero, which every unrelated failure
		// shares. An empty fingerprint is never matched or deduplicated against.
		fpApp, fpAll = "", ""
	}
	files, symbols, raise := cur.anchors()
	pattern := errorPattern(cur, sig)
	if !in.SkipGoRaiseSite && raise == "" && in.RepoRoot != "" && pattern != "" && allowsGoRaiseSite(cur.category, pattern) {
		if file, symbol, _, ok := resolveGoRaiseSite(in.RepoRoot, in.SourceFiles, pattern); ok {
			raise = raiseSite(file, symbol)
			files = appendCapped(files, file, maxFiles)
			symbols = appendCapped(symbols, symbol, maxSymbols)
		}
	}

	return Extracted{
		AlgoVersion:     model.SignatureAlgoVersion,
		FPApp:           fpApp,
		FPAll:           fpAll,
		DiagCode:        cur.diagCode(),
		ErrorPattern:    pattern,
		Category:        cur.category,
		Files:           files,
		Symbols:         symbols,
		RaiseSite:       raise,
		NormalizedLines: sig[:min(len(sig), maxNormalizedLines)],
	}
}

// signatureLines keeps the masked lines that describe the failure. When no line matches the
// signature vocabulary, every focus line is kept so the fingerprint still reflects the output.
// Two kinds of line never lead, because they say nothing about why the command failed: a bare exit
// status trailer such as "exit status 1", and a timestamped log framing line such as "<ts> bash".
// They are kept after the lines that name the error, so the first signature line is always the
// substantive one, and they stand first only when the output holds nothing else.
func signatureLines(focus []string) []string {
	var sig, framing, trailers []string
	for _, line := range focus {
		if strings.Contains(line, "+0x<hex>") || !reSignatureLine.MatchString(line) {
			continue
		}
		if isGenericExitLine(line) {
			trailers = append(trailers, line)
			continue
		}
		sig = append(sig, line)
	}
	if len(sig) == 0 {
		trailers = nil
		for _, line := range focus {
			switch {
			case isGenericExitLine(line):
				trailers = append(trailers, line)
			case isLogFraming(line):
				framing = append(framing, line)
			default:
				sig = append(sig, line)
			}
		}
	}
	if len(sig) == 0 {
		sig, framing = framing, nil
	}
	return dedupe(append(append(sig, framing...), trailers...))
}

// isLogFraming reports whether line starts with a masked timestamp or clock time, as the log lines of CI steps and
// scripts do before they say anything.
func isLogFraming(line string) bool {
	return strings.HasPrefix(line, "<ts>") || strings.HasPrefix(line, "<time>")
}

// isGenericExitLine reports whether line is only a process exit status.
func isGenericExitLine(line string) bool {
	return reGenericExitLine.MatchString(strings.TrimSpace(line))
}

// errorPattern prefers a panic or fatal header, then a structured diagnostic line, then the first signature line.
func errorPattern(a analysis, sig []string) string {
	if a.exception != "" {
		return truncateRunes(a.exception, maxErrorRunes)
	}
	diagLines := make(map[string]bool, len(a.diags))
	for _, d := range a.diags {
		diagLines[d.line] = true
	}
	for _, line := range sig {
		if strings.HasPrefix(line, "panic:") || strings.HasPrefix(line, "fatal error:") || diagLines[line] {
			return truncateRunes(line, maxErrorRunes)
		}
	}
	if len(sig) > 0 {
		return truncateRunes(sig[0], maxErrorRunes)
	}
	return ""
}

// subtractLines returns the focus lines that do not occur in passLines.
func subtractLines(focus, passLines []string) []string {
	shared := make(map[string]struct{}, len(passLines))
	for _, line := range passLines {
		shared[line] = struct{}{}
	}
	var kept []string
	for _, line := range focus {
		if _, ok := shared[line]; !ok {
			kept = append(kept, line)
		}
	}
	return kept
}

// fingerprint hashes a labelled list of identity items. Every field is length-prefixed, so
// distinct item lists never share an encoding.
func fingerprint(label, category string, items []string) string {
	h := sha256.New()
	fields := append([]string{"webtile-signature", strconv.Itoa(model.SignatureAlgoVersion), label, category}, items...)
	for _, field := range fields {
		writeField(h, field)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func writeField(w io.Writer, field string) {
	_, _ = io.WriteString(w, strconv.Itoa(len(field))+":"+field+"\n")
}

func raiseSite(file, symbol string) string {
	if symbol == "" {
		return file
	}
	return file + ":" + symbol
}

// sortedUnique returns the non-empty items in ascending order without duplicates.
func sortedUnique(items []string) []string {
	out := slices.DeleteFunc(slices.Clone(items), func(s string) bool { return s == "" })
	slices.Sort(out)
	return slices.Compact(out)
}

// dedupe keeps the first occurrence of each item, preserving order.
func dedupe(items []string) []string {
	seen := make(map[string]struct{}, len(items))
	out := make([]string, 0, len(items))
	for _, item := range items {
		if _, dup := seen[item]; dup {
			continue
		}
		seen[item] = struct{}{}
		out = append(out, item)
	}
	return out
}

// appendCapped appends item unless it is empty, already present, or the list is full.
func appendCapped(list []string, item string, limit int) []string {
	if item == "" || len(list) >= limit || slices.Contains(list, item) {
		return list
	}
	return append(list, item)
}

// truncateRunes shortens s to at most n runes.
func truncateRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}
