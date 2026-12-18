package cli

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/webtile-oss/track/internal/brand"
	"github.com/webtile-oss/track/internal/daemon"
	"github.com/webtile-oss/track/internal/model"
	"github.com/webtile-oss/track/internal/version"
)

// runStop asks a running daemon to shut down. It never starts one, and it reports a missing daemon as success.
func runStop(ctx context.Context, args []string, e runEnv) int {
	fs := newFlagSet("stop", "stop [flags]", e.stderr)
	cf := bindConnectFlags(fs, false)
	if code, done := parseFlags(fs, args); done {
		return code
	}
	cfg, code, ok := loadConfig(e, false)
	if !ok {
		return code
	}
	s, err := cf.resolve(fs, e.getenv).withConfig(cfg, e.getenv)
	if err != nil {
		return reportError(e.stderr, err)
	}
	if s.socketExplicit {
		if err := daemon.CheckSocketPath(s.socket); err != nil {
			return usageError(e.stderr, err)
		}
	}
	client, _, endpoint, err := probeDaemon(ctx, s)
	if errors.Is(err, daemon.ErrDaemonUnreachable) {
		_, _ = fmt.Fprintf(e.stdout, "%s daemon is not running\n", brand.BinaryName)
		return exitOK
	}
	if err != nil {
		return reportError(e.stderr, err)
	}
	defer func() { _ = client.Close() }()
	if err := client.Shutdown(ctx); err != nil {
		if errors.Is(err, daemon.ErrDaemonUnreachable) {
			_, _ = fmt.Fprintf(e.stdout, "%s daemon is not running\n", brand.BinaryName)
			return exitOK
		}
		return reportError(e.stderr, fmt.Errorf("stop daemon at %s: %w", endpoint, err))
	}
	_, _ = fmt.Fprintf(e.stdout, "%s daemon stopped (%s)\n", brand.BinaryName, endpoint)
	return exitOK
}

// runStatus prints daemon health, the repository store location, and card statistics. Without --standalone it joins
// or starts the shared daemon.
func runStatus(ctx context.Context, args []string, e runEnv) int {
	fs := newFlagSet("status", "status [flags]", e.stderr)
	cf := bindConnectFlags(fs, true)
	workspace := fs.String("workspace", "", "repository directory (default: current directory)")
	asJSON := fs.Bool("json", false, "print the status as JSON")
	if code, done := parseFlags(fs, args); done {
		return code
	}
	ws, err := resolveWorkspace(*workspace)
	if err != nil {
		return reportFailure(e.stdout, e.stderr, *asJSON, err)
	}
	b, done, code := openReadOnlyBackend(ctx, e, cf, fs, *asJSON)
	if b == nil {
		return code
	}
	defer func() { _ = done() }()
	st, err := b.Status(ctx, model.StatusRequest{Workspace: ws})
	if err != nil {
		return reportFailure(e.stdout, e.stderr, *asJSON, err)
	}
	if *asJSON {
		return writeJSONResult(e.stdout, e.stderr, st)
	}
	writeStatusText(e.stdout, st, cf.standalone)
	return exitOK
}

// writeStatusText prints st as a short human-readable block. standalone names the in-process engine as the source.
func writeStatusText(w io.Writer, st *model.StatusResponse, standalone bool) {
	ver := st.Version
	if ver == "" {
		ver = version.Version
	}
	_, _ = fmt.Fprintf(w, "%s %s\n", brand.BinaryName, ver)
	if standalone {
		_, _ = fmt.Fprintln(w, "engine: in-process (standalone)")
	} else {
		_, _ = fmt.Fprintf(w, "daemon: running (pid %d)\n", st.DaemonPID)
	}
	_, _ = fmt.Fprintf(w, "active episodes: %d\n", st.ActiveEpisodes)
	if st.RepoID != "" {
		_, _ = fmt.Fprintf(w, "repository: %s\n", st.RepoID)
	}
	if st.RepoRoot != "" {
		_, _ = fmt.Fprintf(w, "root: %s\n", st.RepoRoot)
	}
	if st.DBPath != "" {
		_, _ = fmt.Fprintf(w, "store: %s\n", st.DBPath)
	}
	if s := st.Stats; s != nil {
		_, _ = fmt.Fprintf(w, "cards: %d total (%d verified, %d draft, %d mined, %d stale)\n",
			s.TotalCards, s.VerifiedCards, s.DraftCards, s.MinedCards, s.StaleCards)
		_, _ = fmt.Fprintf(w, "quarantined: %d; co-change edges: %d; store: %d bytes; schema v%d\n",
			s.QuarantineCount, s.CoChangeEdges, s.DBBytes, s.SchemaVersion)
	}
}
