// Package signature derives deterministic failure fingerprints, anchors, and normalized signature
// lines from raw command output. This file maps runtime error lines back to the Go source call that
// produced them by matching fmt, errors, panic, and logging format strings.
package signature

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

const (
	// maxGoSourceFiles bounds how many Go files one resolution parses.
	maxGoSourceFiles = 2000
	// maxGoSourceBytes skips Go files larger than this size.
	maxGoSourceBytes = 512 << 10
	// minTemplateLiteral requires a format string to contain at least this many non-space literal characters, so short generic formats like "error: %s" cannot match unrelated failures.
	minTemplateLiteral = 12
)

// reFormatVerb matches a printf verb or an escaped percent sign.
var reFormatVerb = regexp.MustCompile(`%%|%[-+# 0]*(?:\*|\d+)?(?:\.(?:\*|\d*))?[a-zA-Z]`)

// goTemplate is one format string found in Go source and the raise site that contains it.
type goTemplate struct {
	file    string
	symbol  string
	format  string
	literal int
	pattern *regexp.Regexp
}

// nonGoErrorPrefixes are external CLI tool headers whose errors never originate from Go source format templates.
var nonGoErrorPrefixes = []string{
	"psql:", "pg_dump:", "mysql:", "sqlite3:",
	"npm ", "yarn ", "pnpm ", "bun ", "node:",
	"git:", "fatal:", "docker:", "kubectl:",
	"cargo ", "rustc:", "python", "pip ", "pytest",
}

// allowsGoRaiseSite reports whether category and errorLine plausibly came from a Go runtime or binary rather than an
// unrelated external tool or non-Go runtime.
func allowsGoRaiseSite(category, errorLine string) bool {
	switch category {
	case CategoryRuntimeException, CategoryToolFinding:
		return false
	}
	lower := strings.ToLower(strings.TrimSpace(errorLine))
	for _, prefix := range nonGoErrorPrefixes {
		if strings.HasPrefix(lower, prefix) {
			return false
		}
	}
	return true
}

// ResolveGoRaiseSite maps one runtime error line back to the Go source site whose format string
// produced it. It parses the Go files under repoRoot, including tests, skipping hidden, vendor,
// testdata, and node_modules directories and bounding the file count and size. It reports the template that
// matches errorLine with the most literal text. ok is false when repoRoot is empty, nothing matches,
// or the tree cannot be read; an I/O error ends the walk and keeps the matches found so far.
func ResolveGoRaiseSite(repoRoot, errorLine string) (file, symbol, template string, ok bool) {
	return resolveGoRaiseSite(repoRoot, nil, errorLine)
}

// resolveGoRaiseSite is ResolveGoRaiseSite restricted to sourceFiles when that list is non-empty.
func resolveGoRaiseSite(repoRoot string, sourceFiles []string, errorLine string) (file, symbol, template string, ok bool) {
	line := strings.TrimSpace(errorLine)
	if repoRoot == "" || line == "" {
		return "", "", "", false
	}
	templates := collectGoTemplates(os.DirFS(repoRoot), sourceFiles)
	best := -1
	for i, t := range templates {
		if t.pattern == nil || !t.pattern.MatchString(line) {
			continue
		}
		if best < 0 || t.literal > templates[best].literal {
			best = i
		}
	}
	if best < 0 {
		return "", "", "", false
	}
	return templates[best].file, templates[best].symbol, templates[best].format, true
}

// collectGoTemplates parses the selected Go files, or walks the whole tree when sourceFiles is empty.
func collectGoTemplates(fsys fs.FS, sourceFiles []string) []goTemplate {
	var out []goTemplate
	if len(sourceFiles) > 0 {
		for i, rel := range sourceFiles {
			if i >= maxGoSourceFiles {
				break
			}
			clean := path.Clean(strings.ReplaceAll(rel, `\`, "/"))
			if !fs.ValidPath(clean) || !strings.HasSuffix(clean, ".go") {
				continue
			}
			out = append(out, goTemplatesInFile(fsys, clean)...)
		}
		return out
	}

	files := 0
	_ = fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if p != "." && isSkippedGoDir(d.Name()) {
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") {
			return nil
		}
		if files >= maxGoSourceFiles {
			return fs.SkipAll
		}
		files++
		out = append(out, goTemplatesInFile(fsys, p)...)
		return nil
	})
	return out
}

// isSkippedGoDir reports whether a directory name is excluded from the source walk.
func isSkippedGoDir(name string) bool {
	return strings.HasPrefix(name, ".") || name == "vendor" || name == "testdata" || name == "node_modules"
}

// goTemplatesInFile extracts every format template from one Go file. Files that exceed the size
// bound or fail to parse contribute nothing.
func goTemplatesInFile(fsys fs.FS, p string) []goTemplate {
	info, err := fs.Stat(fsys, p)
	if err != nil || info.Size() > maxGoSourceBytes {
		return nil
	}
	src, err := fs.ReadFile(fsys, p)
	if err != nil {
		return nil
	}
	f, err := parser.ParseFile(token.NewFileSet(), p, src, parser.SkipObjectResolution)
	if err != nil {
		return nil
	}

	var out []goTemplate
	collect := func(node ast.Node, symbol string) {
		ast.Inspect(node, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			format, ok := formatTemplate(call)
			if !ok {
				return true
			}
			pattern, literal := formatPattern(format)
			t := goTemplate{file: p, symbol: symbol, format: format, literal: literal}
			if literal >= minTemplateLiteral {
				if re, err := regexp.Compile(pattern); err == nil {
					t.pattern = re
				}
			}
			out = append(out, t)
			return true
		})
	}
	for _, decl := range f.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if d.Body != nil {
				collect(d.Body, funcSymbol(d))
			}
		case *ast.GenDecl:
			if d.Tok != token.VAR {
				continue
			}
			for _, spec := range d.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for _, value := range vs.Values {
					collect(value, valueSpecName(vs))
				}
			}
		}
	}
	return out
}

// formatTemplate returns the literal format argument of a call that raises or logs a message:
// panic, fmt-style functions, errors.New, and the Error, Warn, Info, and Debug logging methods.
func formatTemplate(call *ast.CallExpr) (string, bool) {
	switch fn := call.Fun.(type) {
	case *ast.Ident:
		if fn.Name != "panic" {
			return "", false
		}
	case *ast.SelectorExpr:
		switch fn.Sel.Name {
		case "Errorf", "Fatalf", "Panicf", "Printf", "Warnf", "Debug", "Info", "Warn", "Error":
		case "New":
			pkg, ok := fn.X.(*ast.Ident)
			if !ok || pkg.Name != "errors" {
				return "", false
			}
		default:
			return "", false
		}
	default:
		return "", false
	}
	if len(call.Args) == 0 {
		return "", false
	}
	lit, ok := call.Args[0].(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return "", false
	}
	format, err := strconv.Unquote(lit.Value)
	if err != nil {
		return "", false
	}
	return format, true
}

// formatPattern converts a printf format into an unanchored regular expression in which every verb
// matches any text. It also returns the number of non-space literal characters, which ranks matches.
func formatPattern(format string) (pattern string, literal int) {
	var b strings.Builder
	b.WriteString("(?s)")
	last := 0
	for _, loc := range reFormatVerb.FindAllStringIndex(format, -1) {
		literalPart := format[last:loc[0]]
		b.WriteString(regexp.QuoteMeta(literalPart))
		literal += countNonSpace(literalPart)
		if format[loc[0]:loc[1]] == "%%" {
			b.WriteString("%")
			literal++
		} else {
			b.WriteString(".*?")
		}
		last = loc[1]
	}
	tail := format[last:]
	b.WriteString(regexp.QuoteMeta(tail))
	literal += countNonSpace(tail)
	return b.String(), literal
}

// countNonSpace counts the characters of s that are not white space.
func countNonSpace(s string) int {
	n := 0
	for _, r := range s {
		if !unicode.IsSpace(r) {
			n++
		}
	}
	return n
}

// funcSymbol names a function declaration, qualifying methods with their receiver type: "Store.Open".
func funcSymbol(d *ast.FuncDecl) string {
	if d.Recv == nil || len(d.Recv.List) == 0 {
		return d.Name.Name
	}
	return receiverTypeName(d.Recv.List[0].Type) + "." + d.Name.Name
}

// receiverTypeName unwraps pointer and generic receivers to the base type name.
func receiverTypeName(expr ast.Expr) string {
	switch t := expr.(type) {
	case *ast.StarExpr:
		return receiverTypeName(t.X)
	case *ast.IndexExpr:
		return receiverTypeName(t.X)
	case *ast.IndexListExpr:
		return receiverTypeName(t.X)
	case *ast.Ident:
		return t.Name
	default:
		return ""
	}
}

// valueSpecName names a package-level var declaration by its first identifier.
func valueSpecName(vs *ast.ValueSpec) string {
	if len(vs.Names) == 0 {
		return ""
	}
	return vs.Names[0].Name
}
