package cli

import (
	"context"
	"errors"
	"fmt"
	"os/signal"
	"strings"

	"github.com/webtile-oss/track/internal/brand"
	"github.com/webtile-oss/track/internal/config"
	"github.com/webtile-oss/track/internal/daemon"
	"github.com/webtile-oss/track/internal/version"
)

// runServe runs the shared daemon until SIGINT, SIGTERM, or SIGHUP asks it to drain and stop.
func runServe(ctx context.Context, args []string, e runEnv) int {
	sigCtx, stop := signal.NotifyContext(ctx, serveSignals()...)
	defer stop()
	return executeServe(sigCtx, args, e, nil)
}

// executeServe parses serve flags and runs the daemon until ctx is canceled, POST /v1/shutdown arrives, or the idle
// timeout elapses. onListening, when non-nil, receives the bound TCP address and Unix socket path once serving begins.
// Auto-started daemons receive exactly --socket, --listen, and --auto-started from daemon.EnsureRunning.
func executeServe(ctx context.Context, args []string, e runEnv, onListening func(tcpAddr, unixPath string)) int {
	fs := newFlagSet("serve", "serve [flags]", e.stderr)
	socket := fs.String("socket", "", "Unix socket path; with neither --socket nor --listen the default socket is served on Linux and macOS, and 127.0.0.1:4245 on Windows")
	listen := fs.String("listen", "", "TCP listen address such as 127.0.0.1:4245, or off to disable TCP")
	authToken := fs.String("auth-token", "", "Bearer token for TCP listeners (default: the per-user token in the data directory; prefer "+brand.EnvVar("AUTH_TOKEN")+")")
	idle := fs.Duration("idle", config.DefaultDaemonIdleTimeout, "shut down after this idle duration; 0 disables idle shutdown")
	autoStarted := fs.Bool("auto-started", false, "internal: set when another webtile-track command started this daemon")
	if code, done := parseFlags(fs, args); done {
		return code
	}

	cfg, code, ok := loadConfig(e, false)
	if !ok {
		return code
	}
	explicit := visitedFlags(fs)
	idleTimeout := cfg.DaemonIdleTimeout
	if explicit["idle"] {
		idleTimeout = *idle
	}
	if idleTimeout < 0 {
		return usageError(e.stderr, fmt.Errorf("--idle must be >= 0, got %s", idleTimeout))
	}
	socketPath := flagOrEnv(explicit["socket"], strings.TrimSpace(*socket), strings.TrimSpace(e.getenv(brand.EnvVar("SOCKET"))), "")
	listenAddr := flagOrEnv(explicit["listen"], strings.TrimSpace(*listen), strings.TrimSpace(e.getenv(brand.EnvVar("LISTEN"))), "")
	token := flagOrEnv(explicit["auth-token"], strings.TrimSpace(*authToken), strings.TrimSpace(e.getenv(brand.EnvVar("AUTH_TOKEN"))), "")

	dataDir, err := cfg.ResolveDataDir(e.getenv)
	if err != nil {
		return reportError(e.stderr, err)
	}
	if e.deps.NewLocalBackend == nil {
		return reportError(e.stderr, errLocalEngineUnavailable)
	}
	backend, err := e.deps.NewLocalBackend(cfg)
	if err != nil {
		return reportError(e.stderr, fmt.Errorf("open local store: %w", err))
	}
	defer func() { _ = backend.Close() }()

	srv, err := daemon.New(daemon.Options{
		Backend:     backend,
		Version:     version.Version,
		Listen:      listenAddr,
		SocketPath:  socketPath,
		AuthToken:   token,
		DataDir:     dataDir,
		AutoStarted: *autoStarted,
		IdleTimeout: idleTimeout,
		Logger:      newLogger(e.stderr, cfg.LogLevel),
		OnListening: onListening,
	})
	if err != nil {
		if _, isConfig := errors.AsType[*daemon.ConfigError](err); isConfig {
			return usageError(e.stderr, err)
		}
		return reportError(e.stderr, err)
	}
	if err := srv.Serve(ctx); err != nil {
		return reportError(e.stderr, err)
	}
	return exitOK
}
