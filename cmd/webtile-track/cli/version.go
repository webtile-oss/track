package cli

import (
	"context"
	"fmt"

	"github.com/webtile-oss/track/internal/brand"
	"github.com/webtile-oss/track/internal/version"
)

// runVersion prints the build metadata of the running binary.
func runVersion(_ context.Context, args []string, e runEnv) int {
	fs := newFlagSet("version", "version [--json]", e.stderr)
	asJSON := fs.Bool("json", false, "print the build information as JSON")
	if code, done := parseFlags(fs, args); done {
		return code
	}
	info := version.Current()
	if *asJSON {
		return writeJSONResult(e.stdout, e.stderr, info)
	}
	_, _ = fmt.Fprintf(e.stdout, "%s %s\n", brand.BinaryName, info.String())
	return exitOK
}
