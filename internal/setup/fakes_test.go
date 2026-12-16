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

// recordedCmd records one CLI command invoked by setup during a test.
type recordedCmd struct {
	dir     string
	bin     string
	args    []string
	environ []string
}

// fakeHarness stands in for the claude, agy, codex, grok, pi, and opencode CLIs. It writes the real
// harness config files under home (respecting config-dir overrides in environ) so harnesscan inspects
// genuine on-disk state, while recording every CLI command for assertions.
type fakeHarness struct {
	t                      *testing.T
	home                   string
	cwd                    string
	envVars                map[string]string
	servers                map[string]map[string]fakeServerEntry
	versions               map[string]string
	opencodeRejects        func(bin string) string
	opencodeOmitsServer    func(bin string) bool
	opencodeConfigOverride string
	calls                  []string
	cmds                   []recordedCmd
}

type fakeServerEntry struct {
	command  string
	exposure string
}

// newFakeHarness returns a fake with no registrations and an opencode version that supports non-interactive add.
func newFakeHarness(t *testing.T, home, cwd string, envVars map[string]string) *fakeHarness {
	t.Helper()
	return &fakeHarness{
		t:        t,
		home:     home,
		cwd:      cwd,
		envVars:  envVars,
		servers:  map[string]map[string]fakeServerEntry{},
		versions: map[string]string{"opencode": "opencode 2.4.0"},
	}
}

func envLookup(environ []string) func(string) string {
	return func(key string) string {
		prefix := key + "="
		for _, kv := range environ {
			if strings.HasPrefix(kv, prefix) {
				return kv[len(prefix):]
			}
		}
		return ""
	}
}

func (f *fakeHarness) configFileFor(cli string, getenv func(string) string) string {
	dirOr := func(name, fallback string) string {
		if v := strings.TrimSpace(getenv(name)); v != "" {
			if !filepath.IsAbs(v) && f.cwd != "" {
				return filepath.Join(f.cwd, v)
			}
			return v
		}
		return fallback
	}
	switch cli {
	case "claude":
		if v := strings.TrimSpace(getenv("CLAUDE_CONFIG_DIR")); v != "" {
			if !filepath.IsAbs(v) && f.cwd != "" {
				v = filepath.Join(f.cwd, v)
			}
			return filepath.Join(v, ".claude.json")
		}
		return filepath.Join(f.home, ".claude.json")
	case "agy":
		return filepath.Join(f.home, ".gemini", "config", "mcp_config.json")
	case "codex":
		return filepath.Join(dirOr("CODEX_HOME", filepath.Join(f.home, ".codex")), "config.toml")
	case "grok":
		return filepath.Join(f.home, ".grok", "config.toml")
	case "pi":
		return filepath.Join(dirOr("PI_CODING_AGENT_DIR", filepath.Join(f.home, ".pi", "agent")), "mcp.json")
	case "opencode":
		if f.opencodeConfigOverride != "" {
			return f.opencodeConfigOverride
		}
		base := dirOr("XDG_CONFIG_HOME", filepath.Join(f.home, ".config"))
		return filepath.Join(base, "opencode", "opencode.json")
	default:
		f.t.Fatalf("no config file for %q", cli)
		return ""
	}
}

func (f *fakeHarness) configFile(cli string) string {
	return f.configFileFor(cli, func(k string) string { return f.envVars[k] })
}

func (f *fakeHarness) syncConfig(cli string, getenv func(string) string) {
	f.t.Helper()
	path := f.configFileFor(cli, getenv)
	entries := f.servers[cli]
	names := make([]string, 0, len(entries))
	for name := range entries {
		names = append(names, name)
	}
	slices.Sort(names)

	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		f.t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	var content string
	switch cli {
	case "claude", "agy":
		servers := make(map[string]any, len(names))
		for _, name := range names {
			servers[name] = map[string]any{"command": entries[name].command, "args": []string{"mcp"}}
		}
		raw, err := json.Marshal(map[string]any{"mcpServers": servers})
		if err != nil {
			f.t.Fatalf("marshal %s: %v", cli, err)
		}
		content = string(raw) + "\n"
	case "pi":
		servers := make(map[string]any, len(names))
		for _, name := range names {
			obj := map[string]any{"command": entries[name].command, "args": []string{"mcp"}}
			if entries[name].exposure != "" {
				obj["exposure"] = entries[name].exposure
			}
			servers[name] = obj
		}
		raw, err := json.Marshal(map[string]any{"mcpServers": servers})
		if err != nil {
			f.t.Fatalf("marshal pi: %v", err)
		}
		content = string(raw) + "\n"
	case "codex", "grok":
		var b strings.Builder
		for _, name := range names {
			fmt.Fprintf(&b, "[mcp_servers.%s]\ncommand = %q\nargs = [\"mcp\"]\n\n", name, entries[name].command)
		}
		content = b.String()
	case "opencode":
		servers := make(map[string]any, len(names))
		for _, name := range names {
			servers[name] = map[string]any{"type": "local", "command": []string{entries[name].command, "mcp"}}
		}
		raw, err := json.Marshal(map[string]any{"mcp": map[string]any{"servers": servers}})
		if err != nil {
			f.t.Fatalf("marshal opencode: %v", err)
		}
		content = string(raw) + "\n"
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		f.t.Fatalf("write %s: %v", path, err)
	}
}

// seed registers name for cli with command and writes the corresponding harness config file.
func (f *fakeHarness) seed(cli, name, command string) {
	f.seedWithEnv(cli, name, command, "", func(k string) string { return f.envVars[k] })
}

func (f *fakeHarness) seedWithEnv(cli, name, command, exposure string, getenv func(string) string) {
	if f.servers[cli] == nil {
		f.servers[cli] = map[string]fakeServerEntry{}
	}
	f.servers[cli][name] = fakeServerEntry{command: command, exposure: exposure}
	f.syncConfig(cli, getenv)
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
func (f *fakeHarness) run(_ context.Context, dir, bin string, args, environ []string) (CommandResult, error) {
	cli := filepath.Base(bin)
	f.calls = append(f.calls, cli+" "+strings.Join(args, " "))
	f.cmds = append(f.cmds, recordedCmd{dir: dir, bin: bin, args: slices.Clone(args), environ: slices.Clone(environ)})
	getenv := envLookup(environ)
	switch cli {
	case "claude":
		return f.claude(args, getenv), nil
	case "agy":
		return f.jsonCLI("agy", args, getenv), nil
	case "codex":
		return f.jsonCLI("codex", args, getenv), nil
	case "grok":
		return f.jsonCLI("grok", args, getenv), nil
	case "pi":
		return f.pi(args, getenv), nil
	case "opencode":
		return f.opencode(bin, args, getenv), nil
	default:
		return CommandResult{Stderr: "unexpected executable " + cli, ExitCode: 127}, nil
	}
}

func (f *fakeHarness) claude(args []string, getenv func(string) string) CommandResult {
	switch {
	case len(args) >= 6 && args[0] == "mcp" && args[1] == "add" && args[2] == "--scope" && args[3] == "user":
		name := args[4]
		if f.has("claude", name) {
			return CommandResult{Stderr: name + " already exists in user config", ExitCode: 1}
		}
		f.seedWithEnv("claude", name, addedCommand(args), "", getenv)
		return CommandResult{Stdout: "Added stdio MCP server " + name + "\n"}
	case len(args) == 5 && args[0] == "mcp" && args[1] == "remove" && args[2] == "--scope" && args[3] == "user":
		name := args[4]
		if !f.has("claude", name) {
			return CommandResult{Stderr: fmt.Sprintf("No MCP server named %q in user scope", name), ExitCode: 1}
		}
		delete(f.servers["claude"], name)
		f.syncConfig("claude", getenv)
		return CommandResult{Stdout: "Removed MCP server " + name + "\n"}
	}
	return CommandResult{Stderr: "unexpected claude arguments: " + strings.Join(args, " "), ExitCode: 2}
}

func (f *fakeHarness) pi(args []string, getenv func(string) string) CommandResult {
	switch {
	case len(args) >= 4 && args[0] == "mcp" && args[1] == "add":
		exposure := ""
		for i, a := range args {
			if a == "--exposure" && i+1 < len(args) {
				exposure = args[i+1]
			}
		}
		f.seedWithEnv("pi", args[2], addedCommand(args), exposure, getenv)
		return CommandResult{Stdout: "Added " + args[2] + "\n"}
	case len(args) == 3 && args[0] == "mcp" && args[1] == "remove":
		name := args[2]
		if !f.has("pi", name) {
			return CommandResult{Stderr: fmt.Sprintf("No global MCP server named %q", name), ExitCode: 1}
		}
		delete(f.servers["pi"], name)
		f.syncConfig("pi", getenv)
		return CommandResult{Stdout: "Removed " + name + "\n"}
	}
	return CommandResult{Stderr: "pi: unexpected arguments: " + strings.Join(args, " "), ExitCode: 2}
}

func (f *fakeHarness) jsonCLI(cli string, args []string, getenv func(string) string) CommandResult {
	switch {
	case len(args) >= 4 && args[0] == "mcp" && args[1] == "add":
		f.seedWithEnv(cli, args[2], addedCommand(args), "", getenv)
		return CommandResult{Stdout: "Added " + args[2] + "\n"}
	case len(args) == 3 && args[0] == "mcp" && args[1] == "remove":
		name := args[2]
		if !f.has(cli, name) {
			return CommandResult{Stderr: fmt.Sprintf("No MCP server named '%s' found", name), ExitCode: 1}
		}
		delete(f.servers[cli], name)
		f.syncConfig(cli, getenv)
		return CommandResult{Stdout: "Removed " + name + "\n"}
	}
	return CommandResult{Stderr: cli + ": unexpected arguments: " + strings.Join(args, " "), ExitCode: 2}
}

func (f *fakeHarness) opencode(bin string, args []string, getenv func(string) string) CommandResult {
	switch {
	case len(args) == 1 && args[0] == "--version":
		if v, ok := f.versions[bin]; ok {
			return CommandResult{Stdout: v + "\n"}
		}
		return CommandResult{Stdout: f.versions["opencode"] + "\n"}
	case len(args) >= 2 && args[0] == "debug" && args[1] == "config":
		if f.opencodeRejects != nil {
			if msg := f.opencodeRejects(bin); msg != "" {
				return CommandResult{Stderr: msg, ExitCode: 1}
			}
		}
		if f.opencodeOmitsServer != nil && f.opencodeOmitsServer(bin) {
			return CommandResult{Stdout: `[{"type":"document","path":"x","info":{"mcp":{"servers":{}}}}]`}
		}
		data, err := os.ReadFile(f.configFileFor("opencode", getenv))
		if err != nil {
			return CommandResult{Stdout: `{"mcp":{}}`}
		}
		return CommandResult{Stdout: string(data)}
	case len(args) >= 4 && args[0] == "mcp" && args[1] == "add":
		f.seedWithEnv("opencode", args[2], addedCommand(args), "", getenv)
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
	env     Env
	fake    *fakeHarness
	home    string
	cwd     string
	cfg     string
	cache   string
	binDir  string
	exePath string
	envVars map[string]string
	onPath  map[string]string
	tty     *string
}

// newTestSetup builds an Env rooted in t.TempDir(). Only the CLIs named in available are on PATH; webtile-track
// itself is always on PATH and resolves to this test's executable.
func newTestSetup(t *testing.T, available ...string) *testSetup {
	t.Helper()
	root := t.TempDir()
	home := filepath.Join(root, "home")
	cwd := filepath.Join(root, "project")
	cfg := filepath.Join(root, "config")
	cache := filepath.Join(root, "cache")
	binDir := filepath.Join(root, "bin")
	for _, dir := range []string{home, cwd, cfg, cache, binDir} {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}
	exe := filepath.Join(binDir, brand.BinaryName)
	if err := os.WriteFile(exe, []byte("#!/bin/sh\n"), 0o755); err != nil { //nolint:gosec // G306: fake executable in t.TempDir.
		t.Fatalf("write %s: %v", exe, err)
	}
	onPath := map[string]string{brand.BinaryName: exe}
	for _, name := range available {
		p := filepath.Join(binDir, name)
		if err := os.WriteFile(p, []byte("#!/bin/sh\n"), 0o755); err != nil { //nolint:gosec // G306: fake executable in t.TempDir.
			t.Fatalf("write %s: %v", p, err)
		}
		onPath[name] = p
	}
	envVars := map[string]string{"PATH": binDir}
	ts := &testSetup{
		fake:    newFakeHarness(t, home, cwd, envVars),
		home:    home,
		cwd:     cwd,
		cfg:     cfg,
		cache:   cache,
		binDir:  binDir,
		exePath: exe,
		envVars: envVars,
		onPath:  onPath,
	}
	ts.env = Env{
		Home:          ts.home,
		UserConfigDir: func() (string, error) { return ts.cfg, nil },
		UserCacheDir:  func() (string, error) { return ts.cache, nil },
		Cwd:           ts.cwd,
		Getenv:        func(k string) string { return ts.envVars[k] },
		Environ: func() []string {
			out := make([]string, 0, len(ts.envVars))
			for k, v := range ts.envVars {
				out = append(out, k+"="+v)
			}
			return out
		},
		GOOS: "linux",
		LookPath: func(file string) (string, error) {
			if p, ok := ts.onPath[file]; ok {
				return p, nil
			}
			return "", exec.ErrNotFound
		},
		Executable: func() (string, error) { return ts.exePath, nil },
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
