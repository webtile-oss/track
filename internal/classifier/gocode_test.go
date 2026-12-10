package classifier

import (
	"slices"
	"testing"
)

func TestClassifyGoEditTemplateCatalog(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, before, after, want string
		symbols                   []string
	}{
		{
			name:    "nil check added",
			before:  "package p\n\nfunc f(p *T) { p.Run() }\n",
			after:   "package p\n\nfunc f(p *T) { if p == nil { return }; p.Run() }\n",
			want:    CategoryNilCheckAdded,
			symbols: []string{"f"},
		},
		{
			name:    "bounds check added",
			before:  "package p\n\nfunc f(xs []int, i int) int { return xs[i] }\n",
			after:   "package p\n\nfunc f(xs []int, i int) int { if i < len(xs) { return xs[i] }; return 0 }\n",
			want:    CategoryBoundsCheckAdded,
			symbols: []string{"f"},
		},
		{
			name:    "error check added",
			before:  "package p\n\nfunc f() error { return g() }\n",
			after:   "package p\n\nfunc f() error { err := g(); if err != nil { return err }; return nil }\n",
			want:    CategoryErrorCheckAdded,
			symbols: []string{"f"},
		},
		{
			name:    "defer cleanup added",
			before:  "package p\n\nfunc f(c io.Closer) { use(c) }\n",
			after:   "package p\n\nfunc f(c io.Closer) { defer c.Close(); use(c) }\n",
			want:    CategoryDeferCleanupAdded,
			symbols: []string{"f"},
		},
		{
			name:    "lock guard added",
			before:  "package p\n\nfunc f(m *sync.Mutex) { work() }\n",
			after:   "package p\n\nfunc f(m *sync.Mutex) { m.Lock(); work() }\n",
			want:    CategoryLockGuardAdded,
			symbols: []string{"f"},
		},
		{
			name:    "context check added",
			before:  "package p\n\nfunc f(ctx context.Context) error { return work() }\n",
			after:   "package p\n\nfunc f(ctx context.Context) error { if ctx.Err() != nil { return ctx.Err() }; return work() }\n",
			want:    CategoryContextCheckAdded,
			symbols: []string{"f"},
		},
		{
			name:    "comparison operator changed",
			before:  "package p\n\nfunc f(n int) bool { if n < 3 { return true }; return false }\n",
			after:   "package p\n\nfunc f(n int) bool { if n <= 3 { return true }; return false }\n",
			want:    CategoryComparisonOpChanged,
			symbols: []string{"f"},
		},
		{
			name:    "boolean operator changed",
			before:  "package p\n\nfunc f(a, b bool) bool { return a && b }\n",
			after:   "package p\n\nfunc f(a, b bool) bool { return a || b }\n",
			want:    CategoryBooleanOpChanged,
			symbols: []string{"f"},
		},
		{
			name:    "literal changed",
			before:  "package p\n\nfunc f() int { return 1 }\n",
			after:   "package p\n\nfunc f() int { return 2 }\n",
			want:    CategoryLiteralChanged,
			symbols: []string{"f"},
		},
		{
			name:    "callee changed",
			before:  "package p\n\nfunc f(a int) { log(a) }\n",
			after:   "package p\n\nfunc f(a int) { warn(a) }\n",
			want:    CategoryCalleeOrArgsChanged,
			symbols: []string{"f"},
		},
		{
			name:    "general fallback for a pure addition",
			before:  "package p\n\nfunc f() {}\n",
			after:   "package p\n\nfunc f() { x := 1; _ = x }\n",
			want:    CategoryGeneralFix,
			symbols: []string{"f"},
		},
		{
			name:    "error check takes precedence over nil check",
			before:  "package p\n\nfunc f() {}\n",
			after:   "package p\n\nfunc f(err error) { if err != nil { return } }\n",
			want:    CategoryErrorCheckAdded,
			symbols: []string{"f"},
		},
		{
			name:    "method symbols are receiver-qualified",
			before:  "package p\n\nfunc (s *Store) Open() {}\n",
			after:   "package p\n\nfunc (s *Store) Open() { if s == nil { return } }\n",
			want:    CategoryNilCheckAdded,
			symbols: []string{"Store.Open"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			category, symbols := ClassifyGoEdit(tc.before, tc.after)
			if category != tc.want {
				t.Fatalf("category = %q, want %q", category, tc.want)
			}
			if !slices.Equal(symbols, tc.symbols) {
				t.Fatalf("symbols = %v, want %v", symbols, tc.symbols)
			}
		})
	}
}

func TestClassifyGoEditNoSemanticChange(t *testing.T) {
	t.Parallel()
	src := "package p\n\nfunc f() int { return 1 }\n"
	category, symbols := ClassifyGoEdit(src, src)
	if category != CategoryGeneralFix || symbols != nil {
		t.Fatalf("identical sources: got (%q, %v), want (general_fix, nil)", category, symbols)
	}
}

func TestClassifyGoEditNewFileAndUnparseableInput(t *testing.T) {
	t.Parallel()
	category, symbols := ClassifyGoEdit("", "func f(p *T) { if p == nil { return } }\n")
	if category != CategoryNilCheckAdded || !slices.Equal(symbols, []string{"f"}) {
		t.Fatalf("fragment without package clause: got (%q, %v), want (nil_check_added, [f])", category, symbols)
	}

	category, symbols = ClassifyGoEdit("func f( {", "func f() {}")
	if category != CategoryGeneralFix || symbols != nil {
		t.Fatalf("unparseable before-source: got (%q, %v), want (general_fix, nil)", category, symbols)
	}
}

func TestClassifyGoEditIgnoresCommentOnlyChanges(t *testing.T) {
	t.Parallel()
	before := "package p\n\n// old doc\nfunc f() {}\n"
	after := "package p\n\n// new doc\nfunc f() {}\n"
	category, symbols := ClassifyGoEdit(before, after)
	if category != CategoryGeneralFix || symbols != nil {
		t.Fatalf("comment-only edit: got (%q, %v), want (general_fix, nil)", category, symbols)
	}
}
