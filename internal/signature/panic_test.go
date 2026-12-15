package signature

import (
	"fmt"
	"slices"
	"testing"
)

const testRepo = "/home/dev/worktrees/app"

// goPanicOutput renders a Go panic trace whose in-app frames live under root. The runtime frame at
// the top must be skipped by the signature.
func goPanicOutput(root string, line, gid int, addr string) string {
	return fmt.Sprintf(`panic: runtime error: index out of range [5] with length 3

goroutine %d [running]:
runtime.gopanic({0x4b2f20?, 0xc00000e0a0?})
	/usr/local/go/src/runtime/panic.go:770 +0x3a5
example.com/app/internal/app.parse(0x%s, 0x3)
	%s/internal/app/parse.go:%d +0x1d
example.com/app/internal/app.Run()
	%s/internal/app/run.go:12 +0x%s
main.main()
	%s/cmd/app/main.go:9 +0x25
exit status 2
`, gid, addr, root, line, root, addr, root)
}

// goRaceOutput renders a `go test -race` data-race report whose frames live under root.
func goRaceOutput(root string, line, writerGID, readerGID int, addr string) string {
	return fmt.Sprintf(`==================
WARNING: DATA RACE
Write at 0x%s by goroutine %d:
  example.com/app/internal/app.bump()
      %s/internal/app/counter.go:%d +0x44

Previous read at 0x%s by goroutine %d:
  example.com/app/internal/app.read()
      %s/internal/app/counter.go:18 +0x30

Goroutine %d (running) created at:
  example.com/app/internal/app.Start()
      %s/internal/app/start.go:9 +0x3c
==================
`, addr, writerGID, root, line, addr, readerGID, root, writerGID, root)
}

func TestExtractGoPanicFrames(t *testing.T) {
	t.Parallel()
	got := Extract(Input{RawOutput: goPanicOutput(testRepo, 42, 1, "c000012345"), RepoRoot: testRepo})

	if got.Category != CategoryPanic {
		t.Fatalf("Category = %q, want %q", got.Category, CategoryPanic)
	}
	if got.RaiseSite != "internal/app/parse.go:parse" {
		t.Fatalf("RaiseSite = %q, want internal/app/parse.go:parse", got.RaiseSite)
	}
	wantFiles := []string{"internal/app/parse.go", "internal/app/run.go", "cmd/app/main.go"}
	if !slices.Equal(got.Files, wantFiles) {
		t.Fatalf("Files = %v, want %v (runtime frame must not anchor)", got.Files, wantFiles)
	}
	if !slices.Equal(got.Symbols, []string{"parse", "Run", "main"}) {
		t.Fatalf("Symbols = %v, want [parse Run main]", got.Symbols)
	}
	if got.ErrorPattern != "panic: runtime error: index out of range [5] with length 3" {
		t.Fatalf("ErrorPattern = %q", got.ErrorPattern)
	}
}

func TestExtractGoPanicSkipsRuntimeFramesInAppFingerprint(t *testing.T) {
	t.Parallel()
	withRuntime := goPanicOutput(testRepo, 42, 1, "c000012345")
	withoutRuntime := "panic: runtime error: index out of range [5] with length 3\n\n" +
		"goroutine 1 [running]:\n" +
		"example.com/app/internal/app.parse(0xc000012345, 0x3)\n" +
		"\t" + testRepo + "/internal/app/parse.go:42 +0x1d\n" +
		"example.com/app/internal/app.Run()\n" +
		"\t" + testRepo + "/internal/app/run.go:12 +0x30\n" +
		"main.main()\n" +
		"\t" + testRepo + "/cmd/app/main.go:9 +0x25\n" +
		"exit status 2\n"

	a := Extract(Input{RawOutput: withRuntime, RepoRoot: testRepo})
	b := Extract(Input{RawOutput: withoutRuntime, RepoRoot: testRepo})
	if a.FPApp != b.FPApp {
		t.Fatalf("FPApp changed when only the runtime frame was present: runtime frames must be irrelevant to the app fingerprint")
	}
	if a.FPAll == b.FPAll {
		t.Fatalf("FPAll must include the runtime frame: got identical fingerprints for different frame sets")
	}
}

func TestExtractGoRaceReport(t *testing.T) {
	t.Parallel()
	got := Extract(Input{RawOutput: goRaceOutput(testRepo, 12, 7, 8, "c00000b2008"), RepoRoot: testRepo})

	if got.Category != CategoryDataRace {
		t.Fatalf("Category = %q, want %q", got.Category, CategoryDataRace)
	}
	if got.RaiseSite != "internal/app/counter.go:bump" {
		t.Fatalf("RaiseSite = %q, want internal/app/counter.go:bump", got.RaiseSite)
	}
	for _, want := range []string{"bump", "read"} {
		if !slices.Contains(got.Symbols, want) {
			t.Fatalf("Symbols = %v, want it to contain %q from the racing goroutines", got.Symbols, want)
		}
	}
}

func TestExtractPythonTraceback(t *testing.T) {
	t.Parallel()
	raw := `Traceback (most recent call last):
  File "/home/dev/worktrees/app/worker.py", line 12, in run
    return parse(data)
  File "/home/dev/worktrees/app/parse.py", line 40, in parse
    return int(text)
ValueError: invalid literal for int() with base 10: 'x'
`
	got := Extract(Input{RawOutput: raw, RepoRoot: testRepo})
	if got.Category != CategoryRuntimeException {
		t.Fatalf("Category = %q, want %q", got.Category, CategoryRuntimeException)
	}
	if got.RaiseSite != "worker.py:run" {
		t.Fatalf("RaiseSite = %q, want worker.py:run", got.RaiseSite)
	}
	if got.ErrorPattern != "ValueError: invalid literal for int() with base 10: 'x'" {
		t.Fatalf("ErrorPattern = %q", got.ErrorPattern)
	}
}

func TestExtractNodeStackSkipsInternalFrames(t *testing.T) {
	t.Parallel()
	raw := `TypeError: Cannot read properties of undefined (reading 'id')
    at load (/home/dev/worktrees/app/src/user.js:12:9)
    at Object.<anonymous> (/home/dev/worktrees/app/index.js:3:1)
    at Module._compile (node:internal/modules/cjs/loader:1364:14)
`
	got := Extract(Input{RawOutput: raw, RepoRoot: testRepo})
	if got.Category != CategoryRuntimeException {
		t.Fatalf("Category = %q, want %q", got.Category, CategoryRuntimeException)
	}
	if !slices.Equal(got.Files, []string{"src/user.js", "index.js"}) {
		t.Fatalf("Files = %v, want [src/user.js index.js]; node:internal must be skipped", got.Files)
	}
	if got.RaiseSite != "src/user.js:load" {
		t.Fatalf("RaiseSite = %q, want src/user.js:load", got.RaiseSite)
	}
}

func TestExtractGoPanicWithoutRepoRootUsesLastTwoSegments(t *testing.T) {
	t.Parallel()
	got := Extract(Input{RawOutput: goPanicOutput("/anywhere/checkout", 42, 1, "c000012345")})
	if !slices.Contains(got.Files, "app/parse.go") && !slices.Contains(got.Files, "internal/app/parse.go") {
		// The masked absolute path keeps its last two segments when no RepoRoot is given.
		t.Fatalf("Files = %v, want a masked form of internal/app/parse.go", got.Files)
	}
}

// homebrewGoPanic renders a panic raised inside the Go standard library, with the library frame printed from goRoot.
func homebrewGoPanic(root, goRoot string) string {
	return fmt.Sprintf(`panic: regexp: Compile("[unclosed"): error parsing regexp: missing closing ]: `+"`[unclosed`"+`

goroutine 1 [running]:
regexp.MustCompile({0x4b2f20, 0x9})
	%s/src/regexp/regexp.go:312 +0xb0
example.com/hbleak.TriggerPanic(...)
	%s/main.go:4
main.main()
	%s/main.go:5 +0x1d
exit status 2
`, goRoot, root, root)
}

func TestHomebrewGoStandardLibraryFramesAreSkippedLikeTheLinuxOnes(t *testing.T) {
	t.Parallel()
	linux := Extract(Input{RawOutput: homebrewGoPanic(testRepo, "/usr/local/go"), RepoRoot: testRepo})
	for _, goRoot := range []string{
		"/opt/homebrew/Cellar/go/1.27.2/libexec",
		"/usr/local/Cellar/go/1.27.2/libexec",
		"/home/linuxbrew/.linuxbrew/Homebrew/Cellar/go/1.27.2/libexec",
		"/somewhere/else/libexec",
	} {
		got := Extract(Input{RawOutput: homebrewGoPanic(testRepo, goRoot), RepoRoot: testRepo})
		if got.FPApp != linux.FPApp {
			t.Errorf("FPApp with the standard library under %s differs from the /usr/local/go one", goRoot)
		}
		if slices.Contains(got.Symbols, "MustCompile") || slices.Contains(got.Files, "regexp/regexp.go") {
			t.Errorf("standard library frame under %s anchors the card: symbols %v files %v", goRoot, got.Symbols, got.Files)
		}
		if !slices.Equal(got.Symbols, []string{"TriggerPanic", "main"}) {
			t.Errorf("symbols under %s = %v, want [TriggerPanic main]", goRoot, got.Symbols)
		}
	}
}
