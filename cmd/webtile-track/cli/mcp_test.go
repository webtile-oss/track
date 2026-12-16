package cli

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/webtile-oss/track/internal/brand"
	"github.com/webtile-oss/track/internal/daemon"
	"github.com/webtile-oss/track/internal/model"
)

// daemonCwdBackend models the engine of a daemon whose working directory is daemonDir: an empty workspace resolves to
// that directory. A request that reaches it without a workspace therefore lands in the daemon's store, not the caller's.
type daemonCwdBackend struct {
	*fakeBackend
	daemonDir string
}

// Lookup resolves an empty workspace against the daemon directory, then records the request.
func (d daemonCwdBackend) Lookup(ctx context.Context, req model.LookupRequest) (*model.LookupResponse, error) {
	if req.Workspace == "" {
		req.Workspace = d.daemonDir
	}
	return d.fakeBackend.Lookup(ctx, req)
}

// Record resolves an empty workspace against the daemon directory, then records the request.
func (d daemonCwdBackend) Record(ctx context.Context, req model.RecordRequest) (*model.RecordResponse, error) {
	if req.Workspace == "" {
		req.Workspace = d.daemonDir
	}
	return d.fakeBackend.Record(ctx, req)
}

// Inspect resolves an empty workspace against the daemon directory, then records the request.
func (d daemonCwdBackend) Inspect(ctx context.Context, req model.InspectRequest) (*model.InspectResponse, error) {
	if req.Workspace == "" {
		req.Workspace = d.daemonDir
	}
	return d.fakeBackend.Inspect(ctx, req)
}

// startMCP runs executeMCP with args over in-memory pipes and returns a connected MCP client session. stop closes the
// session and returns the exit code of executeMCP. The captured stderr is reported on failures.
func startMCP(t *testing.T, args []string) (*mcp.ClientSession, func() int) {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)

	var stderr syncBuffer
	env := runEnv{stdin: inR, stdout: outW, stderr: &stderr, getenv: os.Getenv, deps: Deps{}}
	done := make(chan int, 1)
	go func() {
		code := executeMCP(ctx, args, env)
		_ = outW.Close()
		done <- code
	}()

	connectCtx, cancelConnect := context.WithTimeout(ctx, 15*time.Second)
	defer cancelConnect()
	client := mcp.NewClient(&mcp.Implementation{Name: "mcp-test", Version: "v0.0.1"}, nil)
	session, err := client.Connect(connectCtx, &mcp.IOTransport{Reader: outR, Writer: inW}, nil)
	if err != nil {
		t.Fatalf("connect MCP client: %v\nmcp stderr:\n%s", err, stderr.String())
	}
	t.Cleanup(func() {
		_ = session.Close()
		_ = inW.Close()
	})
	stop := func() int {
		_ = session.Close()
		_ = inW.Close()
		select {
		case code := <-done:
			return code
		case <-time.After(10 * time.Second):
			t.Fatalf("mcp did not exit after its stdin closed\nmcp stderr:\n%s", stderr.String())
			return exitFailure
		}
	}
	return session, stop
}

// callMCPTool calls one tool with the JSON arguments args and returns the result.
func callMCPTool(t *testing.T, session *mcp.ClientSession, name, args string) *mcp.CallToolResult {
	t.Helper()
	res, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: json.RawMessage(args)})
	if err != nil {
		t.Fatalf("CallTool %s: %v", name, err)
	}
	return res
}

// toolText returns the text of the first content item of res.
func toolText(res *mcp.CallToolResult) string {
	if len(res.Content) == 0 {
		return ""
	}
	if text, ok := res.Content[0].(*mcp.TextContent); ok {
		return text.Text
	}
	return ""
}

// spawnIdleDaemons makes daemon.EnsureRunning start serve commands in this process. Each daemon gets --idle idle, so it
// shuts down once it has been quiet that long, the way an auto-started daemon does after its idle timeout. The returned
// counter counts spawns, and exits receives one value each time a daemon has stopped.
func spawnIdleDaemons(t *testing.T, idle string) (*atomic.Int32, <-chan struct{}) {
	t.Helper()
	deps := standaloneDeps(&fakeBackend{})
	var spawns atomic.Int32
	exits := make(chan struct{}, 8)
	serveCtx, stopServe := context.WithCancel(t.Context())
	t.Cleanup(stopServe)
	previous := daemonSpawn
	daemonSpawn = func(_ context.Context, _ string, args []string, _ []string, _ string) error {
		spawns.Add(1)
		serveArgs := append(append([]string(nil), args[1:]...), "--idle", idle)
		go func() {
			_ = executeServe(serveCtx, serveArgs, testEnv(deps, io.Discard), nil)
			exits <- struct{}{}
		}()
		return nil
	}
	t.Cleanup(func() { daemonSpawn = previous })
	return &spawns, exits
}

// TestMCPWithoutWorkspaceUsesItsOwnRepository is the regression test for requests that name no workspace. The MCP
// process runs in repo, the daemon runs in another directory, and lookup, record, and inspect without a workspace must
// reach the store of repo.
func TestMCPWithoutWorkspaceUsesItsOwnRepository(t *testing.T) {
	isolateUserDirs(t)
	repo := t.TempDir()
	daemonDir := t.TempDir()
	t.Chdir(repo)
	want, err := resolveWorkspace("")
	if err != nil {
		t.Fatalf("resolveWorkspace: %v", err)
	}

	fake := &fakeBackend{}
	addr, _ := startTestDaemon(t, daemonCwdBackend{fakeBackend: fake, daemonDir: daemonDir})
	session, stop := startMCP(t, []string{"--listen", addr})

	if res := callMCPTool(t, session, "lookup", `{"query":"nil map write"}`); res.IsError {
		t.Fatalf("lookup failed: %s", toolText(res))
	}
	if res := callMCPTool(t, session, "record", `{"title":"Nil map write","root_cause":"map not initialised"}`); res.IsError {
		t.Fatalf("record failed: %s", toolText(res))
	}
	if res := callMCPTool(t, session, "inspect", `{"mode":"stats"}`); res.IsError {
		t.Fatalf("inspect failed: %s", toolText(res))
	}
	if code := stop(); code != exitOK {
		t.Fatalf("mcp exit = %d, want %d", code, exitOK)
	}

	fake.locked(func() {
		for name, got := range map[string]string{
			"lookup":  fake.lookupReq.Workspace,
			"record":  fake.recordReq.Workspace,
			"inspect": fake.inspectReq.Workspace,
		} {
			if got != want {
				t.Errorf("%s reached the daemon with workspace %q, want the MCP repository %q", name, got, want)
			}
		}
	})
}

// TestMCPSessionReconnectsAfterDaemonIdleShutdown is the regression test for a quiet session that outlived its daemon:
// once the daemon has idled out and exited, the next call starts it again and succeeds.
func TestMCPSessionReconnectsAfterDaemonIdleShutdown(t *testing.T) {
	isolateUserDirs(t)
	sock := filepath.Join(socketDir(t), "s.sock")
	spawns, exits := spawnIdleDaemons(t, "1s")
	session, stop := startMCP(t, []string{"--socket", sock})

	if res := callMCPTool(t, session, "inspect", `{"mode":"stats"}`); res.IsError {
		t.Fatalf("first call failed: %s", toolText(res))
	}
	if n := spawns.Load(); n != 1 {
		t.Fatalf("spawns after the first call = %d, want 1", n)
	}

	select {
	case <-exits:
	case <-time.After(10 * time.Second):
		t.Fatal("daemon did not idle out")
	}

	if res := callMCPTool(t, session, "inspect", `{"mode":"stats"}`); res.IsError {
		t.Fatalf("call after the daemon idled out failed: %s", toolText(res))
	}
	if n := spawns.Load(); n != 2 {
		t.Fatalf("spawns after reconnecting = %d, want 2", n)
	}
	stop()
}

// TestMCPKeepAliveKeepsQuietSessionAlive checks the keepalive: once a session has lazily connected its daemon,
// sending nothing for longer than the daemon's idle timeout keeps the daemon running so it is not started again.
func TestMCPKeepAliveKeepsQuietSessionAlive(t *testing.T) {
	isolateUserDirs(t)
	t.Setenv(brand.EnvVar("DAEMON_IDLE"), "1s")
	sock := filepath.Join(socketDir(t), "s.sock")
	spawns, exits := spawnIdleDaemons(t, "1s")
	session, stop := startMCP(t, []string{"--socket", sock})

	// First call triggers the lazy daemon connection.
	if res := callMCPTool(t, session, "inspect", `{"mode":"stats"}`); res.IsError {
		t.Fatalf("initial call failed: %s", toolText(res))
	}
	if n := spawns.Load(); n != 1 {
		t.Fatalf("spawns after initial call = %d, want 1", n)
	}

	select {
	case <-exits:
		t.Fatal("daemon idled out although the keepalive probes the quiet session")
	case <-time.After(2500 * time.Millisecond):
	}
	if res := callMCPTool(t, session, "inspect", `{"mode":"stats"}`); res.IsError {
		t.Fatalf("call after the quiet period failed: %s", toolText(res))
	}
	if n := spawns.Load(); n != 1 {
		t.Fatalf("spawns = %d, want the one daemon the session started", n)
	}
	stop()
}

// TestMCPLazyStartupDoesNotSpawnDaemonOnInitializeOrListTools verifies that initialize and tools/list never spawn
// the shared daemon; the daemon starts only on the first tools/call.
func TestMCPLazyStartupDoesNotSpawnDaemonOnInitializeOrListTools(t *testing.T) {
	isolateUserDirs(t)
	t.Setenv(brand.EnvVar("DAEMON_IDLE"), "1s")
	sock := filepath.Join(socketDir(t), "lazy.sock")
	spawns, _ := spawnIdleDaemons(t, "5s")
	session, stop := startMCP(t, []string{"--socket", sock})

	if _, err := session.ListTools(t.Context(), nil); err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	// Let at least one keepalive tick pass to ensure it does not start a daemon before the first tool call.
	time.Sleep(400 * time.Millisecond)
	if n := spawns.Load(); n != 0 {
		t.Fatalf("spawns after initialize + tools/list = %d, want 0", n)
	}

	if res := callMCPTool(t, session, "inspect", `{"mode":"stats"}`); res.IsError {
		t.Fatalf("first tool call failed: %s", toolText(res))
	}
	if n := spawns.Load(); n != 1 {
		t.Fatalf("spawns after first tool call = %d, want 1", n)
	}
	if code := stop(); code != exitOK {
		t.Fatalf("mcp exit = %d, want %d", code, exitOK)
	}
}

// TestMCPRejectsOversizedExplicitSocket checks that an explicit --socket over the OS sun_path limit exits 2.
func TestMCPRejectsOversizedExplicitSocket(t *testing.T) {
	isolateUserDirs(t)
	oversized := "/" + strings.Repeat("a", daemon.MaxSocketPath(runtime.GOOS)+10) + ".sock"
	var stderr syncBuffer
	env := runEnv{stdin: strings.NewReader(""), stdout: io.Discard, stderr: &stderr, getenv: os.Getenv, deps: Deps{}}
	code := executeMCP(t.Context(), []string{"--socket", oversized}, env)
	if code != exitUsage {
		t.Fatalf("executeMCP oversized --socket exit = %d, want %d; stderr: %s", code, exitUsage, stderr.String())
	}
}
