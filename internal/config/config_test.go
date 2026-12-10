package config

import (
	"path/filepath"
	"testing"
	"time"
)

func TestDefaultAndFromEnv(t *testing.T) {
	cfg := Default()
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Default().Validate() failed: %v", err)
	}
	if DefaultListenAddr != "127.0.0.1:4245" {
		t.Fatalf("unexpected default listen addr: %q", DefaultListenAddr)
	}

	env := map[string]string{
		"WEBTILE_TRACK_LOG_LEVEL":        "debug",
		"WEBTILE_TRACK_DATA_DIR":         filepath.Join(t.TempDir(), "custom-track"),
		"WEBTILE_TRACK_DAEMON_IDLE":      "10m",
		"WEBTILE_TRACK_MAX_LOOKUP_CARDS": "5",
		"WEBTILE_TRACK_UPDATE_CHECK":     "off",
	}
	got, err := FromEnv(func(k string) string { return env[k] })
	if err != nil {
		t.Fatalf("FromEnv() failed: %v", err)
	}
	if got.LogLevel != "debug" || got.DaemonIdleTimeout != 10*time.Minute || got.MaxLookupCards != 5 {
		t.Fatalf("unexpected FromEnv config: %+v", got)
	}

	dir, err := got.ResolveDataDir(func(k string) string { return env[k] })
	if err != nil {
		t.Fatalf("ResolveDataDir failed: %v", err)
	}
	if dir != env["WEBTILE_TRACK_DATA_DIR"] {
		t.Fatalf("ResolveDataDir = %q, want %q", dir, env["WEBTILE_TRACK_DATA_DIR"])
	}
}

func TestValidateRejectsInvalid(t *testing.T) {
	cfg := Default()
	cfg.MaxLookupCards = 0
	if err := cfg.Validate(); err == nil {
		t.Fatalf("expected error for MaxLookupCards=0")
	}

	cfg = Default()
	cfg.LogLevel = "verbose"
	if err := cfg.Validate(); err == nil {
		t.Fatalf("expected error for invalid LogLevel")
	}
}
