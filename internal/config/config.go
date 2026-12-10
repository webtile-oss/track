// Package config defines runtime configuration defaults, validation, and environment resolution for webtile-track.
package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/webtile-oss/track/internal/brand"
)

// Default runtime limits, paths, and retrieval thresholds.
const (
	DefaultLogLevel          = "info"
	DefaultListenAddr        = "127.0.0.1:4245"
	DefaultDaemonIdleTimeout = 30 * time.Minute
	DefaultRequestTimeout    = 10 * time.Second
	DefaultHookTimeout       = 1500 * time.Millisecond
	DefaultGitTimeout        = 5 * time.Second
	DefaultMaxLookupCards    = 3
	DefaultMaxReadConns      = 4
	DefaultBusyTimeoutMs     = 5000
	DefaultDFMaxRatio        = 0.25
	DefaultMinIDFMassRatio   = 0.35
	DefaultRRFK              = 60
	DefaultMaxOpenStores     = 16
	DefaultEpisodeTTL        = 2 * time.Hour
)

// Config holds runtime settings shared by the store, engine, daemon, MCP server, hooks, and CLI.
type Config struct {
	// LogLevel is one of debug, info, warn, error.
	LogLevel string
	// DataDir overrides the root directory for per-repo SQLite stores (empty uses <userDataDir>/webtile/track).
	DataDir string
	// DaemonIdleTimeout shuts down an idle auto-started daemon after this duration (0 disables).
	DaemonIdleTimeout time.Duration
	// RequestTimeout bounds backend operations.
	RequestTimeout time.Duration
	// HookTimeout bounds latency-sensitive PreToolUse/PostToolUse hook checks.
	HookTimeout time.Duration
	// GitTimeout bounds git subprocess invocations.
	GitTimeout time.Duration
	// MaxLookupCards caps the number of Pattern Cards returned per lookup (1..10).
	MaxLookupCards int
	// MaxReadConns bounds concurrent SQLite reader connections per repository store.
	MaxReadConns int
	// BusyTimeoutMs sets SQLite busy_timeout in milliseconds.
	BusyTimeoutMs int
	// DFMaxRatio drops query tokens appearing in more than this fraction of cards during BM25 lookup.
	DFMaxRatio float64
	// MinIDFMassRatio requires lexical hits to cover at least this fraction of query IDF mass.
	MinIDFMassRatio float64
	// MaxOpenStores caps simultaneously open per-repo SQLite stores in the shared daemon (LRU eviction).
	MaxOpenStores int
	// EpisodeTTL expires inactive in-memory debugging episodes after this duration.
	EpisodeTTL time.Duration
	// UpdateCheck controls the optional daily release check ("", "on", or "off").
	UpdateCheck string
}

// Default returns a Config populated with safe production defaults.
func Default() Config {
	return Config{
		LogLevel:          DefaultLogLevel,
		DaemonIdleTimeout: DefaultDaemonIdleTimeout,
		RequestTimeout:    DefaultRequestTimeout,
		HookTimeout:       DefaultHookTimeout,
		GitTimeout:        DefaultGitTimeout,
		MaxLookupCards:    DefaultMaxLookupCards,
		MaxReadConns:      DefaultMaxReadConns,
		BusyTimeoutMs:     DefaultBusyTimeoutMs,
		DFMaxRatio:        DefaultDFMaxRatio,
		MinIDFMassRatio:   DefaultMinIDFMassRatio,
		MaxOpenStores:     DefaultMaxOpenStores,
		EpisodeTTL:        DefaultEpisodeTTL,
	}
}

// FromEnv overlays WEBTILE_TRACK_* environment variables onto Default.
func FromEnv(getenv func(string) string) (Config, error) {
	if getenv == nil {
		getenv = os.Getenv
	}
	cfg := Default()
	if v := strings.TrimSpace(getenv(brand.EnvVar("LOG_LEVEL"))); v != "" {
		cfg.LogLevel = strings.ToLower(v)
	}
	if v := strings.TrimSpace(getenv(brand.EnvVar("DATA_DIR"))); v != "" {
		cfg.DataDir = filepath.Clean(v)
	}
	if v := strings.TrimSpace(getenv(brand.EnvVar("DAEMON_IDLE"))); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil {
			return Config{}, fmt.Errorf("%s: %w", brand.EnvVar("DAEMON_IDLE"), err)
		}
		cfg.DaemonIdleTimeout = d
	}
	if v := strings.TrimSpace(getenv(brand.EnvVar("REQUEST_TIMEOUT"))); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil {
			return Config{}, fmt.Errorf("%s: %w", brand.EnvVar("REQUEST_TIMEOUT"), err)
		}
		cfg.RequestTimeout = d
	}
	if v := strings.TrimSpace(getenv(brand.EnvVar("HOOK_TIMEOUT"))); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil {
			return Config{}, fmt.Errorf("%s: %w", brand.EnvVar("HOOK_TIMEOUT"), err)
		}
		cfg.HookTimeout = d
	}
	if v := strings.TrimSpace(getenv(brand.EnvVar("MAX_LOOKUP_CARDS"))); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			return Config{}, fmt.Errorf("%s: %w", brand.EnvVar("MAX_LOOKUP_CARDS"), err)
		}
		cfg.MaxLookupCards = n
	}
	if v := strings.TrimSpace(getenv(brand.EnvVar("UPDATE_CHECK"))); v != "" {
		cfg.UpdateCheck = strings.ToLower(v)
	}
	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// Validate verifies all Config fields are within safe operational bounds.
func (c Config) Validate() error {
	switch c.LogLevel {
	case "debug", "info", "warn", "error":
	default:
		return fmt.Errorf("log level must be debug, info, warn, or error, got %q", c.LogLevel)
	}
	if c.DaemonIdleTimeout < 0 {
		return fmt.Errorf("daemon idle timeout must be >= 0, got %v", c.DaemonIdleTimeout)
	}
	if c.RequestTimeout <= 0 {
		return fmt.Errorf("request timeout must be > 0, got %v", c.RequestTimeout)
	}
	if c.HookTimeout <= 0 {
		return fmt.Errorf("hook timeout must be > 0, got %v", c.HookTimeout)
	}
	if c.GitTimeout <= 0 {
		return fmt.Errorf("git timeout must be > 0, got %v", c.GitTimeout)
	}
	if c.MaxLookupCards < 1 || c.MaxLookupCards > 10 {
		return fmt.Errorf("max lookup cards must be in [1, 10], got %d", c.MaxLookupCards)
	}
	if c.MaxReadConns < 1 || c.MaxReadConns > 16 {
		return fmt.Errorf("max read conns must be in [1, 16], got %d", c.MaxReadConns)
	}
	if c.BusyTimeoutMs < 0 {
		return fmt.Errorf("busy timeout ms must be >= 0, got %d", c.BusyTimeoutMs)
	}
	if c.DFMaxRatio <= 0 || c.DFMaxRatio > 1 {
		return fmt.Errorf("df max ratio must be in (0, 1], got %v", c.DFMaxRatio)
	}
	if c.MinIDFMassRatio < 0 || c.MinIDFMassRatio > 1 {
		return fmt.Errorf("min idf mass ratio must be in [0, 1], got %v", c.MinIDFMassRatio)
	}
	if c.MaxOpenStores < 1 {
		return fmt.Errorf("max open stores must be >= 1, got %d", c.MaxOpenStores)
	}
	if c.EpisodeTTL <= 0 {
		return fmt.Errorf("episode ttl must be > 0, got %v", c.EpisodeTTL)
	}
	switch c.UpdateCheck {
	case "", "on", "off":
	default:
		return fmt.Errorf("update check must be empty, on, or off, got %q", c.UpdateCheck)
	}
	return nil
}

// ResolveDataDir returns the configured DataDir or the OS-appropriate user data directory
// (<XDG_DATA_HOME or ~/.local/share on Unix, %LOCALAPPDATA% on Windows>/webtile/track).
func (c Config) ResolveDataDir(getenv func(string) string) (string, error) {
	if c.DataDir != "" {
		return c.DataDir, nil
	}
	if getenv == nil {
		getenv = os.Getenv
	}
	if xdg := strings.TrimSpace(getenv("XDG_DATA_HOME")); xdg != "" {
		return brand.DirPath(xdg), nil
	}
	if localAppData := strings.TrimSpace(getenv("LOCALAPPDATA")); localAppData != "" {
		return brand.DirPath(localAppData), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home directory: %w", err)
	}
	return brand.DirPath(filepath.Join(home, ".local", "share")), nil
}

// RepoDBPath returns the SQLite file path for repoID under dataDir.
func RepoDBPath(dataDir, repoID string) string {
	return filepath.Join(dataDir, "repos", repoID+".db")
}
