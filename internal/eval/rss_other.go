//go:build !linux && !darwin

package eval

// readRSSKiB reports that resident set size is not measured on this operating system. The harness reads it from
// /proc/self/status on Linux and from getrusage on macOS only.
func readRSSKiB() (kib int64, ok bool) {
	return 0, false
}
