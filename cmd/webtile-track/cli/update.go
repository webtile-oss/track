package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"

	"github.com/webtile-oss/track/internal/brand"
	"github.com/webtile-oss/track/internal/selfupdate"
	"github.com/webtile-oss/track/internal/version"
)

// updateClientFactory constructs the release client used by update. Tests replace it so no test contacts GitHub.
var updateClientFactory = func() *selfupdate.Client {
	return &selfupdate.Client{}
}

// releaseCheckPaths returns the update-check setting file and the release-check cache file. Tests replace it so no
// test reads or writes real user directories.
var releaseCheckPaths = defaultReleaseCheckPaths

// defaultReleaseCheckPaths resolves both files under the user's config and cache directories.
func defaultReleaseCheckPaths() (setting, cache string, err error) {
	configDir, err := os.UserConfigDir()
	if err != nil {
		return "", "", fmt.Errorf("resolve user config directory: %w", err)
	}
	cacheDir, err := os.UserCacheDir()
	if err != nil {
		return "", "", fmt.Errorf("resolve user cache directory: %w", err)
	}
	return selfupdate.SettingPathIn(configDir), selfupdate.CachePathIn(cacheDir), nil
}

// runUpdate checks the release channel and, with --yes or an explicit confirmation, installs a newer release.
func runUpdate(ctx context.Context, args []string, e runEnv) int {
	fs := newFlagSet("update", "update [--check] [--yes]", e.stderr)
	check := fs.Bool("check", false, "report whether a newer release exists without installing it")
	yes := fs.Bool("yes", false, "install a newer release without asking")
	if code, done := parseFlags(fs, args); done {
		return code
	}
	sigCtx, stop := signal.NotifyContext(ctx, interruptSignals()...)
	defer stop()
	return applyUpdate(sigCtx, updateClientFactory(), version.Version, *check, *yes, e)
}

// applyUpdate compares current with the latest release and reports, or installs, the difference. It refuses
// development builds, package-manager-owned executables, and installs without consent.
func applyUpdate(ctx context.Context, client *selfupdate.Client, current string, check, yes bool, e runEnv) int {
	if !selfupdate.IsReleaseVersion(current) {
		return reportError(e.stderr, fmt.Errorf("this is a development build (%s); install a release to use update", current))
	}
	rel, err := client.Latest(ctx)
	if err != nil {
		return reportError(e.stderr, fmt.Errorf("check the latest release: %w", err))
	}
	cmp, ok := selfupdate.CompareVersions(current, rel.Tag)
	if !ok {
		return reportError(e.stderr, fmt.Errorf("latest release tag %q is not a release version", rel.Tag))
	}
	if cmp >= 0 {
		_, _ = fmt.Fprintf(e.stdout, "%s %s is up to date (latest %s)\n", brand.BinaryName, current, rel.Tag)
		return exitOK
	}
	if check {
		_, _ = fmt.Fprintf(e.stdout, "update available: %s (installed %s)\nrun: %s update --yes\n", rel.Tag, current, brand.BinaryName)
		return exitOK
	}
	manager, hint, err := client.InstallOwner()
	if err != nil {
		return reportError(e.stderr, err)
	}
	if manager != "" {
		_, _ = fmt.Fprintf(e.stderr, "%s was installed by %s; run: %s\n", brand.BinaryName, manager, hint)
		return exitFailure
	}
	if !yes {
		if !isTerminal(e.stdin) {
			return usageError(e.stderr, errors.New("pass --yes to install the update without a prompt"))
		}
		if !askYes(e.stderr, e.stdin, fmt.Sprintf("Install %s %s now?", brand.BinaryName, rel.Tag)) {
			_, _ = fmt.Fprintln(e.stdout, "update cancelled; nothing changed")
			return exitOK
		}
	}
	if err := client.Apply(ctx, rel); err != nil {
		return reportError(e.stderr, fmt.Errorf("install %s: %w", rel.Tag, err))
	}
	_, _ = fmt.Fprintf(e.stdout, "updated %s to %s; restart running MCP sessions to use it\n", brand.BinaryName, rel.Tag)
	return exitOK
}

// isTerminal reports whether r is a character device such as a terminal.
func isTerminal(r io.Reader) bool {
	f, ok := r.(*os.File)
	if !ok {
		return false
	}
	info, err := f.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}

// askYes prints question with a [y/N] suffix on stderr and reports whether the first line read from r is a yes.
func askYes(stderr io.Writer, r io.Reader, question string) bool {
	_, _ = fmt.Fprintf(stderr, "%s [y/N] ", question)
	line, err := bufio.NewReader(r).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return true
	default:
		return false
	}
}
