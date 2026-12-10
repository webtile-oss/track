package setup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/webtile-oss/track/internal/brand"
)

// fakeHarness stands in for the claude, codex, pi, and opencode CLIs. It keeps one MCP server table per CLI and
// records every command, so tests can assert both state and the commands setup ran.
type fakeHarness struct {
	// servers maps a CLI name to its registered server names and their commands.
	servers map[string]map[string]string
	// versions maps a CLI name to the output of "--version".
	versions map[string]string
	// calls records each command as "<cli> <args...>" in run order.
	calls []string
}

// newFakeHarness returns a fake with no registrations and an opencode version that supports non-interactive add.
func newFakeHarness() *fakeHarness {
	return &fakeHarness{
		servers:  map[string]map[string]string{},
		versions: map[string]string{"opencode": "opencode 2.4.0"},
	}
}

// seed registers name for cli with command, as if an earlier run or another Webtile product had added it.
func (f *fakeHarness) seed(cli, name, command string) {
	if f.servers[cli] == nil {
		f.servers[cli] = map[string]string{}
	}
	f.servers[cli][name] = command
}

// has reports whether cli has name registered.
func (f *fakeHarness) has(cli, name string) bool {
	_, ok := f.servers[cli][name]
	return ok
}

// mutations counts recorded "mcp add" and "mcp remove" commands.
func (f *fakeHarness) mutations() int {
	n := 0
	for _, call := range f.calls {
		if strings.Contains(call, " mcp add ") || strings.Contains(call, " mcp remove ") {
			n++
		}
	}
	return n
}

// run implements Env.RunCommand by dispatching on the executable's base name.
func (f *fakeHarness) run(_ context.Context, _, bin string, args []string) (CommandResult, error) {
	cli := filepath.Base(bin)
	f.calls = append(f.calls, cli+" "+strings.Join(args, " "))
	switch cli {
	case "claude":
		return f.claude(args), nil
	case "codex":
		return f.codex(args), nil
	case "grok":
		return f.jsonCLI("grok", args, false), nil
	case "pi":
		return f.pi(args), nil
	case "opencode":
		return f.opencode(args), nil
	default:
		return CommandResult{Stderr: "unexpected executable " + cli, ExitCode: 127}, nil
	}
}

// claude answers the claude mcp subcommands that setup uses. Only user scope is modelled.
func (f *fakeHarness) claude(args []string) CommandResult {
	switch {
	case len(args) == 3 && args[0] == "mcp" && args[1] == "get":
		cmd, ok := f.servers["claude"][args[2]]
		if !ok {
			return CommandResult{Stderr: fmt.Sprintf("No MCP server named %q found", args[2]), ExitCode: 1}
		}
		return CommandResult{Stdout: args[2] + ":\n  Scope: User config (available in all your projects)\n  Command: " + cmd + "\n"}
	case len(args) >= 6 && args[0] == "mcp" && args[1] == "add" && args[2] == "--scope" && args[3] == "user":
		name := args[4]
		if f.has("claude", name) {
			return CommandResult{Stderr: name + " already exists in user config", ExitCode: 1}
		}
		f.seed("claude", name, addedCommand(args))
		return CommandResult{Stdout: "Added stdio MCP server " + name + "\n"}
	case len(args) == 5 && args[0] == "mcp" && args[1] == "remove" && args[2] == "--scope" && args[3] == "user":
		name := args[4]
		if !f.has("claude", name) {
			return CommandResult{Stderr: fmt.Sprintf("No MCP server named %q in user scope", name), ExitCode: 1}
		}
		delete(f.servers["claude"], name)
		return CommandResult{Stdout: "Removed MCP server " + name + "\n"}
	}
	return CommandResult{Stderr: "unexpected claude arguments: " + strings.Join(args, " "), ExitCode: 2}
}

// codex answers the codex mcp subcommands that setup uses.
func (f *fakeHarness) codex(args []string) CommandResult {
	return f.jsonCLI("codex", args, false)
}

// pi answers the pi mcp subcommands that setup uses. Its list reports the global scope.
func (f *fakeHarness) pi(args []string) CommandResult {
	return f.jsonCLI("pi", args, true)
}

// jsonCLI answers the list, add, and remove subcommands shared by codex and pi.
func (f *fakeHarness) jsonCLI(cli string, args []string, scoped bool) CommandResult {
	switch {
	case len(args) == 3 && args[0] == "mcp" && args[1] == "list" && args[2] == "--json":
		return CommandResult{Stdout: f.listJSON(cli, scoped)}
	case len(args) >= 4 && args[0] == "mcp" && args[1] == "add":
		f.seed(cli, args[2], addedCommand(args))
		return CommandResult{Stdout: "Added " + args[2] + "\n"}
	case len(args) == 3 && args[0] == "mcp" && args[1] == "remove":
		name := args[2]
		if !f.has(cli, name) {
			return CommandResult{Stderr: fmt.Sprintf("No MCP server named '%s' found", name), ExitCode: 1}
		}
		delete(f.servers[cli], name)
		return CommandResult{Stdout: "Removed " + name + "\n"}
	}
	return CommandResult{Stderr: cli + ": unexpected arguments: " + strings.Join(args, " "), ExitCode: 2}
}

// listJSON encodes cli's registrations as the JSON server list that setup parses.
func (f *fakeHarness) listJSON(cli string, scoped bool) string {
	names := make([]string, 0, len(f.servers[cli]))
	for name := range f.servers[cli] {
		names = append(names, name)
	}
	slices.Sort(names)
	entries := make([]map[string]string, 0, len(names))
	for _, name := range names {
		entry := map[string]string{"name": name}
		if scoped {
			entry["scope"] = "global"
		}
		entries = append(entries, entry)
	}
	data, err := json.Marshal(entries)
	if err != nil {
		return "[]"
	}
	return string(data)
}

// opencode answers the opencode subcommands that setup uses.
func (f *fakeHarness) opencode(args []string) CommandResult {
	switch {
	case len(args) == 1 && args[0] == "--version":
		return CommandResult{Stdout: f.versions["opencode"] + "\n"}
	case len(args) == 2 && args[0] == "mcp" && args[1] == "list":
		var b strings.Builder
		names := make([]string, 0, len(f.servers["opencode"]))
		for name := range f.servers["opencode"] {
			names = append(names, name)
		}
		slices.Sort(names)
		for _, name := range names {
			fmt.Fprintf(&b, "  %s  local\n", name)
		}
		return CommandResult{Stdout: b.String()}
	case len(args) >= 4 && args[0] == "mcp" && args[1] == "add":
		f.seed("opencode", args[2], addedCommand(args))
		return CommandResult{Stdout: "Added " + args[2] + "\n"}
	}
	return CommandResult{Stderr: "unexpected opencode arguments: " + strings.Join(args, " "), ExitCode: 2}
}

// addedCommand returns the program argument that follows the "--" separator in an add command.
func addedCommand(args []string) string {
	for i, arg := range args {
		if arg == "--" && i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}

// testSetup bundles an isolated Env, its fake harness CLIs, and the directories it uses.
type testSetup struct {
	env  Env
	fake *fakeHarness
	// home is the fake user's home directory, cwd the project folder, and cfg the user config directory.
	home string
	cwd  string
	cfg  string
	// tty holds the answers the fake terminal returns. Nil means no controlling terminal.
	tty *string
}

// newTestSetup builds an Env rooted in t.TempDir(). Only the CLIs named in available are on PATH; webtile-track
// itself is always on PATH and resolves to this test's executable.
func newTestSetup(t *testing.T, available ...string) *testSetup {
	t.Helper()
	root := t.TempDir()
	ts := &testSetup{
		fake: newFakeHarness(),
		home: filepath.Join(root, "home"),
		cwd:  filepath.Join(root, "project"),
		cfg:  filepath.Join(root, "config"),
	}
	cache := filepath.Join(root, "cache")
	binDir := filepath.Join(root, "bin")
	for _, dir := range []string{ts.home, ts.cwd, ts.cfg, cache, binDir} {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}
	exe := filepath.Join(binDir, brand.BinaryName)
	writeTestFile(t, exe, "fake webtile-track binary")
	avail := map[string]bool{}
	for _, name := range available {
		avail[name] = true
	}
	ts.env = Env{
		Home:          ts.home,
		UserConfigDir: func() (string, error) { return ts.cfg, nil },
		UserCacheDir:  func() (string, error) { return cache, nil },
		Cwd:           ts.cwd,
		Getenv:        func(string) string { return "" },
		LookPath: func(file string) (string, error) {
			if file == brand.BinaryName {
				return exe, nil
			}
			if avail[file] {
				return filepath.Join(binDir, file), nil
			}
			return "", exec.ErrNotFound
		},
		Executable: func() (string, error) { return exe, nil },
		Argv0:      brand.BinaryName,
		Euid:       1000,
		OpenTerminal: func() (io.ReadCloser, error) {
			if ts.tty == nil {
				return nil, errors.New("no controlling terminal in tests")
			}
			return io.NopCloser(strings.NewReader(*ts.tty)), nil
		},
		Now:        func() time.Time { return time.Date(2026, 5, 3, 9, 0, 0, 0, time.UTC) },
		RunCommand: ts.fake.run,
	}
	return ts
}

// answer makes the fake terminal return the given lines of input.
func (ts *testSetup) answer(lines ...string) {
	text := strings.Join(lines, "\n") + "\n"
	ts.tty = &text
}

// runSetup runs Run with opts and returns the exit code and the captured stdout and stderr.
func (ts *testSetup) runSetup(t *testing.T, opts Options) (int, string, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code := Run(t.Context(), opts, ts.env, &out, &errOut)
	return code, out.String(), errOut.String()
}

// writeTestFile writes content to path, creating parent folders.
func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

// readTestFile returns the content of path, failing the test when it cannot be read.
func readTestFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path) //nolint:gosec // G304: path is a file under the test's t.TempDir.
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(data)
}

// readTestJSON decodes the JSON object at path.
func readTestJSON(t *testing.T, path string) map[string]any {
	t.Helper()
	doc, err := decodeJSONObject([]byte(readTestFile(t, path)))
	if err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}
	return doc
}

// fileExists reports whether path exists.
func fileExists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// hookEventGroups returns the matcher groups of one event in a settings document.
func hookEventGroups(t *testing.T, doc map[string]any, event string) []map[string]any {
	t.Helper()
	hooks, err := jsonObjectField(doc, "hooks")
	if err != nil {
		t.Fatalf("hooks field: %v", err)
	}
	raw, ok := hooks[event].([]any)
	if !ok {
		return nil
	}
	groups := make([]map[string]any, 0, len(raw))
	for _, item := range raw {
		group, ok := item.(map[string]any)
		if !ok {
			t.Fatalf("group %v is not an object", item)
		}
		groups = append(groups, group)
	}
	return groups
}

// groupCommands returns the handler commands in one matcher group.
func groupCommands(t *testing.T, group map[string]any) []string {
	t.Helper()
	handlers, ok := group["hooks"].([]any)
	if !ok {
		t.Fatalf("group %v has no hooks array", group)
	}
	var commands []string
	for _, handler := range handlers {
		obj, ok := handler.(map[string]any)
		if !ok {
			t.Fatalf("handler %v is not an object", handler)
		}
		command, _ := obj["command"].(string)
		commands = append(commands, command)
	}
	return commands
}

func requireErrContains(t *testing.T, err error, substr string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected error containing %q, got nil", substr)
	}
	if !strings.Contains(err.Error(), substr) {
		t.Fatalf("error = %q, want substring %q", err.Error(), substr)
	}
}

func testNow() time.Time {
	return time.Date(2026, 5, 3, 9, 0, 0, 0, time.UTC)
}
