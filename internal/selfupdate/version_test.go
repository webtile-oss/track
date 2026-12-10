package selfupdate

import "testing"

func TestCompareVersions(t *testing.T) {
	t.Parallel()
	cases := []struct {
		current, candidate string
		cmp                int
		ok                 bool
	}{
		{"v1.2.3", "v1.2.4", -1, true},
		{"1.2.3", "v1.2.3", 0, true},
		{"v1.10.0", "v1.9.9", 1, true},
		{"v2.0.0", "v1.99.99", 1, true},
		{"dev", "v1.2.3", 0, false},
		{"v1.2.3", "v1.2.3-rc1", 0, false},
		{"v1.2", "v1.2.3", 0, false},
		{"v1.2.x", "v1.2.3", 0, false},
		{"v1.-2.3", "v1.2.3", 0, false},
	}
	for _, tc := range cases {
		cmp, ok := CompareVersions(tc.current, tc.candidate)
		if cmp != tc.cmp || ok != tc.ok {
			t.Errorf("CompareVersions(%q, %q) = %d, %v; want %d, %v", tc.current, tc.candidate, cmp, ok, tc.cmp, tc.ok)
		}
	}
}

func TestIsReleaseVersion(t *testing.T) {
	t.Parallel()
	if !IsReleaseVersion("v0.1.0") || !IsReleaseVersion("0.1.0") {
		t.Fatal("stable versions must be release versions")
	}
	for _, v := range []string{"dev", "unknown", "abc1234", "v1.0.0-beta"} {
		if IsReleaseVersion(v) {
			t.Errorf("IsReleaseVersion(%q) = true, want false", v)
		}
	}
}
