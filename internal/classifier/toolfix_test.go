package classifier

import (
	"slices"
	"testing"
)

func TestExtractToolFixesRustcSuggestions(t *testing.T) {
	t.Parallel()
	bare := `{"$message_type":"diagnostic","message":"unused import: ` + "`strings`" + `","code":{"code":"unused_imports","explanation":null},"level":"warning","spans":[{"file_name":"src/lib.rs","is_primary":true,"suggested_replacement":null,"suggestion_applicability":null}],"children":[{"message":"remove the unused import","level":"help","spans":[{"file_name":"src/lib.rs","is_primary":true,"suggested_replacement":"","suggestion_applicability":"MachineApplicable"}],"children":[]}],"rendered":"warning: unused import"}`
	wrapped := `{"reason":"compiler-message","package_id":"app 0.1.0","message":{"message":"mismatched types","code":{"code":"E0308","explanation":null},"level":"error","spans":[],"children":[{"message":"consider converting","level":"help","spans":[{"file_name":"src/main.rs","is_primary":true,"suggested_replacement":"u64::from(x)","suggestion_applicability":"MaybeIncorrect"}],"children":[]}],"rendered":"error"}}`

	got := ExtractToolFixes(bare + "\n" + wrapped + "\n")
	want := []ToolFix{
		{
			Tool:          "rustc",
			Code:          "unused_imports",
			Message:       "remove the unused import",
			Applicability: "MachineApplicable",
			File:          "src/lib.rs",
			Replacement:   "",
		},
		{
			Tool:          "rustc",
			Code:          "E0308",
			Message:       "consider converting",
			Applicability: "MaybeIncorrect",
			File:          "src/main.rs",
			Replacement:   "u64::from(x)",
		},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("ExtractToolFixes =\n%+v\nwant\n%+v", got, want)
	}
}

func TestExtractToolFixesGoAnalysisEnvelope(t *testing.T) {
	t.Parallel()
	raw := "# example.com/app\n" +
		"{\n" +
		"\t\"example.com/app\": {\n" +
		"\t\t\"nilness\": [\n" +
		"\t\t\t{\n" +
		"\t\t\t\t\"posn\": \"x.go:3:2\",\n" +
		"\t\t\t\t\"message\": \"nil dereference\",\n" +
		"\t\t\t\t\"suggested_fixes\": [\n" +
		"\t\t\t\t\t{\n" +
		"\t\t\t\t\t\t\"message\": \"add nil check\",\n" +
		"\t\t\t\t\t\t\"edits\": [\n" +
		"\t\t\t\t\t\t\t{\"filename\": \"/abs/x.go\", \"start\": 10, \"end\": 12, \"new\": \"if p == nil { return }\"}\n" +
		"\t\t\t\t\t\t]\n" +
		"\t\t\t\t\t}\n" +
		"\t\t\t\t]\n" +
		"\t\t\t}\n" +
		"\t\t]\n" +
		"\t}\n" +
		"}\n"

	got := ExtractToolFixes(raw)
	want := []ToolFix{{
		Tool:        "go/analysis",
		Code:        "nilness",
		Message:     "add nil check",
		File:        "/abs/x.go",
		Replacement: "if p == nil { return }",
	}}
	if !slices.Equal(got, want) {
		t.Fatalf("ExtractToolFixes =\n%+v\nwant\n%+v", got, want)
	}
}

func TestExtractToolFixesIgnoresPlainOutput(t *testing.T) {
	t.Parallel()
	if got := ExtractToolFixes("ok  \tpkg\t0.01s\n{not json\n"); len(got) != 0 {
		t.Fatalf("plain output must yield no fixes, got %+v", got)
	}
}

func TestExtractToolFixesFallsBackToDiagnosticMessage(t *testing.T) {
	t.Parallel()
	raw := `{"message":"bad","code":{"code":"E0001"},"level":"error","spans":[{"file_name":"a.rs","is_primary":true,"suggested_replacement":"fixed","suggestion_applicability":"HasPlaceholders"}],"children":[],"rendered":"error"}`
	got := ExtractToolFixes(raw)
	if len(got) != 1 || got[0].Message != "bad" || got[0].Applicability != "HasPlaceholders" {
		t.Fatalf("a span suggestion without its own child message must use the diagnostic message: %+v", got)
	}
}
