package cli

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/webtile-oss/track/internal/brand"
)

// stringList collects a repeatable string flag.
type stringList []string

// String returns the collected values joined by commas, for flag help output.
func (l *stringList) String() string {
	if l == nil {
		return ""
	}
	return strings.Join(*l, ",")
}

// Set appends value.
func (l *stringList) Set(value string) error {
	*l = append(*l, value)
	return nil
}

// csvStringList collects a repeatable string flag whose values may also be comma-separated.
type csvStringList []string

// String returns the collected values joined by commas, for flag help output.
func (l *csvStringList) String() string {
	if l == nil {
		return ""
	}
	return strings.Join(*l, ",")
}

// Set appends each non-empty, trimmed comma-separated item of value.
func (l *csvStringList) Set(value string) error {
	for raw := range strings.SplitSeq(value, ",") {
		if item := strings.TrimSpace(raw); item != "" {
			*l = append(*l, item)
		}
	}
	return nil
}

// newFlagSet returns a flag set for one subcommand that writes its errors and usage to stderr.
func newFlagSet(name, synopsis string, stderr io.Writer) *flag.FlagSet {
	fs := flag.NewFlagSet(brand.BinaryName+" "+name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		_, _ = fmt.Fprintf(stderr, "Usage:\n  %s %s\n\nFlags:\n", brand.BinaryName, synopsis)
		fs.PrintDefaults()
	}
	return fs
}

// parseFlags parses args into fs and rejects positional arguments. When done is true the subcommand must return
// code without running: exitOK for -h or --help, and exitUsage for an invalid flag or a positional argument.
func parseFlags(fs *flag.FlagSet, args []string) (code int, done bool) {
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitOK, true
		}
		return exitUsage, true
	}
	if fs.NArg() > 0 {
		_, _ = fmt.Fprintf(fs.Output(), "%s: unexpected argument %q\n", fs.Name(), fs.Arg(0))
		return exitUsage, true
	}
	return exitOK, false
}

// visitedFlags returns the names of the flags explicitly set on fs.
func visitedFlags(fs *flag.FlagSet) map[string]bool {
	explicit := make(map[string]bool)
	fs.Visit(func(f *flag.Flag) { explicit[f.Name] = true })
	return explicit
}

// flagOrEnv returns flagValue when the flag was set, else envValue when non-empty, else fallback.
func flagOrEnv(explicit bool, flagValue, envValue, fallback string) string {
	switch {
	case explicit:
		return flagValue
	case envValue != "":
		return envValue
	default:
		return fallback
	}
}

// resolveWorkspace returns the absolute repository directory: the flag value when set, else the current directory.
func resolveWorkspace(flagValue string) (string, error) {
	if strings.TrimSpace(flagValue) == "" {
		wd, err := os.Getwd()
		if err != nil {
			return "", fmt.Errorf("resolve workspace: %w", err)
		}
		return wd, nil
	}
	abs, err := filepath.Abs(flagValue)
	if err != nil {
		return "", fmt.Errorf("resolve workspace %q: %w", flagValue, err)
	}
	return abs, nil
}

// writeJSON writes v as indented, unescaped JSON followed by a newline.
func writeJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

// writeCompactJSON writes v as single-line, unescaped JSON followed by a newline.
func writeCompactJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	return enc.Encode(v)
}

// writeJSONResult prints v as JSON on stdout and returns the exit code for the outcome.
func writeJSONResult(stdout, stderr io.Writer, v any) int {
	if err := writeJSON(stdout, v); err != nil {
		return reportError(stderr, err)
	}
	return exitOK
}

// reportError prints err on stderr as a webtile-track diagnostic and returns exitFailure.
func reportError(stderr io.Writer, err error) int {
	_, _ = fmt.Fprintf(stderr, "%s: %v\n", brand.BinaryName, err)
	return exitFailure
}

// usageError prints err on stderr as a webtile-track diagnostic and returns exitUsage.
func usageError(stderr io.Writer, err error) int {
	_, _ = fmt.Fprintf(stderr, "%s: %v\n", brand.BinaryName, err)
	return exitUsage
}
