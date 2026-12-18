package version

import "testing"

func TestInfoStringFormat(t *testing.T) {
	t.Parallel()

	info := Info{
		Version:   "v0.1.4",
		Commit:    "abc1234",
		Date:      "2026-12-18T16:00:00Z",
		GoVersion: "go1.27.5",
		Platform:  "windows/amd64",
	}
	want := "v0.1.4 (commit abc1234, built 2026-12-18T16:00:00Z, go1.27.5, windows/amd64)"
	if got := info.String(); got != want {
		t.Fatalf("String() = %q, want %q", got, want)
	}
}
