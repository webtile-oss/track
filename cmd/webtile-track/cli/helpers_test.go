package cli

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/webtile-oss/track/internal/brand"
	"github.com/webtile-oss/track/internal/config"
	"github.com/webtile-oss/track/internal/daemon"
	"github.com/webtile-oss/track/internal/model"
	"github.com/webtile-oss/track/internal/setup"
)

// fakeBackend implements model.Backend for CLI tests. Each method records its request under the mutex and returns
// the configured response, or a default success when none is configured. err, when set, fails every method.
type fakeBackend struct {
	mu sync.Mutex

	lookupReq   model.LookupRequest
	recordReq   model.RecordRequest
	feedbackReq model.FeedbackRequest
	inspectReq  model.InspectRequest
	precheckReq model.PrecheckRequest
	hookReqs    []model.HookEventRequest
	mineReq     model.MineRequest
	exportReq   model.ExportRequest
	importReq   model.ImportRequest
	statusReq   model.StatusRequest
	closed      bool

	lookupResp   *model.LookupResponse
	recordResp   *model.RecordResponse
	feedbackResp *model.FeedbackResponse
	inspectResp  *model.InspectResponse
	precheckResp *model.PrecheckResponse
	hookResp     *model.HookEventResponse
	hookFn       func(ctx context.Context, req model.HookEventRequest) (*model.HookEventResponse, error)
	mineResp     *model.MineResponse
	exportResp   *model.ExportResponse
	importResp   *model.ImportResponse
	statusResp   *model.StatusResponse
	err          error
}

var _ model.Backend = (*fakeBackend)(nil)

// locked runs fn while holding the backend mutex, so tests can read recorded requests safely.
func (f *fakeBackend) locked(fn func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn()
}

// Lookup records req and returns the configured lookup response.
func (f *fakeBackend) Lookup(_ context.Context, req model.LookupRequest) (*model.LookupResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lookupReq = req
	if f.err != nil {
		return nil, f.err
	}
	if f.lookupResp != nil {
		return f.lookupResp, nil
	}
	return &model.LookupResponse{Status: model.StatusNone, Advisory: true, ExecutedByServer: false}, nil
}

// Record records req and returns the configured record response.
func (f *fakeBackend) Record(_ context.Context, req model.RecordRequest) (*model.RecordResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.recordReq = req
	if f.err != nil {
		return nil, f.err
	}
	if f.recordResp != nil {
		return f.recordResp, nil
	}
	return &model.RecordResponse{ID: "pat_new", Tier: model.TierVerified}, nil
}

// Feedback records req and returns the configured feedback response.
func (f *fakeBackend) Feedback(_ context.Context, req model.FeedbackRequest) (*model.FeedbackResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.feedbackReq = req
	if f.err != nil {
		return nil, f.err
	}
	if f.feedbackResp != nil {
		return f.feedbackResp, nil
	}
	return &model.FeedbackResponse{CardID: req.CardID, WorkedCount: 1, WilsonScore: 0.5, Freshness: model.FreshnessFresh, Tier: model.TierVerified}, nil
}

// Inspect records req and returns the configured inspect response.
func (f *fakeBackend) Inspect(_ context.Context, req model.InspectRequest) (*model.InspectResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.inspectReq = req
	if f.err != nil {
		return nil, f.err
	}
	if f.inspectResp != nil {
		return f.inspectResp, nil
	}
	return &model.InspectResponse{}, nil
}

// Precheck records req and returns the configured precheck response.
func (f *fakeBackend) Precheck(_ context.Context, req model.PrecheckRequest) (*model.PrecheckResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.precheckReq = req
	if f.err != nil {
		return nil, f.err
	}
	if f.precheckResp != nil {
		return f.precheckResp, nil
	}
	return &model.PrecheckResponse{Status: model.StatusNone, Advisory: true}, nil
}

// HandleHookEvent records req. The hookFn hook, when set, runs without the mutex so it may block until the context
// ends. Otherwise the configured hook response, or a silent action, is returned.
func (f *fakeBackend) HandleHookEvent(ctx context.Context, req model.HookEventRequest) (*model.HookEventResponse, error) {
	f.mu.Lock()
	f.hookReqs = append(f.hookReqs, req)
	fn := f.hookFn
	resp, err := f.hookResp, f.err
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, req)
	}
	if err != nil {
		return nil, err
	}
	if resp != nil {
		return resp, nil
	}
	return &model.HookEventResponse{Action: "silent"}, nil
}

// Mine records req and returns the configured mine response.
func (f *fakeBackend) Mine(_ context.Context, req model.MineRequest) (*model.MineResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mineReq = req
	if f.err != nil {
		return nil, f.err
	}
	if f.mineResp != nil {
		return f.mineResp, nil
	}
	return &model.MineResponse{RepoID: "repo-1", CommitsScanned: 3, CardsCreated: 1}, nil
}

// Export records req and returns the configured export response.
func (f *fakeBackend) Export(_ context.Context, req model.ExportRequest) (*model.ExportResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.exportReq = req
	if f.err != nil {
		return nil, f.err
	}
	if f.exportResp != nil {
		return f.exportResp, nil
	}
	return &model.ExportResponse{RepoID: "repo-1"}, nil
}

// Import records req and returns the configured import response.
func (f *fakeBackend) Import(_ context.Context, req model.ImportRequest) (*model.ImportResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.importReq = req
	if f.err != nil {
		return nil, f.err
	}
	if f.importResp != nil {
		return f.importResp, nil
	}
	return &model.ImportResponse{RepoID: "repo-1", Stats: model.ImportStats{Imported: 2}}, nil
}

// Status records req and returns the configured status response.
func (f *fakeBackend) Status(_ context.Context, req model.StatusRequest) (*model.StatusResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.statusReq = req
	if f.err != nil {
		return nil, f.err
	}
	if f.statusResp != nil {
		return f.statusResp, nil
	}
	return &model.StatusResponse{
		Version:  "test",
		RepoID:   "repo-1",
		RepoRoot: "/repo",
		DBPath:   "/store/repo-1.db",
		Stats:    &model.StoreStats{TotalCards: 5, VerifiedCards: 2, DraftCards: 1, MinedCards: 2, StaleCards: 0},
	}, nil
}

// Close marks the backend closed.
func (f *fakeBackend) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed = true
	return nil
}

// syncBuffer is a bytes.Buffer safe for concurrent writes from daemon goroutines and reads from the test.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

// Write appends p under the mutex.
func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

// String returns the captured output under the mutex.
func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// standaloneDeps returns Deps whose local engine is backend.
func standaloneDeps(backend model.Backend) Deps {
	return Deps{NewLocalBackend: func(config.Config) (model.Backend, error) { return backend, nil }}
}

// testEnv returns a runEnv with empty stdin, discarded stdout, and stderr written to stderr. The environment is the
// process environment, which tests isolate with t.Setenv.
func testEnv(deps Deps, stderr io.Writer) runEnv {
	return runEnv{stdin: strings.NewReader(""), stdout: io.Discard, stderr: stderr, getenv: os.Getenv, deps: deps}
}

// runCLI runs the CLI with args and empty stdin, returning the exit code and captured output.
func runCLI(t *testing.T, deps Deps, args ...string) (int, string, string) {
	t.Helper()
	return runCLIWithStdin(t, "", deps, args...)
}

// runCLIWithStdin runs the CLI with args and stdin, returning the exit code and captured output.
func runCLIWithStdin(t *testing.T, stdin string, deps Deps, args ...string) (int, string, string) {
	t.Helper()
	var out, errOut syncBuffer
	code := Run(args, strings.NewReader(stdin), &out, &errOut, deps)
	return code, out.String(), errOut.String()
}

// isolateUserDirs points every user directory at a fresh temporary root, disables the release check, clears the
// brand connection variables, and makes any daemon spawn fail the test. Tests that connect to a daemon call it first.
func isolateUserDirs(t *testing.T) {
	t.Helper()
	root := t.TempDir()
	for _, name := range []string{"HOME", "XDG_CONFIG_HOME", "XDG_CACHE_HOME", "XDG_DATA_HOME", "XDG_RUNTIME_DIR", "LOCALAPPDATA"} {
		t.Setenv(name, root)
	}
	t.Setenv(brand.EnvVar("UPDATE_CHECK"), "off")
	t.Setenv(brand.EnvVar("SOCKET"), "")
	t.Setenv(brand.EnvVar("LISTEN"), "")
	t.Setenv(brand.EnvVar("AUTH_TOKEN"), "")
	t.Setenv(brand.EnvVar("DATA_DIR"), filepath.Join(root, "data"))
	spawnGuard(t)
}

// spawnGuard makes any unexpected daemon spawn fail the test, and restores the previous spawn hook on cleanup.
func spawnGuard(t *testing.T) {
	t.Helper()
	previous := daemonSpawn
	daemonSpawn = func(context.Context, string, []string, []string, string) error {
		t.Errorf("unexpected daemon spawn")
		return errors.New("daemon spawn disabled in tests")
	}
	t.Cleanup(func() { daemonSpawn = previous })
}

// overrideSetupEnv makes setup and doctor use env for the rest of the test.
func overrideSetupEnv(t *testing.T, env setup.Env) {
	t.Helper()
	previous := setupEnvFactory
	setupEnvFactory = func() setup.Env { return env }
	t.Cleanup(func() { setupEnvFactory = previous })
}

// fakeSetupEnv returns a setup.Env rooted in a temporary directory. No harness CLI is found on PATH, and every
// command run fails, so setup and doctor observe only the fake environment.
func fakeSetupEnv(t *testing.T, euid int) setup.Env {
	t.Helper()
	home := t.TempDir()
	return setup.Env{
		Home:          home,
		UserConfigDir: func() (string, error) { return filepath.Join(home, ".config"), nil },
		UserCacheDir:  func() (string, error) { return filepath.Join(home, ".cache"), nil },
		Cwd:           home,
		Getenv:        func(string) string { return "" },
		Environ:       func() []string { return nil },
		LookPath:      func(string) (string, error) { return "", exec.ErrNotFound },
		Executable:    func() (string, error) { return filepath.Join(home, "bin", brand.BinaryName), nil },
		Euid:          euid,
		OpenTerminal:  func() (io.ReadCloser, error) { return nil, errors.New("no terminal in tests") },
		Now:           time.Now,
		RunCommand: func(context.Context, string, string, []string, []string) (setup.CommandResult, error) {
			return setup.CommandResult{}, errors.New("harness commands are disabled in tests")
		},
	}
}

// startTestDaemon serves backend over loopback TCP on an ephemeral port. It returns the bound address and a channel
// that closes when Serve returns. The daemon stops when the test ends.
func startTestDaemon(t *testing.T, backend model.Backend) (string, <-chan struct{}) {
	t.Helper()
	// The daemon keeps its per-user token in the data directory, and a client finds that token through the same
	// environment, so the test points both at one fresh directory.
	dataDir := t.TempDir()
	t.Setenv(brand.EnvVar("DATA_DIR"), dataDir)
	srv, err := daemon.New(daemon.Options{
		Backend: backend,
		Version: "test",
		Listen:  "127.0.0.1:0",
		DataDir: dataDir,
		Logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("daemon.New: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		_ = srv.Serve(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-finished:
		case <-time.After(10 * time.Second):
			t.Error("test daemon did not stop")
		}
	})
	return srv.TCPAddr(), finished
}

// freeTCPAddr returns a loopback address with no listener, for "daemon not running" cases.
func freeTCPAddr(t *testing.T) string {
	t.Helper()
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	addr := ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatalf("close listener: %v", err)
	}
	return addr
}

// socketDir returns a short private directory for Unix socket paths. t.TempDir embeds the test name, which can push
// the socket path past the sun_path limit, so this directory is named only by a short prefix under TMPDIR.
func socketDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "w") //nolint:usetesting // t.TempDir embeds the test name, which can push the Unix socket path past sun_path's 108-byte limit
	if err != nil {
		t.Fatalf("create socket directory: %v", err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Errorf("remove socket directory %q: %v", dir, err)
		}
	})
	if len(dir)+len("/s.sock") >= 100 {
		t.Fatalf("socket directory %q is too long for a Unix socket path", dir)
	}
	return dir
}

// waitFor polls cond until it reports true, failing the test after ten seconds.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}
