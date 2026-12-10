package signature

import (
	"reflect"
	"testing"
	"unicode/utf8"

	"github.com/webtile-oss/track/internal/model"
)

// FuzzExtractSignature checks that Extract never panics, is deterministic, and respects its size
// contracts for arbitrary failing and passing output.
func FuzzExtractSignature(f *testing.F) {
	seeds := []string{
		goPanicOutput(testRepo, 42, 1, "c000012345"),
		goRaceOutput(testRepo, 12, 7, 8, "c000012000"),
		`{"Action":"fail","Package":"p","Test":"TestX"}` + "\n",
		"src/app.ts(12,5): error TS2322: bad\n",
		"Traceback (most recent call last):\n  File \"/x/y.py\", line 3, in f\nValueError: nope\n",
		"    at load (/home/dev/app/a.js:1:2)\n",
		"pkg/x.go:12:3: undefined: foo\n",
		`{"version":"2.1.0","runs":[{"results":[{"ruleId":"R1","message":{"text":"m"}}]}]}`,
		"",
	}
	for _, seed := range seeds {
		f.Add(seed, seed)
	}

	f.Fuzz(func(t *testing.T, raw, pass string) {
		in := Input{RawOutput: raw, PassOutput: pass, RepoRoot: testRepo}
		first := Extract(in)
		second := Extract(in)
		if !reflect.DeepEqual(first, second) {
			t.Fatalf("Extract is not deterministic for the same input")
		}
		if first.AlgoVersion != model.SignatureAlgoVersion {
			t.Fatalf("AlgoVersion = %d, want %d", first.AlgoVersion, model.SignatureAlgoVersion)
		}
		if len(first.FPApp) != 64 || len(first.FPAll) != 64 {
			t.Fatalf("fingerprints must be 64 hex characters: %q %q", first.FPApp, first.FPAll)
		}
		if utf8.RuneCountInString(first.ErrorPattern) > maxErrorRunes {
			t.Fatalf("ErrorPattern exceeds %d runes", maxErrorRunes)
		}
		if len(first.NormalizedLines) > maxNormalizedLines || len(first.Files) > maxFiles || len(first.Symbols) > maxSymbols {
			t.Fatalf("anchor lists exceed their caps: lines=%d files=%d symbols=%d",
				len(first.NormalizedLines), len(first.Files), len(first.Symbols))
		}
		if !utf8.ValidString(first.ErrorPattern) {
			t.Fatalf("ErrorPattern is not valid UTF-8: %q", first.ErrorPattern)
		}
	})
}
