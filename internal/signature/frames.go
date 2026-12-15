// Package signature derives deterministic failure fingerprints, anchors, and normalized signature
// lines from raw command output. This file models stack frames and the irrelevant-frame skip list.
package signature

import (
	"slices"
	"strings"
)

// frame is one normalized stack frame: a function identity plus a repository-relative source file.
// Line numbers and arguments are dropped so that frames compare equal across edits and runs.
type frame struct {
	// fn is the function identity, such as an import-qualified Go name or a Python qualname.
	fn string
	// file is the masked repository-relative source path, or empty when unknown.
	file string
	// symbol is the short anchor name, such as Store.Open.
	symbol string
	// inApp is false when the frame belongs to a runtime, standard library, or dependency.
	inApp bool
}

// defaultSkipFuncPrefixes lists function-name prefixes of runtime, test harness, and standard library frames.
var defaultSkipFuncPrefixes = []string{
	"runtime.", "runtime/", "testing.", "syscall.", "reflect.", "sync.", "time.", "os.", "io.",
	"fmt.", "net.", "net/", "bufio.", "context.", "database/", "encoding/", "errors.", "flag.",
	"log.", "sort.", "strconv.", "strings.", "unicode/", "internal/", "bytes.", "math.", "path/",
	"text/", "html/", "crypto/",
	"importlib.", "unittest.", "_pytest.", "pluggy.", "asyncio.", "threading.", "node:",
}

// defaultSkipExactFuncs lists function names that are runtime frames.
var defaultSkipExactFuncs = []string{"panic", "gopanic", "goexit"}

// defaultSkipPathParts lists source-path substrings of toolchains, dependency caches, and interpreters.
var defaultSkipPathParts = []string{
	"/usr/lib/", "/usr/local/go/", "/usr/share/", "/usr/libexec/", "/go/pkg/mod/", "/pkg/mod/",
	// Homebrew installs the Go standard library under its Cellar, on Apple silicon and on Intel Macs, and under
	// libexec/src wherever the Go root is relocated.
	"/opt/homebrew/Cellar/go/", "/usr/local/Cellar/go/", "/homebrew/Cellar/go/", "/libexec/src/",
	"/.cargo/registry/", "/.cargo/git/", "/.rustup/", "/rustc/", "/Library/Developer/",
	"site-packages", "dist-packages", "node_modules/", "node:internal", "<frozen ",
	"_testmain.go", "/go-build", "/lib/python",
}

// skipper decides which frames are irrelevant to the application.
type skipper struct {
	funcPrefixes []string
	pathParts    []string
}

// newSkipper merges caller-supplied patterns into the default skip list. Each pattern is used both
// as a function-name prefix and as a source-path substring.
func newSkipper(extra []string) skipper {
	sk := skipper{
		funcPrefixes: slices.Clone(defaultSkipFuncPrefixes),
		pathParts:    slices.Clone(defaultSkipPathParts),
	}
	for _, pattern := range extra {
		pattern = strings.TrimSpace(pattern)
		if pattern == "" {
			continue
		}
		sk.funcPrefixes = append(sk.funcPrefixes, pattern)
		sk.pathParts = append(sk.pathParts, pattern)
	}
	return sk
}

// skips reports whether a frame with function fn and raw (unmasked) source path rawFile is irrelevant.
func (s skipper) skips(fn, rawFile string) bool {
	if slices.Contains(defaultSkipExactFuncs, fn) {
		return true
	}
	for _, prefix := range s.funcPrefixes {
		if strings.HasPrefix(fn, prefix) {
			return true
		}
	}
	for _, part := range s.pathParts {
		if strings.Contains(rawFile, part) {
			return true
		}
	}
	return false
}

// newFrame builds a normalized frame from raw trace fields. The skip decision uses the raw path,
// because toolchain locations are absolute before masking.
func newFrame(fn, rawFile, symbol string, m masker, sk skipper) frame {
	_, rel := m.file(rawFile)
	return frame{
		fn:     fn,
		file:   rel,
		symbol: symbol,
		inApp:  !sk.skips(fn, rawFile),
	}
}

// frameKey is the identity item a frame contributes to fingerprints.
func (f frame) key() string {
	return "frame\x1f" + f.fn + "\x1f" + f.file
}
