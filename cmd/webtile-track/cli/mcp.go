package cli

import (
	"context"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/webtile-oss/track/internal/config"
	"github.com/webtile-oss/track/internal/daemon"
	"github.com/webtile-oss/track/internal/mcpserver"
	"github.com/webtile-oss/track/internal/model"
	"github.com/webtile-oss/track/internal/selfupdate"
	"github.com/webtile-oss/track/internal/terr"
	"github.com/webtile-oss/track/internal/version"
)

// runMCP serves the native MCP server over stdio until stdin closes or an interrupt arrives.
func runMCP(ctx context.Context, args []string, e runEnv) int {
	sigCtx, stop := signal.NotifyContext(ctx, interruptSignals()...)
	defer stop()
	return executeMCP(sigCtx, args, e)
}

// executeMCP connects the backend, wires the opt-in release notifier, and serves MCP over the invocation's stdio.
// Stdout carries strictly JSON-RPC frames; logs and diagnostics go to stderr.
func executeMCP(ctx context.Context, args []string, e runEnv) int {
	fs := newFlagSet("mcp", "mcp [flags]", e.stderr)
	cf := bindConnectFlags(fs, true)
	if code, done := parseFlags(fs, args); done {
		return code
	}
	cfg, code, ok := loadConfig(e, false)
	if !ok {
		return code
	}
	logger := newLogger(e.stderr, cfg.LogLevel)
	// The daemon's working directory is unrelated to this session's repository, so the workspace of this process is
	// resolved once here and supplied to every request that names none.
	workspace, err := resolveWorkspace("")
	if err != nil {
		return reportError(e.stderr, err)
	}
	s := cf.resolve(fs, e.getenv)
	if !s.standalone && s.socketExplicit {
		if err := daemon.CheckSocketPath(s.socket); err != nil {
			return usageError(e.stderr, err)
		}
	}
	backend, closeBackend, err := connectMCPBackend(ctx, s, cfg, e)
	if err != nil {
		if ctx.Err() != nil {
			return exitOK
		}
		return reportError(e.stderr, err)
	}
	defer func() { _ = closeBackend() }()

	notifier := newReleaseNotifier(cfg.UpdateCheck, logger)
	return serveMCP(ctx, defaultWorkspaceBackend{Backend: backend, workspace: workspace}, notifier, logger, e)
}

// connectMCPBackend configures an MCP session lazily: neither initialize nor tools/list opens a local store or
// spawns the shared daemon. The first tool call opens the standalone engine or starts/joins the daemon; once
// connected, a keepalive probes the daemon until the returned close function runs.
func connectMCPBackend(ctx context.Context, s connectSettings, cfg config.Config, e runEnv) (model.Backend, func() error, error) {
	if s.standalone {
		lb := newLazyBackend(func(callCtx context.Context) (model.Backend, func() error, error) {
			return connectBackend(callCtx, s, cfg, e)
		})
		return lb, lb.Close, nil
	}
	logger := newLogger(e.stderr, cfg.LogLevel)
	s, err := s.withConfig(cfg, e.getenv)
	if err != nil {
		return nil, nil, err
	}
	rb := newReconnectingBackend(s.connector(logger), logger)
	keepCtx, stopKeepAlive := context.WithCancel(ctx)
	go keepDaemonAlive(keepCtx, rb, keepAliveInterval(cfg.DaemonIdleTimeout))
	return rb, func() error {
		stopKeepAlive()
		return rb.Close()
	}, nil
}

// lazyBackend defers opening a standalone backend until the first tool call so initialize and tools/list never
// touch disk or spawn a background process.
type lazyBackend struct {
	mu      sync.Mutex
	connect func(context.Context) (model.Backend, func() error, error)
	backend model.Backend
	closeFn func() error
	closed  bool
}

var _ model.Backend = (*lazyBackend)(nil)

func newLazyBackend(connect func(context.Context) (model.Backend, func() error, error)) *lazyBackend {
	return &lazyBackend{connect: connect}
}

func (l *lazyBackend) resolve(ctx context.Context) (model.Backend, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return nil, terr.New(terr.CodeDaemonUnavailable, "backend closed")
	}
	if l.backend != nil {
		return l.backend, nil
	}
	b, closeFn, err := l.connect(ctx)
	if err != nil {
		return nil, err
	}
	l.backend = b
	l.closeFn = closeFn
	return b, nil
}

func (l *lazyBackend) Close() error {
	l.mu.Lock()
	l.closed = true
	closeFn := l.closeFn
	l.backend = nil
	l.closeFn = nil
	l.mu.Unlock()
	if closeFn != nil {
		return closeFn()
	}
	return nil
}

func (l *lazyBackend) Lookup(ctx context.Context, req model.LookupRequest) (*model.LookupResponse, error) {
	b, err := l.resolve(ctx)
	if err != nil {
		return nil, err
	}
	return b.Lookup(ctx, req)
}

func (l *lazyBackend) Record(ctx context.Context, req model.RecordRequest) (*model.RecordResponse, error) {
	b, err := l.resolve(ctx)
	if err != nil {
		return nil, err
	}
	return b.Record(ctx, req)
}

func (l *lazyBackend) Feedback(ctx context.Context, req model.FeedbackRequest) (*model.FeedbackResponse, error) {
	b, err := l.resolve(ctx)
	if err != nil {
		return nil, err
	}
	return b.Feedback(ctx, req)
}

func (l *lazyBackend) Inspect(ctx context.Context, req model.InspectRequest) (*model.InspectResponse, error) {
	b, err := l.resolve(ctx)
	if err != nil {
		return nil, err
	}
	return b.Inspect(ctx, req)
}

func (l *lazyBackend) Precheck(ctx context.Context, req model.PrecheckRequest) (*model.PrecheckResponse, error) {
	b, err := l.resolve(ctx)
	if err != nil {
		return nil, err
	}
	return b.Precheck(ctx, req)
}

func (l *lazyBackend) HandleHookEvent(ctx context.Context, req model.HookEventRequest) (*model.HookEventResponse, error) {
	b, err := l.resolve(ctx)
	if err != nil {
		return nil, err
	}
	return b.HandleHookEvent(ctx, req)
}

func (l *lazyBackend) Mine(ctx context.Context, req model.MineRequest) (*model.MineResponse, error) {
	b, err := l.resolve(ctx)
	if err != nil {
		return nil, err
	}
	return b.Mine(ctx, req)
}

func (l *lazyBackend) Export(ctx context.Context, req model.ExportRequest) (*model.ExportResponse, error) {
	b, err := l.resolve(ctx)
	if err != nil {
		return nil, err
	}
	return b.Export(ctx, req)
}

func (l *lazyBackend) Import(ctx context.Context, req model.ImportRequest) (*model.ImportResponse, error) {
	b, err := l.resolve(ctx)
	if err != nil {
		return nil, err
	}
	return b.Import(ctx, req)
}

func (l *lazyBackend) Status(ctx context.Context, req model.StatusRequest) (*model.StatusResponse, error) {
	b, err := l.resolve(ctx)
	if err != nil {
		return nil, err
	}
	return b.Status(ctx, req)
}

// defaultWorkspaceBackend supplies a workspace to every request that names none. The daemon resolves an empty workspace
// against its own working directory, so without this an MCP session without an explicit workspace would read and write
// another repository's store.
type defaultWorkspaceBackend struct {
	model.Backend
	workspace string
}

// Lookup fills in the default workspace and forwards the request.
func (b defaultWorkspaceBackend) Lookup(ctx context.Context, req model.LookupRequest) (*model.LookupResponse, error) {
	if req.Workspace == "" {
		req.Workspace = b.workspace
	}
	return b.Backend.Lookup(ctx, req)
}

// Record fills in the default workspace and forwards the request.
func (b defaultWorkspaceBackend) Record(ctx context.Context, req model.RecordRequest) (*model.RecordResponse, error) {
	if req.Workspace == "" {
		req.Workspace = b.workspace
	}
	return b.Backend.Record(ctx, req)
}

// Feedback fills in the default workspace and forwards the request.
func (b defaultWorkspaceBackend) Feedback(ctx context.Context, req model.FeedbackRequest) (*model.FeedbackResponse, error) {
	if req.Workspace == "" {
		req.Workspace = b.workspace
	}
	return b.Backend.Feedback(ctx, req)
}

// Inspect fills in the default workspace and forwards the request.
func (b defaultWorkspaceBackend) Inspect(ctx context.Context, req model.InspectRequest) (*model.InspectResponse, error) {
	if req.Workspace == "" {
		req.Workspace = b.workspace
	}
	return b.Backend.Inspect(ctx, req)
}

// Precheck fills in the default workspace and forwards the request.
func (b defaultWorkspaceBackend) Precheck(ctx context.Context, req model.PrecheckRequest) (*model.PrecheckResponse, error) {
	if req.Workspace == "" {
		req.Workspace = b.workspace
	}
	return b.Backend.Precheck(ctx, req)
}

// HandleHookEvent fills in the default workspace and forwards the event.
func (b defaultWorkspaceBackend) HandleHookEvent(ctx context.Context, req model.HookEventRequest) (*model.HookEventResponse, error) {
	if req.Workspace == "" {
		req.Workspace = b.workspace
	}
	return b.Backend.HandleHookEvent(ctx, req)
}

// Mine fills in the default workspace and forwards the request.
func (b defaultWorkspaceBackend) Mine(ctx context.Context, req model.MineRequest) (*model.MineResponse, error) {
	if req.Workspace == "" {
		req.Workspace = b.workspace
	}
	return b.Backend.Mine(ctx, req)
}

// Export fills in the default workspace and forwards the request.
func (b defaultWorkspaceBackend) Export(ctx context.Context, req model.ExportRequest) (*model.ExportResponse, error) {
	if req.Workspace == "" {
		req.Workspace = b.workspace
	}
	return b.Backend.Export(ctx, req)
}

// Import fills in the default workspace and forwards the request.
func (b defaultWorkspaceBackend) Import(ctx context.Context, req model.ImportRequest) (*model.ImportResponse, error) {
	if req.Workspace == "" {
		req.Workspace = b.workspace
	}
	return b.Backend.Import(ctx, req)
}

// Status fills in the default workspace and forwards the request.
func (b defaultWorkspaceBackend) Status(ctx context.Context, req model.StatusRequest) (*model.StatusResponse, error) {
	if req.Workspace == "" {
		req.Workspace = b.workspace
	}
	return b.Backend.Status(ctx, req)
}

// newReleaseNotifier configures the optional daily release check. It stays off unless the update-check setting or
// WEBTILE_TRACK_UPDATE_CHECK enables it, and a development build makes no network request.
func newReleaseNotifier(envValue string, logger *slog.Logger) *selfupdate.Notifier {
	settingPath, cachePath, err := releaseCheckPaths()
	if err != nil {
		logger.Debug("user directories unavailable; release check uses memory only", "err", err)
	}
	state, err := selfupdate.Resolve(envValue, settingPath)
	if err != nil {
		logger.Warn("release check setting unreadable; keeping the check disabled", "err", err)
	}
	return selfupdate.NewNotifier(selfupdate.NotifierOptions{
		Enabled:   state.On,
		Current:   version.Version,
		Client:    &selfupdate.Client{},
		CachePath: cachePath,
		Logger:    logger,
	})
}

// serveMCP runs the MCP server over the invocation's stdio. The release check runs in the background and is waited
// for before the function returns.
func serveMCP(ctx context.Context, backend model.Backend, notifier *selfupdate.Notifier, logger *slog.Logger, e runEnv) int {
	instructions := mcpserver.DefaultInstructions
	if extra := notifier.Instructions(); extra != "" {
		instructions += "\n\n" + extra
	}
	server := mcpserver.NewServerWithOptions(backend, version.Version, mcpserver.Options{
		Logger:       logger,
		Instructions: instructions,
		Notice:       notifier.Notice,
	})

	checkCtx, stopCheck := context.WithCancel(ctx)
	checked := make(chan struct{})
	go func() {
		defer close(checked)
		notifier.Run(checkCtx)
	}()
	defer func() {
		stopCheck()
		<-checked
	}()

	var err error
	if isProcessStdio(e.stdin, e.stdout) {
		err = mcpserver.ServeStdio(ctx, server)
	} else {
		err = serveMCPStreams(ctx, server, e.stdin, e.stdout)
	}
	if ctx.Err() != nil {
		return exitOK
	}
	if err != nil {
		return reportError(e.stderr, err)
	}
	return exitOK
}

// serveMCPStreams serves server over injected streams. The process stdio path uses mcpserver.ServeStdio, which also
// drains in-flight requests after stdin closes; this path serves caller-supplied streams such as tests.
func serveMCPStreams(ctx context.Context, server *mcp.Server, stdin io.Reader, stdout io.Writer) error {
	transport := &mcp.IOTransport{
		Reader: io.NopCloser(stdin),
		Writer: nopWriteCloser{Writer: stdout},
	}
	return server.Run(ctx, transport)
}

// isProcessStdio reports whether the streams are the process's own standard input and output.
func isProcessStdio(stdin io.Reader, stdout io.Writer) bool {
	return stdin == io.Reader(os.Stdin) && stdout == io.Writer(os.Stdout)
}

// nopWriteCloser adds a no-op Close so the caller keeps ownership of the stream.
type nopWriteCloser struct {
	io.Writer
}

// Close is a no-op.
func (nopWriteCloser) Close() error {
	return nil
}
