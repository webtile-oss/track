package cli

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/webtile-oss/track/internal/config"
	"github.com/webtile-oss/track/internal/selfupdate"
)

// TestDoctorReleaseCheckWarnsWhileAnUpdateIsAvailable checks the default (on), the warning while the cache names a
// newer release, and OK on the latest release.
func TestDoctorReleaseCheckWarnsWhileAnUpdateIsAvailable(t *testing.T) {
	dir := t.TempDir()
	setting := filepath.Join(dir, "update-check.json")
	cachePath := filepath.Join(dir, "release-check.json")
	prevPaths, prevVersion := releaseCheckPaths, doctorVersion
	releaseCheckPaths = func() (string, string, error) { return setting, cachePath, nil }
	t.Cleanup(func() { releaseCheckPaths, doctorVersion = prevPaths, prevVersion })

	doctorVersion = "v1.0.0"
	if got := checkUpdateCheck(config.Config{}); got.state != checkOK || !strings.HasPrefix(got.detail, "on (") {
		t.Fatalf("check without a cache = %+v, want OK and on by default", got)
	}
	if err := selfupdate.WriteCache(cachePath, selfupdate.Cache{CheckedAt: time.Now().UTC(), Latest: "v1.0.1", URL: "https://github.com/webtile-oss/track/releases/tag/v1.0.1"}); err != nil {
		t.Fatal(err)
	}
	got := checkUpdateCheck(config.Config{})
	if got.state != checkWarn || !strings.Contains(got.detail, "an update with bug fixes and new features is available: run webtile-track update") {
		t.Fatalf("check with a newer release = %+v, want WARN naming the update", got)
	}
	doctorVersion = "v1.0.1"
	if got := checkUpdateCheck(config.Config{}); got.state != checkOK {
		t.Fatalf("check on the latest release = %+v, want OK", got)
	}
}
