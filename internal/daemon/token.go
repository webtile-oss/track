package daemon

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/webtile-oss/track/internal/terr"
)

// tokenFileName names the per-user Bearer token file inside the data directory.
const tokenFileName = "token"

// tokenBytes is the entropy of a generated token. It is hex-encoded, so the token is 64 characters long.
const tokenBytes = 32

// nonceBytes is the entropy of a /healthz server-authentication challenge nonce (32 hex chars).
const nonceBytes = 16

// healthzProofDomain separates /healthz challenge MACs from any other use of the Bearer token.
const healthzProofDomain = "webtile-track-healthz:"

// A first start creates the token file before writing it, so a concurrent reader can find it empty. The reader
// retries for at most tokenReadAttempts * tokenReadInterval before it reports the file as malformed.
const (
	tokenReadAttempts = 50
	tokenReadInterval = 10 * time.Millisecond
)

// tokenPattern matches a well-formed token file body: one lowercase hex token.
var tokenPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

// healthzNoncePattern accepts safe URL nonces for /healthz mutual server authentication.
var healthzNoncePattern = regexp.MustCompile(`^[0-9A-Za-z_-]{16,128}$`)

// healthzProof computes HMAC-SHA256(token, healthzProofDomain+nonce) hex-encoded so a TCP daemon can prove
// possession of the per-user token to clients without the client ever sending the token first.
func healthzProof(token, nonce string) string {
	mac := hmac.New(sha256.New, []byte(token))
	_, _ = mac.Write([]byte(healthzProofDomain))
	_, _ = mac.Write([]byte(nonce))
	return hex.EncodeToString(mac.Sum(nil))
}

// verifyHealthzProof reports whether proof matches healthzProof(token, nonce) in constant time.
func verifyHealthzProof(token, nonce, proof string) bool {
	if token == "" || !healthzNoncePattern.MatchString(nonce) || proof == "" {
		return false
	}
	expected := healthzProof(token, nonce)
	return subtle.ConstantTimeCompare([]byte(expected), []byte(proof)) == 1
}

// randomNonce returns a fresh random hex nonce for /healthz server authentication.
func randomNonce() (string, error) {
	raw := make([]byte, nonceBytes)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("daemon: generate challenge nonce: %w", err)
	}
	return hex.EncodeToString(raw), nil
}

// errTokenIncomplete reports a token file that does not hold a complete token yet. It is retried while another
// process is still writing the file.
var errTokenIncomplete = errors.New("daemon: token file is incomplete")

// LoadOrCreateToken returns the per-user Bearer token stored in dataDir/token, creating the token on first use.
// The directory is created with mode 0700 and the file with mode 0600. The file is created with O_EXCL, so
// concurrent first starts agree on one token: each process that loses the race reads the winner's file.
// Loopback TCP listeners of the daemon and their clients use this token when no explicit token is configured.
func LoadOrCreateToken(dataDir string) (string, error) {
	if dataDir == "" {
		return "", errors.New("daemon: token directory is not set")
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return "", terr.Wrap(terr.CodeDaemonUnavailable, "daemon: create token directory "+dataDir, err)
	}
	path := filepath.Join(dataDir, tokenFileName)
	token, err := createTokenFile(path)
	if err == nil {
		return token, nil
	}
	if !errors.Is(err, fs.ErrExist) {
		return "", err
	}
	return readTokenFile(path)
}

// ResolveTCPToken returns the Bearer token for a TCP daemon. An explicit token wins. Otherwise the per-user token in
// dataDir is loaded, or created on first use. It returns "" when both are empty; only the unauthenticated
// GET /healthz probe succeeds then.
func ResolveTCPToken(explicit, dataDir string) (string, error) {
	if explicit != "" {
		return explicit, nil
	}
	if dataDir == "" {
		return "", nil
	}
	return LoadOrCreateToken(dataDir)
}

// createTokenFile writes a new random token to path. It fails with an error wrapping fs.ErrExist when path exists.
func createTokenFile(path string) (string, error) {
	raw := make([]byte, tokenBytes)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("daemon: generate token: %w", err)
	}
	token := hex.EncodeToString(raw)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // G304: path is the token file inside the data directory.
	if err != nil {
		return "", err
	}
	if _, err := f.WriteString(token + "\n"); err != nil {
		return "", failedTokenWrite(f, path, err)
	}
	if err := f.Sync(); err != nil {
		return "", failedTokenWrite(f, path, err)
	}
	if err := f.Close(); err != nil {
		return "", failedTokenWrite(nil, path, err)
	}
	return token, nil
}

// failedTokenWrite closes f when it is open, removes the partial token file, and wraps cause. A reader that raced the
// writer will then retry and create nothing itself.
func failedTokenWrite(f *os.File, path string, cause error) error {
	if f != nil {
		_ = f.Close()
	}
	_ = os.Remove(path)
	return fmt.Errorf("daemon: write token file %s: %w", path, cause)
}

// readTokenFile returns the token stored at path, retrying while another process completes the first write.
func readTokenFile(path string) (string, error) {
	for attempt := 1; ; attempt++ {
		token, err := loadTokenFile(path)
		if err == nil {
			return token, nil
		}
		if !errors.Is(err, errTokenIncomplete) {
			return "", err
		}
		if attempt >= tokenReadAttempts {
			return "", fmt.Errorf("daemon: token file %s holds no complete token; remove it to generate a new one", path)
		}
		time.Sleep(tokenReadInterval)
	}
}

// loadTokenFile reads one token file. It refuses symlinks, non-regular files, and files other users can read.
func loadTokenFile(path string) (string, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return "", fmt.Errorf("daemon: inspect token file %s: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("daemon: token file %s is not a regular file", path)
	}
	if err := checkPrivateFile(path, info); err != nil {
		return "", err
	}
	data, err := os.ReadFile(path) //nolint:gosec // G304: path is the token file inside the data directory.
	if err != nil {
		return "", fmt.Errorf("daemon: read token file %s: %w", path, err)
	}
	token := strings.TrimSpace(string(data))
	if !tokenPattern.MatchString(token) {
		return "", errTokenIncomplete
	}
	return token, nil
}
