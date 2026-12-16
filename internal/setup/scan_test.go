package setup

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/webtile-oss/track/internal/agentskill"
	"github.com/webtile-oss/track/internal/harnesscan"
	"github.com/webtile-oss/track/internal/selfupdate"
)

func TestZeroSubprocessAndZeroWritesOnInspectDryRunAndNoopUndo(t *testing.T) {
	t.Parallel()
	ts := newTestSetup(t, "claude", "codex", "pi", "opencode")
	// Remove pre-created cache dir so we verify nothing creates cache/webtile/track.
	if err := os.RemoveAll(ts.cache); err != nil {
		t.Fatal(err)
	}

	_, statuses := InspectHarnesses(ts.env)
	if len(statuses) != len(setupTools) {
		t.Fatalf("len(statuses) = %d, want %d", len(statuses), len(setupTools))
	}
	if len(ts.fake.cmds) != 0 {
		t.Fatalf("InspectHarnesses ran commands: %+v", ts.fake.cmds)
	}
	if _, err := os.Stat(ts.cache); !os.IsNotExist(err) {
		t.Fatalf("InspectHarnesses created cache dir %s", ts.cache)
	}

	// Dry-run runs no commands (not even opencode --version) and creates nothing.
	code, _, stderr := ts.runSetup(t, Options{DryRun: true})
	if code != ExitOK {
		t.Fatalf("dry-run exit = %d (stderr=%q)", code, stderr)
	}
	if len(ts.fake.cmds) != 0 {
		t.Fatalf("dry-run ran commands: %+v", ts.fake.cmds)
	}
	if _, err := os.Stat(ts.cache); !os.IsNotExist(err) {
		t.Fatalf("dry-run created cache dir %s", ts.cache)
	}

	// No-op --undo against clean HOME runs 0 commands and creates 0 files or cache dirs.
	code, stdout, stderr := ts.runSetup(t, Options{Yes: true, Undo: true})
	if code != ExitOK {
		t.Fatalf("noop undo exit = %d (stderr=%q)", code, stderr)
	}
	if !strings.Contains(stdout, "nothing to change") {
		t.Fatalf("noop undo stdout missing nothing to change:\n%s", stdout)
	}
	if len(ts.fake.cmds) != 0 {
		t.Fatalf("noop undo ran commands: %+v", ts.fake.cmds)
	}
	if _, err := os.Stat(ts.cache); !os.IsNotExist(err) {
		t.Fatalf("noop undo created cache dir %s", ts.cache)
	}
}

func TestBrokenEntriesReplacedAndDisabledEntriesPreserved(t *testing.T) {
	t.Parallel()
	t.Run("ENOENT command is marked broken and replaced via remove+add for claude", func(t *testing.T) {
		t.Parallel()
		ts := newTestSetup(t, "claude")
		ts.fake.seed("claude", setupServerName, "/nonexistent/webtile-track")

		_, statuses := InspectHarnesses(ts.env)
		var claudeSt HarnessStatus
		for _, st := range statuses {
			if st.Name == "claude" {
				claudeSt = st
			}
		}
		if !claudeSt.Broken || claudeSt.Connected {
			t.Fatalf("claude status = %+v, want Broken=true Connected=false", claudeSt)
		}

		code, stdout, stderr := ts.runSetup(t, Options{Yes: true, Harness: "claude", Skill: SkillScopeOff})
		if code != ExitOK {
			t.Fatalf("repair exit = %d (stderr=%q)\nstdout:\n%s", code, stderr, stdout)
		}
		if !strings.Contains(stdout, "updated") || !strings.Contains(stdout, "does not exist") {
			t.Fatalf("expected repair update in stdout:\n%s", stdout)
		}
		if len(ts.fake.cmds) != 2 || ts.fake.cmds[0].args[1] != "remove" || ts.fake.cmds[1].args[1] != "add" {
			t.Fatalf("expected remove then add, got %+v", ts.fake.cmds)
		}
	})

	t.Run("disabled entry is reported and never re-enabled by setup", func(t *testing.T) {
		t.Parallel()
		ts := newTestSetup(t, "pi")
		writeTestFile(t, ts.fake.configFile("pi"), `{"mcpServers":{"webtile-track":{"command":"webtile-track","args":["mcp"],"disabled":true}}}`)

		_, statuses := InspectHarnesses(ts.env)
		var piSt HarnessStatus
		for _, st := range statuses {
			if st.Name == "pi" {
				piSt = st
			}
		}
		if piSt.Connected || piSt.Broken || !strings.Contains(piSt.Detail, "switched off") {
			t.Fatalf("pi disabled status = %+v", piSt)
		}

		code, stdout, stderr := ts.runSetup(t, Options{Yes: true, Harness: "pi", PiExposure: "direct", Skill: SkillScopeOff})
		if code != ExitOK {
			t.Fatalf("exit = %d (stderr=%q)", code, stderr)
		}
		if len(ts.fake.cmds) != 0 {
			t.Fatalf("disabled entry must not be re-enabled, got cmds: %+v", ts.fake.cmds)
		}
		if !strings.Contains(stdout, "switched off") {
			t.Fatalf("stdout missing switched-off note:\n%s", stdout)
		}
	})
}

func TestPiExposureRerunUpdatesAndPiAdapterShadowingReported(t *testing.T) {
	t.Parallel()
	ts := newTestSetup(t, "pi")
	code, _, stderr := ts.runSetup(t, Options{Yes: true, Harness: "pi", Skill: SkillScopeOff})
	if code != ExitOK {
		t.Fatalf("initial pi add exit = %d (stderr=%q)", code, stderr)
	}

	// Re-run with explicit --pi-exposure direct must plan update and rewrite exposure.
	ts.fake.cmds = nil
	code, stdout, stderr := ts.runSetup(t, Options{Yes: true, Harness: "pi", PiExposure: "direct", Skill: SkillScopeOff})
	if code != ExitOK {
		t.Fatalf("exposure update exit = %d (stderr=%q)\nstdout:\n%s", code, stderr, stdout)
	}
	if !strings.Contains(stdout, "Pi (pi): updated") {
		t.Fatalf("expected Pi updated line:\n%s", stdout)
	}
	if len(ts.fake.cmds) != 1 || !slices.Contains(ts.fake.cmds[0].args, "--exposure") || !slices.Contains(ts.fake.cmds[0].args, "direct") {
		t.Fatalf("expected pi mcp add --exposure direct, got %+v", ts.fake.cmds)
	}

	// Third run with same --pi-exposure direct is idempotent (0 commands).
	ts.fake.cmds = nil
	code, stdout, stderr = ts.runSetup(t, Options{Yes: true, Harness: "pi", PiExposure: "direct", Skill: SkillScopeOff})
	if code != ExitOK {
		t.Fatalf("idempotent rerun exit = %d (stderr=%q)", code, stderr)
	}
	if len(ts.fake.cmds) != 0 || !strings.Contains(stdout, "already added, not touched") {
		t.Fatalf("expected idempotent no-op, cmds=%+v stdout:\n%s", ts.fake.cmds, stdout)
	}

	// Seed pi-mcp-adapter@7.0.1 + competing memory plugin. With exposure="direct" already set on
	// 5.0+, CodeShadowedByPiMCPAdapter is suppressed while competing plugins remain reported.
	writeTestFile(t, filepath.Join(ts.home, ".pi", "agent", "settings.json"), `{"packages":["npm:pi-mcp-adapter@7.0.1","npm:claude-mem@1.0.0"]}`)
	scan, statuses := InspectHarnesses(ts.env)
	var piSt HarnessStatus
	for _, st := range statuses {
		if st.Name == "pi" {
			piSt = st
		}
	}
	hasAdapter, hasCompeting := false, false
	for _, f := range piSt.Findings {
		if f.Code == harnesscan.CodeShadowedByPiMCPAdapter {
			hasAdapter = true
		}
	}
	if piScan := scan.Harness("pi"); piScan != nil {
		if !piScan.PiMCPAdapterInstalled {
			t.Fatalf("expected PiMCPAdapterInstalled=true in scan")
		}
		for _, f := range piScan.Findings {
			if f.Code == harnesscan.CodeCompetingPlugin {
				hasCompeting = true
			}
		}
	}
	if hasAdapter || !hasCompeting {
		t.Fatalf("expected suppressed adapter warning on direct@7.0.1 + competing finding (hasAdapter=%t hasCompeting=%t) in %+v", hasAdapter, hasCompeting, piSt.Findings)
	}

	// Switching to codemode on 7.0.1 surfaces the accurate proxy-only pi-mcp-adapter note.
	code, _, stderr = ts.runSetup(t, Options{Yes: true, Harness: "pi", PiExposure: "codemode", Skill: SkillScopeOff})
	if code != ExitOK {
		t.Fatalf("codemode switch exit = %d (stderr=%q)", code, stderr)
	}
	_, statuses = InspectHarnesses(ts.env)
	hasAdapter = false
	for _, st := range statuses {
		if st.Name == "pi" {
			for _, f := range st.Findings {
				if f.Code == harnesscan.CodeShadowedByPiMCPAdapter {
					hasAdapter = true
				}
			}
		}
	}
	if !hasAdapter {
		t.Fatalf("expected CodeShadowedByPiMCPAdapter on codemode@7.0.1")
	}
	_, stdout, _ = ts.runSetup(t, Options{Yes: true, Harness: "pi", Skill: SkillScopeOff})
	if !strings.Contains(stdout, "pi-mcp-adapter") {
		t.Fatalf("setup output missing pi-mcp-adapter note:\n%s", stdout)
	}
}

func TestSetupPiOptionB1a(t *testing.T) {
	t.Parallel()

	t.Run("adapter present defaults to deferred without touching mcp-adapter.json and stays idempotent", func(t *testing.T) {
		t.Parallel()
		ts := newTestSetup(t, "pi")
		writeTestFile(t, filepath.Join(ts.home, ".pi", "agent", "settings.json"), `{"packages":["npm:pi-mcp-adapter@7.0.1"]}`)

		code, stdout, stderr := ts.runSetup(t, Options{Yes: true, Harness: "pi", Skill: SkillScopeOff})
		if code != ExitOK {
			t.Fatalf("exit = %d (stderr=%q)\nstdout:\n%s", code, stderr, stdout)
		}
		if len(ts.fake.cmds) != 1 || !slices.Contains(ts.fake.cmds[0].args, "--exposure") || !slices.Contains(ts.fake.cmds[0].args, "deferred") {
			t.Fatalf("cmds = %+v, want pi mcp add with --exposure deferred", ts.fake.cmds)
		}
		adapterPath := filepath.Join(ts.home, ".pi", "agent", "mcp-adapter.json")
		if fileExists(adapterPath) {
			t.Fatalf("setup must never create %s", adapterPath)
		}

		// Second run is a clean no-op with zero false adapter warning on 7.0.1.
		ts.fake.cmds = nil
		code, stdout, stderr = ts.runSetup(t, Options{Yes: true, Harness: "pi", Skill: SkillScopeOff})
		if code != ExitOK {
			t.Fatalf("rerun exit = %d (stderr=%q)\nstdout:\n%s", code, stderr, stdout)
		}
		if len(ts.fake.cmds) != 0 || !strings.Contains(stdout, "Pi (pi): already added, not touched") {
			t.Fatalf("expected idempotent rerun, cmds=%+v stdout:\n%s", ts.fake.cmds, stdout)
		}
		if strings.Contains(stdout, "pi-mcp-adapter") {
			t.Fatalf("unexpected false adapter warning after exposure=deferred on 7.0.1:\n%s", stdout)
		}
	})

	t.Run("adapter absent omits exposure", func(t *testing.T) {
		t.Parallel()
		ts := newTestSetup(t, "pi")
		code, stdout, stderr := ts.runSetup(t, Options{Yes: true, Harness: "pi", Skill: SkillScopeOff})
		if code != ExitOK {
			t.Fatalf("exit = %d (stderr=%q)\nstdout:\n%s", code, stderr, stdout)
		}
		if len(ts.fake.cmds) != 1 || slices.Contains(ts.fake.cmds[0].args, "--exposure") {
			t.Fatalf("cmds = %+v, want no --exposure when pi-mcp-adapter is absent", ts.fake.cmds)
		}
	})

	t.Run("explicit --pi-exposure overrides adapter default and is preserved on rerun", func(t *testing.T) {
		t.Parallel()
		ts := newTestSetup(t, "pi")
		writeTestFile(t, filepath.Join(ts.home, ".pi", "agent", "settings.json"), `{"packages":["npm:pi-mcp-adapter@7.0.1"]}`)

		code, stdout, stderr := ts.runSetup(t, Options{Yes: true, Harness: "pi", PiExposure: "direct", Skill: SkillScopeOff})
		if code != ExitOK {
			t.Fatalf("exit = %d (stderr=%q)\nstdout:\n%s", code, stderr, stdout)
		}
		if len(ts.fake.cmds) != 1 || !slices.Contains(ts.fake.cmds[0].args, "direct") {
			t.Fatalf("cmds = %+v, want explicit --exposure direct", ts.fake.cmds)
		}

		// Plain rerun must preserve explicit direct choice.
		ts.fake.cmds = nil
		code, stdout, stderr = ts.runSetup(t, Options{Yes: true, Harness: "pi", Skill: SkillScopeOff})
		if code != ExitOK {
			t.Fatalf("rerun exit = %d (stderr=%q)\nstdout:\n%s", code, stderr, stdout)
		}
		if len(ts.fake.cmds) != 0 || !strings.Contains(stdout, "Pi (pi): already added, not touched") {
			t.Fatalf("plain rerun overwrote explicit exposure: cmds=%+v stdout:\n%s", ts.fake.cmds, stdout)
		}

		// Explicit --pi-exposure codemode overrides cleanly.
		code, stdout, stderr = ts.runSetup(t, Options{Yes: true, Harness: "pi", PiExposure: "codemode", Skill: SkillScopeOff})
		if code != ExitOK {
			t.Fatalf("override exit = %d (stderr=%q)\nstdout:\n%s", code, stderr, stdout)
		}
		if len(ts.fake.cmds) != 1 || !slices.Contains(ts.fake.cmds[0].args, "codemode") {
			t.Fatalf("cmds = %+v, want explicit --exposure codemode", ts.fake.cmds)
		}
	})

	t.Run("existing omitted exposure upgrades to deferred when adapter is present and undo preserves mcp-adapter.json", func(t *testing.T) {
		t.Parallel()
		ts := newTestSetup(t, "pi")
		ts.fake.seed("pi", setupServerName, ts.exePath)
		writeTestFile(t, filepath.Join(ts.home, ".pi", "agent", "settings.json"), `{"packages":["npm:pi-mcp-adapter@7.0.1"]}`)
		adapterPath := filepath.Join(ts.home, ".pi", "agent", "mcp-adapter.json")
		const userAdapter = `{"settings":{"toolPrefix":"server"},"mcpServers":{"other":{"command":"echo"}}}`
		writeTestFile(t, adapterPath, userAdapter)

		code, stdout, stderr := ts.runSetup(t, Options{Yes: true, Harness: "pi", Skill: SkillScopeOff})
		if code != ExitOK {
			t.Fatalf("upgrade exit = %d (stderr=%q)\nstdout:\n%s", code, stderr, stdout)
		}
		if !strings.Contains(stdout, "setting Pi exposure to deferred for pi-mcp-adapter") || !strings.Contains(stdout, "Pi (pi): updated") {
			t.Fatalf("stdout missing adapter upgrade detail:\n%s", stdout)
		}
		if len(ts.fake.cmds) != 1 || !slices.Contains(ts.fake.cmds[0].args, "deferred") {
			t.Fatalf("cmds = %+v, want --exposure deferred", ts.fake.cmds)
		}

		code, stdout, stderr = ts.runSetup(t, Options{Yes: true, Undo: true, Harness: "pi", Skill: SkillScopeOff})
		if code != ExitOK {
			t.Fatalf("undo exit = %d (stderr=%q)\nstdout:\n%s", code, stderr, stdout)
		}
		if !strings.Contains(stdout, "Pi (pi): removed") {
			t.Fatalf("undo stdout missing removed:\n%s", stdout)
		}
		if got := readTestFile(t, adapterPath); got != userAdapter {
			t.Fatalf("undo touched user mcp-adapter.json: got=%q want=%q", got, userAdapter)
		}
	})
}

func TestDarwinAbsolutePathPreservesSymlinksAndSkillUsesBareName(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("symlink test requires Unix")
	}
	ts := newTestSetup(t, "claude")
	ts.env.GOOS = "darwin"
	cellar := filepath.Join(filepath.Dir(ts.binDir), "Cellar", "webtile-track", "0.1.2", "bin")
	if err := os.MkdirAll(cellar, 0o755); err != nil { //nolint:gosec // G301: test dir.
		t.Fatal(err)
	}
	realBin := filepath.Join(cellar, "webtile-track")
	if err := os.WriteFile(realBin, []byte("bin"), 0o755); err != nil { //nolint:gosec // G306: test bin.
		t.Fatal(err)
	}
	if err := os.Remove(ts.exePath); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realBin, ts.exePath); err != nil {
		t.Fatal(err)
	}
	linkPath := ts.exePath
	ts.exePath = realBin
	ts.onPath["webtile-track"] = linkPath
	ts.env.Argv0 = linkPath

	registered, skillCmd, err := setupCommands(ts.env)
	if err != nil {
		t.Fatalf("setupCommands: %v", err)
	}
	if registered != linkPath {
		t.Fatalf("darwin registered = %q, want stable symlink %q", registered, linkPath)
	}
	if skillCmd != setupBareCommand {
		t.Fatalf("darwin skillCmd = %q, want bare %q", skillCmd, setupBareCommand)
	}

	child := setupChildEnv([]string{"PATH=/usr/bin:/bin", "CLAUDE_CONFIG_DIR=./cfg", "WEBTILE_TRACK_SECRET=x"}, ts.cwd, ts.home, "darwin")
	envMap := envLookup(child)
	if envMap("WEBTILE_TRACK_SECRET") != "" {
		t.Fatalf("WEBTILE_* not scrubbed from childEnv")
	}
	if envMap("CLAUDE_CONFIG_DIR") != filepath.Join(ts.cwd, "cfg") {
		t.Fatalf("CLAUDE_CONFIG_DIR = %q, want %q", envMap("CLAUDE_CONFIG_DIR"), filepath.Join(ts.cwd, "cfg"))
	}
	if !strings.Contains(envMap("PATH"), "/opt/homebrew/bin") {
		t.Fatalf("darwin child PATH missing /opt/homebrew/bin: %q", envMap("PATH"))
	}
}

func TestCodexEnvVarsProjectScopeAndSymlinkPreservation(t *testing.T) {
	t.Parallel()
	t.Run("fresh setup adds env_vars, detects project scope, and second run is idempotent", func(t *testing.T) {
		t.Parallel()
		ts := newTestSetup(t, "codex")
		writeTestFile(t, filepath.Join(ts.cwd, ".codex", "config.toml"), "[mcp_servers.webtile-track]\ncommand = \"webtile-track\"\nargs = [\"mcp\"]\n")

		_, statuses := InspectHarnesses(ts.env)
		var codexSt HarnessStatus
		for _, st := range statuses {
			if st.Name == "codex" {
				codexSt = st
			}
		}
		if !codexSt.Installed || codexSt.Connected || codexSt.OtherScope != "project" {
			t.Fatalf("codex project-scope status = %+v, want Installed=true Connected=false OtherScope=project", codexSt)
		}

		code, stdout, stderr := ts.runSetup(t, Options{Yes: true, Harness: "codex", Skill: SkillScopeOff})
		if code != ExitOK {
			t.Fatalf("codex add exit = %d (stderr=%q)\nstdout:\n%s", code, stderr, stdout)
		}
		raw := readTestFile(t, ts.fake.configFile("codex"))
		want := `env_vars = ["XDG_RUNTIME_DIR", "XDG_DATA_HOME", "XDG_CACHE_HOME", "XDG_CONFIG_HOME"]`
		if !strings.Contains(raw, want) {
			t.Fatalf("codex config missing env_vars:\n%s", raw)
		}

		ts.fake.cmds = nil
		code, stdout, stderr = ts.runSetup(t, Options{Yes: true, Harness: "codex", Skill: SkillScopeOff})
		if code != ExitOK {
			t.Fatalf("rerun exit = %d (stderr=%q)", code, stderr)
		}
		if len(ts.fake.cmds) != 0 || !strings.Contains(stdout, "already added, not touched") {
			t.Fatalf("expected idempotent rerun, cmds=%+v stdout:\n%s", ts.fake.cmds, stdout)
		}
	})

	t.Run("editCodexEnvVars preserves symlink target and mode and refuses dangling links", func(t *testing.T) {
		t.Parallel()
		if runtime.GOOS == "windows" {
			t.Skip("symlink test requires Unix")
		}
		ts := newTestSetup(t, "codex")
		dotDir := filepath.Join(t.TempDir(), "dotfiles")
		if err := os.MkdirAll(dotDir, 0o700); err != nil {
			t.Fatal(err)
		}
		target := filepath.Join(dotDir, "codex.toml")
		initial := "model = \"x\"\n[mcp_servers.webtile-track]\ncommand = \"" + ts.exePath + "\"\nargs = [\"mcp\"]\n"
		if err := os.WriteFile(target, []byte(initial), 0o640); err != nil { //nolint:gosec // G306: testing mode preservation.
			t.Fatal(err)
		}
		// WriteFile applies the umask; set the mode explicitly so the test does not depend on umask 077.
		if err := os.Chmod(target, 0o640); err != nil { //nolint:gosec // G302: testing mode preservation.
			t.Fatal(err)
		}
		link := ts.fake.configFile("codex")
		if err := os.MkdirAll(filepath.Dir(link), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}

		if err := editCodexEnvVars(link, codexForwardedEnv, ts.env.scanEnv()); err != nil {
			t.Fatalf("editCodexEnvVars(symlink): %v", err)
		}
		linfo, err := os.Lstat(link)
		if err != nil || linfo.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("link %s is no longer a symlink (err=%v)", link, err)
		}
		tinfo, err := os.Stat(target)
		if err != nil || tinfo.Mode().Perm() != 0o640 {
			t.Fatalf("target mode = %o (err=%v), want 0640", tinfo.Mode().Perm(), err)
		}
		if got := readTestFile(t, target); !strings.Contains(got, `env_vars = ["XDG_RUNTIME_DIR"`) {
			t.Fatalf("target missing env_vars:\n%s", got)
		}

		danglingTarget := filepath.Join(dotDir, "missing", "codex.toml")
		danglingLink := filepath.Join(t.TempDir(), "config.toml")
		if err := os.Symlink(danglingTarget, danglingLink); err != nil {
			t.Fatal(err)
		}
		if err := editCodexEnvVars(danglingLink, codexForwardedEnv, ts.env.scanEnv()); err == nil {
			t.Fatal("editCodexEnvVars succeeded on dangling symlink")
		}
		if _, err := os.Lstat(filepath.Dir(danglingTarget)); !os.IsNotExist(err) {
			t.Fatalf("dangling symlink parent was unexpectedly created")
		}
	})
}

func TestRelativeConfigDirVarsResolveAgainstCwdAndSkillMode0644(t *testing.T) {
	t.Parallel()
	ts := newTestSetup(t, "claude", "codex", "pi")
	ts.envVars["CLAUDE_CONFIG_DIR"] = "./rel-claude"
	ts.envVars["CODEX_HOME"] = "./rel-codex"
	ts.envVars["PI_CODING_AGENT_DIR"] = "./rel-pi"

	code, stdout, stderr := ts.runSetup(t, Options{Yes: true, Hooks: "on"})
	if code != ExitOK {
		t.Fatalf("exit = %d (stderr=%q)\nstdout:\n%s", code, stderr, stdout)
	}

	wantSkills := []string{
		filepath.Join(ts.cwd, "rel-claude", "skills", agentskill.SkillName(), agentskill.FileName),
		filepath.Join(ts.cwd, "rel-codex", "skills", agentskill.SkillName(), agentskill.FileName),
		filepath.Join(ts.cwd, "rel-pi", "skills", agentskill.SkillName(), agentskill.FileName),
	}
	for _, p := range wantSkills {
		info, err := os.Stat(p)
		if err != nil {
			t.Errorf("expected skill at %s: %v", p, err)
			continue
		}
		if runtime.GOOS != "windows" && info.Mode().Perm() != skillFileMode {
			t.Errorf("skill %s mode = %o, want %o", p, info.Mode().Perm(), skillFileMode)
		}
	}
	// Verify Codex hooks landed in resolved CODEX_HOME, NOT ~/.codex/hooks.json.
	if !fileExists(filepath.Join(ts.cwd, "rel-codex", "hooks.json")) {
		t.Fatalf("expected Codex hooks in %s", filepath.Join(ts.cwd, "rel-codex", "hooks.json"))
	}
	if fileExists(filepath.Join(ts.home, ".codex", "hooks.json")) {
		t.Fatalf("Codex hooks leaked into default ~/.codex/hooks.json")
	}
	// Verify child CLI commands received absolute resolved paths in environ.
	for _, c := range ts.fake.cmds {
		ev := envLookup(c.environ)
		if ev("CLAUDE_CONFIG_DIR") != filepath.Join(ts.cwd, "rel-claude") {
			t.Errorf("%s saw CLAUDE_CONFIG_DIR=%q", c.bin, ev("CLAUDE_CONFIG_DIR"))
		}
		if ev("CODEX_HOME") != filepath.Join(ts.cwd, "rel-codex") {
			t.Errorf("%s saw CODEX_HOME=%q", c.bin, ev("CODEX_HOME"))
		}
		if ev("PI_CODING_AGENT_DIR") != filepath.Join(ts.cwd, "rel-pi") {
			t.Errorf("%s saw PI_CODING_AGENT_DIR=%q", c.bin, ev("PI_CODING_AGENT_DIR"))
		}
	}
	// --yes leaves the update check off (no setting file written).
	if _, found, err := selfupdate.ReadSetting(selfupdate.SettingPathIn(ts.cfg)); err != nil || found {
		t.Fatalf("--yes wrote update-check setting: found=%t err=%v", found, err)
	}
}

func TestSkippedHarnessWritesNoOrphanHooksAndOpencodeRollsBack(t *testing.T) {
	t.Parallel()
	t.Run("skipped harness gets zero orphan hooks even if config dir exists", func(t *testing.T) {
		t.Parallel()
		ts := newTestSetup(t, "claude") // codex and agy NOT installed
		if err := os.MkdirAll(filepath.Join(ts.home, ".codex"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(ts.home, ".gemini", "config"), 0o700); err != nil {
			t.Fatal(err)
		}
		code, stdout, stderr := ts.runSetup(t, Options{Yes: true, Hooks: "on"})
		if code != ExitOK {
			t.Fatalf("exit = %d (stderr=%q)\nstdout:\n%s", code, stderr, stdout)
		}
		if fileExists(filepath.Join(ts.home, ".codex", "hooks.json")) {
			t.Fatal("wrote orphan codex hooks.json for skipped codex harness")
		}
		if fileExists(filepath.Join(ts.home, ".gemini", "config", "hooks.json")) {
			t.Fatal("wrote orphan agy hooks.json for skipped agy harness")
		}
	})

	t.Run("opencode verification failure rolls back config", func(t *testing.T) {
		t.Parallel()
		ts := newTestSetup(t, "opencode")
		cfgPath := ts.fake.configFile("opencode")
		orig := `{"mcp":{"existing":{"type":"local","command":["echo"]}}}`
		writeTestFile(t, cfgPath, orig)
		ts.fake.opencodeRejects = func(string) string { return "Invalid input mcp.servers.type" }

		code, _, stderr := ts.runSetup(t, Options{Yes: true, Harness: "opencode", Skill: SkillScopeOff})
		if code != ExitFailure {
			t.Fatalf("expected ExitFailure on opencode verify failure, got %d", code)
		}
		if !strings.Contains(stderr, "restored the previous opencode config") {
			t.Fatalf("stderr missing restore note: %q", stderr)
		}
		if got := readTestFile(t, cfgPath); got != orig {
			t.Fatalf("opencode config not restored:\ngot:  %s\nwant: %s", got, orig)
		}
	})

	t.Run("opencode 1.x version gate runs at apply time and skips without failing", func(t *testing.T) {
		t.Parallel()
		ts := newTestSetup(t, "opencode")
		ts.fake.versions["opencode"] = "opencode 1.4.2"
		code, stdout, stderr := ts.runSetup(t, Options{Yes: true, Harness: "opencode", Skill: SkillScopeOff})
		if code != ExitOK {
			t.Fatalf("opencode 1.x gate exit = %d, want 0 (stderr=%q)\nstdout:\n%s", code, stderr, stdout)
		}
		if !strings.Contains(stdout, "older than 2.3") {
			t.Fatalf("stdout missing version skip message:\n%s", stdout)
		}
	})
}

func TestOpencodeDualInstallContract(t *testing.T) {
	t.Parallel()

	t.Run("active 2.x with stale secondary 1.x succeeds and warns without running debug config on 1.x", func(t *testing.T) {
		t.Parallel()
		ts := newTestSetup(t, "opencode")
		activeBin := filepath.Join(ts.binDir, "opencode")
		staleBin := filepath.Join(ts.home, ".bun", "bin", "opencode")
		if err := os.MkdirAll(filepath.Dir(staleBin), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(staleBin, []byte("#!/bin/sh\n"), 0o755); err != nil { //nolint:gosec // G306: fake executable in t.TempDir.
			t.Fatal(err)
		}
		ts.fake.versions[activeBin] = "opencode v2.5.1"
		ts.fake.versions[staleBin] = "1.14.28"

		cfgPath := ts.fake.configFile("opencode")
		writeTestFile(t, cfgPath, `{"provider":{}}`)

		code, stdout, stderr := ts.runSetup(t, Options{Yes: true, Harness: "opencode", Skill: SkillScopeOff})
		if code != ExitOK {
			t.Fatalf("exit = %d, want 0\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
		}
		if strings.Contains(stdout+stderr, "\x1b") {
			t.Fatalf("output contains ANSI escapes:\nstdout=%q\nstderr=%q", stdout, stderr)
		}
		if got := readTestFile(t, cfgPath); !strings.Contains(got, `"webtile-track"`) {
			t.Fatalf("opencode config rolled back or missing server: %s", got)
		}
		staleVersionCalls := 0
		for _, c := range ts.fake.cmds {
			if c.bin != staleBin {
				continue
			}
			if slices.Equal(c.args, []string{"--version"}) {
				staleVersionCalls++
				continue
			}
			t.Fatalf("stale 1.x binary received unexpected command %v (must only receive --version)", c.args)
		}
		if staleVersionCalls != 1 {
			t.Fatalf("stale 1.x --version calls = %d, want 1", staleVersionCalls)
		}
		wantNote := "    note: older opencode 1.14.28 at " + staleBin + " cannot read opencode 2.x config (opencode v2.5.1 at " + activeBin + " is verified); upgrade or remove the older copy"
		if !strings.Contains(stdout, "opencode (opencode): added\n"+wantNote+"\n") {
			t.Fatalf("stdout missing added + note:\n%s", stdout)
		}
		if strings.Contains(stdout, "opencode opencode ") {
			t.Fatalf("stdout duplicated opencode prefix:\n%s", stdout)
		}
	})

	t.Run("active 1.x with secondary 2.x skips cleanly and leaves config untouched", func(t *testing.T) {
		t.Parallel()
		ts := newTestSetup(t, "opencode")
		activeBin := filepath.Join(ts.binDir, "opencode")
		secBin := filepath.Join(ts.home, ".opencode", "bin", "opencode")
		if err := os.MkdirAll(filepath.Dir(secBin), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(secBin, []byte("#!/bin/sh\n"), 0o755); err != nil { //nolint:gosec // G306: fake executable in t.TempDir.
			t.Fatal(err)
		}
		ts.fake.versions[activeBin] = "1.14.28"
		ts.fake.versions[secBin] = "opencode v2.5.1"

		cfgPath := ts.fake.configFile("opencode")
		orig := `{"mcp":{"existing":{"type":"local","command":["echo"]}}}`
		writeTestFile(t, cfgPath, orig)

		code, stdout, stderr := ts.runSetup(t, Options{Yes: true, Harness: "opencode", Skill: SkillScopeOff})
		if code != ExitOK {
			t.Fatalf("exit = %d, want 0 (stderr=%q)\nstdout:\n%s", code, stderr, stdout)
		}
		if strings.Contains(stdout, "opencode (opencode): added") {
			t.Fatalf("active 1.x must never report added:\n%s", stdout)
		}
		if !strings.Contains(stdout, "opencode (opencode): skipped, opencode 1.14.28 is older than 2.3") {
			t.Fatalf("stdout missing skip message:\n%s", stdout)
		}
		if got := readTestFile(t, cfgPath); got != orig {
			t.Fatalf("config modified on skip:\ngot:  %s\nwant: %s", got, orig)
		}
	})

	t.Run("active 2.x verification failure with ANSI stderr or omitted server restores config and exits 1", func(t *testing.T) {
		t.Parallel()
		t.Run("ANSI error", func(t *testing.T) {
			t.Parallel()
			ts := newTestSetup(t, "opencode")
			ts.fake.versions["opencode"] = "opencode v2.5.1"
			cfgPath := ts.fake.configFile("opencode")
			orig := `{"provider":{}}`
			writeTestFile(t, cfgPath, orig)
			ts.fake.opencodeRejects = func(string) string {
				return "\x1b[91m\x1b[1mError: \x1b[0mConfig file is invalid\n\x1b[33mBad schema\x1b[0m"
			}

			code, stdout, stderr := ts.runSetup(t, Options{Yes: true, Harness: "opencode", Skill: SkillScopeOff})
			if code != ExitFailure {
				t.Fatalf("exit = %d, want ExitFailure", code)
			}
			if strings.Contains(stdout, "opencode (opencode): added") {
				t.Fatalf("failed active opencode must never report added:\n%s", stdout)
			}
			if strings.Contains(stdout+stderr, "\x1b") {
				t.Fatalf("output contains ANSI escapes:\nstdout=%q\nstderr=%q", stdout, stderr)
			}
			if !strings.Contains(stderr, "Error: Config file is invalid; Bad schema") || !strings.Contains(stderr, "restored the previous opencode config") {
				t.Fatalf("stderr missing stripped error or restore note: %q", stderr)
			}
			if got := readTestFile(t, cfgPath); got != orig {
				t.Fatalf("config not restored:\ngot:  %s\nwant: %s", got, orig)
			}
		})

		t.Run("omitted server", func(t *testing.T) {
			t.Parallel()
			ts := newTestSetup(t, "opencode")
			ts.fake.versions["opencode"] = "opencode v2.5.1"
			cfgPath := ts.fake.configFile("opencode")
			orig := `{"provider":{}}`
			writeTestFile(t, cfgPath, orig)
			ts.fake.opencodeOmitsServer = func(string) bool { return true }

			code, stdout, stderr := ts.runSetup(t, Options{Yes: true, Harness: "opencode", Skill: SkillScopeOff})
			if code != ExitFailure {
				t.Fatalf("exit = %d, want ExitFailure", code)
			}
			if strings.Contains(stdout, "opencode (opencode): added") {
				t.Fatalf("failed active opencode must never report added:\n%s", stdout)
			}
			if !strings.Contains(stderr, "does not see webtile-track in the opencode config") || !strings.Contains(stderr, "restored the previous opencode config") {
				t.Fatalf("stderr missing omit error or restore note: %q", stderr)
			}
			if got := readTestFile(t, cfgPath); got != orig {
				t.Fatalf("config not restored:\ngot:  %s\nwant: %s", got, orig)
			}
		})
	})

	t.Run("dual 2.x binaries emit zero warnings when both pass and non-fatal note when secondary fails", func(t *testing.T) {
		t.Parallel()
		t.Run("both pass", func(t *testing.T) {
			t.Parallel()
			ts := newTestSetup(t, "opencode")
			activeBin := filepath.Join(ts.binDir, "opencode")
			secDir := filepath.Join(t.TempDir(), "extra-bin")
			if err := os.MkdirAll(secDir, 0o750); err != nil {
				t.Fatal(err)
			}
			secBin := filepath.Join(secDir, "opencode")
			if err := os.WriteFile(secBin, []byte("#!/bin/sh\n"), 0o755); err != nil { //nolint:gosec // G306: fake executable in t.TempDir.
				t.Fatal(err)
			}
			ts.envVars["PATH"] = ts.binDir + string(os.PathListSeparator) + secDir
			ts.fake.versions[activeBin] = "opencode v2.5.1"
			ts.fake.versions[secBin] = "opencode v2.5.0"

			code, stdout, stderr := ts.runSetup(t, Options{Yes: true, Harness: "opencode", Skill: SkillScopeOff})
			if code != ExitOK {
				t.Fatalf("exit = %d, want 0 (stderr=%q)\nstdout:\n%s", code, stderr, stdout)
			}
			_, afterAdded, ok := strings.Cut(stdout, "opencode (opencode): added\n")
			if !ok {
				t.Fatalf("stdout missing added line:\n%s", stdout)
			}
			if strings.Contains(afterAdded, "    note:") {
				t.Fatalf("unexpected secondary warning when both 2.x copies passed:\n%s", afterAdded)
			}
		})

		t.Run("secondary 2.x fails without rollback", func(t *testing.T) {
			t.Parallel()
			ts := newTestSetup(t, "opencode")
			activeBin := filepath.Join(ts.binDir, "opencode")
			secDir := filepath.Join(t.TempDir(), "extra-bin")
			if err := os.MkdirAll(secDir, 0o750); err != nil {
				t.Fatal(err)
			}
			secBin := filepath.Join(secDir, "opencode")
			if err := os.WriteFile(secBin, []byte("#!/bin/sh\n"), 0o755); err != nil { //nolint:gosec // G306: fake executable in t.TempDir.
				t.Fatal(err)
			}
			ts.envVars["PATH"] = ts.binDir + string(os.PathListSeparator) + secDir
			ts.fake.versions[activeBin] = "opencode v2.5.1"
			ts.fake.versions[secBin] = "opencode v2.5.0"
			ts.fake.opencodeRejects = func(bin string) string {
				if bin == secBin {
					return "\x1b[91m\x1b[1mError: \x1b[0msecondary boom"
				}
				return ""
			}

			code, stdout, stderr := ts.runSetup(t, Options{Yes: true, Harness: "opencode", Skill: SkillScopeOff})
			if code != ExitOK {
				t.Fatalf("exit = %d, want 0 (stderr=%q)\nstdout:\n%s", code, stderr, stdout)
			}
			if strings.Contains(stdout+stderr, "\x1b") {
				t.Fatalf("output contains ANSI escapes:\nstdout=%q\nstderr=%q", stdout, stderr)
			}
			_, afterAdded, ok := strings.Cut(stdout, "opencode (opencode): added\n")
			if !ok {
				t.Fatalf("stdout missing added line:\n%s", stdout)
			}
			wantNote := "    note: secondary opencode v2.5.0 at " + secBin + " cannot read the opencode config (Error: secondary boom)"
			if !strings.Contains(afterAdded, wantNote) {
				t.Fatalf("post-apply output missing %q:\n%s", wantNote, afterAdded)
			}
			if got := readTestFile(t, ts.fake.configFile("opencode")); !strings.Contains(got, `"webtile-track"`) {
				t.Fatalf("config rolled back on secondary 2.x warning: %s", got)
			}
		})
	})

	t.Run("snapshot and restore cover .opencode/opencode.json{,c} and ignore relative XDG_CONFIG_HOME", func(t *testing.T) {
		t.Parallel()
		for _, rel := range []string{".opencode/opencode.json", ".opencode/opencode.jsonc"} {
			t.Run(rel, func(t *testing.T) {
				t.Parallel()
				ts := newTestSetup(t, "opencode")
				xdg := filepath.Join(t.TempDir(), "xdg-cfg")
				ts.envVars["XDG_CONFIG_HOME"] = xdg
				cfgPath := filepath.Join(xdg, "opencode", filepath.FromSlash(rel))
				orig := `{"mcp":{}}`
				writeTestFile(t, cfgPath, orig)
				ts.fake.opencodeConfigOverride = cfgPath
				ts.fake.opencodeRejects = func(string) string { return "active verification failed" }

				code, _, stderr := ts.runSetup(t, Options{Yes: true, Harness: "opencode", Skill: SkillScopeOff})
				if code != ExitFailure {
					t.Fatalf("exit = %d, want ExitFailure (stderr=%q)", code, stderr)
				}
				if got := readTestFile(t, cfgPath); got != orig {
					t.Fatalf("%s not restored:\ngot:  %s\nwant: %s", rel, got, orig)
				}
			})
		}

		home := filepath.Join(t.TempDir(), "home")
		files := opencodeConfigFiles(Env{
			Home:   home,
			Getenv: func(k string) string { return map[string]string{"XDG_CONFIG_HOME": "relative/xdg"}[k] },
		})
		wantDir := filepath.Join(home, ".config", "opencode")
		want := []string{
			filepath.Join(wantDir, "opencode.json"),
			filepath.Join(wantDir, "opencode.jsonc"),
			filepath.Join(wantDir, ".opencode", "opencode.json"),
			filepath.Join(wantDir, ".opencode", "opencode.jsonc"),
			filepath.Join(wantDir, "config.json"),
		}
		if !slices.Equal(files, want) {
			t.Fatalf("opencodeConfigFiles(relative XDG) = %v, want %v", files, want)
		}
	})
}

func TestOpencodeLabel(t *testing.T) {
	t.Parallel()
	tests := []struct {
		in   string
		want string
	}{
		{in: "opencode v2.5.1", want: "opencode v2.5.1"},
		{in: "opencode 2.4.0", want: "opencode 2.4.0"},
		{in: "1.14.28", want: "opencode 1.14.28"},
		{in: "\x1b[1mopencode v2.5.1\x1b[0m", want: "opencode v2.5.1"},
		{in: "", want: "opencode"},
	}
	for _, tt := range tests {
		if got := opencodeLabel(tt.in); got != tt.want {
			t.Errorf("opencodeLabel(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}
