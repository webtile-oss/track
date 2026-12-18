package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/webtile-oss/track/internal/brand"
	"github.com/webtile-oss/track/internal/model"
	"github.com/webtile-oss/track/internal/terr"
)

func TestIsLoopback(t *testing.T) {
	t.Parallel()

	cases := []struct {
		addr    string
		want    bool
		wantErr bool
	}{
		{"127.0.0.1:4245", true, false},
		{"127.0.1.1:8080", true, false},
		{"[::1]:4245", true, false},
		{"localhost:4245", true, false},
		{"LOCALHOST:4245", true, false},
		{"off", true, false},
		{"OFF", true, false},
		{"0.0.0.0:4245", false, false},
		{"[::]:4245", false, false},
		{":4245", false, false},
		{"192.168.1.5:4245", false, false},
		{"example.com:4245", false, false},
		{"not-a-hostport", false, true},
	}

	for _, tc := range cases {
		got, err := IsLoopback(tc.addr)
		if (err != nil) != tc.wantErr {
			t.Errorf("IsLoopback(%q) err = %v, wantErr = %v", tc.addr, err, tc.wantErr)
			continue
		}
		if got != tc.want {
			t.Errorf("IsLoopback(%q) = %v, want %v", tc.addr, got, tc.want)
		}
	}
}

func TestDefaultSocketPath(t *testing.T) {
	if runtime.GOOS == "windows" {
		if got := DefaultSocketPath(); got != "" {
			t.Errorf("DefaultSocketPath() on windows = %q, want empty", got)
		}
		return
	}

	runtimeDir := t.TempDir()
	t.Setenv("XDG_RUNTIME_DIR", runtimeDir)
	want := filepath.Join(runtimeDir, "webtile", "track", "daemon.sock")
	if len(want) <= MaxSocketPath(runtime.GOOS) {
		if got := DefaultSocketPath(); got != want {
			t.Errorf("DefaultSocketPath() with XDG_RUNTIME_DIR = %q, want %q", got, want)
		}
	}

	// Verify fallback order explicitly without depending on host /run/user/<uid>.
	env := socketEnv{
		goos:         "linux",
		getenv:       func(string) string { return "" },
		userCacheDir: func() (string, error) { return "/home/u/.cache", nil },
		tempDir:      func() string { return "/tmp" },
		uid:          1000,
		privateDir:   func(dir string) bool { return dir == "/run/user/1000" },
	}
	if got := defaultSocketPath(env); got != "/run/user/1000/webtile/track/daemon.sock" {
		t.Errorf("linux /run/user fallback = %q", got)
	}
	env.privateDir = func(string) bool { return false }
	if got := defaultSocketPath(env); got != "/home/u/.cache/webtile/track/daemon.sock" {
		t.Errorf("cache fallback = %q", got)
	}
	// Relative XDG_RUNTIME_DIR is ignored.
	env.getenv = func(string) string { return "relative/runtime/dir" }
	if got := defaultSocketPath(env); got != "/home/u/.cache/webtile/track/daemon.sock" {
		t.Errorf("relative XDG_RUNTIME_DIR fallback = %q", got)
	}
	// Long Darwin cache path falls back to short hashed wtt-<hash> path <= 103 bytes.
	darwinEnv := socketEnv{
		goos:   "darwin",
		getenv: func(string) string { return "" },
		userCacheDir: func() (string, error) {
			return "/Users/very-long-username/" + strings.Repeat("nested/", 12) + "Library/Caches", nil
		},
		tempDir:    func() string { return "/var/folders/ab/cdefghijklmnop/T" },
		uid:        501,
		privateDir: func(string) bool { return false },
	}
	short := defaultSocketPath(darwinEnv)
	if len(short) == 0 || len(short) > maxSocketPathBSD || !strings.Contains(short, "wtt-") {
		t.Errorf("darwin long fallback = %q (len=%d), want wtt-* <= %d", short, len(short), maxSocketPathBSD)
	}
	if err := checkSocketPathFor(strings.Repeat("a", 104), "darwin"); err == nil {
		t.Error("expected 104-byte darwin socket path to fail CheckSocketPath")
	}
	if err := checkSocketPathFor(strings.Repeat("a", 108), "linux"); err == nil {
		t.Error("expected 108-byte linux socket path to fail CheckSocketPath")
	}
}

// TestDefaultSocketPathNeverLeavesASetRuntimeDirectory checks that a set XDG_RUNTIME_DIR never selects the user's
// /run/user/<uid> directory or cache directory. Those belong to another environment of the same user, so a process
// with its own runtime directory (a test, a sandbox) would otherwise reach that environment's daemon.
func TestDefaultSocketPathNeverLeavesASetRuntimeDirectory(t *testing.T) {
	t.Parallel()

	linuxEnv := func(runtimeDir, cache string) socketEnv {
		return socketEnv{
			goos: "linux",
			getenv: func(name string) string {
				if name == "XDG_RUNTIME_DIR" {
					return runtimeDir
				}
				return ""
			},
			userCacheDir: func() (string, error) { return cache, nil },
			tempDir:      func() string { return "/tmp" },
			uid:          1000,
			privateDir:   func(dir string) bool { return dir == "/run/user/1000" },
		}
	}
	longRuntime := "/" + strings.Repeat("x", 100)

	t.Run("a too-long XDG_RUNTIME_DIR uses a hashed temporary directory", func(t *testing.T) {
		t.Parallel()
		got := defaultSocketPath(linuxEnv(longRuntime, "/home/u/.cache"))
		if !strings.HasPrefix(got, "/tmp/wtt-") || !strings.HasSuffix(got, "/daemon.sock") || len(got) > maxSocketPathLinux {
			t.Fatalf("defaultSocketPath() = %q, want /tmp/wtt-<hash>/daemon.sock", got)
		}
	})

	t.Run("the hashed path depends on the XDG_RUNTIME_DIR value", func(t *testing.T) {
		t.Parallel()
		first := defaultSocketPath(linuxEnv(longRuntime, "/home/u/.cache"))
		second := defaultSocketPath(linuxEnv("/"+strings.Repeat("y", 100), "/home/u/.cache"))
		if first == second {
			t.Fatalf("two different too-long XDG_RUNTIME_DIR values share the socket path %q", first)
		}
		if again := defaultSocketPath(linuxEnv(longRuntime, "/home/u/.cache")); again != first {
			t.Fatalf("the fallback path is not stable: %q then %q", first, again)
		}
	})

	t.Run("the runtime hash never equals the hash of a cache directory with the same path", func(t *testing.T) {
		t.Parallel()
		long := "/" + strings.Repeat("c", 100)
		withRuntime := defaultSocketPath(linuxEnv(long, "/home/u/.cache"))
		env := linuxEnv("", long)
		env.privateDir = func(string) bool { return false }
		withCache := defaultSocketPath(env)
		if withRuntime == "" || withRuntime == withCache {
			t.Fatalf("runtime fallback %q and cache fallback %q must be two different non-empty paths", withRuntime, withCache)
		}
	})

	t.Run("a too-long XDG_RUNTIME_DIR with a too-long temporary directory gives no socket path", func(t *testing.T) {
		t.Parallel()
		env := linuxEnv(longRuntime, "/home/u/.cache")
		env.tempDir = func() string { return "/" + strings.Repeat("t", 100) }
		if got := defaultSocketPath(env); got != "" {
			t.Fatalf("defaultSocketPath() = %q, want \"\" so that the daemon is reached over TCP", got)
		}
	})

	t.Run("a relative XDG_RUNTIME_DIR does not select /run/user", func(t *testing.T) {
		t.Parallel()
		if got := defaultSocketPath(linuxEnv("relative/runtime", "/home/u/.cache")); got != "/home/u/.cache/webtile/track/daemon.sock" {
			t.Fatalf("defaultSocketPath() = %q, want the cache directory", got)
		}
	})

	t.Run("an unset XDG_RUNTIME_DIR still uses /run/user", func(t *testing.T) {
		t.Parallel()
		if got := defaultSocketPath(linuxEnv("", "/home/u/.cache")); got != "/run/user/1000/webtile/track/daemon.sock" {
			t.Fatalf("defaultSocketPath() = %q, want /run/user/1000/webtile/track/daemon.sock", got)
		}
	})
}

func TestDaemonEnvIsolatesPiSessionTempVars(t *testing.T) {
	inherited := []string{
		"PATH=/usr/bin:/bin",
		"PI_DISK_TMP_ACTIVE=1",
		"PI_SESSION_TMP_ROOT=/home/u/.local/state/pi/tmp/sessions/session.123",
		"PI_TEMP_BASE=/home/u/.local/state/pi/tmp",
		"PI_SUBAGENTS_TEMP_ROOT=/home/u/.local/state/pi/subagents",
		"TMPDIR=/home/u/.local/state/pi/tmp/sessions/session.123/tmp",
		"GOTMPDIR=/home/u/.local/state/pi/tmp/sessions/session.123/gotmp",
		"WEBTILE_TRACK_DATA_DIR=/data",
		"WEBTILE_OTHER_SECRET=dropme",
	}
	got := daemonEnvWithTemp(inherited, nil, "/cache/webtile/track/tmp")
	for _, kv := range got {
		if strings.HasPrefix(kv, "PI_DISK_TMP_ACTIVE=") ||
			strings.HasPrefix(kv, "PI_SESSION_TMP_ROOT=") ||
			strings.HasPrefix(kv, "PI_TEMP_BASE=") ||
			strings.HasPrefix(kv, "PI_SUBAGENTS_TEMP_ROOT=") ||
			strings.HasPrefix(kv, "WEBTILE_OTHER_SECRET=") {
			t.Errorf("daemonEnvWithTemp leaked %q", kv)
		}
		if strings.Contains(kv, "session.123") {
			t.Errorf("daemonEnvWithTemp kept Pi session temp path %q", kv)
		}
	}
	if !slices.Contains(got, "TMPDIR=/cache/webtile/track/tmp") || !slices.Contains(got, "GOTMPDIR=/cache/webtile/track/tmp") {
		t.Errorf("daemonEnvWithTemp did not redirect TMPDIR/GOTMPDIR to cache tmp: %v", got)
	}
	if !slices.Contains(got, "WEBTILE_TRACK_DATA_DIR=/data") {
		t.Errorf("daemonEnvWithTemp dropped preserved WEBTILE_TRACK_DATA_DIR: %v", got)
	}
}

func TestServerConfigValidation(t *testing.T) {
	t.Parallel()

	t.Run("nil backend", func(t *testing.T) {
		t.Parallel()
		_, err := New(Options{Listen: "127.0.0.1:0", Logger: discardLogger()})
		if _, ok := errors.AsType[*ConfigError](err); !ok {
			t.Fatalf("err = %v, want *ConfigError", err)
		}
	})

	t.Run("non-loopback requires auth token", func(t *testing.T) {
		t.Parallel()
		_, err := New(Options{Backend: newFakeBackend(), Listen: "0.0.0.0:4245", Logger: discardLogger()})
		ce, ok := errors.AsType[*ConfigError](err)
		if !ok {
			t.Fatalf("err = %v, want *ConfigError", err)
		}
		if !strings.Contains(ce.Error(), brand.EnvVar("AUTH_TOKEN")) {
			t.Errorf("ConfigError = %q, want mention of %s", ce.Error(), brand.EnvVar("AUTH_TOKEN"))
		}
	})

	t.Run("nothing to listen on", func(t *testing.T) {
		t.Parallel()
		_, err := New(Options{Backend: newFakeBackend(), Listen: "off", Logger: discardLogger()})
		if _, ok := errors.AsType[*ConfigError](err); !ok {
			t.Fatalf("err = %v, want *ConfigError", err)
		}
	})

	t.Run("negative idle timeout", func(t *testing.T) {
		t.Parallel()
		_, err := New(Options{Backend: newFakeBackend(), Listen: "127.0.0.1:0", IdleTimeout: -time.Second, Logger: discardLogger()})
		if _, ok := errors.AsType[*ConfigError](err); !ok {
			t.Fatalf("err = %v, want *ConfigError", err)
		}
	})
}

func TestStatusForCodeMapsEveryWireCode(t *testing.T) {
	t.Parallel()

	cases := map[terr.Code]int{
		terr.CodeInvalidRequest:    http.StatusBadRequest,
		terr.CodeUnauthorized:      http.StatusUnauthorized,
		terr.CodeNotFound:          http.StatusNotFound,
		terr.CodeConflict:          http.StatusConflict,
		terr.CodeQuarantined:       http.StatusUnprocessableEntity,
		terr.CodeStoreUnavailable:  http.StatusServiceUnavailable,
		terr.CodeDaemonUnavailable: http.StatusServiceUnavailable,
		terr.CodeTimeout:           http.StatusGatewayTimeout,
		terr.CodeInternal:          http.StatusInternalServerError,
	}
	for code, want := range cases {
		if got := StatusForCode(code); got != want {
			t.Errorf("StatusForCode(%s) = %d, want %d", code, got, want)
		}
	}
}

func TestClientDaemonRoundtripTCPAndMCP(t *testing.T) {
	t.Parallel()

	be := newFakeBackend()
	srv, err := New(Options{
		Backend:   be,
		Version:   "1.4.2",
		Listen:    "127.0.0.1:0",
		AuthToken: testToken,
		Logger:    discardLogger(),
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.Serve(t.Context()) }()
	t.Cleanup(func() {
		_ = srv.Shutdown(context.Background())
		<-serveErr
	})

	if srv.TCPAddr() == "" || srv.Addr() != srv.TCPAddr() {
		t.Fatalf("Addr()=%q TCPAddr()=%q", srv.Addr(), srv.TCPAddr())
	}

	cli, err := NewClient(ClientOptions{BaseURL: "http://" + srv.TCPAddr(), AuthToken: testToken})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	t.Cleanup(func() { _ = cli.Close() })

	verifyFullRoundtrip(t, cli, be, "1.4.2")

	// The Streamable HTTP MCP endpoint is mounted on the daemon at /mcp.
	mcpClient := mcp.NewClient(&mcp.Implementation{Name: "daemon-mcp-test", Version: "0.0.1"}, nil)
	session, err := mcpClient.Connect(t.Context(), &mcp.StreamableClientTransport{
		Endpoint:   "http://" + srv.TCPAddr() + "/mcp",
		HTTPClient: authorizedHTTPClient(testToken),
	}, nil)
	if err != nil {
		t.Fatalf("mcp Connect over daemon /mcp: %v", err)
	}
	t.Cleanup(func() { _ = session.Close() })

	list, err := session.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatalf("mcp ListTools: %v", err)
	}
	if len(list.Tools) != 5 {
		t.Fatalf("mcp ListTools count = %d, want 5", len(list.Tools))
	}
	res, err := session.CallTool(t.Context(), &mcp.CallToolParams{
		Name:      "precheck",
		Arguments: json.RawMessage(`{"files":["a.go"]}`),
	})
	if err != nil || res.IsError {
		t.Fatalf("mcp CallTool precheck err=%v isError=%v", err, res != nil && res.IsError)
	}

	// POST /v1/shutdown gracefully stops Serve with a nil error.
	if err := cli.Shutdown(t.Context()); err != nil {
		t.Fatalf("cli.Shutdown: %v", err)
	}
	select {
	case err := <-serveErr:
		if err != nil {
			t.Fatalf("Serve after /v1/shutdown returned %v, want nil", err)
		}
	case <-time.After(shutdownWait):
		t.Fatal("Serve did not exit after POST /v1/shutdown")
	}
	// Replace serveErr so cleanup does not block on a second receive.
	serveErr <- nil
}

func TestClientDaemonRoundtripUnixSocket(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix sockets are not served on Windows")
	}
	t.Parallel()

	sock := filepath.Join(shortSocketDir(t), "d.sock")
	be := newFakeBackend()
	srv, err := New(Options{
		Backend:    be,
		Version:    "2.0.0-unix",
		SocketPath: sock,
		Listen:     "off",
		Logger:     discardLogger(),
	})
	if err != nil {
		t.Fatalf("New unix server: %v", err)
	}
	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.Serve(t.Context()) }()
	t.Cleanup(func() {
		_ = srv.Shutdown(context.Background())
		<-serveErr
	})

	if srv.TCPAddr() != "" || srv.SocketPath() != sock || srv.Addr() != sock {
		t.Fatalf("TCPAddr=%q SocketPath=%q Addr=%q", srv.TCPAddr(), srv.SocketPath(), srv.Addr())
	}

	cli, err := NewClient(ClientOptions{SocketPath: sock})
	if err != nil {
		t.Fatalf("NewClient unix: %v", err)
	}
	t.Cleanup(func() { _ = cli.Close() })

	verifyFullRoundtrip(t, cli, be, "2.0.0-unix")

	if err := cli.Shutdown(t.Context()); err != nil {
		t.Fatalf("unix cli.Shutdown: %v", err)
	}
	select {
	case err := <-serveErr:
		if err != nil {
			t.Fatalf("Serve unix returned %v, want nil", err)
		}
	case <-time.After(shutdownWait):
		t.Fatal("unix Serve did not exit after /v1/shutdown")
	}
	serveErr <- nil
}

// verifyFullRoundtrip calls every REST route through cli and checks that each request reaches the backend
// unchanged and each response decodes into the matching model type.
func verifyFullRoundtrip(t *testing.T, cli *Client, be *fakeBackend, wantVersion string) {
	t.Helper()

	health, err := cli.Health(t.Context())
	if err != nil {
		t.Fatalf("Health: %v", err)
	}
	if !health.OK || health.Service != brand.BinaryName || health.Version != wantVersion || health.PID != os.Getpid() || health.UptimeMs < 0 {
		t.Errorf("Health = %+v", health)
	}

	lookupReq := model.LookupRequest{Workspace: "/repo", ErrorOutput: "panic: nil map", Files: []string{"a.go"}, Limit: 2}
	lookupRes, err := cli.Lookup(t.Context(), lookupReq)
	if err != nil {
		t.Fatalf("Lookup: %v", err)
	}
	if lookupRes.Status != model.StatusFound || len(lookupRes.Cards) != 1 {
		t.Errorf("Lookup result = %+v", lookupRes)
	}

	recordReq := model.RecordRequest{Title: "Nil map write", Files: []string{"a.go"}, Source: model.SourceAgentRecord, Tier: model.TierVerified}
	recordRes, err := cli.Record(t.Context(), recordReq)
	if err != nil {
		t.Fatalf("Record: %v", err)
	}
	if recordRes.ID != "pat_1" || recordRes.Tier != model.TierVerified {
		t.Errorf("Record result = %+v", recordRes)
	}

	feedbackRes, err := cli.Feedback(t.Context(), model.FeedbackRequest{CardID: "pat_1", Result: model.OutcomeWorked})
	if err != nil {
		t.Fatalf("Feedback: %v", err)
	}
	if feedbackRes.CardID != "pat_1" || feedbackRes.WorkedCount != 1 {
		t.Errorf("Feedback result = %+v", feedbackRes)
	}

	inspectRes, err := cli.Inspect(t.Context(), model.InspectRequest{Mode: "stats"})
	if err != nil {
		t.Fatalf("Inspect: %v", err)
	}
	if inspectRes.Stats == nil || inspectRes.Stats.TotalCards != 3 {
		t.Errorf("Inspect result = %+v", inspectRes)
	}

	precheckRes, err := cli.Precheck(t.Context(), model.PrecheckRequest{Files: []string{"a.go"}})
	if err != nil {
		t.Fatalf("Precheck: %v", err)
	}
	if precheckRes.Status != model.StatusFound || len(precheckRes.Warnings) != 1 {
		t.Errorf("Precheck result = %+v", precheckRes)
	}

	hookReq := model.HookEventRequest{Phase: "post", Command: "go test ./...", ExitCode: 1, HasExit: true}
	hookRes, err := cli.HandleHookEvent(t.Context(), hookReq)
	if err != nil {
		t.Fatalf("HandleHookEvent: %v", err)
	}
	if hookRes.Action != "silent" {
		t.Errorf("HandleHookEvent action = %q, want silent", hookRes.Action)
	}

	mineRes, err := cli.Mine(t.Context(), model.MineRequest{Mode: "git", MaxCommits: 10})
	if err != nil {
		t.Fatalf("Mine: %v", err)
	}
	if mineRes.CardsCreated != 1 {
		t.Errorf("Mine result = %+v", mineRes)
	}

	exportRes, err := cli.Export(t.Context(), model.ExportRequest{Path: "/data/cards.jsonl"})
	if err != nil {
		t.Fatalf("Export: %v", err)
	}
	if exportRes.Count != 2 || exportRes.Path != "/data/cards.jsonl" {
		t.Errorf("Export result = %+v", exportRes)
	}

	importRes, err := cli.Import(t.Context(), model.ImportRequest{Path: "/data/cards.jsonl", Format: "jsonl"})
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	if importRes.Stats.Imported != 2 {
		t.Errorf("Import result = %+v", importRes)
	}

	statusRes, err := cli.Status(t.Context(), model.StatusRequest{Workspace: "/repo"})
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if statusRes.DaemonPID != os.Getpid() || statusRes.Version != "test" {
		t.Errorf("Status result = %+v, want DaemonPID set to the daemon process", statusRes)
	}

	be.mu.Lock()
	defer be.mu.Unlock()
	if !reflect.DeepEqual(be.lastLookup, lookupReq) {
		t.Errorf("lastLookup = %+v, want %+v", be.lastLookup, lookupReq)
	}
	if !reflect.DeepEqual(be.lastRecord, recordReq) {
		t.Errorf("lastRecord = %+v, want %+v", be.lastRecord, recordReq)
	}
	if be.lastHook.Command != hookReq.Command || be.lastHook.ExitCode != 1 {
		t.Errorf("lastHook = %+v, want %+v", be.lastHook, hookReq)
	}
	if be.lastStatus.Workspace != "/repo" {
		t.Errorf("lastStatus = %+v, want workspace /repo", be.lastStatus)
	}
}

func TestAuthHostValidationErrorsAndBodyLimit(t *testing.T) {
	t.Parallel()

	const token = "super-secret-track-token"
	be := newFakeBackend()
	be.recordFn = func(context.Context, model.RecordRequest) (*model.RecordResponse, error) {
		return nil, terr.New(terr.CodeNotFound, "missing card")
	}
	be.lookupFn = func(context.Context, model.LookupRequest) (*model.LookupResponse, error) {
		panic("sensitive panic secret")
	}

	srv, err := New(Options{
		Backend:      be,
		Version:      "1.0.0",
		Listen:       "127.0.0.1:0",
		AuthToken:    token,
		AllowedHosts: []string{"track.internal"},
		Logger:       discardLogger(),
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.Serve(t.Context()) }()
	t.Cleanup(func() {
		_ = srv.Shutdown(context.Background())
		<-serveErr
	})

	baseURL := "http://" + srv.TCPAddr()

	// 1. GET /healthz succeeds without a token.
	unauthCli, err := NewClient(ClientOptions{BaseURL: baseURL})
	if err != nil {
		t.Fatalf("NewClient unauth: %v", err)
	}
	t.Cleanup(func() { _ = unauthCli.Close() })
	if _, err := unauthCli.Health(t.Context()); err != nil {
		t.Fatalf("GET /healthz should be exempt from bearer auth, got %v", err)
	}

	// 2. A missing bearer token fails with UNAUTHORIZED.
	if _, err := unauthCli.Status(t.Context(), model.StatusRequest{}); err == nil {
		t.Fatal("expected UNAUTHORIZED error without token")
	} else if te, ok := errors.AsType[*terr.Error](err); !ok || te.Code != terr.CodeUnauthorized {
		t.Errorf("error = %v, want UNAUTHORIZED", err)
	}

	// 3. A wrong bearer token fails with UNAUTHORIZED and a WWW-Authenticate challenge.
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, baseURL+statusPath, bytes.NewReader([]byte(`{}`)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer wrong-token")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("wrong token request: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized || resp.Header.Get("WWW-Authenticate") != "Bearer" {
		t.Errorf("status=%d WWW-Authenticate=%q, want 401 Bearer", resp.StatusCode, resp.Header.Get("WWW-Authenticate"))
	}

	// 4. A DNS-rebinding Host header is rejected with 403 FORBIDDEN_HOST.
	evilReq, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, baseURL+healthzPath, nil)
	evilReq.Host = "evil.attacker.test:4245"
	evilResp, err := http.DefaultClient.Do(evilReq)
	if err != nil {
		t.Fatalf("evil host request: %v", err)
	}
	var evilErr ErrorResponse
	_ = json.NewDecoder(evilResp.Body).Decode(&evilErr)
	_ = evilResp.Body.Close()
	if evilResp.StatusCode != http.StatusForbidden || evilErr.Code != forbiddenHostCode {
		t.Errorf("evil host status=%d body=%+v, want 403 FORBIDDEN_HOST", evilResp.StatusCode, evilErr)
	}

	// 5. An explicitly allowed Host passes.
	allowedReq, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, baseURL+healthzPath, nil)
	allowedReq.Host = "track.internal:4245"
	allowedResp, err := http.DefaultClient.Do(allowedReq)
	if err != nil {
		t.Fatalf("allowed host request: %v", err)
	}
	_ = allowedResp.Body.Close()
	if allowedResp.StatusCode != http.StatusOK {
		t.Errorf("allowed host status = %d, want 200", allowedResp.StatusCode)
	}

	// 6. A valid bearer token preserves typed errors and sanitizes panics.
	authCli, err := NewClient(ClientOptions{BaseURL: baseURL, AuthToken: token})
	if err != nil {
		t.Fatalf("NewClient auth: %v", err)
	}
	t.Cleanup(func() { _ = authCli.Close() })

	_, err = authCli.Record(t.Context(), model.RecordRequest{Title: "missing"})
	if te, ok := errors.AsType[*terr.Error](err); !ok || te.Code != terr.CodeNotFound {
		t.Errorf("Record error = %v, want NOT_FOUND", err)
	}

	_, err = authCli.Lookup(t.Context(), model.LookupRequest{Query: "panic"})
	if te, ok := errors.AsType[*terr.Error](err); !ok || te.Code != terr.CodeInternal {
		t.Errorf("Lookup panic error = %v, want INTERNAL_ERROR", err)
	}
	if err != nil && strings.Contains(err.Error(), "sensitive") {
		t.Errorf("panic error leaked internal detail: %v", err)
	}

	// 7. An oversized POST body is rejected with 413 BODY_TOO_LARGE.
	var huge bytes.Buffer
	huge.WriteString(`{"workspace":"`)
	huge.Write(bytes.Repeat([]byte("a"), int(maxBodyBytes)+128))
	huge.WriteString(`"}`)
	hugeReq, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, baseURL+lookupPath, bytes.NewReader(huge.Bytes()))
	hugeReq.Header.Set("Content-Type", "application/json")
	hugeReq.Header.Set("Authorization", "Bearer "+token)
	hugeResp, err := http.DefaultClient.Do(hugeReq)
	if err != nil {
		t.Fatalf("huge request: %v", err)
	}
	var hugeErr ErrorResponse
	_ = json.NewDecoder(hugeResp.Body).Decode(&hugeErr)
	_ = hugeResp.Body.Close()
	if hugeResp.StatusCode != http.StatusRequestEntityTooLarge || hugeErr.Code != bodyTooLargeCode {
		t.Errorf("huge status=%d body=%+v, want 413 BODY_TOO_LARGE", hugeResp.StatusCode, hugeErr)
	}
}

func TestSecurityOriginRoutesHeadersAndInputSanitization(t *testing.T) {
	t.Parallel()

	srv, err := New(Options{
		Backend:      newFakeBackend(),
		Version:      "sec-test",
		Listen:       "127.0.0.1:0",
		AuthToken:    testToken,
		AllowedHosts: []string{"track.internal"},
		Logger:       discardLogger(),
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.Serve(t.Context()) }()
	t.Cleanup(func() {
		_ = srv.Shutdown(context.Background())
		<-serveErr
	})

	baseURL := "http://" + srv.TCPAddr()
	authed := authorizedHTTPClient(testToken)

	t.Run("cross-origin Origin header rejected with 403 on /v1/* and /mcp", func(t *testing.T) {
		for _, tc := range []struct {
			path   string
			origin string
		}{
			{statusPath, "https://evil.example"},
			{mcpPath, "https://evil.example"},
			{lookupPath, "null"},
			{mcpPath, "javascript://127.0.0.1"},
		} {
			req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, baseURL+tc.path, bytes.NewReader([]byte(`{}`)))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Origin", tc.origin)
			resp, err := authed.Do(req)
			if err != nil {
				t.Fatalf("POST %s Origin=%q: %v", tc.path, tc.origin, err)
			}
			var body ErrorResponse
			_ = json.NewDecoder(resp.Body).Decode(&body)
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusForbidden || body.Code != forbiddenHostCode {
				t.Errorf("POST %s Origin=%q status=%d body=%+v, want 403 %s", tc.path, tc.origin, resp.StatusCode, body, forbiddenHostCode)
			}
		}

		// Allowed loopback and configured origins pass and carry security response headers.
		for _, origin := range []string{"http://127.0.0.1:4245", "https://track.internal:4245"} {
			req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, baseURL+healthzPath, nil)
			req.Header.Set("Origin", origin)
			resp, err := authed.Do(req)
			if err != nil {
				t.Fatalf("GET /healthz Origin=%q: %v", origin, err)
			}
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Errorf("GET /healthz Origin=%q status=%d, want 200", origin, resp.StatusCode)
			}
			if got := resp.Header.Get("X-Content-Type-Options"); got != "nosniff" {
				t.Errorf("X-Content-Type-Options = %q, want nosniff", got)
			}
			if got := resp.Header.Get("Cross-Origin-Resource-Policy"); got != "same-origin" {
				t.Errorf("Cross-Origin-Resource-Policy = %q, want same-origin", got)
			}
		}
	})

	t.Run("routing: unknown path is 404 and wrong method is 405 with Allow", func(t *testing.T) {
		resp, err := authed.Get(baseURL + "/v1/nope") //nolint:noctx // test request against a loopback test server.
		if err != nil {
			t.Fatalf("GET unknown: %v", err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("unknown path status = %d, want 404", resp.StatusCode)
		}

		resp, err = authed.Get(baseURL + lookupPath) //nolint:noctx // test request against a loopback test server.
		if err != nil {
			t.Fatalf("GET lookup: %v", err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusMethodNotAllowed || resp.Header.Get("Allow") != http.MethodPost {
			t.Errorf("GET lookup status=%d Allow=%q, want 405 POST", resp.StatusCode, resp.Header.Get("Allow"))
		}
	})

	t.Run("POST /v1/shutdown without application/json Content-Type rejected with 415", func(t *testing.T) {
		for _, ct := range []string{"", "text/plain", "application/x-www-form-urlencoded"} {
			req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, baseURL+shutdownPath, nil)
			if ct != "" {
				req.Header.Set("Content-Type", ct)
			}
			resp, err := authed.Do(req)
			if err != nil {
				t.Fatalf("POST /v1/shutdown CT=%q: %v", ct, err)
			}
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusUnsupportedMediaType {
				t.Errorf("POST /v1/shutdown CT=%q status=%d, want 415", ct, resp.StatusCode)
			}
		}
		// The daemon must still be alive after rejected shutdown attempts.
		healthReq, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, baseURL+healthzPath, nil)
		healthResp, err := authed.Do(healthReq)
		if err != nil {
			t.Fatalf("healthz after rejected shutdown: %v", err)
		}
		_ = healthResp.Body.Close()
		if healthResp.StatusCode != http.StatusOK {
			t.Fatalf("healthz status = %d, want 200", healthResp.StatusCode)
		}
	})

	t.Run("unknown-field errors sanitize huge and unsafe field names", func(t *testing.T) {
		cases := []struct {
			name string
			body string
			want string
		}{
			{"safe short field", `{"bogus":1}`, "unknown field bogus"},
			{"huge field name", `{"` + strings.Repeat("a", 5000) + `":1}`, "unknown field"},
			{"unsafe chars field", `{"bad field!":1}`, "unknown field"},
		}
		for _, tc := range cases {
			req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, baseURL+lookupPath, strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			resp, err := authed.Do(req)
			if err != nil {
				t.Fatalf("%s request: %v", tc.name, err)
			}
			var body ErrorResponse
			_ = json.NewDecoder(resp.Body).Decode(&body)
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusBadRequest || body.Code != string(terr.CodeInvalidRequest) || body.Error != tc.want {
				t.Errorf("%s: status=%d body=%+v, want 400 INVALID_REQUEST %q", tc.name, resp.StatusCode, body, tc.want)
			}
		}
	})

	t.Run("client refuses redirects", func(t *testing.T) {
		redir := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, baseURL+healthzPath, http.StatusFound)
		}))
		t.Cleanup(redir.Close)

		cli, err := NewClient(ClientOptions{BaseURL: redir.URL})
		if err != nil {
			t.Fatalf("NewClient: %v", err)
		}
		t.Cleanup(func() { _ = cli.Close() })
		if _, err := cli.Health(t.Context()); err == nil {
			t.Fatal("expected error on 302 redirect response, got nil")
		}
	})
}

func TestIdleTimeoutAutoShutdown(t *testing.T) {
	t.Parallel()

	inFlightStarted := make(chan struct{})
	releaseInFlight := make(chan struct{})

	be := newFakeBackend()
	be.lookupFn = func(context.Context, model.LookupRequest) (*model.LookupResponse, error) {
		close(inFlightStarted)
		<-releaseInFlight
		return &model.LookupResponse{Status: model.StatusNone}, nil
	}

	srv, err := New(Options{
		Backend:     be,
		Version:     "idle-test",
		Listen:      "127.0.0.1:0",
		AuthToken:   testToken,
		IdleTimeout: 60 * time.Millisecond,
		Logger:      discardLogger(),
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.Serve(t.Context()) }()

	cli, err := NewClient(ClientOptions{BaseURL: "http://" + srv.TCPAddr(), AuthToken: testToken})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	t.Cleanup(func() { _ = cli.Close() })

	// A request that outlives IdleTimeout must keep the server alive while it is in flight.
	reqDone := make(chan error, 1)
	go func() {
		_, callErr := cli.Lookup(t.Context(), model.LookupRequest{Query: "nil map"})
		reqDone <- callErr
	}()

	<-inFlightStarted
	if got := srv.act.idleFor(); got != 0 {
		t.Fatalf("idleFor() while request in flight = %s, want 0", got)
	}
	holdTimer := time.NewTimer(100 * time.Millisecond)
	defer holdTimer.Stop()
	select {
	case err := <-serveErr:
		t.Fatalf("server exited while request was in flight: %v", err)
	case <-holdTimer.C:
	}

	close(releaseInFlight)
	if err := <-reqDone; err != nil {
		t.Fatalf("in-flight Lookup failed: %v", err)
	}

	// With no requests in flight, the idle timeout fires even while a keep-alive connection is open.
	select {
	case err := <-serveErr:
		if err != nil {
			t.Fatalf("Serve after idle timeout returned %v, want nil", err)
		}
	case <-time.After(2 * time.Second):
		_ = srv.Shutdown(context.Background())
		t.Fatal("server did not shut down after IdleTimeout elapsed")
	}
}

func TestShutdownBeforeServeAndUnreachableClient(t *testing.T) {
	t.Parallel()

	srv, err := New(Options{
		Backend:   newFakeBackend(),
		Listen:    "127.0.0.1:0",
		AuthToken: testToken,
		Logger:    discardLogger(),
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	addr := srv.TCPAddr()

	if err := srv.Shutdown(t.Context()); err != nil {
		t.Fatalf("Shutdown before Serve: %v", err)
	}
	// A second Shutdown is a no-op.
	if err := srv.Shutdown(t.Context()); err != nil {
		t.Fatalf("second Shutdown: %v", err)
	}
	if err := srv.Serve(t.Context()); !errors.Is(err, ErrServerClosed) {
		t.Errorf("Serve after Shutdown = %v, want ErrServerClosed", err)
	}

	cli, err := NewClient(ClientOptions{BaseURL: "http://" + addr})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	t.Cleanup(func() { _ = cli.Close() })

	_, err = cli.Health(t.Context())
	if !errors.Is(err, ErrDaemonUnreachable) {
		t.Errorf("Health on closed daemon = %v, want ErrDaemonUnreachable", err)
	}
	te, ok := errors.AsType[*terr.Error](err)
	if !ok || te.Code != terr.CodeDaemonUnavailable {
		t.Errorf("error = %v, want *terr.Error(DAEMON_UNAVAILABLE)", err)
	} else if te.Message != "daemon unreachable" || te.Err == nil {
		t.Errorf("terr.Error Message=%q Err=%v, want sanitized message with wrapped cause", te.Message, te.Err)
	}

	// Shutdown with an already-canceled context after Serve has exited must still return nil.
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if err := srv.Shutdown(canceled); err != nil {
		t.Errorf("Shutdown(canceledCtx) after already stopped = %v, want nil", err)
	}
}

func TestClientRequiresTransport(t *testing.T) {
	t.Parallel()

	if _, err := NewClient(ClientOptions{}); err == nil {
		t.Error("NewClient with no socket or base URL = nil error, want error")
	}
	if _, err := NewClient(ClientOptions{BaseURL: "127.0.0.1:4245"}); err == nil {
		t.Error("NewClient with a relative base URL = nil error, want error")
	}
}
