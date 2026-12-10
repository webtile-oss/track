package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/webtile-oss/track/internal/brand"
	"github.com/webtile-oss/track/internal/config"
)

// autostartHelperVariable marks the child process of TestAutostartChildResolvesInheritedDataDir.
const autostartHelperVariable = "WEBTILE_TRACK_TEST_AUTOSTART_HELPER"

// TestDaemonEnvPreservesTrackSettingsAndDropsSecrets checks that an auto-started daemon inherits the WEBTILE_TRACK_*
// settings of its caller, while the inherited auth token and unrelated brand variables stay out. An explicit override
// replaces an inherited entry of the same name.
func TestDaemonEnvPreservesTrackSettingsAndDropsSecrets(t *testing.T) {
	t.Parallel()

	inherited := []string{
		"PATH=/usr/bin",
		brand.EnvVar("DATA_DIR") + "=/parent/data",
		brand.EnvVar("LOG_LEVEL") + "=debug",
		brand.EnvVar("DAEMON_IDLE") + "=2m",
		brand.EnvVar("MAX_LOOKUP_CARDS") + "=5",
		brand.EnvVar("UPDATE_CHECK") + "=off",
		brand.EnvVar("HOOK_TIMEOUT") + "=2s",
		brand.EnvVar("AUTH_TOKEN") + "=inherited-secret",
		"WEBTILE_FOCUS_LOG_LEVEL=debug",
	}
	overrides := []string{brand.EnvVar("AUTH_TOKEN") + "=explicit-token"}
	want := []string{
		"PATH=/usr/bin",
		brand.EnvVar("DATA_DIR") + "=/parent/data",
		brand.EnvVar("LOG_LEVEL") + "=debug",
		brand.EnvVar("DAEMON_IDLE") + "=2m",
		brand.EnvVar("MAX_LOOKUP_CARDS") + "=5",
		brand.EnvVar("UPDATE_CHECK") + "=off",
		brand.EnvVar("HOOK_TIMEOUT") + "=2s",
		brand.EnvVar("AUTH_TOKEN") + "=explicit-token",
	}
	if got := daemonEnv(inherited, overrides); !slices.Equal(got, want) {
		t.Errorf("daemonEnv() = %v, want %v", got, want)
	}
}

// TestAutostartHelperProcess is the child side of TestAutostartChildResolvesInheritedDataDir. It reports the data
// directory that a daemon started with this environment resolves, exactly as serve does.
func TestAutostartHelperProcess(t *testing.T) {
	if os.Getenv(autostartHelperVariable) != "1" {
		t.Skip("runs only as the child of TestAutostartChildResolvesInheritedDataDir")
	}
	cfg, err := config.FromEnv(os.Getenv)
	if err != nil {
		t.Fatalf("FromEnv: %v", err)
	}
	dir, err := cfg.ResolveDataDir(os.Getenv)
	if err != nil {
		t.Fatalf("ResolveDataDir: %v", err)
	}
	_, _ = fmt.Fprintf(os.Stdout, "resolved-data-dir=%s\n", dir)
}

// TestAutostartChildResolvesInheritedDataDir starts a real child process with the command an auto-started daemon
// uses, and checks that the child resolves the WEBTILE_TRACK_DATA_DIR of its caller. Without it, the auto-started
// daemon would store its cards and its per-user token in a different directory from the one the caller reads.
func TestAutostartChildResolvesInheritedDataDir(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "custom-data")
	t.Setenv(brand.EnvVar("DATA_DIR"), dataDir)

	cmd := daemonCommand(os.Args[0], []string{"-test.run=^TestAutostartHelperProcess$"},
		[]string{autostartHelperVariable + "=1"}, t.TempDir())
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("helper child: %v\n%s", err, out)
	}
	want := "resolved-data-dir=" + dataDir
	if !strings.Contains(string(out), want) {
		t.Fatalf("child output lacks %q:\n%s", want, out)
	}
}

// TestEnsureRunningAuthenticatesTCPDaemonViaChallenge checks that a TCP probe never sends the Bearer token on
// /healthz, challenges the server with a fresh nonce, and accepts a daemon that returns a valid HMAC proof.
func TestEnsureRunningAuthenticatesTCPDaemonViaChallenge(t *testing.T) {
	t.Parallel()

	dataDir := t.TempDir()
	token, err := LoadOrCreateToken(dataDir)
	if err != nil {
		t.Fatalf("LoadOrCreateToken: %v", err)
	}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != healthzPath {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.Header.Get("Authorization") != "" {
			t.Error("TCP /healthz probe must not send Authorization header")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		nonce := r.URL.Query().Get("nonce")
		if !healthzNoncePattern.MatchString(nonce) {
			t.Errorf("TCP /healthz probe sent invalid nonce %q", nonce)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(HealthResponse{
			OK:        true,
			Service:   brand.BinaryName,
			Version:   "5.0.0",
			AuthProof: healthzProof(token, nonce),
		})
	}))
	t.Cleanup(ts.Close)

	dir := t.TempDir()
	ep, err := EnsureRunning(t.Context(), EnsureOptions{
		ListenAddr:  ts.Listener.Addr().String(),
		DataDir:     dataDir,
		LockPath:    filepath.Join(dir, "run", "daemon.lock"),
		LogPath:     filepath.Join(dir, "daemon.log"),
		Exe:         "/fake/webtile-track",
		WaitTimeout: 2 * time.Second,
		Spawn: func(context.Context, string, []string, []string, string) error {
			t.Error("EnsureRunning spawned a daemon although the authenticated probe succeeds")
			return nil
		},
		Logger: discardLogger(),
	})
	if err != nil {
		t.Fatalf("EnsureRunning: %v", err)
	}
	if ep.Started || ep.Version != "5.0.0" {
		t.Fatalf("endpoint = %+v, want the running daemon at version 5.0.0", ep)
	}
}
