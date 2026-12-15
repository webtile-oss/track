// Package engine implements the Webtile Track backend that serves model.Backend: the pooled
// per-repository stores, the live episode tracker, and the grounded Pattern Card operations.
// This file defines the Service, its options, the store leases, and the repository and path helpers
// shared by every operation.
package engine

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/webtile-oss/track/internal/config"
	"github.com/webtile-oss/track/internal/freshness"
	"github.com/webtile-oss/track/internal/model"
	"github.com/webtile-oss/track/internal/repoid"
	"github.com/webtile-oss/track/internal/safety"
	"github.com/webtile-oss/track/internal/signature"
	"github.com/webtile-oss/track/internal/store"
	"github.com/webtile-oss/track/internal/terr"
)

// Compile-time check that Service serves the shared backend contract.
var _ model.Backend = (*Service)(nil)

// Retrieval, episode, and output bounds. The caps match the signature and Pattern Card field limits.
const (
	// maxLookupLimit caps the cards one lookup returns, matching the upper bound of config.MaxLookupCards.
	maxLookupLimit = 10
	// candidateFactor widens each store query beyond the returned limit so that ranking has candidates.
	candidateFactor = 3
	// maxAnchorFiles and maxAnchorSymbols match the file and symbol caps of signature.Extract.
	maxAnchorFiles   = 12
	maxAnchorSymbols = 16
)

// Option configures optional Service dependencies.
type Option func(*Service)

// WithDataDir sets the root directory that holds <dir>/repos/<repo-id>.db. An empty dir keeps the
// directory that config.Config.ResolveDataDir selects.
func WithDataDir(dir string) Option {
	return func(s *Service) {
		s.dataDir = dir
	}
}

// WithClock overrides the clock used for episode expiry and cache ages. A nil function is ignored.
func WithClock(fn func() time.Time) Option {
	return func(s *Service) {
		if fn != nil {
			s.now = fn
		}
	}
}

// WithLogger sets the logger for operator-facing messages such as store close failures. A nil logger is ignored.
func WithLogger(l *slog.Logger) Option {
	return func(s *Service) {
		if l != nil {
			s.logger = l
		}
	}
}

// WithStoreDriver selects the database/sql driver used to open repository stores. An empty name selects
// the default modernc.org/sqlite driver.
func WithStoreDriver(name string) Option {
	return func(s *Service) {
		s.driver = name
	}
}

// Service is the local Webtile Track backend. Every method is safe for concurrent use: repository
// stores are pooled with reference counts, and the episode and pass caches guard their state with
// their own locks.
type Service struct {
	cfg      config.Config
	dataDir  string
	driver   string
	now      func() time.Time
	logger   *slog.Logger
	checker  *freshness.Checker
	verdicts *verdictCache
	pool     *storePool
	episodes *episodeTracker
	passes   *passCache
}

// NewService returns a Service configured by cfg and opts. Zero-valued sizing fields in cfg fall back to
// their config defaults, so a partially filled Config is usable.
func NewService(cfg config.Config, opts ...Option) *Service {
	cfg = withDefaults(cfg)
	s := &Service{
		cfg:    cfg,
		now:    time.Now,
		logger: slog.New(slog.DiscardHandler),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}
	s.checker = freshness.NewChecker(cfg)
	s.verdicts = newVerdictCache()
	s.pool = newStorePool(cfg.MaxOpenStores, s.logger)
	s.episodes = newEpisodeTracker(cfg.EpisodeTTL, s.now)
	s.passes = newPassCache(cfg.EpisodeTTL, s.now)
	return s
}

// withDefaults replaces zero-valued sizing fields of cfg with the config defaults.
func withDefaults(cfg config.Config) config.Config {
	def := config.Default()
	if cfg.MaxOpenStores < 1 {
		cfg.MaxOpenStores = def.MaxOpenStores
	}
	if cfg.EpisodeTTL <= 0 {
		cfg.EpisodeTTL = def.EpisodeTTL
	}
	if cfg.DFMaxRatio <= 0 || cfg.DFMaxRatio > 1 {
		cfg.DFMaxRatio = def.DFMaxRatio
	}
	if cfg.MaxLookupCards < 1 {
		cfg.MaxLookupCards = def.MaxLookupCards
	}
	if cfg.GitTimeout <= 0 {
		cfg.GitTimeout = def.GitTimeout
	}
	return cfg
}

// Close closes every idle repository store, forbids new store leases, and drops the in-memory episodes
// and pass cache. A store still leased by an in-flight call closes when that call releases it. Close
// returns the joined close errors and is safe to call more than once.
func (s *Service) Close() error {
	s.episodes.clear()
	s.passes.clear()
	return s.pool.close()
}

// lease is one reference to a pooled repository store, held for the duration of one operation.
type lease struct {
	ident  repoid.Identity
	dbPath string
	st     *store.SQLiteStore
	pool   *storePool
	entry  *pooledStore
}

// release returns the reference taken by acquire. Every successful acquire is released exactly once.
func (l *lease) release() {
	l.pool.release(l.entry)
}

// repoPaths returns the repository-relative paths of the leased repository's files.
func (l *lease) repoPaths(files []string) []string {
	return repoPaths(l.ident.Root, files)
}

// acquire resolves workspace to its repository identity and leases the pooled store of that repository.
func (s *Service) acquire(ctx context.Context, workspace string) (*lease, error) {
	ident, err := repoid.Resolve(ctx, workspace)
	if err != nil {
		return nil, err
	}
	return s.leaseFor(ctx, ident)
}

// leaseFor leases the pooled store of the repository identified by ident, opening it on first use.
func (s *Service) leaseFor(ctx context.Context, ident repoid.Identity) (*lease, error) {
	dbPath, err := s.dbPath(ident.ID)
	if err != nil {
		return nil, err
	}
	entry, err := s.pool.acquire(ident.ID, func() (*store.SQLiteStore, error) {
		return s.openStore(ctx, dbPath)
	})
	if err != nil {
		return nil, err
	}
	return &lease{ident: ident, dbPath: dbPath, st: entry.st, pool: s.pool, entry: entry}, nil
}

// dataRoot returns the absolute data directory that holds the repository stores and the exports directory.
// WithDataDir takes precedence; otherwise the configured or OS-default directory is used.
func (s *Service) dataRoot() (string, error) {
	dir := s.dataDir
	if dir == "" {
		resolved, err := s.cfg.ResolveDataDir(os.Getenv)
		if err != nil {
			return "", terr.Wrap(terr.CodeStoreUnavailable, "resolve data directory", err)
		}
		dir = resolved
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", terr.Wrap(terr.CodeStoreUnavailable, "resolve data directory", err)
	}
	return abs, nil
}

// dbPath returns the SQLite file that holds the Pattern Cards of repoID.
func (s *Service) dbPath(repoID string) (string, error) {
	dir, err := s.dataRoot()
	if err != nil {
		return "", err
	}
	return config.RepoDBPath(dir, repoID), nil
}

// openStore creates the store directory, refuses a network filesystem, and opens the repository database.
// The directory must exist before the filesystem check, which inspects it.
func (s *Service) openStore(ctx context.Context, dbPath string) (*store.SQLiteStore, error) {
	dir := filepath.Dir(dbPath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, terr.Wrap(terr.CodeStoreUnavailable, fmt.Sprintf("create store directory %s", dir), err)
	}
	if err := repoid.CheckLocalFS(dir); err != nil {
		return nil, err
	}
	return store.Open(ctx, dbPath, store.Options{
		DriverName:    s.driver,
		MaxReadConns:  s.cfg.MaxReadConns,
		BusyTimeoutMs: s.cfg.BusyTimeoutMs,
	})
}

// repoPaths returns the distinct repository-relative paths of the files that lie inside root, in first-seen
// order, at most maxAnchorFiles of them. Files outside root are dropped.
func repoPaths(root string, files []string) []string {
	var out []string
	for _, f := range files {
		rel, ok := repoRelative(root, f)
		if !ok || slices.Contains(out, rel) {
			continue
		}
		out = append(out, rel)
		if len(out) == maxAnchorFiles {
			break
		}
	}
	return out
}

// repoRelative returns file as a clean slash-separated path relative to root. Absolute paths are resolved
// through symbolic links when they exist and then made relative to root. Either kind is spelled as the file
// system stores it, so on a case-insensitive volume "Main.go" and "main.go" name one file, and a path printed under
// another spelling of the repository directory still lies inside root. It reports false for empty paths, paths that
// contain NUL, and paths that leave root.
func repoRelative(root, file string) (string, bool) {
	file = strings.TrimSpace(file)
	if file == "" || strings.ContainsRune(file, 0) {
		return "", false
	}
	if filepath.IsAbs(file) {
		if resolved, err := filepath.EvalSymlinks(file); err == nil {
			file = resolved
		}
	} else {
		file = filepath.Join(root, file)
	}
	rel, err := filepath.Rel(root, repoid.CanonicalDiskPath(file))
	if err != nil {
		return "", false
	}
	file = rel
	clean := path.Clean(filepath.ToSlash(file))
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") || path.IsAbs(clean) {
		return "", false
	}
	return clean, true
}

// extractSignature scrubs secrets from output and derives its signature, using pass as the passing baseline
// for pass/fail differencing. Blank output yields a signature with no fingerprints, so that empty text can
// never match a card or collide with another empty record.
func extractSignature(output, pass, root string) signature.Extracted {
	scrubbed, _ := safety.ScrubText(output)
	if strings.TrimSpace(scrubbed) == "" {
		return signature.Extracted{AlgoVersion: model.SignatureAlgoVersion}
	}
	return signature.Extract(signature.Input{RawOutput: scrubbed, PassOutput: pass, RepoRoot: root})
}

// truncateRunes returns s cut to at most n runes.
func truncateRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}

// firstNonEmpty returns preferred when it has any value, and fallback otherwise.
func firstNonEmpty(preferred, fallback []string) []string {
	if len(preferred) > 0 {
		return preferred
	}
	return fallback
}

// lookupLimit returns the requested card count, falling back to the configured default and capping at maxLookupLimit.
func lookupLimit(requested, fallback int) int {
	if requested <= 0 {
		requested = fallback
	}
	return min(requested, maxLookupLimit)
}
