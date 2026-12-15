// Package signature derives deterministic failure fingerprints, anchors, and normalized signature
// lines from raw command output. This file parses one output into diagnostics, frames, and test
// identities, then selects the failure category and fingerprint items.
package signature

import (
	"strings"
)

// diagnostic is one structured compiler, linter, or tool finding.
type diagnostic struct {
	// code is the diagnostic code such as TS6305, E0382, or a SARIF ruleId; empty when none exists.
	code string
	// file is the repository-relative file, or empty.
	file string
	// message is the masked diagnostic message.
	message string
	// ident is a tool-provided identity (SARIF partialFingerprints). When set it replaces message in the identity key.
	ident string
	// line is the masked, trimmed display line used as an error pattern candidate.
	line string
	// tool is true for SARIF findings and false for compiler output.
	tool bool
}

// key returns the identity item this diagnostic contributes to fingerprints.
func (d diagnostic) key() string {
	identity := d.message
	if d.ident != "" {
		identity = d.ident
	}
	return "diag\x1f" + d.code + "\x1f" + d.file + "\x1f" + identity
}

// analysis is the parsed view of one command output before fingerprinting.
type analysis struct {
	// focus holds the masked failure-focused lines, before pass/fail differencing.
	focus []string
	// all holds every masked output line. A passing run contributes its all lines as the baseline to subtract.
	all []string
	// diags holds structured and compiler diagnostics in output order.
	diags []diagnostic
	// frames holds normalized stack frames from the crashing goroutine, or from every racing goroutine.
	frames []frame
	// tests holds failing go test identities in the form "package|TestName".
	tests []string
	// stack names the stack kind: "panic", "race", "python", "node", or empty.
	stack string
	// exception is the masked Python exception line that ends a traceback, or empty.
	exception string
	// category is the failure category selected by categorize.
	category string
}

// analyze parses one raw output. Structured JSON formats are unwrapped first; plain text is then
// scanned for compiler diagnostics and stack traces.
func analyze(raw string, m masker, sk skipper) analysis {
	// Invalid UTF-8 is replaced once at the input boundary, so every derived line, path, and error pattern is valid text.
	body := strings.ToValidUTF8(strings.ReplaceAll(raw, "\r\n", "\n"), "\uFFFD")
	focusText, allText := body, body
	var a analysis
	if run, ok := parseGoTestJSON(body); ok {
		focusText = strings.Join(run.focus, "\n")
		allText = strings.Join(run.all, "\n")
		a.tests = run.tests
	} else if run, ok := parseRustcJSON(body, m); ok {
		focusText, allText = run.rendered, run.rendered
		a.diags = append(a.diags, run.diags...)
	} else if run, ok := parseSARIF(body, m); ok {
		focusText, allText = run.rendered, run.rendered
		a.diags = append(a.diags, run.diags...)
	}
	a.focus = maskLines(focusText, m)
	a.all = maskLines(allText, m)
	a.parsePlain(focusText, m, sk)
	a.category = a.categorize()
	return a
}

// parsePlain adds compiler diagnostics from text and at most one stack trace: Go panic or race,
// then Python traceback, then Node.js stack.
func (a *analysis) parsePlain(text string, m masker, sk skipper) {
	lines := strings.Split(text, "\n")
	for _, raw := range lines {
		if d, ok := matchCompilerLine(raw, m); ok {
			a.diags = append(a.diags, d)
		}
	}
	if kind, frames, ok := parseGoStack(text, m, sk); ok {
		a.stack, a.frames = kind, frames
		return
	}
	if frames, exception, ok := parsePythonStack(lines, m, sk); ok {
		a.stack, a.frames, a.exception = "python", frames, exception
		return
	}
	if frames, ok := parseNodeStack(lines, m, sk); ok {
		a.stack, a.frames = "node", frames
	}
}

// maskLines masks every line of text, trims it, and drops blank lines.
func maskLines(text string, m masker) []string {
	var out []string
	for raw := range strings.SplitSeq(text, "\n") {
		if line := strings.TrimSpace(m.line(raw)); line != "" {
			out = append(out, line)
		}
	}
	return out
}

// categorize selects the failure category by precedence: race, panic, runtime stack, test failure,
// compiler diagnostic, tool finding, then unstructured.
func (a analysis) categorize() string {
	switch {
	case a.stack == "race":
		return CategoryDataRace
	case a.stack == "panic":
		return CategoryPanic
	case a.stack == "python" || a.stack == "node":
		return CategoryRuntimeException
	case len(a.tests) > 0:
		return CategoryTestFailure
	case anyDiagnostic(a.diags, false):
		return CategoryCompileError
	case anyDiagnostic(a.diags, true):
		return CategoryToolFinding
	default:
		return CategoryUnstructured
	}
}

func anyDiagnostic(diags []diagnostic, tool bool) bool {
	for _, d := range diags {
		if d.tool == tool {
			return true
		}
	}
	return false
}

// identities returns the app-level and all-level fingerprint items. The app level holds test
// identities, in-app frames, and, when no test failed, diagnostics. The all level adds skipped
// frames, every diagnostic, and every signature line. Unordered sets are sorted; frame order is
// preserved because it is meaningful. When no app-level item exists, the first signature line stands in.
func (a analysis) identities(sig []string) (app, all []string) {
	tests := sortedUnique(a.tests)
	testItems := make([]string, 0, len(tests))
	for _, t := range tests {
		testItems = append(testItems, "test\x1f"+t)
	}

	diagItems := make([]string, 0, len(a.diags))
	for _, d := range a.diags {
		diagItems = append(diagItems, d.key())
	}
	diagItems = sortedUnique(diagItems)

	var appFrames, allFrames []string
	for _, f := range a.frames {
		allFrames = append(allFrames, f.key())
		if f.inApp {
			appFrames = append(appFrames, f.key())
		}
	}

	app = append(app, testItems...)
	app = append(app, appFrames...)
	if len(tests) == 0 {
		app = append(app, diagItems...)
	}
	if len(app) == 0 && len(sig) > 0 {
		app = []string{sig[0]}
	}

	all = append(all, allFrames...)
	all = append(all, testItems...)
	all = append(all, diagItems...)
	all = append(all, sortedUnique(sig)...)
	return app, all
}

// identityless reports whether the failure has nothing that tells it apart from any other failing command: no test,
// frame, or diagnostic, and no signature line beyond bare exit status trailers and timestamped log framing.
func (a analysis) identityless(sig []string) bool {
	if len(a.tests) > 0 || len(a.frames) > 0 || len(a.diags) > 0 || len(sig) == 0 {
		return false
	}
	for _, line := range sig {
		if !isGenericExitLine(line) && !isLogFraming(line) {
			return false
		}
	}
	return true
}

// anchors returns the anchored files, symbols, and first raise site. Raise sites prefer the innermost
// in-app frame, then the first diagnostic file.
func (a analysis) anchors() (files, symbols []string, raise string) {
	for _, f := range a.frames {
		if !f.inApp {
			continue
		}
		if raise == "" && f.file != "" {
			raise = raiseSite(f.file, f.symbol)
		}
		files = appendCapped(files, f.file, maxFiles)
		symbols = appendCapped(symbols, f.symbol, maxSymbols)
	}
	for _, d := range a.diags {
		if raise == "" && d.file != "" {
			raise = d.file
		}
		files = appendCapped(files, d.file, maxFiles)
	}
	for _, t := range a.tests {
		_, name, _ := strings.Cut(t, "|")
		symbols = appendCapped(symbols, name, maxSymbols)
	}
	return files, symbols, raise
}

// diagCode returns the first non-empty diagnostic code.
func (a analysis) diagCode() string {
	for _, d := range a.diags {
		if d.code != "" {
			return d.code
		}
	}
	return ""
}
