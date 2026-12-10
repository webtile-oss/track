package eval

import (
	"os"
	"strconv"
	"strings"
)

// readRSSKiB returns the resident set size of this process in KiB, from the VmRSS line of /proc/self/status. ok is
// false when the line cannot be read or parsed.
func readRSSKiB() (kib int64, ok bool) {
	data, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return 0, false
	}
	for line := range strings.SplitSeq(string(data), "\n") {
		rest, found := strings.CutPrefix(line, "VmRSS:")
		if !found {
			continue
		}
		fields := strings.Fields(rest)
		if len(fields) == 0 {
			return 0, false
		}
		v, err := strconv.ParseInt(fields[0], 10, 64)
		if err != nil {
			return 0, false
		}
		return v, true
	}
	return 0, false
}
