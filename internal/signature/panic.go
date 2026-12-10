// Package signature derives deterministic failure fingerprints, anchors, and normalized signature
// lines from raw command output. This file parses Go panic and data-race traces with panicparse,
// and Python and Node.js stack traces with stdlib regular expressions.
package signature

import (
	"io"
	"regexp"
	"strings"

	"github.com/maruel/panicparse/v2/stack"
)

var (
	rePyFrame     = regexp.MustCompile(`^\s*File "(.+)", line \d+, in (.+)$`)
	rePyException = regexp.MustCompile(`^([A-Za-z_][\w.]*)(?:: .*)?$`)
	reNodeFrame   = regexp.MustCompile(`^\s+at (?:(.+?) \()?(.+?):\d+:\d+\)?$`)
)

// parseGoStack parses the first Go panic or data-race trace in text. A race report yields the frames
// of every goroutine it lists; a panic yields the frames of the crashing goroutine only.
// The returned kind is "race" or "panic". Files are never read: options leave path guessing off.
func parseGoStack(text string, m masker, sk skipper) (kind string, frames []frame, ok bool) {
	if !strings.Contains(text, "goroutine ") && !strings.Contains(text, "Goroutine ") && !strings.Contains(text, "DATA RACE") {
		return "", nil, false
	}
	snap, _, _ := stack.ScanSnapshot(strings.NewReader(text), io.Discard, &stack.Opts{})
	// A non-nil error alongside a snapshot reports a malformed tail after complete goroutines; the complete goroutines are kept.
	if snap == nil || len(snap.Goroutines) == 0 {
		return "", nil, false
	}

	goroutines := snap.Goroutines
	kind = "panic"
	if snap.IsRace() {
		kind = "race"
	} else {
		goroutines = firstGoroutine(snap.Goroutines)
	}
	for _, g := range goroutines {
		for _, c := range g.Stack.Calls {
			frames = append(frames, newFrame(c.Func.Complete, c.RemoteSrcPath, shortGoSymbol(c.Func.Name), m, sk))
		}
	}
	return kind, frames, len(frames) > 0
}

// firstGoroutine returns the goroutine marked First, which is the one that crashed, or the first goroutine when none is marked.
func firstGoroutine(goroutines []*stack.Goroutine) []*stack.Goroutine {
	for _, g := range goroutines {
		if g.First {
			return []*stack.Goroutine{g}
		}
	}
	return goroutines[:1]
}

// shortGoSymbol turns a panicparse method name such as "(*Store).Open" into "Store.Open".
func shortGoSymbol(name string) string {
	return strings.ReplaceAll(strings.ReplaceAll(name, "(*", ""), ")", "")
}

// parsePythonStack reads the frames of the first Python traceback and its exception line, which
// ends the traceback and is not a frame. The exception line is masked; it identifies the failure
// better than the traceback header.
func parsePythonStack(lines []string, m masker, sk skipper) (frames []frame, exception string, ok bool) {
	inTrace := false
	for _, line := range lines {
		if strings.HasPrefix(line, "Traceback (most recent call last):") {
			inTrace = true
			continue
		}
		if !inTrace {
			continue
		}
		if match := rePyFrame.FindStringSubmatch(line); match != nil {
			frames = append(frames, newFrame(match[2], match[1], match[2], m, sk))
			continue
		}
		if !strings.HasPrefix(line, " ") && rePyException.MatchString(line) {
			exception = strings.TrimSpace(m.line(line))
			break
		}
	}
	return frames, exception, len(frames) > 0
}

// parseNodeStack reads the frames of Node.js "    at fn (file:line:col)" lines.
func parseNodeStack(lines []string, m masker, sk skipper) ([]frame, bool) {
	var frames []frame
	for _, line := range lines {
		match := reNodeFrame.FindStringSubmatch(line)
		if match == nil {
			continue
		}
		fn := match[1]
		if fn == "" {
			fn = "<anonymous>"
		}
		frames = append(frames, newFrame(fn, match[2], fn, m, sk))
	}
	return frames, len(frames) > 0
}
