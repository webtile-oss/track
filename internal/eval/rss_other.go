//go:build !linux

package eval

// readRSSKiB reports that resident set size is not measured on this operating system. The harness reads it from
// /proc/self/status on Linux only.
func readRSSKiB() (kib int64, ok bool) {
	return 0, false
}
