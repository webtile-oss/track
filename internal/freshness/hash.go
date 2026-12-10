// Package freshness computes git-anchored freshness for Pattern Cards and runs the bounded git
// subprocesses shared by the miner and the engine. This file hashes anchored file content so that
// a card's recorded line hash can detect edits that git history does not show yet.
package freshness

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
)

// maxHashBytes bounds how much of a file ContentHash reads. Larger files hash to "".
const maxHashBytes = 4 << 20

// lineHashLen is the number of hexadecimal characters kept from the SHA-256 digest.
const lineHashLen = 16

// ContentHash returns the first 16 hexadecimal characters of the SHA-256 digest of the file at abs,
// computed after normalizing CRLF line endings to LF so that a checkout's line-ending mode does not
// change the hash. It returns "" when the file cannot be read or exceeds 4 MiB.
func ContentHash(abs string) string {
	f, err := os.Open(abs) //nolint:gosec // G304: ContentHash reads validated repository anchor files.
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, maxHashBytes+1))
	if err != nil || len(data) > maxHashBytes {
		return ""
	}
	sum := sha256.Sum256(bytes.ReplaceAll(data, []byte("\r\n"), []byte("\n")))
	return hex.EncodeToString(sum[:])[:lineHashLen]
}
