package cli

import (
	"context"
	"fmt"
	"strings"

	"github.com/webtile-oss/track/internal/setup"
)

// setupEnvFactory constructs the host environment for setup and doctor. Tests replace it so they never touch real
// user home, config, or cache directories.
var setupEnvFactory = setup.DefaultEnv

// runSetup connects the MCP server, the managed SKILL.md, and optional silent hooks to agent harnesses. It delegates
// planning, confirmation, and writes to internal/setup.
func runSetup(ctx context.Context, args []string, e runEnv) int {
	fs := newFlagSet("setup", "setup [flags]", e.stderr)
	yes := fs.Bool("yes", false, "apply planned changes without prompting")
	dryRun := fs.Bool("dry-run", false, "preview planned commands and file changes without applying them")
	undo := fs.Bool("undo", false, "remove the MCP server, managed SKILL.md files, managed hooks, and the update-check setting")
	harness := fs.String("harness", "", "comma-separated harnesses to target (claude,agy,codex,grok,cursor,pi,opencode,all; empty selects all)")
	hooks := fs.String("hooks", "", "wire the silent PreToolUse, PostToolUse, and PostToolUseFailure hooks: on or off (empty asks, or leaves them unwired with --yes)")
	skill := fs.String("skill", setup.SkillScopeUser, "where to manage SKILL.md: user, project, or off")
	updateCheck := fs.String("update-check", "", "set the daily release check preference: on or off (empty leaves it unchanged)")
	piExposure := fs.String("pi-exposure", "", "Pi MCP exposure mode: codemode, deferred, direct, or hidden (empty uses Pi default)")
	allowRoot := fs.Bool("allow-root", false, "permit running setup as root")
	if code, done := parseFlags(fs, args); done {
		return code
	}

	hooksMode := strings.ToLower(strings.TrimSpace(*hooks))
	switch hooksMode {
	case "", "on", "off":
	default:
		return usageError(e.stderr, fmt.Errorf("--hooks must be on or off, got %q", *hooks))
	}
	updateMode := strings.ToLower(strings.TrimSpace(*updateCheck))
	switch updateMode {
	case "", "on", "off":
	default:
		return usageError(e.stderr, fmt.Errorf("--update-check must be on or off, got %q", *updateCheck))
	}

	return setup.Run(ctx, setup.Options{
		Yes:         *yes,
		DryRun:      *dryRun,
		Undo:        *undo,
		AllowRoot:   *allowRoot,
		Harness:     strings.TrimSpace(*harness),
		UpdateCheck: updateMode,
		Hooks:       hooksMode,
		Skill:       strings.ToLower(strings.TrimSpace(*skill)),
		PiExposure:  strings.ToLower(strings.TrimSpace(*piExposure)),
	}, setupEnvFactory(), e.stdout, e.stderr)
}
