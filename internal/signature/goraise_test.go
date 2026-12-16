package signature

import (
	"os"
	"path/filepath"
	"testing"
)

const goRaiseFixture = `package config

import (
	"errors"
	"fmt"
)

var ErrMissing = errors.New("config file is missing")

type Loader struct{}

func (l *Loader) Load(path string) error {
	return fmt.Errorf("failed to load config %q: %w", path, errors.New("io"))
}

func parse(v int) {
	if v < 0 {
		panic("negative value not allowed")
	}
}
`

const verboseFixture = `package other

import "fmt"

func run(x string) error {
	return fmt.Errorf("failed to %s", x)
}
`

// writeFixtureTree creates repo files under t.TempDir and returns the repository root.
func writeFixtureTree(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for rel, body := range files {
		full := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			t.Fatalf("mkdir %s: %v", rel, err)
		}
		if err := os.WriteFile(full, []byte(body), 0o600); err != nil {
			t.Fatalf("write %s: %v", rel, err)
		}
	}
	return root
}

func TestResolveGoRaiseSiteMatchesFormatTemplates(t *testing.T) {
	t.Parallel()
	root := writeFixtureTree(t, map[string]string{
		"internal/config/load.go": goRaiseFixture,
	})

	cases := []struct {
		name, line, wantFile, wantSymbol, wantTemplate string
	}{
		{
			name:         "fmt.Errorf with %q and %w",
			line:         `failed to load config "x.json": open x.json: no such file`,
			wantFile:     "internal/config/load.go",
			wantSymbol:   "Loader.Load",
			wantTemplate: "failed to load config %q: %w",
		},
		{
			name:         "package-level errors.New",
			line:         "config file is missing",
			wantFile:     "internal/config/load.go",
			wantSymbol:   "ErrMissing",
			wantTemplate: "config file is missing",
		},
		{
			name:         "panic literal",
			line:         "panic: negative value not allowed",
			wantFile:     "internal/config/load.go",
			wantSymbol:   "parse",
			wantTemplate: "negative value not allowed",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			file, symbol, template, ok := ResolveGoRaiseSite(root, tc.line)
			if !ok {
				t.Fatalf("ResolveGoRaiseSite(%q) ok = false", tc.line)
			}
			if file != tc.wantFile || symbol != tc.wantSymbol || template != tc.wantTemplate {
				t.Fatalf("got (%q, %q, %q), want (%q, %q, %q)", file, symbol, template,
					tc.wantFile, tc.wantSymbol, tc.wantTemplate)
			}
		})
	}
}

func TestResolveGoRaiseSitePrefersMostLiteralTemplate(t *testing.T) {
	t.Parallel()
	root := writeFixtureTree(t, map[string]string{
		"internal/config/load.go": goRaiseFixture,
		"internal/other/run.go":   verboseFixture,
	})
	file, symbol, _, ok := ResolveGoRaiseSite(root, `failed to load config "x.json": no such file`)
	if !ok {
		t.Fatalf("expected a match")
	}
	if file != "internal/config/load.go" || symbol != "Loader.Load" {
		t.Fatalf("got (%q, %q), want the template with more literal text (internal/config/load.go Loader.Load)", file, symbol)
	}
}

func TestResolveGoRaiseSiteRejectsUnmatchedAndSkippedTrees(t *testing.T) {
	t.Parallel()
	root := writeFixtureTree(t, map[string]string{
		"internal/config/load.go": goRaiseFixture,
		"vendor/dep/dep.go":       "package dep\n\nfunc f() error { return errorsNew(\"vendor only message here\") }\n\nfunc errorsNew(s string) error { return nil }\n",
	})
	if _, _, _, ok := ResolveGoRaiseSite(root, "completely unrelated text"); ok {
		t.Fatalf("unrelated text must not match any template")
	}
	if _, _, _, ok := ResolveGoRaiseSite(root, "vendor only message here"); ok {
		t.Fatalf("vendor directories must be skipped")
	}
	if _, _, _, ok := ResolveGoRaiseSite("", "config file is missing"); ok {
		t.Fatalf("empty repo root must not resolve")
	}
	if _, _, _, ok := ResolveGoRaiseSite(filepath.Join(root, "does-not-exist"), "config file is missing"); ok {
		t.Fatalf("missing repo root must not resolve")
	}
}

func TestResolveGoRaiseSiteHonorsSourceFileList(t *testing.T) {
	t.Parallel()
	root := writeFixtureTree(t, map[string]string{
		"internal/config/load.go": goRaiseFixture,
		"internal/other/run.go":   verboseFixture,
	})
	if _, _, _, ok := resolveGoRaiseSite(root, []string{"internal/other/run.go"}, "config file is missing"); ok {
		t.Fatalf("a source list excluding load.go must not resolve its template")
	}
	file, _, _, ok := resolveGoRaiseSite(root, []string{"internal/config/load.go"}, "config file is missing")
	if !ok || file != "internal/config/load.go" {
		t.Fatalf("source list including load.go: ok=%v file=%q", ok, file)
	}
}

func TestResolveGoRaiseSiteRejectsShortGenericTemplatesAndNonGoTools(t *testing.T) {
	t.Parallel()
	root := writeFixtureTree(t, map[string]string{
		"pkg/err.go": "package pkg\nimport \"fmt\"\nfunc GenericErr(m string) error { return fmt.Errorf(\"error: %s\", m) }\nfunc LongErr(m string) error { return fmt.Errorf(\"database connection to server refused: %s\", m) }\n",
	})
	if file, sym, _, ok := ResolveGoRaiseSite(root, "psql: error: connection to server refused"); ok {
		t.Fatalf("short generic template matched unrelated psql error: (%q, %q)", file, sym)
	}
	ex := Extract(Input{
		RawOutput: "psql: database connection to server refused: port 5432\n",
		RepoRoot:  root,
	})
	if ex.RaiseSite != "" || len(ex.Files) != 0 || len(ex.Symbols) != 0 {
		t.Fatalf("non-Go psql output resolved Go raise site: raise=%q files=%v symbols=%v", ex.RaiseSite, ex.Files, ex.Symbols)
	}
	skipped := Extract(Input{
		RawOutput:       "database connection to server refused: port 5432\n",
		RepoRoot:        root,
		SkipGoRaiseSite: true,
	})
	if skipped.RaiseSite != "" || len(skipped.Files) != 0 {
		t.Fatalf("SkipGoRaiseSite still resolved raise site: raise=%q files=%v", skipped.RaiseSite, skipped.Files)
	}
}

func TestExtractMasksSymlinkAliasesToRepoPlaceholder(t *testing.T) {
	t.Parallel()
	ex := Extract(Input{
		RawOutput:   "Traceback (most recent call last):\n  File \"/work/sym/worker.py\", line 9, in run\n    int(\"x\")\nValueError: bad\n",
		RepoRoot:    "/work/real",
		RepoAliases: []string{"/work/sym"},
	})
	if len(ex.Files) != 1 || ex.Files[0] != "worker.py" {
		t.Fatalf("symlink alias files = %v, want [worker.py]", ex.Files)
	}
}
