package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"runtime"
	"strings"
	"time"

	"github.com/webtile-oss/track/internal/brand"
	"github.com/webtile-oss/track/internal/config"
	"github.com/webtile-oss/track/internal/daemon"
	"github.com/webtile-oss/track/internal/model"
	"github.com/webtile-oss/track/internal/version"
)

// daemonProbeTimeout bounds one health probe of a daemon endpoint.
const daemonProbeTimeout = 2 * time.Second

// errLocalEngineUnavailable reports that this build did not link an in-process storage engine.
var errLocalEngineUnavailable = errors.New("the local storage engine is not linked into this build")

// daemonSpawn overrides detached daemon spawning in daemon.EnsureRunning. Nil uses the real spawn. Tests set it so
// they never start a real process.
var daemonSpawn func(ctx context.Context, exe string, args []string, env []string, logPath string) error

// connectFlags holds the flags that select how a command reaches its backend.
type connectFlags struct {
	standalone bool
	socket     string
	listen     string
	authToken  string
}

// bindConnectFlags registers the connection flags on fs. --standalone is registered only when standalone is set,
// because commands such as stop always talk to the daemon.
func bindConnectFlags(fs *flag.FlagSet, standalone bool) *connectFlags {
	cf := &connectFlags{}
	if standalone {
		fs.BoolVar(&cf.standalone, "standalone", false, "run the storage engine in this process instead of the shared daemon")
	}
	fs.StringVar(&cf.socket, "socket", "", "daemon Unix socket path (default under $XDG_RUNTIME_DIR or user cache dir)")
	fs.StringVar(&cf.listen, "listen", "", "daemon loopback TCP address host:port, used instead of the socket when --socket is not set (default 127.0.0.1:4245)")
	fs.StringVar(&cf.authToken, "auth-token", "", "Bearer token for an authenticated daemon (default: the per-user token; prefer the "+brand.EnvVar("AUTH_TOKEN")+" environment variable)")
	return cf
}

// connectSettings is the resolved connection plan of one invocation.
type connectSettings struct {
	standalone     bool
	socket         string
	socketExplicit bool
	listen         string
	listenExplicit bool
	authToken      string
	// dataDir holds the per-user token of a TCP daemon. withConfig sets it from the configuration.
	dataDir string
}

// resolve applies flag > environment > default precedence. A TCP address set without an explicit socket selects TCP
// over the default socket. Windows has no Unix sockets, so it always uses TCP.
func (cf *connectFlags) resolve(fs *flag.FlagSet, getenv func(string) string) connectSettings {
	explicit := visitedFlags(fs)
	envSocket := strings.TrimSpace(getenv(brand.EnvVar("SOCKET")))
	envListen := strings.TrimSpace(getenv(brand.EnvVar("LISTEN")))
	envToken := strings.TrimSpace(getenv(brand.EnvVar("AUTH_TOKEN")))

	s := connectSettings{
		standalone:     cf.standalone,
		socket:         flagOrEnv(explicit["socket"], strings.TrimSpace(cf.socket), envSocket, daemon.DefaultSocketPathWith(getenv)),
		socketExplicit: explicit["socket"] || envSocket != "",
		listen:         flagOrEnv(explicit["listen"], strings.TrimSpace(cf.listen), envListen, config.DefaultListenAddr),
		listenExplicit: explicit["listen"] || envListen != "",
		authToken:      flagOrEnv(explicit["auth-token"], strings.TrimSpace(cf.authToken), envToken, ""),
	}
	if s.listenExplicit && !s.socketExplicit {
		s.socket = ""
	}
	if runtime.GOOS == "windows" {
		s.socket = ""
	}
	return s
}

// withConfig records the data directory of cfg. A TCP daemon's per-user token lives there.
func (s connectSettings) withConfig(cfg config.Config, getenv func(string) string) (connectSettings, error) {
	dataDir, err := cfg.ResolveDataDir(getenv)
	if err != nil {
		return s, fmt.Errorf("resolve data directory: %w", err)
	}
	s.dataDir = dataDir
	return s, nil
}

// ensureOptions builds the daemon.EnsureRunning options for s.
func (s connectSettings) ensureOptions(logger *slog.Logger) daemon.EnsureOptions {
	opts := daemon.EnsureOptions{
		SocketPath: s.socket,
		ListenAddr: s.listen,
		AuthToken:  s.authToken,
		DataDir:    s.dataDir,
		Version:    version.Version,
		Spawn:      daemonSpawn,
		Logger:     logger,
	}
	if s.socket == "" && s.authToken != "" {
		// The token travels in the child environment, never on its command line.
		opts.Env = []string{brand.EnvVar("AUTH_TOKEN") + "=" + s.authToken}
	}
	return opts
}

// connector returns the function that starts or joins the shared daemon and opens a client on it.
func (s connectSettings) connector(logger *slog.Logger) func(ctx context.Context) (*daemon.Client, error) {
	return func(ctx context.Context) (*daemon.Client, error) {
		ep, err := daemon.EnsureRunning(ctx, s.ensureOptions(logger))
		if err != nil {
			return nil, err
		}
		return s.clientFor(ep)
	}
}

// clientFor opens a client on ep. A TCP endpoint is authenticated with the explicit token, or else with the per-user
// token of the data directory.
func (s connectSettings) clientFor(ep daemon.Endpoint) (*daemon.Client, error) {
	token := s.authToken
	if ep.BaseURL != "" {
		resolved, err := daemon.ResolveTCPToken(s.authToken, s.dataDir)
		if err != nil {
			return nil, err
		}
		token = resolved
	}
	return daemon.NewClientFromEndpoint(ep, token)
}

// connectBackend returns the backend a command should use: the in-process engine for --standalone, otherwise the
// shared daemon, started on demand. The returned cleanup closes the backend.
func connectBackend(ctx context.Context, s connectSettings, cfg config.Config, e runEnv) (model.Backend, func() error, error) {
	return connectBackendMode(ctx, s, cfg, e, false)
}

// connectBackendMode connects like connectBackend, opening an existing local store read-only when readOnly is true
// and running in --standalone mode.
func connectBackendMode(ctx context.Context, s connectSettings, cfg config.Config, e runEnv, readOnly bool) (model.Backend, func() error, error) {
	if s.standalone {
		ctor := e.deps.NewLocalBackend
		if readOnly && e.deps.NewReadOnlyLocalBackend != nil {
			ctor = e.deps.NewReadOnlyLocalBackend
		}
		if ctor == nil {
			return nil, nil, errLocalEngineUnavailable
		}
		b, err := ctor(cfg)
		if err != nil {
			return nil, nil, fmt.Errorf("open local store: %w", err)
		}
		return b, b.Close, nil
	}
	s, err := s.withConfig(cfg, e.getenv)
	if err != nil {
		return nil, nil, err
	}
	c, err := s.connector(newLogger(e.stderr, cfg.LogLevel))(ctx)
	if err != nil {
		return nil, nil, err
	}
	return c, c.Close, nil
}

// openBackend loads the configuration, resolves cf, and connects. On failure it reports the problem on stderr, and
// also as one JSON failure object on stdout when asJSON is set, and returns the exit code to return; the backend is
// nil then.
func openBackend(ctx context.Context, e runEnv, cf *connectFlags, fs *flag.FlagSet, asJSON bool) (model.Backend, func() error, int) {
	return openBackendMode(ctx, e, cf, fs, false, asJSON)
}

// openReadOnlyBackend is openBackend for commands that only read from the store (lookup, precheck, inspect, status,
// export), so --standalone works inside read-only sandboxes.
func openReadOnlyBackend(ctx context.Context, e runEnv, cf *connectFlags, fs *flag.FlagSet, asJSON bool) (model.Backend, func() error, int) {
	return openBackendMode(ctx, e, cf, fs, true, asJSON)
}

func openBackendMode(ctx context.Context, e runEnv, cf *connectFlags, fs *flag.FlagSet, readOnly, asJSON bool) (model.Backend, func() error, int) {
	cfg, code, ok := loadConfig(e, asJSON)
	if !ok {
		return nil, nil, code
	}
	s := cf.resolve(fs, e.getenv)
	if !s.standalone && s.socketExplicit {
		if err := daemon.CheckSocketPath(s.socket); err != nil {
			return nil, nil, usageFailure(e.stdout, e.stderr, asJSON, err)
		}
	}
	b, done, err := connectBackendMode(ctx, s, cfg, e, readOnly)
	if err != nil {
		return nil, nil, reportFailure(e.stdout, e.stderr, asJSON, err)
	}
	return b, done, exitOK
}

// probeDaemon reports a running daemon without starting one. On Unix it probes only the Unix socket unless TCP was
// explicitly configured; on Windows (where sockets are unavailable) it probes TCP. It returns
// daemon.ErrDaemonUnreachable when no daemon answers. The caller owns the returned client.
func probeDaemon(ctx context.Context, s connectSettings) (*daemon.Client, *daemon.HealthResponse, string, error) {
	if s.socket != "" {
		c, h, err := tryDaemon(ctx, daemon.ClientOptions{SocketPath: s.socket, AuthToken: s.authToken})
		if err == nil {
			return c, h, s.socket, nil
		}
		if !errors.Is(err, daemon.ErrDaemonUnreachable) || s.socketExplicit || (runtime.GOOS != "windows" && !s.listenExplicit) {
			return nil, nil, s.socket, err
		}
	}
	if strings.EqualFold(s.listen, "off") {
		return nil, nil, s.listen, daemon.ErrDaemonUnreachable
	}
	token, err := daemon.ResolveTCPToken(s.authToken, s.dataDir)
	if err != nil {
		return nil, nil, s.listen, err
	}
	c, h, err := tryDaemon(ctx, daemon.ClientOptions{BaseURL: "http://" + s.listen, AuthToken: token})
	return c, h, s.listen, err
}

// tryDaemon probes the health endpoint of one daemon target. A responder that does not name this binary is refused.
func tryDaemon(ctx context.Context, opts daemon.ClientOptions) (*daemon.Client, *daemon.HealthResponse, error) {
	c, err := daemon.NewClient(opts)
	if err != nil {
		return nil, nil, err
	}
	probeCtx, cancel := context.WithTimeout(ctx, daemonProbeTimeout)
	defer cancel()
	health, err := c.Health(probeCtx)
	if err != nil {
		_ = c.Close()
		return nil, nil, err
	}
	if !health.OK || health.Service != brand.BinaryName {
		_ = c.Close()
		target := opts.BaseURL
		if target == "" {
			target = opts.SocketPath
		}
		return nil, nil, fmt.Errorf("the server at %s is not %s", target, brand.BinaryName)
	}
	return c, health, nil
}

// loadConfig reads the WEBTILE_TRACK_* environment into a validated config. An invalid setting is reported on stderr,
// and also as one JSON failure object on stdout when asJSON is set, and returns exitUsage with ok false.
func loadConfig(e runEnv, asJSON bool) (config.Config, int, bool) {
	cfg, err := config.FromEnv(e.getenv)
	if err != nil {
		return config.Config{}, usageFailure(e.stdout, e.stderr, asJSON, err), false
	}
	return cfg, exitOK, true
}

// newLogger returns a text logger on w at levelText, falling back to info for an unknown level.
func newLogger(w io.Writer, levelText string) *slog.Logger {
	var level slog.Level
	if err := level.UnmarshalText([]byte(levelText)); err != nil {
		level = slog.LevelInfo
	}
	return slog.New(slog.NewTextHandler(w, &slog.HandlerOptions{Level: level}))
}
