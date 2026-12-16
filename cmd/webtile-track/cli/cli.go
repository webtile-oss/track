// Package cli implements the webtile-track command-line interface: the stdio MCP server, the shared local
// daemon, silent-unless-hit harness hooks, Pattern Card lookup and maintenance, agent setup, and self-update.
//
// Command results go to stdout and diagnostics go to stderr. In stdio MCP mode stdout carries only JSON-RPC
// frames, and hook mode writes nothing to stdout unless it has additionalContext to inject.
package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/webtile-oss/track/internal/brand"
	"github.com/webtile-oss/track/internal/config"
	"github.com/webtile-oss/track/internal/model"
)

// Process exit codes returned by Run.
const (
	exitOK      = 0
	exitFailure = 1
	exitUsage   = 2
)

// Usage groups, in the order the usage text lists them.
const (
	groupDaemon   = "Daemon and MCP"
	groupPatterns = "Pattern cards"
	groupMaintain = "Maintenance"
	groupAgents   = "Agent integration"
	groupRelease  = "Release"
)

// Deps supplies the implementations that live outside this package. main.go wires the real storage engine and
// eval harness; tests supply fakes.
type Deps struct {
	// NewLocalBackend opens an in-process Backend for cfg. It serves --standalone commands and the daemon that
	// serve runs. Nil reports the local engine as unavailable.
	NewLocalBackend func(cfg config.Config) (model.Backend, error)
	// NewReadOnlyLocalBackend opens an in-process read-only Backend for read-only --standalone commands so they
	// succeed inside sandboxes where the store directory is read-only. Nil falls back to NewLocalBackend.
	NewReadOnlyLocalBackend func(cfg config.Config) (model.Backend, error)
	// RunEval runs the reproducible evaluation harness for workspace and writes its report to stdout. Nil reports
	// eval as unavailable.
	RunEval func(ctx context.Context, workspace string, jsonOut bool, stdout, stderr io.Writer) error
}

// runEnv carries the streams, environment lookup, and injected dependencies of one invocation. It holds no
// context; every function receives the context as its first argument.
type runEnv struct {
	stdin  io.Reader
	stdout io.Writer
	stderr io.Writer
	getenv func(string) string
	deps   Deps
}

// command describes one registered subcommand.
type command struct {
	name    string
	group   string
	summary string
	run     func(ctx context.Context, args []string, e runEnv) int
}

// Run executes the webtile-track subcommand named by args[0] and returns the process exit code: 0 on success, 1 on
// failure, and 2 on usage errors. Nil streams behave as an empty input and discarded output.
func Run(args []string, stdin io.Reader, stdout, stderr io.Writer, deps Deps) int {
	e := runEnv{stdin: stdin, stdout: stdout, stderr: stderr, getenv: os.Getenv, deps: deps}
	if e.stdin == nil {
		e.stdin = strings.NewReader("")
	}
	if e.stdout == nil {
		e.stdout = io.Discard
	}
	if e.stderr == nil {
		e.stderr = io.Discard
	}
	return dispatch(context.Background(), args, e)
}

// dispatch routes args[0] to its registered command. Help and version are handled here.
func dispatch(ctx context.Context, args []string, e runEnv) int {
	if len(args) == 0 {
		printUsage(e.stderr)
		return exitUsage
	}
	switch args[0] {
	case "-h", "--help", "help":
		printUsage(e.stdout)
		return exitOK
	case "--version":
		return runVersion(ctx, args[1:], e)
	}
	for _, c := range commandList() {
		if c.name == args[0] {
			return c.run(ctx, args[1:], e)
		}
	}
	_, _ = fmt.Fprintf(e.stderr, "%s: unknown command %q; run '%s help' for the list\n", brand.BinaryName, args[0], brand.BinaryName)
	return exitUsage
}

// commandList returns the registry of every subcommand. It is a function rather than a package variable so the
// command handlers may reference the usage text without an initialization cycle.
func commandList() []command {
	return []command{
		{name: "mcp", group: groupDaemon, summary: "Serve the native MCP server over stdio (joins or starts the shared daemon).", run: runMCP},
		{name: "serve", group: groupDaemon, summary: "Run the shared local daemon (0600 Unix socket on Unix; loopback TCP on Windows).", run: runServe},
		{name: "stop", group: groupDaemon, summary: "Stop the running shared daemon.", run: runStop},
		{name: "status", group: groupDaemon, summary: "Show daemon, repository store, and card statistics.", run: runStatus},
		{name: "doctor", group: groupDaemon, summary: "Check the data directory, git, the daemon, and agent harness registrations.", run: runDoctor},
		{name: "lookup", group: groupPatterns, summary: "Find Pattern Cards for an error, diagnostic, symptom, file, or symbol.", run: runLookup},
		{name: "precheck", group: groupPatterns, summary: "List recorded dead ends and blast radius for files before editing them.", run: runPrecheck},
		{name: "inspect", group: groupPatterns, summary: "Read one card, list drafts, show store statistics, or list quarantined inputs.", run: runInspect},
		{name: "record", group: groupPatterns, summary: "Save a verified Pattern Card after a bug is confirmed fixed.", run: runRecord},
		{name: "feedback", group: groupPatterns, summary: "Record whether a Pattern Card worked, failed, is stale, or did not apply.", run: runFeedback},
		{name: "mine", group: groupMaintain, summary: "Mine git history and agent session transcripts into Pattern Cards.", run: runMine},
		{name: "export", group: groupMaintain, summary: "Export the repository's cards as JSONL.", run: runExport},
		{name: "import", group: groupMaintain, summary: "Import JSONL, docs/solutions, .projectmem, or .agent-memory records.", run: runImport},
		{name: "eval", group: groupMaintain, summary: "Run the reproducible evaluation harness.", run: runEval},
		{name: "setup", group: groupAgents, summary: "Connect the MCP server, SKILL.md, and optional hooks to agent harnesses.", run: runSetup},
		{name: "hook", group: groupAgents, summary: "Run a silent-unless-hit harness hook (reads the hook JSON on stdin).", run: runHook},
		{name: "update", group: groupRelease, summary: "Check for or install a newer release from GitHub Releases.", run: runUpdate},
		{name: "version", group: groupRelease, summary: "Print build version, commit, Go version, and platform.", run: runVersion},
	}
}

// printUsage writes the top-level usage text, grouped by command, to w.
func printUsage(w io.Writer) {
	_, _ = fmt.Fprintf(w, "%s (%s): %s\n\n", brand.ProductTrack.Title, brand.BinaryName, brand.Tagline)
	_, _ = fmt.Fprintf(w, "Usage:\n  %s <command> [flags]\n\n", brand.BinaryName)
	commands := commandList()
	for _, group := range []string{groupDaemon, groupPatterns, groupMaintain, groupAgents, groupRelease} {
		_, _ = fmt.Fprintf(w, "%s:\n", group)
		for _, c := range commands {
			if c.group == group {
				_, _ = fmt.Fprintf(w, "  %-10s %s\n", c.name, c.summary)
			}
		}
		_, _ = fmt.Fprintln(w)
	}
	_, _ = fmt.Fprintf(w, "Run '%s <command> -h' for the flags of one command.\n", brand.BinaryName)
}
