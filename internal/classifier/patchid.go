// Package classifier classifies fix diffs and tool-suggested fixes into deterministic categories,
// separates production from test changes, drops noise hunks, and computes a stable patch identity
// without spawning git. This file computes the stable patch identity.
package classifier

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
)

// stablePatchID hashes the kept hunks the way `git patch-id --stable` does: each file contributes its
// path, and each body line contributes its prefix character and its content with white space removed.
// Hunk headers, their line numbers and context text, index lines, and "\ No newline" markers are not
// hashed, so a change keeps its identity when it moves to other line numbers or lands in another hunk
// position. A file rename changes the path and therefore the identity.
func stablePatchID(files []keptFile) string {
	h := sha256.New()
	for _, f := range files {
		writeLine(h, "file "+f.path)
		for _, hk := range f.hunks {
			for _, body := range hk.body {
				writeLine(h, normalizeBody(body))
			}
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

// normalizeBody keeps the leading prefix character and strips white space from the content.
// Body lines always carry a prefix character, so line[:1] is safe.
func normalizeBody(line string) string {
	return line[:1] + stripSpace(line[1:])
}

func writeLine(w io.Writer, s string) {
	_, _ = io.WriteString(w, s+"\n")
}
