package cli

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/webtile-oss/track/internal/brand"
	"github.com/webtile-oss/track/internal/terr"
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

// reportError prints err on stderr as a webtile-track diagnostic, followed by its hint when there is one, and returns
// exitFailure. An unwritable directory and an EPERM, EROFS, or SQLITE_READONLY failure each get a hint (see errorHint).
func reportError(stderr io.Writer, err error) int {
	_, _ = fmt.Fprintf(stderr, "%s: %v\n", brand.BinaryName, err)
	if hint := errorHint(err); hint != "" {
		_, _ = fmt.Fprintf(stderr, "hint: %s\n", hint)
	}
	return exitFailure
}

// jsonFailure is the stdout object of a failed command that was run with --json.
type jsonFailure struct {
	Success bool      `json:"success"`
	Code    terr.Code `json:"code"`
	Error   string    `json:"error"`
	Hint    string    `json:"hint,omitempty"`
}

// reportFailure reports err for a command that failed after its flags were parsed. It always writes the stderr
// diagnostic and returns exitFailure. When asJSON is set, it also writes one JSON failure object to stdout.
func reportFailure(stdout, stderr io.Writer, asJSON bool, err error) int {
	code := reportError(stderr, err)
	if asJSON {
		writeFailureJSON(stdout, failureOf(err))
	}
	return code
}

// usageFailure is reportFailure for a validation error, which exits with exitUsage. Its JSON code is INVALID_REQUEST.
func usageFailure(stdout, stderr io.Writer, asJSON bool, err error) int {
	usageError(stderr, err)
	if asJSON {
		writeFailureJSON(stdout, jsonFailure{Success: false, Code: terr.CodeInvalidRequest, Error: err.Error()})
	}
	return exitUsage
}

// failureOf returns the JSON failure object for a runtime error. The error text drops its leading code, which is
// reported on its own field.
func failureOf(err error) jsonFailure {
	code, ok := terr.CodeOf(err)
	if !ok {
		code = terr.CodeInternal
	}
	return jsonFailure{
		Success: false,
		Code:    code,
		Error:   strings.TrimPrefix(err.Error(), string(code)+": "),
		Hint:    errorHint(err),
	}
}

// writeFailureJSON writes failure as one compact JSON object on stdout. A write error is ignored because the stderr
// diagnostic already reports the failure.
func writeFailureJSON(stdout io.Writer, failure jsonFailure) {
	_ = writeCompactJSON(stdout, failure)
}

// errorHint returns the hint for err, or "" when none applies. An unwritable directory names the directory and the
// variable that moves the data directory. A sandbox permission or read-only failure points at the MCP tools.
func errorHint(err error) string {
	if dir, ok := unwritableDirectory(err); ok {
		return fmt.Sprintf("%s cannot create the directory %s; set %s to a writable directory (XDG_DATA_HOME also works)", brand.BinaryName, dir, brand.EnvVar("DATA_DIR"))
	}
	if isSandboxWriteOrSocketErr(err) {
		return fmt.Sprintf("inside a restricted sandbox, use the %s MCP tools (which run outside the sandbox) or pass --standalone for read-only queries", brand.BinaryName)
	}
	return ""
}

// unwritableDirectory returns the directory that err reports as not creatable. Only store and daemon directory
// failures qualify, so a read-only store file keeps the sandbox hint.
func unwritableDirectory(err error) (string, bool) {
	te, ok := errors.AsType[*terr.Error](err)
	if !ok || (te.Code != terr.CodeStoreUnavailable && te.Code != terr.CodeDaemonUnavailable) {
		return "", false
	}
	pathErr, ok := errors.AsType[*fs.PathError](te)
	if !ok || pathErr.Op != "mkdir" {
		return "", false
	}
	return pathErr.Path, true
}

// isSandboxWriteOrSocketErr reports whether err looks like an EPERM, EROFS, or read-only SQLite failure typical of
// sandboxed agent shells (Linux bwrap/seccomp or macOS Seatbelt).
func isSandboxWriteOrSocketErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, fs.ErrPermission) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "operation not permitted") ||
		strings.Contains(msg, "read-only file system") ||
		strings.Contains(msg, "readonly database") ||
		strings.Contains(msg, "permission denied")
}

// usageError prints err on stderr as a webtile-track diagnostic and returns exitUsage.
func usageError(stderr io.Writer, err error) int {
	_, _ = fmt.Fprintf(stderr, "%s: %v\n", brand.BinaryName, err)
	return exitUsage
}
