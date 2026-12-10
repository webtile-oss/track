package cli

import (
	"context"
	"io"
	"log/slog"
	"os"
	"os/signal"

	"github.com/modelcontextprotocol/go-sdk/mcp"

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
	backend, closeBackend, err := connectBackend(ctx, cf.resolve(fs, e.getenv), cfg, e)
	if err != nil {
		if ctx.Err() != nil {
			return exitOK
		}
		return reportError(e.stderr, err)
	}
	defer func() { _ = closeBackend() }()

	notifier := newReleaseNotifier(cfg.UpdateCheck, logger)
	return serveMCP(ctx, backend, notifier, logger, e)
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
