package eval

import (
	"encoding/json"
	"fmt"
	"strconv"
)

// tick is the backtick that rustc quotes identifiers with. It cannot appear in a raw string literal.
const tick = "`"

// recordedRoot is the checkout directory of the metamorphic base renderings.
const recordedRoot = "/home/dev/worktrees/app-a"

// variant is one rendering of a logical failure: the values that change between runs of the same failure.
type variant struct {
	// root is the checkout directory that the output prints before repository-relative paths.
	root string
	// line is the line number printed for the failing source line.
	line int
	// stamp is the timestamp the run printed.
	stamp string
	// addr is the hexadecimal address the runtime printed, without its 0x prefix.
	addr string
	// gid is the goroutine number the runtime printed.
	gid int
	// wording is 0 for the recorded message. 1 repeats the same error with its values changed.
	wording int
}

// baseVariant returns the recorded rendering of a failure checked out under root.
func baseVariant(root string) variant {
	return variant{root: root, line: 42, stamp: "2026-03-14T09:11:02.512Z", addr: "c000012345", gid: 1}
}

// stampLine is the log line that a CI step prints before its tool output. It carries the run's timestamp.
func stampLine(v variant) string {
	return v.stamp + " ci step started\n"
}

// jsonLine encodes v as one compact JSON line. Every input is a fixed fixture, so an encoding error is a bug in
// this file and stops the run.
func jsonLine(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(fmt.Sprintf("eval: encode fixture output: %v", err))
	}
	return string(b) + "\n"
}

// family is one logical failure. Its label identifies it across renderings. The flags record which volatile
// values its output carries, so that a perturbation is only applied where the output could change.
type family struct {
	// label is the stable identity of the failure, used in every report.
	label string
	// title, cause, and fix are the text recorded with the Pattern Card in the retrieval suite.
	title string
	cause string
	fix   string
	// files are the repository-relative files that the trace names. The retrieval fixture creates them.
	files []string
	// rootSlot reports that the output prints checkout-absolute paths.
	rootSlot bool
	// addrSlot reports that the output prints runtime addresses.
	addrSlot bool
	// gidSlot reports that the output prints goroutine numbers.
	gidSlot bool
	// render prints the failure as its tool would.
	render func(v variant) string
}

// seededFamilies returns the failures that the metamorphic suite perturbs and the retrieval suite records. Each
// family's trace names files that the retrieval fixture repository creates.
func seededFamilies() []family {
	return []family{
		{
			label: "go-panic-index", title: "parse panics on index out of range in internal/app/parse.go",
			cause:    "header parser indexes split fields without checking the count when the input has fewer fields",
			fix:      "bounds check added before indexing the split fields in parse",
			files:    []string{"internal/app/parse.go", "internal/app/run.go", "cmd/app/main.go"},
			rootSlot: true, addrSlot: true, gidSlot: true, render: goPanicIndex,
		},
		{
			label: "go-panic-nilmap", title: "cache Put writes to a nil map on first use",
			cause:    "cache value built without its map on the lazy initialization path",
			fix:      "initialize the map in the constructor before the first Put",
			files:    []string{"internal/cache/cache.go", "internal/app/run.go", "cmd/app/main.go"},
			rootSlot: true, addrSlot: true, gidSlot: true, render: goPanicNilMap,
		},
		{
			label: "go-panic-invariant", title: "ledger Post panics when the balance goes negative",
			cause:    "posting path checks the balance after the write instead of before it",
			fix:      "reject the posting before applying it when the balance would go negative",
			files:    []string{"internal/ledger/post.go", "internal/app/run.go"},
			rootSlot: true, addrSlot: true, gidSlot: true, render: goPanicInvariant,
		},
		{
			label: "go-nil-deref", title: "Service.Lookup dereferences a nil store after a failed open",
			cause:    "open error is logged but the store pointer is still used by the caller",
			fix:      "return the open error before the store is used",
			files:    []string{"internal/engine/lookup.go", "cmd/app/main.go"},
			rootSlot: true, addrSlot: true, gidSlot: true, render: goNilDeref,
		},
		{
			label: "go-race-counter", title: "counter bump races with read in the start path",
			cause:    "counter is read by the reporter goroutine without the lock the writer holds",
			fix:      "guard the counter with its mutex on both the write and the read",
			files:    []string{"internal/app/counter.go", "internal/app/start.go"},
			rootSlot: true, addrSlot: true, gidSlot: true, render: goRaceCounter,
		},
		{
			label: "go-test-failure", title: "TestParseHeader expects three fields and the parser returns four",
			cause:  "trailing separator produces an empty fourth field that the test does not expect",
			fix:    "strip the trailing separator before counting fields",
			files:  []string{"internal/app/parse.go", "internal/app/parse_test.go"},
			render: goTestFailure,
		},
		{
			label: "go-build-failure", title: "parse.go uses strconv without importing it",
			cause:  "import removed while the conversion helper was moved to another file",
			fix:    "add the strconv import back to parse.go",
			files:  []string{"internal/app/parse.go"},
			render: goBuildFailure,
		},
		{
			label: "go-compile-plain", title: "round receives an int amount where float64 is required",
			cause:  "amount type changed to int while the rounding call still expects a float",
			fix:    "convert the amount to float64 before calling round",
			files:  []string{"internal/ledger/post.go"},
			render: goCompilePlain,
		},
		{
			label: "rustc-borrow", title: "value moved into the writer before its final use",
			cause:  "buffer moved into the writer thread and then read on the main thread",
			fix:    "clone the buffer before moving it into the writer",
			files:  []string{"src/main.rs"},
			render: rustcBorrow,
		},
		{
			label: "rustc-mismatch", title: "counter width mismatch in the library accumulator",
			cause:  "accumulator narrowed to u32 while callers still pass u64 totals",
			fix:    "widen the accumulator to u64",
			files:  []string{"src/lib.rs"},
			render: rustcMismatch,
		},
		{
			label: "sarif-deprecated", title: "strings.Title is deprecated in the title helper",
			cause:  "title helper still uses the deprecated Unicode-unaware function",
			fix:    "replace strings.Title with cases.Title",
			files:  []string{"internal/text/title.go"},
			render: sarifDeprecated,
		},
		{
			label: "sarif-gosec", title: "file path built from a variable in the read helper",
			cause:  "read helper opens a path joined from request input without checking its base",
			fix:    "validate the path stays under the base directory before opening it",
			files:  []string{"internal/fs/read.go"},
			render: sarifGosec,
		},
		{
			label: "ts-paren", title: "string assigned to a numeric field in the app module",
			cause:  "form value is passed through without parsing it to a number",
			fix:    "parse the form value to a number before assignment",
			files:  []string{"src/app.ts"},
			render: tsParen,
		},
		{
			label: "ts-pretty", title: "api module import path is missing the types file",
			cause:  "relative import points at a directory that has no types module",
			fix:    "correct the relative import of the types module",
			files:  []string{"web/src/api.ts"},
			render: tsPretty,
		},
		{
			label: "py-valueerror", title: "worker parse fails on non-numeric input",
			cause:    "input is converted with int before its format is checked",
			fix:      "validate the input format before the integer conversion",
			files:    []string{"worker.py", "parse.py"},
			rootSlot: true, render: pyValueError,
		},
		{
			label: "py-keyerror", title: "export region lookup raises KeyError for legacy rows",
			cause:    "legacy rows have no region key and the export indexes the dict directly",
			fix:      "read the region with a default when the key is absent",
			files:    []string{"api/export.py"},
			rootSlot: true, render: pyKeyError,
		},
		{
			label: "node-typeerror", title: "cart loader reads id from an undefined session item",
			cause:    "session cart item is undefined when the session expires during the request",
			fix:      "guard the session item before reading its id",
			files:    []string{"src/cart.js", "src/routes.js"},
			rootSlot: true, render: nodeTypeError,
		},
	}
}

// distractorFamilies returns n more recorded Go nil-dereference cards in separate packages. They fill the store to
// the size of a real repository, so that document-frequency pruning and ranking operate on realistic counts.
func distractorFamilies(n int) []family {
	out := make([]family, 0, n)
	for i := range n {
		pkg := fmt.Sprintf("svc%02d", i)
		file := "internal/" + pkg + "/handler.go"
		out = append(out, family{
			label:    "distractor-" + pkg,
			title:    fmt.Sprintf("Serve dereferences a nil session in %s", file),
			cause:    "request session is optional on this route and the handler reads it unconditionally",
			fix:      "check the session for nil before the handler reads it",
			files:    []string{file, "cmd/app/main.go"},
			rootSlot: true, addrSlot: true, gidSlot: true,
			render: func(v variant) string { return goNilDerefIn(v, pkg, i) },
		})
	}
	return out
}

// unseenFamilies returns failures that no card in the store describes. Their packages, files, and messages are not
// in the seeded families, so every lookup for them should return nothing.
func unseenFamilies() []family {
	return []family{
		{label: "billing-nil-invoice", render: goNilInvoice},
		{label: "billing-test-rounding", render: goTestRounding},
		{label: "web-implicit-any", render: tsImplicitAny},
		{label: "jobs-zero-division", render: pyZeroDivision},
		{label: "ledger-no-method", render: rustcNoMethod},
		{label: "reports-sql-rule", render: sarifSQL},
		{label: "middleware-reference", render: nodeReferenceError},
		{label: "billing-cli-arguments", render: goCompileBilling},
		{label: "reports-race-cache", render: goRaceReports},
		{label: "makefile-integration", render: makeUnstructured},
	}
}

// fixtureFiles returns the file contents that the retrieval fixture repository commits, keyed by path. Contents are
// placeholders: the grounding gate only checks that the files exist and hashes their bytes.
func fixtureFiles(families []family) map[string]string {
	files := make(map[string]string)
	for _, f := range families {
		for _, rel := range f.files {
			files[rel] = "fixture source for a recorded failure\n"
		}
	}
	return files
}

// goPanicIndex renders a Go runtime panic for an index outside a slice.
func goPanicIndex(v variant) string {
	index, length := 5, 3
	if v.wording == 1 {
		index, length = 9, 4
	}
	return stampLine(v) + fmt.Sprintf(`panic: runtime error: index out of range [%d] with length %d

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
`, index, length, v.gid, v.addr, v.root, v.line, v.root, v.addr, v.root)
}

// goPanicNilMap renders a Go runtime panic for a write to a nil map.
func goPanicNilMap(v variant) string {
	return stampLine(v) + fmt.Sprintf(`panic: assignment to entry in nil map

goroutine %d [running]:
example.com/app/internal/cache.(*Cache).Put(0x%s, {0x0?, 0x0?}, 0x2a)
	%s/internal/cache/cache.go:%d +0x%s
example.com/app/internal/app.Run()
	%s/internal/app/run.go:12 +0x1d
main.main()
	%s/cmd/app/main.go:9 +0x25
exit status 2
`, v.gid, v.addr, v.root, v.line, v.addr, v.root, v.root)
}

// goPanicInvariant renders a Go panic raised by an application invariant.
func goPanicInvariant(v variant) string {
	return stampLine(v) + fmt.Sprintf(`panic: invariant violated: ledger balance is negative

goroutine %d [running]:
example.com/app/internal/ledger.(*Book).Post(0x%s, {0x9a0b20, 0xc000014090})
	%s/internal/ledger/post.go:%d +0x%s
example.com/app/internal/app.Run()
	%s/internal/app/run.go:12 +0x1d
exit status 2
`, v.gid, v.addr, v.root, v.line, v.addr, v.root)
}

// goNilDeref renders a Go nil pointer dereference with its signal line.
func goNilDeref(v variant) string {
	return stampLine(v) + fmt.Sprintf(`panic: runtime error: invalid memory address or nil pointer dereference
[signal SIGSEGV: segmentation violation code=0x1 addr=0x0 pc=0x%s]

goroutine %d [running]:
example.com/app/internal/engine.(*Service).Lookup(0xc000010000, {0x0, 0x0})
	%s/internal/engine/lookup.go:%d +0x%s
main.main()
	%s/cmd/app/main.go:9 +0x25
exit status 2
`, v.addr, v.gid, v.root, v.line, v.addr, v.root)
}

// goNilDerefIn renders a nil dereference in package svcNN, for the distractor cards.
func goNilDerefIn(v variant, pkg string, n int) string {
	return stampLine(v) + fmt.Sprintf(`panic: runtime error: invalid memory address or nil pointer dereference
[signal SIGSEGV: segmentation violation code=0x1 addr=0x0 pc=0x%s]

goroutine %d [running]:
example.com/app/internal/%s.(*Handler).Serve(0xc000010000, {0x0, 0x0})
	%s/internal/%s/handler.go:%d +0x%s
main.main()
	%s/cmd/app/main.go:9 +0x25
exit status 2
`, v.addr, v.gid, pkg, v.root, pkg, v.line+n, v.addr, v.root)
}

// goRaceCounter renders a Go data-race report with a write, a previous read, and the creating goroutine.
func goRaceCounter(v variant) string {
	return stampLine(v) + fmt.Sprintf(`==================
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
`, v.addr, v.gid, v.root, v.line, v.addr, v.gid+1, v.root, v.gid, v.root)
}

// goTestFailure renders a failing go test -json stream with one failing test and its assertion output.
func goTestFailure(v variant) string {
	got := 4
	if v.wording == 1 {
		got = 5
	}
	const pkg = "example.com/app/internal/app"
	return fmt.Sprintf(`{"Time":"%[1]s","Action":"run","Package":"%[2]s","Test":"TestParseHeader"}
{"Time":"%[1]s","Action":"output","Package":"%[2]s","Test":"TestParseHeader","Output":"=== RUN   TestParseHeader\n"}
{"Time":"%[1]s","Action":"output","Package":"%[2]s","Test":"TestParseHeader","Output":"    parse_test.go:%[3]d: want 3 got %[4]d\n"}
{"Time":"%[1]s","Action":"fail","Package":"%[2]s","Test":"TestParseHeader","Elapsed":0.01}
{"Time":"%[1]s","Action":"output","Package":"%[2]s","Output":"FAIL\n"}
{"Time":"%[1]s","Action":"fail","Package":"%[2]s","Elapsed":0.02}
`, v.stamp, pkg, v.line, got)
}

// goBuildFailure renders a go test -json stream for a package that does not compile.
func goBuildFailure(v variant) string {
	const pkg = "example.com/app/internal/app"
	return fmt.Sprintf(`{"Time":"%[1]s","Action":"start","Package":"%[2]s"}
{"Time":"%[1]s","Action":"output","Package":"%[2]s","Output":"# example.com/app/internal/app\n"}
{"Time":"%[1]s","Action":"output","Package":"%[2]s","Output":"internal/app/parse.go:%[3]d:2: undefined: strconv\n"}
{"Time":"%[1]s","Action":"fail","Package":"%[2]s","Elapsed":0.2}
`, v.stamp, pkg, v.line)
}

// goCompilePlain renders plain go build output for a type error.
func goCompilePlain(v variant) string {
	typ := "int"
	if v.wording == 1 {
		typ = "int64"
	}
	return stampLine(v) + fmt.Sprintf("# example.com/app/internal/ledger\n"+
		"internal/ledger/post.go:%d:14: cannot use amount (variable of type %s) as float64 value in argument to round\n"+
		"FAIL\texample.com/app/internal/ledger [build failed]\n", v.line, typ)
}

// rustcDiagnostic encodes one rustc error in its JSON message format.
func rustcDiagnostic(code, file string, line int, message, rendered string) string {
	return jsonLine(map[string]any{
		"$message_type": "diagnostic",
		"message":       message,
		"code":          map[string]any{"code": code, "explanation": nil},
		"level":         "error",
		"spans":         []any{map[string]any{"file_name": file, "line_start": line, "is_primary": true}},
		"children":      []any{},
		"rendered":      rendered,
	})
}

// rustcBorrow renders a rustc use-after-move error.
func rustcBorrow(v variant) string {
	name := "v"
	if v.wording == 1 {
		name = "buf"
	}
	msg := "borrow of moved value: " + tick + name + tick
	rendered := "error[E0382]: " + msg + "\n --> src/main.rs:" + strconv.Itoa(v.line) + ":20\n"
	return stampLine(v) + rustcDiagnostic("E0382", "src/main.rs", v.line, msg, rendered)
}

// rustcMismatch renders a rustc type mismatch.
func rustcMismatch(v variant) string {
	const msg = "mismatched types"
	rendered := "error[E0308]: " + msg + "\n --> src/lib.rs:" + strconv.Itoa(v.line) + ":9\n"
	return stampLine(v) + rustcDiagnostic("E0308", "src/lib.rs", v.line, msg, rendered)
}

// sarifLocation encodes one SARIF physical location.
func sarifLocation(uri string, line int) map[string]any {
	return map[string]any{"physicalLocation": map[string]any{
		"artifactLocation": map[string]any{"uri": uri},
		"region":           map[string]any{"startLine": line},
	}}
}

// sarifLog encodes one SARIF run with one result. The fingerprints are omitted when nil.
func sarifLog(startTime, ruleID, text, uri string, line int, fingerprints map[string]any) string {
	result := map[string]any{
		"ruleId":    ruleID,
		"message":   map[string]any{"text": text},
		"locations": []any{sarifLocation(uri, line)},
	}
	if fingerprints != nil {
		result["partialFingerprints"] = fingerprints
	}
	return jsonLine(map[string]any{
		"version": "2.1.0",
		"runs": []any{map[string]any{
			"invocations": []any{map[string]any{"startTimeUtc": startTime}},
			"tool":        map[string]any{"driver": map[string]any{"name": "scanner"}},
			"results":     []any{result},
		}},
	})
}

// sarifDeprecated renders a SARIF result whose tool supplies a line-independent partial fingerprint.
func sarifDeprecated(v variant) string {
	return sarifLog(v.stamp, "SA1019", "strings.Title has been deprecated", "internal/text/title.go", v.line,
		map[string]any{"primaryLocationLineHash": "9f2c:1"})
}

// sarifGosec renders a SARIF result without a tool fingerprint, so its identity is its message.
func sarifGosec(v variant) string {
	return sarifLog(v.stamp, "G304", "Potential file inclusion via variable", "internal/fs/read.go", v.line, nil)
}

// tsParen renders the parenthesized form of a TypeScript compiler error.
func tsParen(v variant) string {
	return stampLine(v) + fmt.Sprintf("src/app.ts(%d,5): error TS2322: Type 'string' is not assignable to type 'number'.\n", v.line)
}

// tsPretty renders the pretty-off form of a TypeScript compiler error.
func tsPretty(v variant) string {
	return stampLine(v) + fmt.Sprintf("web/src/api.ts:%d:23 - error TS2307: Cannot find module './types'.\n", v.line)
}

// pyValueError renders a Python traceback that ends in a ValueError.
func pyValueError(v variant) string {
	return stampLine(v) + fmt.Sprintf(`Traceback (most recent call last):
  File "%s/worker.py", line %d, in run
    return parse(data)
  File "%s/parse.py", line %d, in parse
    value = int(raw)
ValueError: bad input
`, v.root, v.line, v.root, v.line+6)
}

// pyKeyError renders a Python traceback that ends in a KeyError.
func pyKeyError(v variant) string {
	return stampLine(v) + fmt.Sprintf(`Traceback (most recent call last):
  File "%s/api/export.py", line %d, in export_region
    return rows[key]
KeyError: 'region'
`, v.root, v.line)
}

// nodeTypeError renders a Node.js stack for a TypeError.
func nodeTypeError(v variant) string {
	return stampLine(v) + fmt.Sprintf(`TypeError: Cannot read properties of undefined (reading 'id')
    at loadCart (%s/src/cart.js:%d:22)
    at handler (%s/src/routes.js:8:5)
`, v.root, v.line, v.root)
}

// goNilInvoice renders an unseen nil dereference in another package.
func goNilInvoice(v variant) string {
	return stampLine(v) + fmt.Sprintf(`panic: runtime error: invalid memory address or nil pointer dereference
[signal SIGSEGV: segmentation violation code=0x1 addr=0x18 pc=0x%s]

goroutine %d [running]:
example.com/app/internal/billing.(*Invoice).Total(0x0)
	%s/internal/billing/invoice.go:%d +0x%s
example.com/app/internal/billing.Rollup(...)
	%s/internal/billing/rollup.go:71 +0x2c
exit status 2
`, v.addr, v.gid, v.root, v.line, v.addr, v.root)
}

// goTestRounding renders an unseen failing assertion in a different package.
func goTestRounding(v variant) string {
	const pkg = "example.com/app/internal/billing"
	return fmt.Sprintf(`{"Time":"%[1]s","Action":"run","Package":"%[2]s","Test":"TestInvoiceRounding"}
{"Time":"%[1]s","Action":"output","Package":"%[2]s","Test":"TestInvoiceRounding","Output":"    invoice_test.go:%[3]d: want 10.5 got 10.49\n"}
{"Time":"%[1]s","Action":"fail","Package":"%[2]s","Test":"TestInvoiceRounding","Elapsed":0.01}
`, v.stamp, pkg, v.line)
}

// tsImplicitAny renders an unseen TypeScript implicit-any error.
func tsImplicitAny(v variant) string {
	return stampLine(v) + fmt.Sprintf("web/src/cart.ts(%d,9): error TS7006: Parameter 'item' implicitly has an 'any' type.\n", v.line)
}

// pyZeroDivision renders an unseen Python traceback for a division by zero.
func pyZeroDivision(v variant) string {
	return stampLine(v) + fmt.Sprintf(`Traceback (most recent call last):
  File "%s/jobs/billing_rollup.py", line %d, in rollup
    share = total / count
ZeroDivisionError: division by zero
`, v.root, v.line)
}

// rustcNoMethod renders an unseen rustc error for a missing method.
func rustcNoMethod(v variant) string {
	const msg = "no method named `flush` found for struct `LedgerWriter` in the current scope"
	rendered := "error[E0599]: " + msg + "\n --> crates/ledger/src/writer.rs:" + strconv.Itoa(v.line) + ":14\n"
	return stampLine(v) + rustcDiagnostic("E0599", "crates/ledger/src/writer.rs", v.line, msg, rendered)
}

// sarifSQL renders an unseen SARIF injection finding with no tool fingerprint.
func sarifSQL(v variant) string {
	return sarifLog(v.stamp, "CWE-89", "SQL query built from user input", "internal/reports/query.go", v.line, nil)
}

// nodeReferenceError renders an unseen Node.js ReferenceError.
func nodeReferenceError(v variant) string {
	return stampLine(v) + fmt.Sprintf(`ReferenceError: session is not defined
    at requireUser (%s/src/middleware/auth.js:%d:5)
`, v.root, v.line)
}

// goCompileBilling renders an unseen Go compile error in a command package.
func goCompileBilling(v variant) string {
	return stampLine(v) + fmt.Sprintf("# example.com/app/cmd/billing\n"+
		"cmd/billing/main.go:%d:9: too many arguments in call to newLedger\n", v.line)
}

// goRaceReports renders an unseen Go data-race report in a reports package.
func goRaceReports(v variant) string {
	return stampLine(v) + fmt.Sprintf(`==================
WARNING: DATA RACE
Read at 0x%s by goroutine %d:
  example.com/app/internal/reports.(*cache).get()
      %s/internal/reports/cache.go:%d +0x5c

Goroutine %d (running) created at:
  example.com/app/internal/reports.Warm()
      %s/internal/reports/warm.go:21 +0x3c
==================
`, v.addr, v.gid, v.root, v.line, v.gid+2, v.root)
}

// makeUnstructured renders an unseen build failure with no recognized structure.
func makeUnstructured(v variant) string {
	return stampLine(v) + fmt.Sprintf("make: *** [Makefile:%d: integration] Error 2\n", v.line)
}
