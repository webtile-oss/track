// Package classifier classifies fix diffs and tool-suggested fixes into deterministic categories,
// separates production from test changes, drops noise hunks, and computes a stable patch identity
// without spawning git. This file extracts the replacements that compilers and analyzers suggest.
package classifier

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
)

// ToolFix is one replacement suggested by a compiler or analyzer, captured verbatim.
type ToolFix struct {
	// Tool is "rustc" for rustc suggestions or "go/analysis" for analyzer suggested fixes.
	Tool string
	// Code is the rustc error code (E0382) or the go/analysis analyzer name (nilness).
	Code string
	// Message describes the suggestion, taken from the suggestion or from its diagnostic.
	Message string
	// Applicability is rustc's suggestion_applicability, such as MachineApplicable. Empty for go/analysis.
	Applicability string
	// File is the file the replacement applies to, as reported by the tool.
	File string
	// Replacement is the suggested new text.
	Replacement string
}

// rustcSpan is one source span of a rustc diagnostic, with its optional suggestion.
type rustcSpan struct {
	FileName                string  `json:"file_name"`
	SuggestedReplacement    *string `json:"suggested_replacement"`
	SuggestionApplicability string  `json:"suggestion_applicability"`
}

// rustcDiagnostic is the subset of a rustc diagnostic needed for suggestions. Children carry the help
// messages that hold most suggested replacements.
type rustcDiagnostic struct {
	Message string `json:"message"`
	Level   string `json:"level"`
	Code    *struct {
		Code string `json:"code"`
	} `json:"code"`
	Spans    []rustcSpan       `json:"spans"`
	Children []rustcDiagnostic `json:"children"`
}

// goTextEdit is one edit of a go/analysis suggested fix.
type goTextEdit struct {
	Filename string `json:"filename"`
	New      string `json:"new"`
}

// goSuggestedFix is one go/analysis suggested fix.
type goSuggestedFix struct {
	Message string       `json:"message"`
	Edits   []goTextEdit `json:"edits"`
}

// goAnalysisDiagnostic is one diagnostic in `go vet -json` or go/analysis -json output.
type goAnalysisDiagnostic struct {
	Message        string           `json:"message"`
	SuggestedFixes []goSuggestedFix `json:"suggested_fixes"`
}

// ExtractToolFixes returns the suggested fixes found in rawOutput, in output order. It reads rustc
// JSON diagnostics, both the bare and the cargo-wrapped form, and go/analysis -json envelopes, which
// may span several lines. Every suggestion is returned, whatever its applicability.
func ExtractToolFixes(rawOutput string) []ToolFix {
	var fixes []ToolFix
	forEachJSONValue(rawOutput, func(raw []byte) {
		if diag, ok := decodeRustcDiagnostic(raw); ok {
			code := ""
			if diag.Code != nil {
				code = diag.Code.Code
			}
			fixes = collectRustcFixes(fixes, diag, code, diag.Message)
			return
		}
		var tree map[string]map[string][]goAnalysisDiagnostic
		if json.Unmarshal(raw, &tree) == nil {
			fixes = collectAnalysisFixes(fixes, tree)
		}
	})
	return fixes
}

// collectRustcFixes appends every span suggestion of diag and of its children. A child's own message
// replaces the parent message when the child has one.
func collectRustcFixes(fixes []ToolFix, diag rustcDiagnostic, code, message string) []ToolFix {
	for _, span := range diag.Spans {
		if span.SuggestedReplacement == nil {
			continue
		}
		fixes = append(fixes, ToolFix{
			Tool:          "rustc",
			Code:          code,
			Message:       message,
			Applicability: span.SuggestionApplicability,
			File:          span.FileName,
			Replacement:   *span.SuggestedReplacement,
		})
	}
	for _, child := range diag.Children {
		childMessage := child.Message
		if childMessage == "" {
			childMessage = message
		}
		fixes = collectRustcFixes(fixes, child, code, childMessage)
	}
	return fixes
}

// collectAnalysisFixes appends every go/analysis suggested edit. Packages and analyzers are visited in
// sorted order so the output does not depend on map iteration order.
func collectAnalysisFixes(fixes []ToolFix, tree map[string]map[string][]goAnalysisDiagnostic) []ToolFix {
	for _, pkg := range sortedKeys(tree) {
		analyzers := tree[pkg]
		for _, analyzer := range sortedKeys(analyzers) {
			for _, diag := range analyzers[analyzer] {
				for _, fix := range diag.SuggestedFixes {
					message := fix.Message
					if message == "" {
						message = diag.Message
					}
					for _, edit := range fix.Edits {
						fixes = append(fixes, ToolFix{
							Tool:        "go/analysis",
							Code:        analyzer,
							Message:     message,
							File:        edit.Filename,
							Replacement: edit.New,
						})
					}
				}
			}
		}
	}
	return fixes
}

// decodeRustcDiagnostic decodes one JSON value as a rustc diagnostic. The cargo envelope carries the
// diagnostic under "message" as an object; rustc's own format carries the message as a string.
// ok is false unless the value has a level.
func decodeRustcDiagnostic(raw []byte) (rustcDiagnostic, bool) {
	var envelope struct {
		Message json.RawMessage `json:"message"`
	}
	if json.Unmarshal(raw, &envelope) != nil {
		return rustcDiagnostic{}, false
	}
	var diag rustcDiagnostic
	if len(envelope.Message) > 0 && envelope.Message[0] == '{' {
		if json.Unmarshal(envelope.Message, &diag) != nil || diag.Level == "" {
			return rustcDiagnostic{}, false
		}
		return diag, true
	}
	if json.Unmarshal(raw, &diag) != nil || diag.Level == "" {
		return rustcDiagnostic{}, false
	}
	return diag, true
}

// forEachJSONValue calls visit with every JSON object that starts at the beginning of a line. An
// object may span several lines, as indented `go vet -json` output does. Text that is not JSON is
// skipped one line at a time.
func forEachJSONValue(text string, visit func(raw []byte)) {
	for lineStart := 0; lineStart < len(text); {
		next := len(text)
		if idx := strings.IndexByte(text[lineStart:], '\n'); idx >= 0 {
			next = lineStart + idx + 1
		}
		if text[lineStart] == '{' {
			dec := json.NewDecoder(strings.NewReader(text[lineStart:]))
			var raw json.RawMessage
			if err := dec.Decode(&raw); err == nil {
				visit(raw)
				next = lineStart + int(dec.InputOffset())
			}
		}
		lineStart = next
	}
}

// sortedKeys returns the keys of m in ascending order.
func sortedKeys[V any](m map[string]V) []string {
	keys := slices.Collect(maps.Keys(m))
	slices.Sort(keys)
	return keys
}
