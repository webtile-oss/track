package daemon

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/webtile-oss/track/internal/terr"
)

func TestLoadOrCreateTokenCreatesPrivateDirectoryAndFile(t *testing.T) {
	t.Parallel()

	dataDir := filepath.Join(t.TempDir(), "nested", "track")
	token, err := LoadOrCreateToken(dataDir)
	if err != nil {
		t.Fatalf("LoadOrCreateToken: %v", err)
	}
	if !tokenPattern.MatchString(token) {
		t.Fatalf("token %q is not 64 lowercase hex characters", token)
	}
	if runtime.GOOS == "windows" {
		return
	}
	dirInfo, err := os.Stat(dataDir)
	if err != nil {
		t.Fatalf("stat token directory: %v", err)
	}
	if perm := dirInfo.Mode().Perm(); perm != 0o700 {
		t.Errorf("token directory mode = %04o, want 0700", perm)
	}
	fileInfo, err := os.Stat(filepath.Join(dataDir, tokenFileName))
	if err != nil {
		t.Fatalf("stat token file: %v", err)
	}
	if perm := fileInfo.Mode().Perm(); perm != 0o600 {
		t.Errorf("token file mode = %04o, want 0600", perm)
	}
}

func TestLoadOrCreateTokenIsStableAcrossCalls(t *testing.T) {
	t.Parallel()

	dataDir := t.TempDir()
	first, err := LoadOrCreateToken(dataDir)
	if err != nil {
		t.Fatalf("first LoadOrCreateToken: %v", err)
	}
	second, err := LoadOrCreateToken(dataDir)
	if err != nil {
		t.Fatalf("second LoadOrCreateToken: %v", err)
	}
	if first != second {
		t.Fatalf("token changed between calls: %q then %q", first, second)
	}
}

// TestLoadOrCreateTokenConcurrentFirstStartAgrees checks that racing first starts settle on one token: the O_EXCL
// creator wins, and every other caller reads the winner's file.
func TestLoadOrCreateTokenConcurrentFirstStartAgrees(t *testing.T) {
	t.Parallel()

	dataDir := t.TempDir()
	const callers = 16
	tokens := make([]string, callers)
	errs := make([]error, callers)
	var wg sync.WaitGroup
	for i := range callers {
		wg.Go(func() {
			tokens[i], errs[i] = LoadOrCreateToken(dataDir)
		})
	}
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Fatalf("caller %d: %v", i, err)
		}
		if tokens[i] != tokens[0] {
			t.Fatalf("caller %d got %q, caller 0 got %q", i, tokens[i], tokens[0])
		}
	}
}

func TestLoadOrCreateTokenReadsExistingTokenFile(t *testing.T) {
	t.Parallel()

	dataDir := t.TempDir()
	const existing = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	if err := os.WriteFile(filepath.Join(dataDir, tokenFileName), []byte(existing+"\n"), 0o600); err != nil {
		t.Fatalf("write token file: %v", err)
	}
	token, err := LoadOrCreateToken(dataDir)
	if err != nil {
		t.Fatalf("LoadOrCreateToken: %v", err)
	}
	if token != existing {
		t.Fatalf("token = %q, want the existing %q", token, existing)
	}
}

func TestLoadOrCreateTokenRefusesMalformedToken(t *testing.T) {
	t.Parallel()

	dataDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dataDir, tokenFileName), []byte("not-a-token\n"), 0o600); err != nil {
		t.Fatalf("write token file: %v", err)
	}
	_, err := LoadOrCreateToken(dataDir)
	if err == nil || !strings.Contains(err.Error(), "remove it to generate a new one") {
		t.Fatalf("LoadOrCreateToken on a malformed token = %v, want a refusal that names the remedy", err)
	}
}

func TestLoadOrCreateTokenRefusesGroupOrWorldReadableFile(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("POSIX mode bits do not apply on Windows")
	}

	dataDir := t.TempDir()
	const token = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	path := filepath.Join(dataDir, tokenFileName)
	if err := os.WriteFile(path, []byte(token+"\n"), 0o600); err != nil {
		t.Fatalf("write token file: %v", err)
	}
	if err := os.Chmod(path, 0o644); err != nil { //nolint:gosec // G302: the test makes the token group-readable on purpose.
		t.Fatalf("chmod token file: %v", err)
	}
	_, err := LoadOrCreateToken(dataDir)
	if err == nil || !strings.Contains(err.Error(), "must be 0600") {
		t.Fatalf("LoadOrCreateToken on a 0644 token file = %v, want a mode refusal", err)
	}
}

func TestLoadOrCreateTokenRequiresDirectory(t *testing.T) {
	t.Parallel()

	if _, err := LoadOrCreateToken(""); err == nil {
		t.Fatal("LoadOrCreateToken with an empty directory = nil error, want error")
	}
}

func TestResolveTCPTokenPrefersExplicitTokenWithoutTouchingDisk(t *testing.T) {
	t.Parallel()

	dataDir := t.TempDir()
	token, err := ResolveTCPToken("explicit-token", dataDir)
	if err != nil {
		t.Fatalf("ResolveTCPToken: %v", err)
	}
	if token != "explicit-token" {
		t.Fatalf("token = %q, want the explicit token", token)
	}
	if _, err := os.Stat(filepath.Join(dataDir, tokenFileName)); !os.IsNotExist(err) {
		t.Fatalf("an explicit token must not create the token file (stat err = %v)", err)
	}

	empty, err := ResolveTCPToken("", "")
	if err != nil || empty != "" {
		t.Fatalf("ResolveTCPToken with no token and no directory = %q, %v; want empty and nil", empty, err)
	}
}

func TestLoadOrCreateTokenUnwritableDirectoryIsDaemonUnavailable(t *testing.T) {
	t.Parallel()

	// A regular file in place of the data directory makes MkdirAll fail on every platform.
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatalf("write blocker file: %v", err)
	}
	_, err := LoadOrCreateToken(filepath.Join(blocker, "track"))
	code, ok := terr.CodeOf(err)
	if !ok || code != terr.CodeDaemonUnavailable {
		t.Fatalf("LoadOrCreateToken error code = %v (%v), want DAEMON_UNAVAILABLE", code, err)
	}
	if !strings.Contains(err.Error(), "daemon: create token directory") {
		t.Fatalf("LoadOrCreateToken error %q does not name the token directory", err)
	}
}
