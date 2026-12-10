// Package signature derives deterministic failure fingerprints, anchors, and normalized signature
// lines from raw command output. This file parses structured diagnostics: go test -json, rustc
// --message-format=json, SARIF, and Go and TypeScript compiler lines.
package signature

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// goTestActions lists the Action values that identify a go test -json event.
var goTestActions = []string{"start", "run", "pause", "cont", "pass", "bench", "fail", "output", "skip", "attr"}

// goTestEvent is one line of `go test -json` output.
type goTestEvent struct {
	Action  string `json:"Action"`
	Package string `json:"Package"`
	Test    string `json:"Test"`
	Output  string `json:"Output"`
}

// goTestRun is the plain-text view of a `go test -json` stream.
type goTestRun struct {
	// focus holds the output of failing tests, or of the package when no test failed (build failures).
	focus []string
	// all holds the output of every event, for use as a pass baseline.
	all []string
	// tests holds failing test identities in the form "package|TestName".
	tests []string
}

// parseGoTestJSON decodes a `go test -json` stream. ok is false when text contains no recognized event.
func parseGoTestJSON(text string) (goTestRun, bool) {
	type testKey struct{ pkg, name string }
	var order []testKey
	output := make(map[testKey][]string)
	failed := make(map[testKey]bool)
	events := 0
	for line := range strings.SplitSeq(text, "\n") {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "{") {
			continue
		}
		var ev goTestEvent
		if json.Unmarshal([]byte(trimmed), &ev) != nil || !slices.Contains(goTestActions, ev.Action) {
			continue
		}
		events++
		key := testKey{pkg: ev.Package, name: ev.Test}
		if _, seen := output[key]; !seen {
			output[key] = nil
			order = append(order, key)
		}
		if ev.Action == "output" {
			output[key] = append(output[key], strings.Split(strings.TrimSuffix(ev.Output, "\n"), "\n")...)
		}
		if ev.Action == "fail" {
			failed[key] = true
		}
	}
	if events == 0 {
		return goTestRun{}, false
	}

	var run goTestRun
	for _, key := range order {
		run.all = append(run.all, output[key]...)
		if key.name != "" && failed[key] {
			run.focus = append(run.focus, output[key]...)
			run.tests = append(run.tests, key.pkg+"|"+key.name)
		}
	}
	if len(run.tests) == 0 {
		for _, key := range order {
			if key.name == "" {
				run.focus = append(run.focus, output[key]...)
			}
		}
	}
	return run, true
}

// rustcSpan is one source span of a rustc diagnostic.
type rustcSpan struct {
	FileName  string `json:"file_name"`
	IsPrimary bool   `json:"is_primary"`
}

// rustcDiagnostic is the subset of a rustc diagnostic that signatures use.
type rustcDiagnostic struct {
	Message string `json:"message"`
	Level   string `json:"level"`
	Code    *struct {
		Code string `json:"code"`
	} `json:"code"`
	Spans    []rustcSpan `json:"spans"`
	Rendered string      `json:"rendered"`
}

// rustcRun holds the error diagnostics of a rustc JSON stream.
type rustcRun struct {
	// rendered is the human-readable text of every error diagnostic.
	rendered string
	diags    []diagnostic
}

// decodeRustcDiagnostic decodes one JSON line from either rustc's own message format or the cargo
// envelope, where the diagnostic sits under "message".
func decodeRustcDiagnostic(line []byte) (rustcDiagnostic, bool) {
	var envelope struct {
		Message json.RawMessage `json:"message"`
	}
	if json.Unmarshal(line, &envelope) != nil {
		return rustcDiagnostic{}, false
	}
	var diag rustcDiagnostic
	if len(envelope.Message) > 0 && envelope.Message[0] == '{' {
		if json.Unmarshal(envelope.Message, &diag) != nil || diag.Level == "" {
			return rustcDiagnostic{}, false
		}
		return diag, true
	}
	if json.Unmarshal(line, &diag) != nil || diag.Level == "" {
		return rustcDiagnostic{}, false
	}
	return diag, true
}

// parseRustcJSON extracts error-level diagnostics from a rustc JSON stream. found reports whether any
// diagnostic line was recognized, including warnings that are not kept.
func parseRustcJSON(text string, m masker) (run rustcRun, found bool) {
	var rendered []string
	for line := range strings.SplitSeq(text, "\n") {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "{") {
			continue
		}
		diag, ok := decodeRustcDiagnostic([]byte(trimmed))
		if !ok {
			continue
		}
		found = true
		if !strings.HasPrefix(diag.Level, "error") {
			continue
		}
		code := ""
		if diag.Code != nil {
			code = diag.Code.Code
		}
		body := diag.Rendered
		if body == "" {
			body = diag.Level + ": " + diag.Message
		}
		rendered = append(rendered, body)
		run.diags = append(run.diags, newDiagnostic(code, primarySpanFile(diag.Spans), diag.Message, firstLine(body), false, m))
	}
	run.rendered = strings.Join(rendered, "\n")
	return run, found
}

// primarySpanFile returns the file of the primary span, or of the first span when none is primary.
func primarySpanFile(spans []rustcSpan) string {
	for _, span := range spans {
		if span.IsPrimary {
			return span.FileName
		}
	}
	if len(spans) > 0 {
		return spans[0].FileName
	}
	return ""
}

// sarifLog is the subset of a SARIF 2.x document that signatures use.
type sarifLog struct {
	Runs []struct {
		Results []sarifResult `json:"results"`
	} `json:"runs"`
}

// sarifResult is one SARIF result. partialFingerprints are tool-provided identities that survive line shifts.
type sarifResult struct {
	RuleID  string `json:"ruleId"`
	Message struct {
		Text string `json:"text"`
	} `json:"message"`
	Locations []struct {
		PhysicalLocation struct {
			ArtifactLocation struct {
				URI string `json:"uri"`
			} `json:"artifactLocation"`
			Region struct {
				StartLine int `json:"startLine"`
			} `json:"region"`
		} `json:"physicalLocation"`
	} `json:"locations"`
	PartialFingerprints map[string]string `json:"partialFingerprints"`
}

// sarifRun holds the results of a SARIF document as diagnostics and one synthesized line per result.
type sarifRun struct {
	rendered string
	diags    []diagnostic
}

// parseSARIF decodes a SARIF document. ok is false unless text is one JSON object with at least one run.
func parseSARIF(text string, m masker) (run sarifRun, ok bool) {
	trimmed := strings.TrimSpace(text)
	if !strings.HasPrefix(trimmed, "{") {
		return sarifRun{}, false
	}
	var log sarifLog
	if json.Unmarshal([]byte(trimmed), &log) != nil || len(log.Runs) == 0 {
		return sarifRun{}, false
	}
	var lines []string
	for _, r := range log.Runs {
		for _, res := range r.Results {
			uri, startLine := "", 0
			if len(res.Locations) > 0 {
				uri = res.Locations[0].PhysicalLocation.ArtifactLocation.URI
				startLine = res.Locations[0].PhysicalLocation.Region.StartLine
			}
			uri = strings.TrimPrefix(uri, "file://")
			synth := fmt.Sprintf("%s: %s (%s:%d)", res.RuleID, res.Message.Text, uri, startLine)
			lines = append(lines, synth)
			d := newDiagnostic(res.RuleID, uri, res.Message.Text, synth, true, m)
			d.ident = fingerprintValues(res.PartialFingerprints)
			run.diags = append(run.diags, d)
		}
	}
	run.rendered = strings.Join(lines, "\n")
	return run, true
}

// fingerprintValues joins a partialFingerprints map as sorted key=value pairs.
func fingerprintValues(values map[string]string) string {
	keys := make([]string, 0, len(values))
	for k := range values {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, k+"="+values[k])
	}
	return strings.Join(parts, ",")
}

var (
	// reGoDiag matches "file.go:line[:col]: message", with optional leading whitespace as printed by go test assertions.
	reGoDiag = regexp.MustCompile(`^\s*((?:\./)?[^\s:()]+\.go):\d+(?::\d+)?: (.+?)\s*$`)
	// reTSParen matches tsc's default "file.ts(line,col): error TS1234: message" form.
	reTSParen = regexp.MustCompile(`^\s*([^\s()]+\.[cm]?[jt]sx?)\(\d+,\d+\): error (TS\d+): (.+?)\s*$`)
	// reTSPretty matches tsc's pretty-off "file.ts:line:col - error TS1234: message" form.
	reTSPretty = regexp.MustCompile(`^\s*([^\s:()]+\.[cm]?[jt]sx?):\d+:\d+ - error (TS\d+): (.+?)\s*$`)
)

// matchCompilerLine recognizes one Go or TypeScript compiler diagnostic line. Go diagnostics carry no code.
func matchCompilerLine(raw string, m masker) (diagnostic, bool) {
	if match := reGoDiag.FindStringSubmatch(raw); match != nil {
		return newDiagnostic("", match[1], match[2], raw, false, m), true
	}
	for _, re := range []*regexp.Regexp{reTSParen, reTSPretty} {
		if match := re.FindStringSubmatch(raw); match != nil {
			return newDiagnostic(match[2], match[1], match[3], raw, false, m), true
		}
	}
	return diagnostic{}, false
}

// newDiagnostic builds a diagnostic with masked file, message, and display line.
func newDiagnostic(code, rawFile, message, rawLine string, tool bool, m masker) diagnostic {
	_, file := m.file(rawFile)
	return diagnostic{
		code:    code,
		file:    file,
		message: m.line(message),
		line:    strings.TrimSpace(m.line(rawLine)),
		tool:    tool,
	}
}

// firstLine returns the text before the first newline.
func firstLine(s string) string {
	line, _, _ := strings.Cut(s, "\n")
	return line
}
