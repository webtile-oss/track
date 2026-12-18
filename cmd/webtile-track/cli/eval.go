package cli

import (
	"context"
	"errors"
	"fmt"
)

// runEval runs the reproducible evaluation harness through Deps.RunEval. The harness is linked by main.go; a build
// without it reports eval as unavailable.
func runEval(ctx context.Context, args []string, e runEnv) int {
	fs := newFlagSet("eval", "eval [flags]", e.stderr)
	workspace := fs.String("workspace", "", "repository directory the evaluation runs over (default: current directory)")
	asJSON := fs.Bool("json", false, "print the report as JSON")
	if code, done := parseFlags(fs, args); done {
		return code
	}
	if e.deps.RunEval == nil {
		return reportFailure(e.stdout, e.stderr, *asJSON, errors.New("eval is not available in this build"))
	}
	ws, err := resolveWorkspace(*workspace)
	if err != nil {
		return reportFailure(e.stdout, e.stderr, *asJSON, err)
	}
	if err := e.deps.RunEval(ctx, ws, *asJSON, e.stdout, e.stderr); err != nil {
		return reportError(e.stderr, fmt.Errorf("eval: %w", err))
	}
	return exitOK
}
