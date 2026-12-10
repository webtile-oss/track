// Package classifier classifies fix diffs and tool-suggested fixes into deterministic categories,
// separates production from test changes, drops noise hunks, and computes a stable patch identity
// without spawning git. This file classifies Go source edits by comparing function bodies in their
// go/ast form.
package classifier

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"slices"
	"strings"
)

// goFunc is the feature multiset of one function body. conds holds the expression behind each
// condition feature, so added conditions can be classified by structure.
type goFunc struct {
	counts map[string]int
	conds  map[string]ast.Expr
}

// goFuncs holds the functions of one Go source in declaration order.
type goFuncs struct {
	names []string
	funcs map[string]goFunc
}

// condKind classifies an added condition expression.
type condKind int

const (
	condNone condKind = iota
	condError
	condCtx
	condBounds
	condNil
)

// ClassifyGoEdit compares the function bodies of two Go sources and returns the fix-template category
// and the names of the functions whose bodies changed. Functions are matched by receiver and name.
// Features are multisets of conditions, defer and lock calls, calls, comparisons, boolean operators,
// and literals. Precedence is error check, nil check, bounds check, defer, lock, context check,
// comparison operator, boolean operator, literal, callee or arguments, then general_fix.
// A source that does not parse yields CategoryGeneralFix with no symbols.
func ClassifyGoEdit(beforeSrc, afterSrc string) (category string, symbols []string) {
	before, okBefore := parseGoFuncs(beforeSrc)
	after, okAfter := parseGoFuncs(afterSrc)
	if !okBefore || !okAfter {
		return CategoryGeneralFix, nil
	}

	added := make(map[string]int)
	removed := make(map[string]int)
	var addedConds []ast.Expr
	for _, name := range unionNames(after.names, before.names) {
		af := after.funcs[name]
		bf := before.funcs[name]
		plus := multisetDiff(af.counts, bf.counts)
		minus := multisetDiff(bf.counts, af.counts)
		if len(plus) == 0 && len(minus) == 0 {
			continue
		}
		symbols = append(symbols, name)
		for key, n := range plus {
			added[key] += n
			if expr, ok := af.conds[key]; ok {
				addedConds = append(addedConds, expr)
			}
		}
		for key, n := range minus {
			removed[key] += n
		}
	}

	cmpChanged := changedPairs(removed, added, "cmp")
	boolChanged := changedPairs(removed, added, "bool")
	var errAdded, nilAdded, boundsAdded, ctxAdded bool
	for _, expr := range addedConds {
		switch classifyCond(expr, cmpChanged) {
		case condError:
			errAdded = true
		case condNil:
			nilAdded = true
		case condBounds:
			boundsAdded = true
		case condCtx:
			ctxAdded = true
		case condNone:
		}
	}

	switch {
	case errAdded:
		category = CategoryErrorCheckAdded
	case nilAdded:
		category = CategoryNilCheckAdded
	case boundsAdded:
		category = CategoryBoundsCheckAdded
	case hasKind(added, "defer"):
		category = CategoryDeferCleanupAdded
	case hasKind(added, "lock"):
		category = CategoryLockGuardAdded
	case ctxAdded || hasKind(added, "ctx"):
		category = CategoryContextCheckAdded
	case len(cmpChanged) > 0:
		category = CategoryComparisonOpChanged
	case len(boolChanged) > 0:
		category = CategoryBooleanOpChanged
	case hasKind(removed, "lit") && hasKind(added, "lit"):
		category = CategoryLiteralChanged
	case hasKind(removed, "call") && hasKind(added, "call"):
		category = CategoryCalleeOrArgsChanged
	default:
		category = CategoryGeneralFix
	}
	return category, symbols
}

// parseGoFuncs parses src and collects the feature multiset of every function with a body. An empty
// source has no functions. A source without a package clause is parsed as a fragment inside one.
func parseGoFuncs(src string) (goFuncs, bool) {
	out := goFuncs{funcs: make(map[string]goFunc)}
	if strings.TrimSpace(src) == "" {
		return out, true
	}
	file, err := parseGoFile(src)
	if err != nil {
		return goFuncs{}, false
	}
	for _, decl := range file.Decls {
		fd, ok := decl.(*ast.FuncDecl)
		if !ok || fd.Body == nil {
			continue
		}
		name := funcName(fd)
		if _, seen := out.funcs[name]; !seen {
			out.names = append(out.names, name)
		}
		out.funcs[name] = collectFeatures(fd.Body)
	}
	return out, true
}

// parseGoFile parses a complete Go file, or a fragment wrapped in a synthetic package clause.
func parseGoFile(src string) (*ast.File, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "source.go", src, parser.SkipObjectResolution)
	if err == nil {
		return file, nil
	}
	if strings.HasPrefix(strings.TrimSpace(src), "package ") {
		return nil, err
	}
	return parser.ParseFile(fset, "source.go", "package p\n"+src, parser.SkipObjectResolution)
}

// collectFeatures walks a function body and records every feature key with its multiplicity.
func collectFeatures(body *ast.BlockStmt) goFunc {
	f := goFunc{counts: make(map[string]int), conds: make(map[string]ast.Expr)}
	addCond := func(expr ast.Expr) {
		key := "cond\x00" + types.ExprString(expr)
		f.counts[key]++
		f.conds[key] = expr
	}
	ast.Inspect(body, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.IfStmt:
			addCond(node.Cond)
		case *ast.ForStmt:
			if node.Cond != nil {
				addCond(node.Cond)
			}
		case *ast.DeferStmt:
			f.counts["defer\x00"+types.ExprString(node.Call)]++
		case *ast.CallExpr:
			f.counts["call\x00"+types.ExprString(node)]++
			if sel, ok := node.Fun.(*ast.SelectorExpr); ok {
				switch {
				case (sel.Sel.Name == "Lock" || sel.Sel.Name == "RLock") && len(node.Args) == 0:
					f.counts["lock\x00"+types.ExprString(sel.X)]++
				case (sel.Sel.Name == "Err" || sel.Sel.Name == "Done") && isCtxIdent(sel.X):
					f.counts["ctx\x00"+types.ExprString(node)]++
				}
			}
		case *ast.BinaryExpr:
			switch node.Op {
			case token.EQL, token.NEQ, token.LSS, token.LEQ, token.GTR, token.GEQ:
				f.counts[comparePair(node)+"\x00"+node.Op.String()]++
			case token.LAND, token.LOR:
				f.counts["bool\x00"+types.ExprString(node.X)+"\x00"+types.ExprString(node.Y)+"\x00"+node.Op.String()]++
			}
		case *ast.BasicLit:
			f.counts["lit\x00"+node.Value]++
		}
		return true
	})
	return f
}

// comparePair identifies a comparison by its operands, without the operator.
func comparePair(be *ast.BinaryExpr) string {
	return "cmp\x00" + types.ExprString(be.X) + "\x00" + types.ExprString(be.Y)
}

// changedPairs returns the operand pairs of the given kind whose operator differs between removed and
// added features. A pair counts as changed when it appears in removed with another operator.
func changedPairs(removed, added map[string]int, kind string) map[string]bool {
	removedOps := make(map[string]map[string]bool)
	for key := range removed {
		if pair, op, ok := splitPair(key, kind); ok {
			if removedOps[pair] == nil {
				removedOps[pair] = make(map[string]bool)
			}
			removedOps[pair][op] = true
		}
	}
	changed := make(map[string]bool)
	for key := range added {
		if pair, op, ok := splitPair(key, kind); ok && removedOps[pair] != nil && !removedOps[pair][op] {
			changed[pair] = true
		}
	}
	return changed
}

// splitPair decodes a "kind\x00X\x00Y\x00op" feature key.
func splitPair(key, kind string) (pair, op string, ok bool) {
	parts := strings.Split(key, "\x00")
	if len(parts) != 4 || parts[0] != kind {
		return "", "", false
	}
	return strings.Join(parts[:3], "\x00"), parts[3], true
}

// hasKind reports whether any feature of the given kind is present.
func hasKind(features map[string]int, kind string) bool {
	for key := range features {
		if strings.HasPrefix(key, kind+"\x00") {
			return true
		}
	}
	return false
}

// multisetDiff returns the entries of a whose counts exceed those in b.
func multisetDiff(a, b map[string]int) map[string]int {
	out := make(map[string]int)
	for key, n := range a {
		if extra := n - b[key]; extra > 0 {
			out[key] = extra
		}
	}
	return out
}

// unionNames returns a's names followed by the names of b that a lacks.
func unionNames(a, b []string) []string {
	out := slices.Clone(a)
	for _, name := range b {
		if !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	return out
}

// classifyCond classifies one added condition. Conditions that contain a changed comparison are
// operator changes and are left to the comparison category.
func classifyCond(expr ast.Expr, changedCmp map[string]bool) condKind {
	if anyNode(expr, func(n ast.Node) bool {
		be, ok := n.(*ast.BinaryExpr)
		return ok && isComparisonOp(be.Op) && changedCmp[comparePair(be)]
	}) {
		return condNone
	}
	switch {
	case hasErrNilCompare(expr):
		return condError
	case hasCtxCall(expr):
		return condCtx
	case hasLenBound(expr):
		return condBounds
	case hasNilCompare(expr):
		return condNil
	default:
		return condNone
	}
}

func hasErrNilCompare(expr ast.Expr) bool {
	return anyNode(expr, func(n ast.Node) bool {
		be, ok := n.(*ast.BinaryExpr)
		if !ok || (be.Op != token.EQL && be.Op != token.NEQ) {
			return false
		}
		other := nilComparand(be)
		id, isIdent := other.(*ast.Ident)
		return isIdent && strings.Contains(strings.ToLower(id.Name), "err")
	})
}

func hasNilCompare(expr ast.Expr) bool {
	return anyNode(expr, func(n ast.Node) bool {
		be, ok := n.(*ast.BinaryExpr)
		return ok && (be.Op == token.EQL || be.Op == token.NEQ) && nilComparand(be) != nil
	})
}

func hasLenBound(expr ast.Expr) bool {
	return anyNode(expr, func(n ast.Node) bool {
		be, ok := n.(*ast.BinaryExpr)
		if !ok || !isOrderingOp(be.Op) {
			return false
		}
		return isLenCall(be.X) || isLenCall(be.Y)
	})
}

func hasCtxCall(expr ast.Expr) bool {
	return anyNode(expr, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return false
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		return ok && (sel.Sel.Name == "Err" || sel.Sel.Name == "Done") && isCtxIdent(sel.X)
	})
}

// nilComparand returns the operand of a comparison that is not the nil identifier, or nil when neither side is nil.
func nilComparand(be *ast.BinaryExpr) ast.Expr {
	if isNilIdent(be.Y) {
		return be.X
	}
	if isNilIdent(be.X) {
		return be.Y
	}
	return nil
}

func isNilIdent(e ast.Expr) bool {
	id, ok := e.(*ast.Ident)
	return ok && id.Name == "nil"
}

func isLenCall(e ast.Expr) bool {
	call, ok := e.(*ast.CallExpr)
	if !ok {
		return false
	}
	id, ok := call.Fun.(*ast.Ident)
	return ok && id.Name == "len"
}

func isCtxIdent(e ast.Expr) bool {
	id, ok := e.(*ast.Ident)
	return ok && strings.Contains(strings.ToLower(id.Name), "ctx")
}

func isComparisonOp(op token.Token) bool {
	switch op {
	case token.EQL, token.NEQ, token.LSS, token.LEQ, token.GTR, token.GEQ:
		return true
	default:
		return false
	}
}

func isOrderingOp(op token.Token) bool {
	switch op {
	case token.LSS, token.LEQ, token.GTR, token.GEQ:
		return true
	default:
		return false
	}
}

// anyNode reports whether pred holds for any node in expr.
func anyNode(expr ast.Expr, pred func(ast.Node) bool) bool {
	found := false
	ast.Inspect(expr, func(n ast.Node) bool {
		if found {
			return false
		}
		if pred(n) {
			found = true
		}
		return !found
	})
	return found
}

// funcName names a function declaration, qualifying methods with their receiver type.
func funcName(fd *ast.FuncDecl) string {
	if fd.Recv == nil || len(fd.Recv.List) == 0 {
		return fd.Name.Name
	}
	return receiverTypeName(fd.Recv.List[0].Type) + "." + fd.Name.Name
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
