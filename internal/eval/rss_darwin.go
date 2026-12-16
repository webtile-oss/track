//go:build darwin

package eval

import "syscall"

// readRSSKiB returns the peak resident set size of this process in KiB, from getrusage. macOS has no /proc, and
// getrusage reports the high-water mark in bytes, not the current size that the Linux reading gives. ok is false when
// the call fails.
func readRSSKiB() (kib int64, ok bool) {
	var ru syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &ru); err != nil {
		return 0, false
	}
	return ru.Maxrss / 1024, true
}
