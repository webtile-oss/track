//go:build windows

package workdir

import (
	"fmt"
	"unicode/utf16"

	"golang.org/x/sys/windows"
)

// maxWorkingDirUnits is the first length, in UTF-16 code units, that Windows refuses as a working directory.
const maxWorkingDirUnits = 248

// shortPathBufferUnits holds the longest path Windows accepts, so GetShortPathName never needs a second call.
const shortPathBufferUnits = 32767

// Resolve returns dir when Windows can start program in it. A longer dir is replaced by its 8.3 short form when that is
// shorter than the limit. Otherwise Resolve returns an error that names the path length and the fix.
func Resolve(program, dir string) (string, error) {
	if unitLen(dir) < maxWorkingDirUnits {
		return dir, nil
	}
	if short, ok := shortForm(dir); ok && unitLen(short) < maxWorkingDirUnits {
		return short, nil
	}
	return "", fmt.Errorf("cannot start %s in %s: the path is %d characters and Windows cannot start a program in a folder longer than %d characters; move the workspace to a shorter path (for example with subst)", program, dir, unitLen(dir), maxWorkingDirUnits-1)
}

// unitLen returns the length of s in UTF-16 code units, which is how Windows counts path length.
func unitLen(s string) int {
	return len(utf16.Encode([]rune(s)))
}

// shortForm returns the 8.3 short form of dir, and false when the volume has none or the lookup fails.
func shortForm(dir string) (string, bool) {
	in, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return "", false
	}
	buf := make([]uint16, shortPathBufferUnits)
	n, err := windows.GetShortPathName(in, &buf[0], uint32(len(buf)))
	if err != nil || n == 0 || int(n) >= len(buf) {
		return "", false
	}
	return windows.UTF16ToString(buf[:n]), true
}
