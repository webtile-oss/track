package cli

import (
	"context"
	"io"
	"log/slog"
	"os"
	"os/signal"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/webtile-oss/track/internal/config"
	"github.com/webtile-oss/track/internal/mcpserver"
	"github.com/webtile-oss/track/internal/model"
	"github.com/webtile-oss/track/internal/selfupdate"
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
	cfg, code, ok := loadConfig(e)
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
	backend, closeBackend, err := connectMCPBackend(ctx, cf.resolve(fs, e.getenv), cfg, e)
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

// connectMCPBackend connects an MCP session. --standalone uses the in-process engine. Otherwise the shared daemon is started
// or joined now, behind a reconnectingBackend, and a keepalive probes it until the returned close function runs.
func connectMCPBackend(ctx context.Context, s connectSettings, cfg config.Config, e runEnv) (model.Backend, func() error, error) {
	if s.standalone {
		return connectBackend(ctx, s, cfg, e)
	}
	logger := newLogger(e.stderr, cfg.LogLevel)
	s, err := s.withConfig(cfg, e.getenv)
	if err != nil {
		return nil, nil, err
	}
	rb := newReconnectingBackend(s.connector(logger), logger)
	if _, err := rb.current(ctx); err != nil {
		return nil, nil, err
	}
	keepCtx, stopKeepAlive := context.WithCancel(ctx)
	go keepDaemonAlive(keepCtx, rb, keepAliveInterval(cfg.DaemonIdleTimeout))
	return rb, func() error {
		stopKeepAlive()
		return rb.Close()
	}, nil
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
