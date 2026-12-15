package signature

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// volatile holds every value that changes between runs of the same logical failure.
type volatile struct {
	root  string
	line  int
	gid   int
	addr  string
	stamp string
}

// buildFn renders one failing run with the given volatile values and its matching repo root.
type buildFn func(t *testing.T, v volatile) Input

// TestFingerprintsAreStableAcrossVolatileValues proves FPApp and FPAll remain identical when the
// checkout directory is rewritten, line numbers shift, timestamps change, memory addresses change,
// goroutine IDs change, and the failure is reproduced from another git worktree path.
func TestFingerprintsAreStableAcrossVolatileValues(t *testing.T) {
	t.Parallel()
	base := volatile{root: "/home/dev/worktrees/app-a", line: 42, gid: 1, addr: "c000012345", stamp: ""}
	variants := map[string]volatile{
		"checkout directory rewritten": {root: "/home/dev/worktrees/app-b", line: 42, gid: 1, addr: "c000012345"},
		"line numbers shifted":         {root: base.root, line: 4242, gid: 1, addr: "c000012345"},
		"timestamp inserted":           {root: base.root, line: 42, gid: 1, addr: "c000012345", stamp: "2026-05-01T12:00:00.123456Z"},
		"memory addresses changed":     {root: base.root, line: 42, gid: 1, addr: "c0000fff00"},
		"goroutine ID changed":         {root: base.root, line: 42, gid: 91, addr: "c000012345"},
		"git worktree path switched":   {root: "/srv/ci/work/feature-x", line: 42, gid: 1, addr: "c000012345"},
	}

	builders := map[string]buildFn{
		"go panic": func(t *testing.T, v volatile) Input {
			t.Helper()
			return Input{RawOutput: v.stamp + "\n" + goPanicOutput(v.root, v.line, v.gid, v.addr), RepoRoot: v.root}
		},
		"go data race": func(t *testing.T, v volatile) Input {
			t.Helper()
			return Input{RawOutput: v.stamp + "\n" + goRaceOutput(v.root, v.line, v.gid, v.gid+1, v.addr), RepoRoot: v.root}
		},
		"go test json build failure": func(t *testing.T, v volatile) Input {
			t.Helper()
			const pkg = "example.com/app/internal/app"
			raw := goTestStream(t,
				map[string]any{"Action": "output", "Package": pkg, "Output": v.stamp + "\n"},
				map[string]any{"Action": "output", "Package": pkg, "Output": fmt.Sprintf("%s/internal/app/parse.go:%d:2: undefined: strconv\n", v.root, v.line)},
				map[string]any{"Action": "fail", "Package": pkg, "Elapsed": float64(v.line) / 1000},
			)
			return Input{RawOutput: raw, RepoRoot: v.root}
		},
		"sarif result": func(t *testing.T, v volatile) Input {
			t.Helper()
			raw := fmt.Sprintf(`{"version":"2.1.0","runs":[{"results":[{"ruleId":"SA1019",`+
				`"message":{"text":"strings.Title has been deprecated"},`+
				`"locations":[{"physicalLocation":{"artifactLocation":{"uri":"internal/text/title.go"},"region":{"startLine":%d}}}],`+
				`"partialFingerprints":{"primaryLocationLineHash":"9f2c:1"}}]}]}`, v.line)
			return Input{RawOutput: raw, RepoRoot: v.root}
		},
		"python traceback": func(t *testing.T, v volatile) Input {
			t.Helper()
			raw := fmt.Sprintf("%s\nTraceback (most recent call last):\n  File \"%s/worker.py\", line %d, in run\n    return parse(data)\nValueError: bad input\n",
				v.stamp, v.root, v.line)
			return Input{RawOutput: raw, RepoRoot: v.root}
		},
	}

	for builderName, build := range builders {
		t.Run(builderName, func(t *testing.T) {
			t.Parallel()
			want := Extract(build(t, base))
			if want.FPApp == "" || want.FPAll == "" {
				t.Fatalf("baseline produced empty fingerprints: %+v", want)
			}
			for name, v := range variants {
				got := Extract(build(t, v))
				if got.FPApp != want.FPApp {
					t.Errorf("%s: FPApp changed\n got %s\nwant %s", name, got.FPApp, want.FPApp)
				}
				if got.FPAll != want.FPAll {
					t.Errorf("%s: FPAll changed\n got %s\nwant %s", name, got.FPAll, want.FPAll)
				}
				if got.Category != want.Category || got.ErrorPattern != want.ErrorPattern || !slices.Equal(got.Files, want.Files) {
					t.Errorf("%s: anchors changed: got (%q, %q, %v) want (%q, %q, %v)", name,
						got.Category, got.ErrorPattern, got.Files, want.Category, want.ErrorPattern, want.Files)
				}
			}
		})
	}
}

// TestMaskedOutputContainsNoVolatileTokens checks that masking removes the values the metamorphic
// test varies, so stability does not rest on accidental equality.
func TestMaskedOutputContainsNoVolatileTokens(t *testing.T) {
	t.Parallel()
	got := Extract(Input{RawOutput: goPanicOutput("/home/dev/worktrees/app-a", 4242, 91, "c0000fff00"), RepoRoot: "/home/dev/worktrees/app-a"})
	for _, line := range got.NormalizedLines {
		for _, leaked := range []string{"/home/dev", "c0000fff00", "4242", "goroutine 91"} {
			if strings.Contains(line, leaked) {
				t.Fatalf("normalized line %q still contains volatile token %q", line, leaked)
			}
		}
	}
}

// TestMaskingPlaceholders pins the placeholder vocabulary used in normalized lines.
func TestMaskingPlaceholders(t *testing.T) {
	t.Parallel()
	m := newMasker("/home/dev/worktrees/app")
	cases := []struct {
		name, in, want string
	}{
		{"checkout path", "/home/dev/worktrees/app/internal/x.go:12:3: boom", "<repo>/internal/x.go:<n>:<n>: boom"},
		{"temp path", "/tmp/go-build12/b001/x.test", "<tmp>/x.test"},
		{"foreign absolute path", "/opt/tools/bin/linter", "<abs>/bin/linter"},
		{"hex address", "pc=0x4a5b2c", "pc=0x<hex>"},
		{"timestamp", "at 2026-05-01T12:00:00.5Z done", "at <ts> done"},
		{"duration", "--- FAIL: TestX (0.12s)", "--- FAIL: TestX (<dur>)"},
		{"uuid", "run 3f2504e0-4f89-11d3-9a0c-0305e82c3301 failed", "run <uuid> failed"},
		{"goroutine", "goroutine 17 [running]:", "goroutine <gid> [running]:"},
		{"python line", `File "a.py", line 12, in f`, `File "a.py", line <n>, in f`},
		{"typescript position", "src/a.ts(12,5): error", "src/a.ts(<n>,<n>): error"},
	}
	for _, tc := range cases {
		if got := m.line(tc.in); got != tc.want {
			t.Errorf("%s: m.line(%q) = %q, want %q", tc.name, tc.in, got, tc.want)
		}
	}
}

// TestMaskerOnMacOSMatchesTheRootUnderEverySpellingTheKernelAllows checks the macOS aliases of a checkout root: the
// /private prefix of /var, /tmp, and /etc is optional, and letter case does not tell two paths apart.
func TestMaskerOnMacOSMatchesTheRootUnderEverySpellingTheKernelAllows(t *testing.T) {
	t.Parallel()
	const tmpRoot = "/private/var/folders/ab/xyz/T/mv-p1-02"
	const homeRoot = "/Users/me/myRepo"
	cases := []struct {
		name, goos, root, in, want, wantRel string
	}{
		{"var alias of a private root", "darwin", tmpRoot, "/var/folders/ab/xyz/T/mv-p1-02/pkg/calc/calc.go:4:9", "<repo>/pkg/calc/calc.go:<n>:<n>", "pkg/calc/calc.go"},
		{"canonical spelling still matches", "darwin", tmpRoot, tmpRoot + "/pkg/calc/calc.go:4:9", "<repo>/pkg/calc/calc.go:<n>:<n>", "pkg/calc/calc.go"},
		{"tmp alias", "darwin", "/private/tmp/repo", "/tmp/repo/a.go:1", "<repo>/a.go:<n>", "a.go"},
		{"another case of the root", "darwin", homeRoot, "/Users/me/MYREPO/main.go:3", "<repo>/main.go:<n>", "main.go"},
		{"case of the parent directories", "darwin", homeRoot, "/users/ME/myrepo/main.go:3", "<repo>/main.go:<n>", "main.go"},
		{"the root itself", "darwin", homeRoot, "/Users/me/MYREPO", "<repo>", ""},
		{"a sibling whose name starts with the root", "darwin", homeRoot, "/Users/me/myRepoX/main.go:3", "<abs>/myRepoX/main.go:<n>", "myRepoX/main.go"},
		{"a private path that is not a link", "darwin", "/private/other/repo", "/other/repo/a.go:1", "<abs>/repo/a.go:<n>", "repo/a.go"},
		{"linux keeps the var path outside the root", "linux", tmpRoot, "/var/folders/ab/xyz/T/mv-p1-02/pkg/calc/calc.go:4:9", "<tmp>/calc.go:<n>:<n>", "calc.go"},
		{"linux compares case", "linux", homeRoot, "/Users/me/MYREPO/main.go:3", "<abs>/MYREPO/main.go:<n>", "MYREPO/main.go"},
	}
	for _, tc := range cases {
		m := newMaskerFor(tc.root, tc.goos)
		got, rel := m.pathToken(tc.in)
		if got != tc.want || rel != tc.wantRel {
			t.Errorf("%s: pathToken(%q) = %q, %q; want %q, %q", tc.name, tc.in, got, rel, tc.want, tc.wantRel)
		}
	}
}
