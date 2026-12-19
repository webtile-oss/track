package selfupdate

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/webtile-oss/track/internal/brand"
)

func TestEnvVarMatchesConfigVariable(t *testing.T) {
	t.Parallel()
	if EnvVar != brand.EnvVar("UPDATE_CHECK") {
		t.Fatalf("EnvVar = %q, want %q", EnvVar, brand.EnvVar("UPDATE_CHECK"))
	}
}

func TestResolveDefaultsOnAndHonoursEnvironment(t *testing.T) {
	t.Parallel()
	path := SettingPathIn(t.TempDir())

	got, err := Resolve("", path)
	if err != nil {
		t.Fatalf("Resolve default: %v", err)
	}
	if !got.On || got.Source != SourceDefault {
		t.Fatalf("default setting = %+v, want on with SourceDefault (on by default, notify only)", got)
	}

	if err := Write(path, true); err != nil {
		t.Fatalf("Write on: %v", err)
	}
	got, err = Resolve("", path)
	if err != nil || !got.On || got.Source != SourceFile {
		t.Fatalf("file setting = %+v, %v; want on from SourceFile", got, err)
	}

	got, err = Resolve("off", path)
	if err != nil || got.On || got.Source != EnvVar {
		t.Fatalf("env off must override file on: %+v, %v", got, err)
	}
	got, err = Resolve("on", SettingPathIn(t.TempDir()))
	if err != nil || !got.On || got.Source != EnvVar {
		t.Fatalf("env on must enable without a file: %+v, %v", got, err)
	}

	_, err = Resolve("maybe", path)
	if err == nil || !strings.Contains(err.Error(), EnvVar+" must be on or off") {
		t.Fatalf("invalid env value error = %v", err)
	}
}

func TestSettingReadWriteRemove(t *testing.T) {
	t.Parallel()
	path := SettingPathIn(t.TempDir())
	if !strings.HasSuffix(path, filepath.Join("webtile", "track", "update-check.json")) {
		t.Fatalf("setting path %q is not under webtile/track", path)
	}

	if err := Write(path, false); err != nil {
		t.Fatalf("Write: %v", err)
	}
	on, found, err := ReadSetting(path)
	if err != nil || !found || on {
		t.Fatalf("ReadSetting = %v, %v, %v; want off, found", on, found, err)
	}
	if runtimeHasPermissions() {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatalf("stat setting: %v", err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("setting mode = %v, want 0600", info.Mode().Perm())
		}
	}

	removed, err := Remove(path)
	if err != nil || !removed {
		t.Fatalf("Remove = %v, %v; want removed", removed, err)
	}
	removed, err = Remove(path)
	if err != nil || removed {
		t.Fatalf("second Remove = %v, %v; want not removed", removed, err)
	}
}

func TestSettingRejectsMalformedDocuments(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"missing enabled": `{}`,
		"null enabled":    `{"enabled": null}`,
		"unknown field":   `{"enabled": true, "extra": 1}`,
		"trailing data":   `{"enabled": true} {}`,
		"not json":        `enabled`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "update-check.json")
			if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
				t.Fatalf("write setting: %v", err)
			}
			_, found, err := ReadSetting(path)
			if err == nil || found {
				t.Fatalf("ReadSetting(%s) = found %v, err %v; want error", name, found, err)
			}
		})
	}
}

func TestSettingEmptyPathAndWriteErrors(t *testing.T) {
	t.Parallel()
	if on, found, err := ReadSetting(""); on || found || err != nil {
		t.Fatalf("ReadSetting(\"\") = %v, %v, %v; want no file", on, found, err)
	}
	if err := Write("", true); err == nil {
		t.Fatal("Write with empty path must fail")
	}
	if removed, err := Remove(""); removed || err != nil {
		t.Fatalf("Remove(\"\") = %v, %v", removed, err)
	}
	if SettingPathIn("") != "" || CachePathIn("") != "" {
		t.Fatal("empty config or cache directory must yield empty paths")
	}
}

func TestDescribeSource(t *testing.T) {
	t.Parallel()
	cases := map[UpdateCheckSetting]string{
		{On: true, Source: EnvVar}:      "set by " + EnvVar,
		{On: false, Source: SourceFile}: "set in the setting file",
		{Source: SourceDefault}:         "not set (default)",
	}
	for setting, want := range cases {
		if got := setting.DescribeSource(); got != want {
			t.Errorf("DescribeSource(%+v) = %q, want %q", setting, got, want)
		}
	}
}

func TestCacheRoundTripAndValidation(t *testing.T) {
	t.Parallel()
	path := CachePathIn(t.TempDir())
	if !strings.HasSuffix(path, filepath.Join("webtile", "track", "release-check.json")) {
		t.Fatalf("cache path %q is not under webtile/track", path)
	}
	if _, found, err := ReadCache(path); found || err != nil {
		t.Fatalf("missing cache = found %v, err %v", found, err)
	}

	checked := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	want := Cache{CheckedAt: checked, Latest: "v1.2.3", URL: "https://github.com/webtile-oss/track/releases/tag/v1.2.3"}
	if err := WriteCache(path, want); err != nil {
		t.Fatalf("WriteCache: %v", err)
	}
	got, found, err := ReadCache(path)
	if err != nil || !found {
		t.Fatalf("ReadCache = %v, %v", found, err)
	}
	if !got.CheckedAt.Equal(want.CheckedAt) || got.Latest != want.Latest || got.URL != want.URL {
		t.Fatalf("cache round trip = %+v, want %+v", got, want)
	}

	bad := want
	bad.URL = "https://evil.example.com/releases/tag/v1.2.3"
	if err := WriteCache(path, bad); err == nil {
		t.Fatal("WriteCache must refuse a non-GitHub release URL")
	}
	if err := os.WriteFile(path, []byte(`{"checked_at":"2026-05-01T12:00:00Z","latest":"dev","url":"x"}`), 0o600); err != nil {
		t.Fatalf("write corrupt cache: %v", err)
	}
	if _, found, err := ReadCache(path); found || err == nil {
		t.Fatalf("corrupt cache must be ignored with an error, got found=%v err=%v", found, err)
	}
}

func TestValidReleaseURLRules(t *testing.T) {
	t.Parallel()
	valid := "https://github.com/webtile-oss/track/releases/tag/v1.2.3"
	if !validReleaseURL(valid) {
		t.Fatalf("validReleaseURL(%q) = false", valid)
	}
	for _, raw := range []string{
		"",
		"http://github.com/webtile-oss/track/releases/tag/v1.2.3",
		"https://example.com/webtile-oss/track/releases/tag/v1.2.3",
		valid + "?x=1",
		valid + "#frag",
		"https://github.com/webtile-oss/track/releases/tag/v1.2.3%2F",
		"https://github.com/webtile-oss/track/releases/tag/latest",
		"https://github.com/webtile-oss/scrape/releases/tag/v1.2.3",
	} {
		if validReleaseURL(raw) {
			t.Errorf("validReleaseURL(%q) = true, want false", raw)
		}
	}
}

func TestManagedDetectsPackageManagers(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"/opt/homebrew/Cellar/webtile-track/1.0/bin/webtile-track":       "homebrew",
		`C:\Users\me\scoop\apps\webtile-track\current\webtile-track.exe`: "scoop",
		"/usr/bin/webtile-track":                         "system package manager",
		"/nix/store/abc-webtile-track/bin/webtile-track": "nix",
		"/snap/webtile-track/current/bin/webtile-track":  "snap",
		"/home/me/go/bin/webtile-track":                  "go install",
		"/home/me/.local/bin/webtile-track":              "",
		"/usr/local/bin/webtile-track":                   "",
	}
	for path, want := range cases {
		manager, _ := Managed(path, "linux")
		if manager != want {
			t.Errorf("Managed(%q) manager = %q, want %q", path, manager, want)
		}
	}
}

// runtimeHasPermissions reports whether the host enforces POSIX file modes that the tests can check.
func runtimeHasPermissions() bool {
	return os.PathSeparator == '/'
}
