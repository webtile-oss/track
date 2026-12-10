package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/webtile-oss/track/internal/brand"
	"github.com/webtile-oss/track/internal/model"
)

// testToken is the explicit Bearer token of tests that do not exercise the per-user token file.
const testToken = "test-bearer-token-0123456789abcdef"

// bearerTransport sends Authorization: Bearer token on every request it forwards.
type bearerTransport struct {
	token string
	base  http.RoundTripper
}

// RoundTrip clones req, adds the Bearer header, and forwards the clone, so the caller's request is not modified.
func (t bearerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	clone.Header.Set("Authorization", "Bearer "+t.token)
	return t.base.RoundTrip(clone)
}

// authorizedHTTPClient returns an HTTP client that presents token on every request.
func authorizedHTTPClient(token string) *http.Client {
	return &http.Client{Transport: bearerTransport{token: token, base: http.DefaultTransport}}
}

// postStatusCode posts body to url with client and returns the HTTP status code. The response body is discarded.
func postStatusCode(t *testing.T, client *http.Client, url, body string) int {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		t.Fatalf("build POST %s: %v", url, err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("POST %s: %v", url, err)
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}

// TestLoopbackTCPRequiresPerUserTokenForStateRoutes is the regression test for unauthenticated loopback access. A
// loopback TCP daemon without an explicit token must refuse every unauthenticated call to the state-changing /v1
// routes and to /mcp, and must still serve the owner's per-user token and the 0600 Unix socket.
func TestLoopbackTCPRequiresPerUserTokenForStateRoutes(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("unix sockets are not served on Windows")
	}

	dataDir := t.TempDir()
	sock := filepath.Join(shortSocketDir(t), "d.sock")
	be := newFakeBackend()
	srv, err := New(Options{
		Backend:    be,
		Version:    "auth-test",
		Listen:     "127.0.0.1:0",
		SocketPath: sock,
		DataDir:    dataDir,
		Logger:     discardLogger(),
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

	base := "http://" + srv.TCPAddr()
	token, err := LoadOrCreateToken(dataDir)
	if err != nil {
		t.Fatalf("LoadOrCreateToken: %v", err)
	}

	unauthenticated := []struct {
		path string
		body string
	}{
		{exportPath, `{"path":"/tmp/victim/out.jsonl"}`},
		{importPath, `{"path":"/tmp/victim/notes.md"}`},
		{statusPath, `{"workspace":"/tmp"}`},
		{shutdownPath, `{}`},
		{mcpPath, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`},
	}
	for _, route := range unauthenticated {
		if got := postStatusCode(t, http.DefaultClient, base+route.path, route.body); got != http.StatusUnauthorized {
			t.Errorf("unauthenticated POST %s = %d, want 401", route.path, got)
		}
	}
	be.mu.Lock()
	untouched := be.lastExport == (model.ExportRequest{}) &&
		be.lastImport == (model.ImportRequest{}) &&
		be.lastStatus == (model.StatusRequest{})
	be.mu.Unlock()
	if !untouched {
		t.Fatal("an unauthenticated request reached the backend")
	}

	authorized := authorizedHTTPClient(token)
	for _, route := range unauthenticated[:3] {
		if got := postStatusCode(t, authorized, base+route.path, route.body); got != http.StatusOK {
			t.Errorf("authorized POST %s = %d, want 200", route.path, got)
		}
	}
	statusReq, err := http.NewRequestWithContext(t.Context(), http.MethodGet, base+statusPath+"?workspace=%2Frepo", nil)
	if err != nil {
		t.Fatalf("build GET status: %v", err)
	}
	statusResp, err := authorized.Do(statusReq)
	if err != nil {
		t.Fatalf("authorized GET status: %v", err)
	}
	_ = statusResp.Body.Close()
	if statusResp.StatusCode != http.StatusOK {
		t.Errorf("authorized GET status = %d, want 200", statusResp.StatusCode)
	}

	// The Unix socket is protected by its 0600 mode, so a client without any token succeeds over it.
	unix, err := NewClient(ClientOptions{SocketPath: sock})
	if err != nil {
		t.Fatalf("NewClient unix: %v", err)
	}
	t.Cleanup(func() { _ = unix.Close() })
	if _, err := unix.Export(t.Context(), model.ExportRequest{Path: "/tmp/victim/out.jsonl"}); err != nil {
		t.Errorf("unix socket Export without a token: %v", err)
	}
	if _, err := unix.Status(t.Context(), model.StatusRequest{}); err != nil {
		t.Errorf("unix socket Status without a token: %v", err)
	}

	if got := postStatusCode(t, authorized, base+shutdownPath, `{}`); got != http.StatusOK {
		t.Errorf("authorized POST shutdown = %d, want 200", got)
	}
	select {
	case err := <-serveErr:
		serveErr <- err
	case <-time.After(3 * time.Second):
		t.Fatal("daemon did not stop after an authorized POST /v1/shutdown")
	}
}

// TestLoopbackTCPWithoutTokenOrDataDirIsRefused checks that a loopback TCP listener cannot start without a token
// source: the per-user token needs a data directory to live in.
func TestLoopbackTCPWithoutTokenOrDataDirIsRefused(t *testing.T) {
	t.Parallel()

	_, err := New(Options{Backend: newFakeBackend(), Listen: "127.0.0.1:0", Logger: discardLogger()})
	if _, ok := errors.AsType[*ConfigError](err); !ok {
		t.Fatalf("New without a token or data directory = %v, want *ConfigError", err)
	}
}

// TestLoopbackTCPGeneratesAndUsesPerUserToken checks that an unconfigured loopback daemon authenticates with the token
// file in its data directory, and that the token file is the one the daemon reads.
func TestLoopbackTCPGeneratesAndUsesPerUserToken(t *testing.T) {
	t.Parallel()

	dataDir := t.TempDir()
	srv, err := New(Options{
		Backend: newFakeBackend(),
		Version: "token-test",
		Listen:  "127.0.0.1:0",
		DataDir: dataDir,
		Logger:  discardLogger(),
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

	token, err := LoadOrCreateToken(dataDir)
	if err != nil {
		t.Fatalf("LoadOrCreateToken: %v", err)
	}
	base := "http://" + srv.TCPAddr()
	if got := postStatusCode(t, http.DefaultClient, base+statusPath, `{}`); got != http.StatusUnauthorized {
		t.Errorf("POST status without the token = %d, want 401", got)
	}
	if got := postStatusCode(t, authorizedHTTPClient(token), base+statusPath, `{}`); got != http.StatusOK {
		t.Errorf("POST status with the per-user token = %d, want 200", got)
	}
	if got := postStatusCode(t, authorizedHTTPClient(token+"x"), base+statusPath, `{}`); got != http.StatusUnauthorized {
		t.Errorf("POST status with a wrong token = %d, want 401", got)
	}
}

// TestStatusAcceptsGetWithWorkspaceQueryAndPostWithBody checks both status methods of SPEC §5.1 and daemon.Client.
func TestStatusAcceptsGetWithWorkspaceQueryAndPostWithBody(t *testing.T) {
	t.Parallel()

	be := newFakeBackend()
	srv, err := New(Options{
		Backend:   be,
		Version:   "status-test",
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

	base := "http://" + srv.TCPAddr()
	client := authorizedHTTPClient(testToken)

	getReq, err := http.NewRequestWithContext(t.Context(), http.MethodGet, base+statusPath+"?workspace=%2Frepo%2Fa", nil)
	if err != nil {
		t.Fatalf("build GET status: %v", err)
	}
	getResp, err := client.Do(getReq)
	if err != nil {
		t.Fatalf("GET status: %v", err)
	}
	_ = getResp.Body.Close()
	if getResp.StatusCode != http.StatusOK {
		t.Fatalf("GET status = %d, want 200", getResp.StatusCode)
	}
	be.mu.Lock()
	if got := be.lastStatus.Workspace; got != "/repo/a" {
		t.Errorf("GET status workspace = %q, want /repo/a", got)
	}
	be.mu.Unlock()

	if got := postStatusCode(t, client, base+statusPath, `{"workspace":"/repo/b"}`); got != http.StatusOK {
		t.Fatalf("POST status = %d, want 200", got)
	}
	be.mu.Lock()
	if got := be.lastStatus.Workspace; got != "/repo/b" {
		t.Errorf("POST status workspace = %q, want /repo/b", got)
	}
	be.mu.Unlock()

	putReq, err := http.NewRequestWithContext(t.Context(), http.MethodPut, base+statusPath, nil)
	if err != nil {
		t.Fatalf("build PUT status: %v", err)
	}
	putResp, err := client.Do(putReq)
	if err != nil {
		t.Fatalf("PUT status: %v", err)
	}
	_ = putResp.Body.Close()
	if putResp.StatusCode != http.StatusMethodNotAllowed || putResp.Header.Get("Allow") != "GET, POST" {
		t.Errorf("PUT status = %d Allow=%q, want 405 GET, POST", putResp.StatusCode, putResp.Header.Get("Allow"))
	}
}

// TestDefaultListenTargetsAreSocketOnlyOnUnix checks that an unconfigured daemon serves only the Unix socket on Linux
// and macOS, and only loopback TCP on Windows, which has no Unix sockets.
func TestDefaultListenTargetsAreSocketOnlyOnUnix(t *testing.T) {
	t.Parallel()

	listen, socket := resolveListenTargets("", "")
	if runtime.GOOS == "windows" {
		if listen != "127.0.0.1:4245" || socket != "" {
			t.Fatalf("resolveListenTargets on Windows = (%q, %q), want loopback TCP only", listen, socket)
		}
		return
	}
	if listen != listenOff || socket != DefaultSocketPath() {
		t.Fatalf("resolveListenTargets = (%q, %q), want (%q, %q)", listen, socket, listenOff, DefaultSocketPath())
	}
}

// TestTCPClientAuthenticatesServerBeforeSendingTokenOrPayload verifies that a TCP port squatter pretending to be
// webtile-track on /healthz never receives the Bearer token or any request payload.
func TestTCPClientAuthenticatesServerBeforeSendingTokenOrPayload(t *testing.T) {
	t.Parallel()

	var leakedAuth atomic.Bool
	var receivedPost atomic.Bool
	squatter := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			leakedAuth.Store(true)
		}
		if r.Method != http.MethodGet || r.URL.Path != healthzPath {
			receivedPost.Store(true)
			http.Error(w, "unexpected request", http.StatusTeapot)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(HealthResponse{
			OK:        true,
			Service:   brand.BinaryName,
			Version:   "spoof",
			PID:       1,
			AuthProof: "0000000000000000000000000000000000000000000000000000000000000000",
		})
	}))
	defer squatter.Close()

	if _, ok := probeEndpoint(t.Context(), Endpoint{BaseURL: squatter.URL}, testToken); ok {
		t.Fatal("probeEndpoint accepted a TCP squatter with an invalid auth_proof")
	}

	client, err := NewClient(ClientOptions{BaseURL: squatter.URL, AuthToken: testToken})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })

	if _, err := client.Health(t.Context()); err == nil {
		t.Fatal("Client.Health accepted a TCP squatter with an invalid auth_proof")
	}
	if _, err := client.HandleHookEvent(t.Context(), model.HookEventRequest{Workspace: "/repo", Phase: "post", Output: "secret stderr"}); err == nil {
		t.Fatal("Client.HandleHookEvent sent a hook payload to an unauthenticated TCP squatter")
	}
	if err := client.Shutdown(t.Context()); err == nil {
		t.Fatal("Client.Shutdown succeeded against an unauthenticated TCP squatter")
	}
	if leakedAuth.Load() {
		t.Fatal("Bearer token was sent to an unauthenticated TCP squatter")
	}
	if receivedPost.Load() {
		t.Fatal("POST payload was sent to an unauthenticated TCP squatter")
	}
}
