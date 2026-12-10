package eval

import (
	"crypto/sha256"
	"encoding/hex"
	"math"
	"slices"
	"strings"
	"time"
)

// Ratio is a count of hits out of a total, with its value. A total of zero means that no case was measured, and
// its value is zero.
type Ratio struct {
	Hits  int     `json:"hits"`
	Total int     `json:"total"`
	Value float64 `json:"value"`
}

// newRatio returns hits out of total with the value hits/total.
func newRatio(hits, total int) Ratio {
	r := Ratio{Hits: hits, Total: total}
	if total > 0 {
		r.Value = float64(hits) / float64(total)
	}
	return r
}

// latencyStats summarizes timed samples with nearest-rank percentiles.
type latencyStats struct {
	p50us float64
	p99us float64
}

// summarize returns the p50 and p99 of samples in microseconds. It sorts samples in place. An empty slice yields zero.
func summarize(samples []time.Duration) latencyStats {
	if len(samples) == 0 {
		return latencyStats{}
	}
	slices.Sort(samples)
	return latencyStats{
		p50us: microseconds(samples[nearestRank(len(samples), 0.50)]),
		p99us: microseconds(samples[nearestRank(len(samples), 0.99)]),
	}
}

// nearestRank returns the zero-based index of the q quantile of n sorted samples.
func nearestRank(n int, q float64) int {
	rank := int(math.Ceil(q*float64(n))) - 1
	return min(max(rank, 0), n-1)
}

// microseconds converts d to fractional microseconds.
func microseconds(d time.Duration) float64 {
	return float64(d) / float64(time.Microsecond)
}

// digest returns the hexadecimal SHA-256 of the parts joined with NUL separators. It derives the synthetic fingerprints.
func digest(parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:])
}
