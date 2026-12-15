package signature

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/webtile-oss/track/internal/model"
)

func mustJSONLine(t *testing.T, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal fixture: %v", err)
	}
	return string(data)
}

func goTestStream(t *testing.T, events ...map[string]any) string {
	t.Helper()
	var b strings.Builder
	for _, ev := range events {
		b.WriteString(mustJSONLine(t, ev))
		b.WriteByte('\n')
	}
	return b.String()
}

func TestExtractGoTestFailure(t *testing.T) {
	t.Parallel()
	const pkg = "example.com/app/internal/app"
	raw := goTestStream(t,
		map[string]any{"Action": "run", "Package": pkg, "Test": "TestParse"},
		map[string]any{"Action": "output", "Package": pkg, "Test": "TestParse", "Output": "=== RUN   TestParse\n"},
		map[string]any{"Action": "output", "Package": pkg, "Test": "TestParse", "Output": "    parse_test.go:12: expected 3, got 4\n"},
		map[string]any{"Action": "output", "Package": pkg, "Test": "TestParse", "Output": "--- FAIL: TestParse (0.00s)\n"},
		map[string]any{"Action": "fail", "Package": pkg, "Test": "TestParse", "Elapsed": 0},
		map[string]any{"Action": "output", "Package": pkg, "Output": "FAIL\texample.com/app/internal/app\t0.012s\n"},
		map[string]any{"Action": "fail", "Package": pkg, "Elapsed": 0.012},
	)
	got := Extract(Input{RawOutput: raw, RepoRoot: testRepo})

	if got.Category != CategoryTestFailure {
		t.Fatalf("Category = %q, want %q", got.Category, CategoryTestFailure)
	}
	if !slices.Equal(got.Symbols, []string{"TestParse"}) {
		t.Fatalf("Symbols = %v, want [TestParse]", got.Symbols)
	}
	if got.ErrorPattern != "parse_test.go:<n>: expected 3, got 4" {
		t.Fatalf("ErrorPattern = %q", got.ErrorPattern)
	}
	if !slices.Contains(got.Files, "parse_test.go") {
		t.Fatalf("Files = %v, want parse_test.go", got.Files)
	}
	if got.DiagCode != "" {
		t.Fatalf("DiagCode = %q, want empty for go test", got.DiagCode)
	}
}

func TestExtractGoTestBuildFailureUsesPackageOutput(t *testing.T) {
	t.Parallel()
	const pkg = "example.com/app/internal/app"
	raw := goTestStream(t,
		map[string]any{"Action": "output", "Package": pkg, "Output": "# example.com/app/internal/app\n"},
		map[string]any{"Action": "output", "Package": pkg, "Output": "internal/app/parse.go:7:2: undefined: strconv\n"},
		map[string]any{"Action": "fail", "Package": pkg, "Elapsed": 0.1},
	)
	got := Extract(Input{RawOutput: raw, RepoRoot: testRepo})

	if got.Category != CategoryCompileError {
		t.Fatalf("Category = %q, want %q", got.Category, CategoryCompileError)
	}
	if got.ErrorPattern != "internal/app/parse.go:<n>: undefined: strconv" {
		t.Fatalf("ErrorPattern = %q", got.ErrorPattern)
	}
	if !slices.Equal(got.Files, []string{"internal/app/parse.go"}) {
		t.Fatalf("Files = %v", got.Files)
	}
}

func TestExtractRustcJSONErrorsOnly(t *testing.T) {
	t.Parallel()
	errorDiag := map[string]any{
		"$message_type": "diagnostic",
		"message":       "borrow of moved value: `v`",
		"code":          map[string]any{"code": "E0382", "explanation": nil},
		"level":         "error",
		"spans": []any{map[string]any{
			"file_name": "src/main.rs", "line_start": 4, "is_primary": true,
			"suggested_replacement": nil, "suggestion_applicability": nil,
		}},
		"children": []any{},
		"rendered": "error[E0382]: borrow of moved value: `v`\n --> src/main.rs:4:20\n",
	}
	warningDiag := map[string]any{
		"$message_type": "diagnostic",
		"message":       "unused variable: `x`",
		"code":          map[string]any{"code": "unused_variables", "explanation": nil},
		"level":         "warning",
		"spans": []any{map[string]any{
			"file_name": "src/lib.rs", "line_start": 9, "is_primary": true,
		}},
		"children": []any{},
		"rendered": "warning: unused variable: `x`\n --> src/lib.rs:9:9\n",
	}
	cargoWrapped := map[string]any{
		"reason":     "compiler-message",
		"package_id": "app 0.1.0",
		"message": map[string]any{
			"message": "mismatched types",
			"code":    map[string]any{"code": "E0308", "explanation": nil},
			"level":   "error",
			"spans": []any{map[string]any{
				"file_name": "src/lib.rs", "line_start": 9, "is_primary": true,
			}},
			"children": []any{},
			"rendered": "error[E0308]: mismatched types\n --> src/lib.rs:9:9\n",
		},
	}

	raw := mustJSONLine(t, errorDiag) + "\n" + mustJSONLine(t, warningDiag) + "\n"
	got := Extract(Input{RawOutput: raw, RepoRoot: testRepo})
	if got.DiagCode != "E0382" {
		t.Fatalf("DiagCode = %q, want E0382 (warnings must not count)", got.DiagCode)
	}
	if got.Category != CategoryCompileError {
		t.Fatalf("Category = %q, want %q", got.Category, CategoryCompileError)
	}
	if !slices.Equal(got.Files, []string{"src/main.rs"}) {
		t.Fatalf("Files = %v, want [src/main.rs]", got.Files)
	}
	if got.ErrorPattern != "error[E0382]: borrow of moved value: `v`" {
		t.Fatalf("ErrorPattern = %q", got.ErrorPattern)
	}

	wrapped := Extract(Input{RawOutput: mustJSONLine(t, cargoWrapped) + "\n", RepoRoot: testRepo})
	if wrapped.DiagCode != "E0308" {
		t.Fatalf("cargo-wrapped DiagCode = %q, want E0308", wrapped.DiagCode)
	}
}

func TestExtractSARIFResult(t *testing.T) {
	t.Parallel()
	raw := `{"version":"2.1.0","runs":[{"tool":{"driver":{"name":"staticcheck"}},"results":[` +
		`{"ruleId":"SA1019","message":{"text":"strings.Title has been deprecated"},` +
		`"locations":[{"physicalLocation":{"artifactLocation":{"uri":"internal/text/title.go"},"region":{"startLine":12}}}],` +
		`"partialFingerprints":{"primaryLocationLineHash":"9f2c:1"}}]}]}`
	got := Extract(Input{RawOutput: raw, RepoRoot: testRepo})

	if got.Category != CategoryToolFinding {
		t.Fatalf("Category = %q, want %q", got.Category, CategoryToolFinding)
	}
	if got.DiagCode != "SA1019" {
		t.Fatalf("DiagCode = %q, want SA1019", got.DiagCode)
	}
	if !slices.Equal(got.Files, []string{"internal/text/title.go"}) {
		t.Fatalf("Files = %v", got.Files)
	}
}

func TestExtractTypeScriptDiagnostic(t *testing.T) {
	t.Parallel()
	raw := "src/app.ts(12,5): error TS2322: Type 'string' is not assignable to type 'number'.\n"
	got := Extract(Input{RawOutput: raw, RepoRoot: testRepo})

	if got.DiagCode != "TS2322" {
		t.Fatalf("DiagCode = %q, want TS2322", got.DiagCode)
	}
	if got.Category != CategoryCompileError {
		t.Fatalf("Category = %q", got.Category)
	}
	if !slices.Equal(got.Files, []string{"src/app.ts"}) {
		t.Fatalf("Files = %v", got.Files)
	}
}

func TestPassOutputDifferencingRemovesSharedLines(t *testing.T) {
	t.Parallel()
	fail := "warning: deprecated config key \"legacy\"\nerror: cannot find module foo\n"
	baseline := "warning: deprecated config key \"legacy\"\nok\n"

	withPass := Extract(Input{RawOutput: fail, PassOutput: baseline})
	withoutShared := Extract(Input{RawOutput: "error: cannot find module foo\n"})

	if !slices.Equal(withPass.NormalizedLines, []string{"error: cannot find module foo"}) {
		t.Fatalf("NormalizedLines = %q, want only the failure-specific line", withPass.NormalizedLines)
	}
	if withPass.FPAll != withoutShared.FPAll || withPass.FPApp != withoutShared.FPApp {
		t.Fatalf("pass-differenced fingerprints must equal the fingerprints of output lacking the shared line")
	}
	unsubtracted := Extract(Input{RawOutput: fail})
	if unsubtracted.FPAll == withPass.FPAll {
		t.Fatalf("differencing must change FPAll when a shared line exists")
	}
}

func TestPassOutputFallsBackToFullMaskedOutputWhenEverythingIsShared(t *testing.T) {
	t.Parallel()
	raw := "error: cannot find module foo\nexit status 1\n"
	plain := Extract(Input{RawOutput: raw})
	shared := Extract(Input{RawOutput: raw, PassOutput: raw})

	if shared.FPAll != plain.FPAll || shared.FPApp != plain.FPApp {
		t.Fatalf("identical pass output must fall back to the full masked output, not an empty signature")
	}
	if len(shared.NormalizedLines) == 0 {
		t.Fatalf("NormalizedLines must not be empty after fallback")
	}
}

func TestExtractUnstructuredOutputFallsBackToFirstLine(t *testing.T) {
	t.Parallel()
	got := Extract(Input{RawOutput: "make: *** [build] Error 2\n"})
	if got.Category != CategoryUnstructured {
		t.Fatalf("Category = %q, want %q", got.Category, CategoryUnstructured)
	}
	if got.ErrorPattern != "make: *** [build] Error 2" {
		t.Fatalf("ErrorPattern = %q", got.ErrorPattern)
	}
	if got.AlgoVersion != model.SignatureAlgoVersion {
		t.Fatalf("AlgoVersion = %d, want %d", got.AlgoVersion, model.SignatureAlgoVersion)
	}
}

func TestExtractEmptyInputIsDeterministic(t *testing.T) {
	t.Parallel()
	a := Extract(Input{})
	b := Extract(Input{})
	if a.FPApp == "" || a.FPAll == "" || a.FPApp != b.FPApp || a.FPAll != b.FPAll {
		t.Fatalf("empty input must still yield stable non-empty fingerprints: %+v", a)
	}
}

func TestNonCollisionAcrossDistinctFailures(t *testing.T) {
	t.Parallel()
	parse := Extract(Input{RawOutput: goPanicOutput(testRepo, 42, 1, "c000012345"), RepoRoot: testRepo})
	otherFrame := strings.Replace(goPanicOutput(testRepo, 42, 1, "c000012345"), "app.parse(", "app.render(", 1)
	render := Extract(Input{RawOutput: otherFrame, RepoRoot: testRepo})
	if parse.FPApp == render.FPApp {
		t.Fatalf("distinct in-app frames must produce distinct FPApp")
	}
	if parse.FPAll == render.FPAll {
		t.Fatalf("distinct in-app frames must produce distinct FPAll")
	}

	sameFramesOtherMessage := strings.Replace(goPanicOutput(testRepo, 42, 1, "c000012345"), "index out of range [5] with length 3", "nil map write", 1)
	msg := Extract(Input{RawOutput: sameFramesOtherMessage, RepoRoot: testRepo})
	if parse.FPApp != msg.FPApp {
		t.Fatalf("same frames with a different message must keep FPApp, which is app-level identity")
	}
	if parse.FPAll == msg.FPAll {
		t.Fatalf("same frames with a different message must change FPAll")
	}

	ts2322 := Extract(Input{RawOutput: "src/app.ts(12,5): error TS2322: bad type\n", RepoRoot: testRepo})
	ts2345 := Extract(Input{RawOutput: "src/app.ts(12,5): error TS2345: bad argument\n", RepoRoot: testRepo})
	if ts2322.FPApp == ts2345.FPApp || ts2322.FPAll == ts2345.FPAll {
		t.Fatalf("distinct TypeScript codes must produce distinct fingerprints")
	}
}

func TestGenericExitStatusTrailerDoesNotReplaceTheErrorLine(t *testing.T) {
	t.Parallel()
	shell := Extract(Input{RawOutput: "ops/vault/run.sh: line 14: VAULT_ENDPOINT: unbound variable\nexit status 1\n"})
	yaml := Extract(Input{RawOutput: "yaml: line 38: mapping values are not allowed in this context\nexit status 1\n"})
	tls := Extract(Input{RawOutput: "curl: (60) SSL certificate problem: self-signed certificate in certificate chain\nexit status 60\n"})

	if !strings.Contains(shell.ErrorPattern, "unbound variable") {
		t.Fatalf("shell ErrorPattern = %q, want the unbound variable line", shell.ErrorPattern)
	}
	if !strings.Contains(yaml.ErrorPattern, "mapping values are not allowed") {
		t.Fatalf("yaml ErrorPattern = %q, want the mapping values line", yaml.ErrorPattern)
	}
	if !strings.Contains(tls.ErrorPattern, "SSL certificate problem") {
		t.Fatalf("tls ErrorPattern = %q, want the certificate line", tls.ErrorPattern)
	}
	if shell.FPApp == yaml.FPApp || shell.FPApp == tls.FPApp || yaml.FPApp == tls.FPApp {
		t.Fatalf("distinct shell failures that share an exit status trailer must not share FPApp: %q %q %q", shell.FPApp, yaml.FPApp, tls.FPApp)
	}
	if shell.FPAll == yaml.FPAll || shell.FPAll == tls.FPAll {
		t.Fatalf("distinct shell failures that share an exit status trailer must not share FPAll")
	}
}

func TestGenericExitStatusTrailerFollowsTheSubstantiveLines(t *testing.T) {
	t.Parallel()
	got := Extract(Input{RawOutput: "exit status 3\nerror: cannot read config\n"})
	if got.ErrorPattern != "error: cannot read config" {
		t.Fatalf("ErrorPattern = %q, want the error line even when the trailer comes first", got.ErrorPattern)
	}
	if len(got.NormalizedLines) != 2 || got.NormalizedLines[0] != "error: cannot read config" {
		t.Fatalf("NormalizedLines = %q, want the error line first and the trailer last", got.NormalizedLines)
	}
}

func TestGenericExitStatusAloneHasNoFingerprint(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{"exit status 1\n", "exit status 2\n", "Command exited with code 7.\n", "exit code 1"} {
		got := Extract(Input{RawOutput: raw})
		if got.FPApp != "" || got.FPAll != "" {
			t.Fatalf("Extract(%q) fingerprints = %q %q, want none: a bare exit status identifies no failure", raw, got.FPApp, got.FPAll)
		}
	}
	if got := Extract(Input{RawOutput: "boom: disk full\nexit status 1\n"}); got.FPApp == "" || got.FPAll == "" {
		t.Fatalf("a failure with an error line must keep its fingerprints, got %q %q", got.FPApp, got.FPAll)
	}
}

func TestExitStatusInsideAMessageStaysASignatureLine(t *testing.T) {
	t.Parallel()
	got := Extract(Input{RawOutput: "worker exited unexpectedly after 3 retries\n"})
	if got.ErrorPattern != "worker exited unexpectedly after 3 retries" {
		t.Fatalf("ErrorPattern = %q, want the full message", got.ErrorPattern)
	}
}

func TestTimestampedFramingLineDoesNotLeadAnUnstructuredSignature(t *testing.T) {
	t.Parallel()
	vault := Extract(Input{RawOutput: "2026-03-14T09:00:00Z bash\nops/vault/run.sh: line 14: VAULT_ENDPOINT: unbound variable\nexit status 1\n"})
	build := Extract(Input{RawOutput: "2026-03-14T09:00:00Z bash\nops/build/run.sh: line 14: BUILD_ENDPOINT: unbound variable\nexit status 1\n"})
	if !strings.Contains(vault.ErrorPattern, "VAULT_ENDPOINT") {
		t.Fatalf("ErrorPattern = %q, want the unbound variable line and not the timestamped label", vault.ErrorPattern)
	}
	if vault.FPApp == build.FPApp || vault.FPAll == build.FPAll {
		t.Fatalf("scripts that print the same timestamped label must not share a fingerprint")
	}
	if label := Extract(Input{RawOutput: "2026-03-14T09:00:00Z bash\nexit status 1\n"}); label.FPApp != "" || label.FPAll != "" {
		t.Fatalf("a timestamped label and an exit status identify no failure, got %q %q", label.FPApp, label.FPAll)
	}
}
