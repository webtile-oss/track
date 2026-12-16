// Package setup connects the webtile-track MCP server, manages the embedded agent SKILL.md files, wires the
// optional silent hooks, and configures the optional daily update check across supported coding agent
// harnesses. Setup never writes CLAUDE.md, AGENTS.md, or any repository file.
package setup

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/webtile-oss/track/internal/brand"
	"github.com/webtile-oss/track/internal/harnesscan"
)

// Process exit codes returned by Run.
const (
	// ExitOK reports that every requested setup action succeeded or the user declined changes.
	ExitOK = 0
	// ExitFailure reports that at least one harness, skill, hook, or update-check operation failed.
	ExitFailure = 1
	// ExitUsage reports invalid options or a refused root invocation.
	ExitUsage = 2
)

// setupServerName is the MCP server key registered in every harness.
var setupServerName = brand.MCPServerName()

const (
	setupMCPArg      = "mcp"
	setupBareCommand = brand.BinaryName
)

// setupToolTimeout bounds one harness command so a hung CLI cannot stall setup. Tests may shorten it.
var setupToolTimeout = 60 * time.Second

// setupWaitDelay bounds how long setup waits for output pipes after a timed-out harness command is killed.
const setupWaitDelay = time.Second

// errAlreadyAdded and errNotAdded represent idempotent no-op outcomes reported by harness CLIs.
var (
	errAlreadyAdded = errors.New("the server is already added")
	errNotAdded     = errors.New("the server is not added")
)

// Options controls one invocation of Run.
type Options struct {
	// Yes applies planned changes without prompting on the controlling terminal.
	Yes bool
	// DryRun prints planned commands and file changes without running harness commands or touching files.
	DryRun bool
	// Undo removes the webtile-track MCP server, managed SKILL.md files, webtile-track hooks, and the update-check setting.
	Undo bool
	// AllowRoot permits running when Env.Euid == 0.
	AllowRoot bool
	// Harness is a comma-separated list of harnesses to target (empty selects all).
	Harness string
	// UpdateCheck explicitly sets the daily release check preference to "on" or "off" (empty leaves it unset).
	UpdateCheck string
	// Hooks is "on" to wire the silent PreToolUse, PostToolUse, and PostToolUseFailure hooks, "off" to skip them without asking, or
	// empty to ask once on the controlling terminal (and leave them unwired with --yes).
	Hooks string
	// Skill selects where SKILL.md is managed: "user" (default when empty), "project", or "off".
	Skill string
	// PiExposure optionally selects Pi's MCP exposure mode ("codemode", "deferred", "direct", or "hidden").
	PiExposure string
}

// CommandResult holds the captured stdout, stderr, and exit code of one harness CLI invocation.
type CommandResult struct {
	// Stdout is the standard output written by the command.
	Stdout string
	// Stderr is the standard error written by the command.
	Stderr string
	// ExitCode is the process exit status (0 for success).
	ExitCode int
}

// describe returns an error naming reason with the command's own diagnostic text (stderr preferred),
// with ANSI terminal escape sequences removed.
func (r CommandResult) describe(reason string) error {
	text := strings.TrimSpace(stripANSI(r.Stderr))
	if text == "" {
		text = strings.TrimSpace(stripANSI(r.Stdout))
	}
	if text == "" {
		return errors.New(reason)
	}
	return fmt.Errorf("%s: %s", reason, text)
}

// Env supplies host hooks read and called by Run, InspectHarnesses, and CheckHarnesses. DefaultEnv returns the
// real host; tests supply an isolated Env backed by t.TempDir().
type Env struct {
	// Home is the user's home directory, holding agent skills folders, Claude Code and Codex settings, and Cursor's config.
	Home string
	// UserConfigDir returns the user's configuration directory, as os.UserConfigDir does.
	UserConfigDir func() (string, error)
	// UserCacheDir returns the user's cache directory, as os.UserCacheDir does. Setup creates its isolated empty
	// working directory under <cache>/webtile/track lazily only when a harness CLI command is actually executed so
	// project config never leaks into harness commands.
	UserCacheDir func() (string, error)
	// Cwd is the caller's working directory, used to resolve relative config-dir variables, detect other-scope entries,
	// and place project skills.
	Cwd string
	// Getenv reads an environment variable, as os.Getenv does.
	Getenv func(string) string
	// Environ returns the environment as KEY=value entries, as os.Environ does. Nil means os.Environ.
	Environ func() []string
	// GOOS is the target operating system name, as runtime.GOOS reports it. Empty means runtime.GOOS.
	GOOS string
	// LookPath resolves a command name on PATH, as exec.LookPath does.
	LookPath func(string) (string, error)
	// Executable returns the path of the running binary, as os.Executable does.
	Executable func() (string, error)
	// Argv0 is the argv[0] the binary was started with.
	Argv0 string
	// Euid is the effective user ID, or -1 on platforms without one.
	Euid int
	// OpenTerminal opens the controlling terminal for confirmation prompts.
	OpenTerminal func() (io.ReadCloser, error)
	// Now returns the current time, used to timestamp configuration backups.
	Now func() time.Time
	// RunCommand executes a harness CLI binary with args in dir using environ and returns its captured output.
	// Setup runs a harness CLI only to apply add/remove, check opencode's version right before add, or verify
	// opencode config after add — never during planning, doctor, dry-run, or no-op undo.
	RunCommand func(ctx context.Context, dir, bin string, args, environ []string) (CommandResult, error)
}

// DefaultEnv returns an Env backed by the real host operating system.
func DefaultEnv() Env {
	home, err := os.UserHomeDir()
	if err != nil {
		home = ""
	}
	argv0 := ""
	if len(os.Args) > 0 {
		argv0 = os.Args[0]
	}
	cwd, err := os.Getwd()
	if err != nil {
		cwd = ""
	}
	return Env{
		Home:          home,
		UserConfigDir: os.UserConfigDir,
		UserCacheDir:  os.UserCacheDir,
		Cwd:           cwd,
		Getenv:        os.Getenv,
		Environ:       os.Environ,
		GOOS:          runtime.GOOS,
		LookPath:      exec.LookPath,
		Executable:    os.Executable,
		Argv0:         argv0,
		Euid:          effectiveUID(),
		OpenTerminal:  openControllingTerminal,
		Now:           time.Now,
		RunCommand:    defaultRunCommand,
	}
}

// getenv reads key through Env.Getenv, returning "" when the hook is not configured.
func (e Env) getenv(key string) string {
	if e.Getenv == nil {
		return ""
	}
	return e.Getenv(key)
}

// lookPath resolves file through Env.LookPath, reporting exec.ErrNotFound when the hook is not configured.
func (e Env) lookPath(file string) (string, error) {
	if e.LookPath == nil {
		return "", exec.ErrNotFound
	}
	return e.LookPath(file)
}

// executable returns the running binary path through Env.Executable.
func (e Env) executable() (string, error) {
	if e.Executable == nil {
		return "", errors.New("executable path hook is not configured")
	}
	return e.Executable()
}

// userConfigDir returns the user configuration directory through Env.UserConfigDir.
func (e Env) userConfigDir() (string, error) {
	if e.UserConfigDir == nil {
		return "", errors.New("user config directory hook is not configured")
	}
	return e.UserConfigDir()
}

// userCacheDir returns the user cache directory through Env.UserCacheDir.
func (e Env) userCacheDir() (string, error) {
	if e.UserCacheDir == nil {
		return "", errors.New("user cache directory hook is not configured")
	}
	return e.UserCacheDir()
}

// openTerminal opens the controlling terminal through Env.OpenTerminal.
func (e Env) openTerminal() (io.ReadCloser, error) {
	if e.OpenTerminal == nil {
		return nil, errors.New("no controlling terminal")
	}
	return e.OpenTerminal()
}

// now returns the current time through Env.Now.
func (e Env) now() time.Time {
	if e.Now == nil {
		return time.Now()
	}
	return e.Now()
}

// runCommand runs a harness CLI through Env.RunCommand with the scrubbed child environment.
func (e Env) runCommand(ctx context.Context, dir, bin string, args []string) (CommandResult, error) {
	run := e.RunCommand
	if run == nil {
		run = defaultRunCommand
	}
	return run(ctx, dir, bin, args, e.childEnv())
}

// HarnessStatus reports whether webtile-track is connected to one agent harness. InspectHarnesses and
// CheckHarnesses return one per harness for diagnostic commands such as `webtile-track doctor`.
type HarnessStatus struct {
	// Name is the --harness identifier ("claude", "agy", "codex", "grok", "pi", or "opencode").
	Name string
	// Label is the human-readable harness name.
	Label string
	// Installed reports whether the harness CLI (or Cursor's configuration folder) was found.
	Installed bool
	// Connected reports whether webtile-track is registered and runnable in the harness's managed scope.
	Connected bool
	// OtherScope names another scope that holds webtile-track, such as "local" or "project".
	OtherScope string
	// Via describes how the harness was inspected ("cli", "cursor-json", or "" when not installed).
	Via string
	// SkillInstalled reports whether a managed SKILL.md exists in this harness's user skills directory.
	SkillInstalled bool
	// Detail is a concise human-readable status summary.
	Detail string
	// Broken reports a registration that the harness cannot start (such as an ENOENT command).
	Broken bool
	// Findings lists the warning and error findings reported by the read-only harness scan.
	Findings []harnesscan.Finding
	// Err holds any error encountered while inspecting the harness.
	Err error
}

// ValidHarnesses returns a fresh slice of supported --harness values in canonical order, including compatibility
// aliases (such as "cursor" alongside "grok") so unified multi-product installs work with either name.
func ValidHarnesses() []string {
	names := make([]string, 0, len(setupTools)+2)
	for _, tool := range setupTools {
		names = append(names, tool.name)
		names = append(names, tool.aliases...)
	}
	return names
}

// CheckHarnesses inspects every supported harness without modifying any configuration or files and without
// spawning any subprocess or daemon. It returns one HarnessStatus per harness in canonical order.
func CheckHarnesses(_ context.Context, env Env) []HarnessStatus {
	_, statuses := InspectHarnesses(env)
	return statuses
}

// InspectHarnesses reads the configuration of every supported harness without running any subprocess or writing
// any files, returning the full scan together with one status per harness.
func InspectHarnesses(env Env) (harnesscan.Result, []HarnessStatus) {
	run := setupRun{env: env, scan: Scan(env)}
	statuses := make([]HarnessStatus, 0, len(setupTools))
	for _, tool := range setupTools {
		statuses = append(statuses, run.checkHarness(tool))
	}
	return run.scan, statuses
}

// checkHarness builds the diagnostic status for one harness from the read-only scan.
func (r setupRun) checkHarness(tool setupTool) HarnessStatus {
	st := HarnessStatus{
		Name:           tool.name,
		Label:          tool.label,
		SkillInstalled: r.userSkillInstalled(tool),
	}

	h := r.scan.Harness(tool.name)
	if h == nil || !h.Installed {
		if tool.cursorFallback {
			return r.checkCursorHarness(st, r.scan.Harness("cursor"))
		}
		st.Detail = "not installed"
		return st
	}

	st.Installed = true
	st.Via = "cli"
	st.Findings = reportedFindings(h)
	st.Broken = h.Worst() == harnesscan.SeverityError
	if problem := h.UserFileProblem(); problem != nil {
		st.Err = errors.New(problem.Message)
		st.Detail = "could not read " + tool.bin + "'s configuration: " + problem.Message
		return st
	}
	user := h.User()
	if user != nil && !user.Disabled && brokenEntryReason(user, r.env.goos()) == "" {
		st.Connected = true
	}
	st.OtherScope = strings.Join(plannedScopes(h), " and ")
	switch {
	case user != nil && user.Disabled:
		st.Detail = "registered in " + user.Source + " but switched off"
	case user != nil && st.Broken:
		st.Detail = "registered in " + user.Source + ", but its command cannot start"
	case user != nil && st.OtherScope != "":
		st.Detail = fmt.Sprintf("connected (also in %s scope)", st.OtherScope)
	case user != nil:
		st.Detail = "connected"
	case st.OtherScope != "":
		st.Detail = fmt.Sprintf("not connected in managed scope (found in %s scope)", st.OtherScope)
	default:
		st.Detail = "not connected"
	}
	return st
}

func reportedFindings(h *harnesscan.Harness) []harnesscan.Finding {
	var out []harnesscan.Finding
	for _, f := range h.Findings {
		if f.Severity != harnesscan.SeverityInfo {
			out = append(out, f)
		}
	}
	return out
}

// checkCursorHarness reads Cursor's mcp.json without changing it.
func (r setupRun) checkCursorHarness(st HarnessStatus, h *harnesscan.Harness) HarnessStatus {
	if r.env.Home == "" {
		st.Detail = "not installed"
		return st
	}
	dir := filepath.Join(r.env.Home, ".cursor")
	info, err := os.Lstat(dir)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		st.Detail = "not installed"
		return st
	}
	st.Installed = true
	st.Via = "cursor-json"
	if h != nil {
		st.Findings = reportedFindings(h)
		st.Broken = h.Worst() == harnesscan.SeverityError
	}
	path := cursorMCPPath(r.env.Home)
	file, err := loadJSONDoc(path)
	if err != nil {
		st.Err = err
		st.Detail = err.Error()
		return st
	}
	registered, err := serverRegistered(file.doc)
	if err != nil {
		st.Err = err
		st.Detail = err.Error()
		return st
	}
	if registered && !st.Broken {
		st.Connected = true
	}
	switch {
	case registered && st.Broken:
		st.Detail = "registered in " + path + ", but its command cannot start"
	case registered:
		st.Detail = "connected via " + path
	default:
		st.Detail = "not connected (" + path + ")"
	}
	return st
}

// setupState describes what setup found for one target and what it plans to do.
type setupState int

const (
	// setupStateUnknown is the zero value sentinel so an uninitialized plan is never treated as a change.
	setupStateUnknown setupState = iota
	// setupChange means the target will be added, updated, or removed.
	setupChange
	// setupUnchanged means the target is already in the desired state.
	setupUnchanged
	// setupSkipped means the target is unavailable or preserved untouched; detail explains why.
	setupSkipped
	// setupManual means the change must be performed by hand; detail prints the instruction.
	setupManual
	// setupFailed means setup could not inspect the target, so it will not modify it.
	setupFailed
)

// setupPlan is the planned action for one harness, skill, or hook target.
type setupPlan struct {
	label  string
	state  setupState
	verb   string
	detail string
	steps  []setupStep
	next   string
	notes  []string
}

// setupStep is one command or file mutation in a setupPlan.
// notes optionally collects non-fatal warnings emitted after a successful apply.
type setupStep struct {
	show  string
	run   func(ctx context.Context) error
	notes *[]string
}

// isolatedFolder creates the empty temporary working directory lazily on the first harness CLI command
// so planning, doctor, dry runs, and no-op undos never touch the filesystem.
type isolatedFolder struct {
	env Env
	dir string
}

func (f *isolatedFolder) path() (string, error) {
	if f.dir != "" {
		return f.dir, nil
	}
	d, err := createSetupFolder(f.env)
	if err != nil {
		return "", fmt.Errorf("cannot create an empty folder for the tool commands: %w", err)
	}
	f.dir = d
	return d, nil
}

func (f *isolatedFolder) cleanup(stderr io.Writer) {
	if f.dir != "" {
		removeSetupFolder(stderr, f.dir)
		f.dir = ""
	}
}

// setupRun carries resolved settings for one setup invocation into planning and execution.
type setupRun struct {
	env          Env
	command      string
	skillCommand string
	scan         harnesscan.Result
	dry          bool
	undo         bool
	piExposure   string
	isolated     *isolatedFolder
}

// piAdapterDefaultExposure is the Pi MCP exposure mode Track defaults to when pi-mcp-adapter is
// detected in Pi's settings.json and --pi-exposure was not explicitly passed. Deferred maps to
// directTools: "search" (0 Turn-1 schema tokens while webtile-track.ts hooks remain active).
const piAdapterDefaultExposure = "deferred"

// effectivePiExposure returns the Pi --exposure value to pass to "pi mcp add": explicit
// --pi-exposure always wins; otherwise when pi-mcp-adapter is installed Track defaults to
// "deferred"; otherwise empty (Pi built-in codemode default).
func (r setupRun) effectivePiExposure() string {
	if r.piExposure != "" {
		return r.piExposure
	}
	if h := r.scan.Harness("pi"); h != nil && h.PiMCPAdapterInstalled {
		return piAdapterDefaultExposure
	}
	return ""
}

func (r setupRun) toolAddArgs(tool setupTool) []string {
	if tool.name == "pi" {
		return piAddArgsWithExposure(r.command, r.effectivePiExposure())
	}
	return tool.addArgs(r.command)
}

// Run executes `webtile-track setup` with opts against env, writing plan and status output to stdout and
// prompts and errors to stderr. It returns ExitOK (0), ExitFailure (1), or ExitUsage (2).
func Run(ctx context.Context, opts Options, env Env, stdout, stderr io.Writer) int {
	if stdout == nil {
		stdout = io.Discard
	}
	if stderr == nil {
		stderr = io.Discard
	}
	if err := validateOptions(opts); err != nil {
		_, _ = fmt.Fprintf(stderr, "%s: %v\n", brand.BinaryName, err)
		return ExitUsage
	}
	tools, err := selectSetupTools(opts.Harness)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "%s: %v\n", brand.BinaryName, err)
		return ExitUsage
	}
	if env.Euid == 0 && !opts.AllowRoot {
		_, _ = fmt.Fprintf(stderr, "%s: setup refuses to run as root because it would configure root's agents; run it as your user, or pass --allow-root\n", brand.BinaryName)
		return ExitUsage
	}
	command, skillCommand, err := setupCommands(env)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "%s: %v\n", brand.BinaryName, err)
		return ExitFailure
	}

	iso := &isolatedFolder{env: env}
	defer iso.cleanup(stderr)

	run := setupRun{
		env:          env,
		command:      command,
		skillCommand: skillCommand,
		scan:         Scan(env),
		dry:          opts.DryRun,
		undo:         opts.Undo,
		piExposure:   strings.ToLower(strings.TrimSpace(opts.PiExposure)),
		isolated:     iso,
	}

	plans := make([]setupPlan, 0, len(tools)+len(skillDirSpecs)+len(jsonHookHarnesses)+len(manualHookHarnesses))
	skippedTools := make(map[string]bool, len(tools))
	for _, tool := range tools {
		tp := run.planTool(tool)
		if tp.state == setupSkipped {
			skippedTools[tool.name] = true
		}
		plans = append(plans, tp)
	}
	plans = append(plans, run.planSkills(tools, skillScopeOf(opts.Skill))...)
	switch {
	case opts.Undo:
		plans = append(plans, run.planHooks(tools, skippedTools, false)...)
	case opts.Hooks == hooksOn:
		plans = append(plans, run.planHooks(tools, skippedTools, true)...)
	}
	writeSetupPlan(stdout, command, env.goos(), plans)

	failures := countSetupState(plans, setupFailed)
	ucPlan := planUpdateCheck(env, updateCheckRequest{
		value: opts.UpdateCheck,
		yes:   opts.Yes,
		undo:  opts.Undo,
		dry:   opts.DryRun,
	}, stdout)
	if ucPlan.failed {
		failures++
	}

	if opts.DryRun {
		_, _ = fmt.Fprintln(stdout, "dry run: no tool command was run and no file was changed.")
		return setupExit(failures)
	}
	if opts.Undo {
		return runUndo(ctx, opts, env, command, plans, ucPlan, failures, stdout, stderr)
	}
	return runInstall(ctx, opts, run, tools, skippedTools, plans, ucPlan, failures, stdout, stderr)
}

// runUndo confirms and applies the removal plans, then removes the update-check setting when requested.
func runUndo(ctx context.Context, opts Options, env Env, command string, plans []setupPlan, ucPlan updateCheckPlan, failures int, stdout, stderr io.Writer) int {
	changes := countSetupState(plans, setupChange)
	settingExists := ucPlan.action == updateCheckRemove
	if changes == 0 && !settingExists {
		_, _ = fmt.Fprintln(stdout, "nothing to change")
		return finishSetup(stdout, plans, true, failures)
	}
	if !opts.Yes {
		tty, err := env.openTerminal()
		if err != nil {
			_, _ = fmt.Fprintf(stdout, "No terminal to answer on, so nothing was changed. %s\n", setupNoTerminalHint(command, true, opts.Harness, opts.Skill, env.goos()))
			return setupExit(failures)
		}
		defer func() { _ = tty.Close() }()
		question := "Remove " + setupServerName + " from these tools?"
		if changes == 0 {
			question = "Remove the " + brand.BinaryName + " update-check setting?"
		}
		if !askSetupReader(stderr, bufio.NewReader(tty), question) {
			_, _ = fmt.Fprintln(stdout, "Nothing was changed.")
			return setupExit(failures)
		}
	}
	failures += applySetupPlans(ctx, plans, true, stdout, stderr)
	if settingExists && removeUpdateCheck(ucPlan.path, stdout) {
		failures++
	}
	return finishSetup(stdout, plans, true, failures)
}

// runInstall confirms and applies the add and update plans. Without --yes it asks once about the MCP server and,
// when --hooks was not given, once about the silent hooks. It then asks about the update check when it is unset.
func runInstall(ctx context.Context, opts Options, run setupRun, tools []setupTool, skippedTools map[string]bool, plans []setupPlan, ucPlan updateCheckPlan, failures int, stdout, stderr io.Writer) int {
	if countSetupState(plans, setupChange) == 0 {
		return runNoChangeInstall(run.env, ucPlan, plans, failures, stdout, stderr)
	}

	var reader *bufio.Reader
	if !opts.Yes {
		tty, err := run.env.openTerminal()
		if err != nil {
			if ucPlan.action == updateCheckAsk {
				_, _ = fmt.Fprintln(stdout, updateCheckNoTerminalLine)
			}
			hint := setupNoTerminalHint(run.command, false, opts.Harness, opts.Skill, run.env.goos())
			if ucPlan.written {
				_, _ = fmt.Fprintf(stdout, "No terminal to answer on, so no tools were changed. %s\n", hint)
			} else {
				_, _ = fmt.Fprintf(stdout, "No terminal to answer on, so nothing was changed. %s\n", hint)
			}
			return setupExit(failures)
		}
		defer func() { _ = tty.Close() }()
		reader = bufio.NewReader(tty)
		if !askSetupReader(stderr, reader, "Add "+setupServerName+" to these tools?") {
			if ucPlan.written {
				_, _ = fmt.Fprintln(stdout, "No tools were changed.")
			} else {
				_, _ = fmt.Fprintln(stdout, "Nothing was changed.")
			}
			return setupExit(failures)
		}
		if opts.Hooks == "" && hooksApplicable(tools) && askSetupReaderDefaultNo(stderr, reader, setupHooksQuestion) {
			hookPlans := run.planHooks(tools, skippedTools, true)
			writePlanLines(stdout, hookPlans)
			plans = append(plans, hookPlans...)
			failures += countSetupState(hookPlans, setupFailed)
		}
	}

	failures += applySetupPlans(ctx, plans, false, stdout, stderr)
	if ucPlan.action == updateCheckAsk && askAndWriteUpdateCheck(ucPlan, reader, stdout, stderr) {
		failures++
	}
	return finishSetup(stdout, plans, false, failures)
}

// runNoChangeInstall handles an install run whose plans all already match: only the update-check question remains.
func runNoChangeInstall(env Env, ucPlan updateCheckPlan, plans []setupPlan, failures int, stdout, stderr io.Writer) int {
	switch {
	case ucPlan.action == updateCheckAsk:
		tty, err := env.openTerminal()
		if err != nil {
			_, _ = fmt.Fprintln(stdout, updateCheckNoTerminalLine)
			_, _ = fmt.Fprintln(stdout, "nothing to change")
			break
		}
		defer func() { _ = tty.Close() }()
		if askAndWriteUpdateCheck(ucPlan, bufio.NewReader(tty), stdout, stderr) {
			failures++
		}
	case !ucPlan.written:
		_, _ = fmt.Fprintln(stdout, "nothing to change")
	}
	return finishSetup(stdout, plans, false, failures)
}

// validateOptions rejects option values that Run cannot act on.
func validateOptions(opts Options) error {
	switch opts.UpdateCheck {
	case "", "on", "off":
	default:
		return fmt.Errorf("--update-check must be on or off, got %q", opts.UpdateCheck)
	}
	if opts.UpdateCheck != "" && opts.Undo {
		return errors.New("--update-check cannot be used with --undo")
	}
	switch opts.Hooks {
	case "", hooksOn, "off":
	default:
		return fmt.Errorf("--hooks must be on or off, got %q", opts.Hooks)
	}
	switch skillScopeOf(opts.Skill) {
	case SkillScopeUser, SkillScopeProject, SkillScopeOff:
	default:
		return fmt.Errorf("--skill must be user, project or off, got %q", opts.Skill)
	}
	switch strings.ToLower(strings.TrimSpace(opts.PiExposure)) {
	case "", "codemode", "deferred", "direct", "hidden":
	default:
		return fmt.Errorf("--pi-exposure must be codemode, deferred, direct, or hidden, got %q", opts.PiExposure)
	}
	return nil
}

// skillScopeOf returns the skill scope, defaulting to SkillScopeUser when empty.
func skillScopeOf(scope string) string {
	if scope == "" {
		return SkillScopeUser
	}
	return scope
}

// setupHooksQuestion is asked on the controlling terminal when --hooks was not given.
const setupHooksQuestion = "Also wire silent hooks for the agents that support them? They add context only when a card matches. Wire them?"

// hooksApplicable reports whether any selected harness can receive silent hooks.
func hooksApplicable(tools []setupTool) bool {
	if harnessSelected(tools, "pi") {
		return true
	}
	for _, h := range jsonHookHarnesses {
		if harnessSelected(tools, h.name) {
			return true
		}
	}
	for _, name := range manualHookHarnesses {
		if harnessSelected(tools, name) {
			return true
		}
	}
	return false
}

// selectSetupTools returns the harnesses named by list in setupTools order. Empty or "all" selects all.
func selectSetupTools(list string) ([]setupTool, error) {
	trimmed := strings.TrimSpace(list)
	if trimmed == "" || strings.EqualFold(trimmed, "all") {
		return setupTools, nil
	}
	wanted := make(map[string]bool)
	for raw := range strings.SplitSeq(list, ",") {
		name := strings.ToLower(strings.TrimSpace(raw))
		if name == "all" {
			return setupTools, nil
		}
		matched := ""
		for _, tool := range setupTools {
			if tool.matches(name) {
				matched = tool.name
				break
			}
		}
		if matched == "" {
			return nil, fmt.Errorf("unknown harness %q (expected %s, or all)", name, strings.Join(ValidHarnesses(), ", "))
		}
		wanted[matched] = true
	}
	var selected []setupTool
	for _, tool := range setupTools {
		if wanted[tool.name] {
			selected = append(selected, tool)
		}
	}
	return selected, nil
}

// setupCommands returns the command registered in agent harnesses and the command named in SKILL.md.
// Off macOS the registered command is the bare name when PATH resolves it to this executable; on
// macOS it is the stable absolute path (preserving symlinks like /opt/homebrew/bin/webtile-track)
// because desktop-launched tools inherit PATH=/usr/bin:/bin and cannot resolve bare names.
func setupCommands(env Env) (registered, skill string, err error) {
	exe, err := env.executable()
	if err != nil {
		return "", "", fmt.Errorf("cannot locate this binary: %w", err)
	}
	bareOnPath := false
	if found, lerr := env.lookPath(setupBareCommand); lerr == nil && sameFile(found, exe) {
		bareOnPath = true
	}
	registered, err = absoluteSetupCommand(env, exe)
	if err != nil {
		return "", "", err
	}
	if bareOnPath {
		skill = setupBareCommand
		if env.goos() != "darwin" {
			registered = setupBareCommand
		}
	} else {
		skill = registered
	}
	return registered, skill, nil
}

// absoluteSetupCommand returns the absolute path to register for exe while keeping symlinks intact.
func absoluteSetupCommand(env Env, exe string) (string, error) {
	started := env.Argv0
	if started != "" && !strings.ContainsAny(started, `/\`) {
		resolved, err := env.lookPath(started)
		if err != nil {
			started = ""
		} else {
			started = resolved
		}
	}
	if started != "" {
		if abs, err := filepath.Abs(started); err == nil && sameFile(abs, exe) {
			return abs, nil
		}
	}
	if env.goos() == "darwin" {
		for _, dir := range darwinToolDirs(env.Home) {
			if link := filepath.Join(dir, setupBareCommand); sameFile(link, exe) {
				return link, nil
			}
		}
	}
	return filepath.Abs(exe)
}

// sameFile reports whether a and b refer to the same file, following symlinks.
func sameFile(a, b string) bool {
	infoA, err := os.Stat(a)
	if err != nil {
		return false
	}
	infoB, err := os.Stat(b)
	if err != nil {
		return false
	}
	return os.SameFile(infoA, infoB)
}

// planTool determines the planned action for one harness using the read-only harness scan.
// Planning runs no subprocesses and writes no files.
func (r setupRun) planTool(tool setupTool) setupPlan {
	h := r.scan.Harness(tool.name)
	if h == nil || !h.Installed {
		if tool.cursorFallback {
			return r.planCursor(tool)
		}
		return setupPlan{label: tool.label, state: setupSkipped, detail: tool.bin + " is not on PATH"}
	}
	bin := toolBinary(h)
	if r.dry {
		return r.planDry(tool, h, bin)
	}

	p := setupPlan{label: tool.label, next: tool.next, notes: planNotes(h)}
	if problem := h.UserFileProblem(); problem != nil {
		return failedPlan(p, fmt.Sprintf("could not read %s's configuration: %s", tool.bin, problem.Message))
	}
	user := h.User()
	note := scopeNote(plannedScopes(h))
	if r.undo {
		if user == nil {
			p.state = setupUnchanged
			p.detail = withNote("not added, nothing to remove", note)
			return p
		}
		if tool.removeArgs == nil {
			p.state = setupManual
			p.detail = tool.manualRemove
			return p
		}
		p.state, p.verb = setupChange, "remove"
		p.detail = note
		p.steps = []setupStep{r.commandStep(tool, bin, "remove", tool.removeArgs)}
		return p
	}
	if user != nil {
		return r.planRegistered(tool, h, bin, user, p, note)
	}

	p.state, p.verb = setupChange, "add"
	p.detail = note
	p.steps = r.addSteps(tool, h, bin)
	if tool.gate != nil {
		p.steps = append([]setupStep{r.gateStep(tool, bin)}, p.steps...)
	}
	return p
}

// setupSkipError is returned by an apply-time gate step when a harness is skipped without failure.
type setupSkipError struct{ reason string }

func (e *setupSkipError) Error() string { return e.reason }

// gateStep checks version prerequisites right before applying an add (never during planning).
func (r setupRun) gateStep(tool setupTool, bin string) setupStep {
	return setupStep{
		show: quoteCommand([]string{tool.bin, "--version"}) + " (checked before the add)",
		run: func(ctx context.Context) error {
			dir, err := r.isolated.path()
			if err != nil {
				return err
			}
			reason, err := tool.gate(ctx, r.env, dir, bin)
			if err != nil {
				return fmt.Errorf("could not check the version: %w", err)
			}
			if reason != "" {
				return &setupSkipError{reason: reason + ", or add it by hand with: " + quoteCommand(append([]string{tool.bin}, r.toolAddArgs(tool)...))}
			}
			return nil
		},
	}
}

// planRegistered plans a harness that already has a user-scope entry. Broken entries are replaced,
// explicit Pi exposure changes update the entry, and Codex entries missing env_vars are updated;
// switched-off entries are never re-enabled.
func (r setupRun) planRegistered(tool setupTool, h *harnesscan.Harness, bin string, user *harnesscan.Server, p setupPlan, note string) setupPlan {
	if reason := brokenEntryReason(user, r.env.goos()); reason != "" && tool.repair {
		p.state, p.verb = setupChange, "update"
		p.detail = withNote("the registered entry is replaced: "+reason, note)
		p.steps = r.repairSteps(tool, h, bin)
		return p
	}
	if tool.name == "pi" && !user.Disabled {
		targetExposure := r.piExposure
		if targetExposure == "" && h.PiMCPAdapterInstalled && user.Exposure == "" {
			targetExposure = piAdapterDefaultExposure
		}
		if targetExposure != "" && !strings.EqualFold(user.Exposure, targetExposure) {
			p.state, p.verb = setupChange, "update"
			detail := "setting Pi exposure to " + targetExposure
			if user.Exposure != "" {
				detail = fmt.Sprintf("changing Pi exposure from %s to %s", user.Exposure, targetExposure)
			} else if r.piExposure == "" && h.PiMCPAdapterInstalled {
				detail = "setting Pi exposure to " + targetExposure + " for pi-mcp-adapter"
			}
			p.detail = withNote(detail, note)
			p.steps = r.repairSteps(tool, h, bin)
			return p
		}
	}
	if missing := missingForwardedEnv(user); tool.forwardEnv && len(missing) > 0 && !user.Disabled {
		p.state, p.verb = setupChange, "update"
		p.detail = withNote("the entry does not pass "+strings.Join(missing, ", ")+" to the server, so the server and the command line can use different runtime and data folders", note)
		p.steps = []setupStep{r.forwardEnvStep(h)}
		return p
	}
	p.state = setupUnchanged
	p.detail = withNote("already added, not touched", note)
	return p
}

func (r setupRun) addSteps(tool setupTool, h *harnesscan.Harness, bin string) []setupStep {
	steps := []setupStep{r.commandStep(tool, bin, "add", r.toolAddArgs(tool))}
	if tool.forwardEnv {
		steps = append(steps, r.forwardEnvStep(h))
	}
	return steps
}

func (r setupRun) repairSteps(tool setupTool, h *harnesscan.Harness, bin string) []setupStep {
	steps := r.addSteps(tool, h, bin)
	if !tool.removeFirst || tool.removeArgs == nil {
		return steps
	}
	remove := r.commandStep(tool, bin, "remove", tool.removeArgs)
	return append([]setupStep{{
		show: remove.show,
		run: func(ctx context.Context) error {
			if err := remove.run(ctx); err != nil && !errors.Is(err, errNotAdded) {
				return err
			}
			return nil
		},
	}}, steps...)
}

func (r setupRun) forwardEnvStep(h *harnesscan.Harness) setupStep {
	path := ""
	if len(h.UserFiles) > 0 {
		path = h.UserFiles[0]
	}
	return setupStep{
		show: fmt.Sprintf("set env_vars = [%s] on [mcp_servers.%s] in %s", strings.Join(codexForwardedEnv, ", "), setupServerName, path),
		run: func(context.Context) error {
			if path == "" {
				return errors.New("the Codex configuration file is unknown")
			}
			return editCodexEnvVars(path, codexForwardedEnv, r.env.scanEnv())
		},
	}
}

// withNote appends note to detail separated by "; ", or returns detail unchanged when note is "".
func withNote(detail, note string) string {
	if note == "" {
		return detail
	}
	return detail + "; " + note
}

// planDry returns the dry-run plan for an installed CLI harness without running any harness command.
func (r setupRun) planDry(tool setupTool, h *harnesscan.Harness, bin string) setupPlan {
	p := setupPlan{label: tool.label, state: setupChange, next: tool.next, verb: "add", notes: planNotes(h)}
	args := r.toolAddArgs(tool)
	if r.undo {
		if tool.removeArgs == nil {
			p.state = setupManual
			p.detail = tool.manualRemove
			return p
		}
		args = tool.removeArgs
		p.verb = "remove"
	}
	p.detail = "whether " + setupServerName + " is already registered is checked on a real run"
	p.steps = []setupStep{r.commandStep(tool, bin, p.verb, args)}
	if tool.forwardEnv && !r.undo {
		p.steps = append(p.steps, r.forwardEnvStep(h))
	}
	return p
}

// commandStep returns the setupStep that runs args with bin in the lazily created isolated directory. Output
// matching the harness's already-added or not-added text counts as an idempotent outcome rather than a failure.
func (r setupRun) commandStep(tool setupTool, bin, verb string, args []string) setupStep {
	if verb == "add" && tool.verifiedAdd {
		return r.verifiedAddStep(tool, bin, args)
	}
	return setupStep{
		show: quoteCommand(append([]string{tool.bin}, args...)),
		run: func(ctx context.Context) error {
			dir, err := r.isolated.path()
			if err != nil {
				return err
			}
			res, err := r.env.runCommand(ctx, dir, bin, args)
			if err != nil {
				return err
			}
			output := stripANSI(res.Stdout + res.Stderr)
			if verb == "add" && tool.addedText != "" && strings.Contains(output, tool.addedText) {
				return errAlreadyAdded
			}
			if verb == "remove" && tool.missingText != "" && strings.Contains(output, tool.missingText) {
				return errNotAdded
			}
			if res.ExitCode != 0 {
				return res.describe(fmt.Sprintf("%s exited with status %d", tool.bin, res.ExitCode))
			}
			return nil
		},
	}
}

// verifiedAddStep snapshots opencode global configs before add, verifies the active binary can read
// the updated config (restoring the previous files on error), and surfaces secondary-install issues
// as non-fatal notes.
func (r setupRun) verifiedAddStep(tool setupTool, bin string, args []string) setupStep {
	var notes []string
	return setupStep{
		show:  quoteCommand(append([]string{tool.bin}, args...)),
		notes: &notes,
		run: func(ctx context.Context) error {
			dir, err := r.isolated.path()
			if err != nil {
				return err
			}
			files := opencodeConfigFiles(r.env)
			snaps, err := snapshotFiles(files)
			if err != nil {
				return fmt.Errorf("back up the %s config before adding: %w", tool.bin, err)
			}
			res, err := r.env.runCommand(ctx, dir, bin, args)
			if err == nil && res.ExitCode != 0 {
				err = res.describe(fmt.Sprintf("%s exited with status %d", tool.bin, res.ExitCode))
			}
			var warnings []string
			if err == nil {
				var scanned []harnesscan.Binary
				if h := r.scan.Harness(tool.name); h != nil {
					scanned = h.Binaries
				}
				warnings, err = verifyOpencodeReaders(ctx, r.env, dir, opencodeBinaries(r.env, bin, scanned))
			}
			if err == nil {
				notes = append(notes[:0], warnings...)
				return nil
			}
			if rerr := restoreFiles(snaps); rerr != nil {
				return errors.Join(err, fmt.Errorf("restoring the %s config also failed: %w", tool.bin, rerr))
			}
			return fmt.Errorf("%w (setup restored the previous %s config)", err, tool.bin)
		},
	}
}

// failedPlan marks p as setupFailed with reason.
func failedPlan(p setupPlan, reason string) setupPlan {
	p.state = setupFailed
	p.detail = reason
	return p
}

// createSetupFolder creates an empty temporary directory under <userCacheDir>/webtile/track so harness commands
// run outside any project tree.
func createSetupFolder(env Env) (string, error) {
	cacheDir, err := env.userCacheDir()
	if err != nil {
		return "", err
	}
	if cacheDir == "" {
		return "", errors.New("user cache directory is empty")
	}
	parent := brand.DirPath(cacheDir)
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return "", err
	}
	return os.MkdirTemp(parent, "setup-")
}

// removeSetupFolder deletes the empty isolated folder created by createSetupFolder.
func removeSetupFolder(stderr io.Writer, dir string) {
	if err := os.Remove(dir); err != nil {
		_, _ = fmt.Fprintf(stderr, "%s: setup: could not remove the folder %s: %v\n", brand.BinaryName, dir, err)
	}
}

// applySetupPlans runs the planned steps of each plan in setupChange state and returns how many failed.
func applySetupPlans(ctx context.Context, plans []setupPlan, undo bool, stdout, stderr io.Writer) int {
	failures := 0
	for i := range plans {
		p := plans[i]
		if p.state != setupChange {
			continue
		}
		err := runSetupSteps(ctx, p.steps)
		skip, skipped := errors.AsType[*setupSkipError](err)
		switch {
		case skipped:
			plans[i].state, plans[i].detail = setupSkipped, skip.reason
			_, _ = fmt.Fprintf(stdout, "%s: skipped, %s\n", p.label, skip.reason)
		case errors.Is(err, errAlreadyAdded):
			_, _ = fmt.Fprintf(stdout, "%s: already added, not touched\n", p.label)
		case errors.Is(err, errNotAdded):
			_, _ = fmt.Fprintf(stdout, "%s: not added, nothing to remove\n", p.label)
		case err != nil:
			failures++
			_, _ = fmt.Fprintf(stdout, "%s: failed\n", p.label)
			_, _ = fmt.Fprintf(stderr, "%s: setup: %s: %v\n", brand.BinaryName, p.label, err)
		case undo || p.verb == "remove":
			_, _ = fmt.Fprintf(stdout, "%s: removed\n", p.label)
			writeApplyNotes(stdout, p.steps)
		case p.verb == "update":
			_, _ = fmt.Fprintf(stdout, "%s: updated\n", p.label)
			writeApplyNotes(stdout, p.steps)
		default:
			_, _ = fmt.Fprintf(stdout, "%s: added\n", p.label)
			writeApplyNotes(stdout, p.steps)
		}
	}
	return failures
}

// writeApplyNotes prints non-fatal post-apply notes indented with four spaces so summary parsers
// treat them as advisory details attached to the preceding status line.
func writeApplyNotes(w io.Writer, steps []setupStep) {
	for _, step := range steps {
		if step.notes == nil {
			continue
		}
		for _, note := range *step.notes {
			_, _ = fmt.Fprintf(w, "    note: %s\n", stripANSI(note))
		}
	}
}

// runSetupSteps executes steps sequentially and stops at the first error.
func runSetupSteps(ctx context.Context, steps []setupStep) error {
	for _, step := range steps {
		if err := step.run(ctx); err != nil {
			return err
		}
	}
	return nil
}

// finishSetup prints next-step hints for connected harnesses and returns the final exit code.
func finishSetup(stdout io.Writer, plans []setupPlan, undo bool, failures int) int {
	if undo {
		return setupExit(failures)
	}
	for _, p := range plans {
		connected := p.state == setupUnchanged || (p.state == setupChange && (p.verb == "add" || p.verb == "update"))
		if connected && p.next != "" {
			_, _ = fmt.Fprintf(stdout, "Next: %s, then ask it to check the webtile-track MCP tools.\n", p.next)
		}
	}
	return setupExit(failures)
}

// setupExit returns ExitFailure when any failure occurred and ExitOK otherwise.
func setupExit(failures int) int {
	if failures > 0 {
		return ExitFailure
	}
	return ExitOK
}

// countSetupState counts plans currently in state.
func countSetupState(plans []setupPlan, state setupState) int {
	n := 0
	for _, p := range plans {
		if p.state == state {
			n++
		}
	}
	return n
}

// writeSetupPlan writes the registered command and the planned actions to w.
func writeSetupPlan(w io.Writer, command, goos string, plans []setupPlan) {
	_, _ = fmt.Fprintf(w, "command: %s\n", describeSetupCommand(command, goos))
	writePlanLines(w, plans)
}

// writePlanLines writes one line per plan (and its steps and notes) to w.
func writePlanLines(w io.Writer, plans []setupPlan) {
	for _, p := range plans {
		switch p.state {
		case setupChange:
			header := fmt.Sprintf("%s: %s", p.label, p.verb)
			if p.detail != "" {
				header += " (" + p.detail + ")"
			}
			_, _ = fmt.Fprintln(w, header)
			for _, step := range p.steps {
				_, _ = fmt.Fprintf(w, "    %s\n", step.show)
			}
		case setupUnchanged:
			_, _ = fmt.Fprintf(w, "%s: %s\n", p.label, p.detail)
		case setupSkipped:
			_, _ = fmt.Fprintf(w, "%s: skipped, %s\n", p.label, p.detail)
		case setupManual:
			_, _ = fmt.Fprintf(w, "%s: by hand, %s\n", p.label, p.detail)
		case setupFailed:
			_, _ = fmt.Fprintf(w, "%s: failed, %s\n", p.label, p.detail)
		case setupStateUnknown:
			_, _ = fmt.Fprintf(w, "%s: unknown state\n", p.label)
		default:
			_, _ = fmt.Fprintf(w, "%s: unexpected state %d\n", p.label, p.state)
		}
		for _, note := range p.notes {
			_, _ = fmt.Fprintf(w, "    note: %s\n", note)
		}
	}
}

// describeSetupCommand explains why setup registers command.
func describeSetupCommand(command, goos string) string {
	switch {
	case command == setupBareCommand:
		return brand.BinaryName + " (PATH resolves it to this binary, so the name survives updates)"
	case goos == "darwin":
		return command + " (absolute path: a tool started from the macOS desktop has no shell PATH, so a bare name would fail)"
	default:
		return command + " (this binary; " + brand.BinaryName + " is not on PATH as this binary)"
	}
}

// quoteCommand formats argv for display, quoting arguments that contain spaces or tabs.
func quoteCommand(argv []string) string {
	parts := make([]string, len(argv))
	for i, arg := range argv {
		if strings.ContainsAny(arg, " \t") {
			parts[i] = `"` + arg + `"`
		} else {
			parts[i] = arg
		}
	}
	return strings.Join(parts, " ")
}

// setupQuoteShellArg quotes value as one argument for the shell on goos. It reports false when the value cannot
// be quoted safely on that system.
func setupQuoteShellArg(value, goos string) (string, bool) {
	if goos == "windows" {
		if strings.Contains(value, `"`) {
			return "", false
		}
		return `"` + value + `"`, true
	}
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'", true
}

// setupNoTerminalHint returns the instruction shown when setup cannot open a controlling terminal.
func setupNoTerminalHint(command string, undo bool, harness, skill, goos string) string {
	args := []string{"setup"}
	if undo {
		args = append(args, "--undo")
	}
	if harness != "" {
		args = append(args, "--harness", harness)
	}
	if skill != "" && skill != SkillScopeUser {
		args = append(args, "--skill", skill)
	}
	args = append(args, "--yes")

	program := setupBareCommand
	if command != setupBareCommand {
		quoted, ok := setupQuoteShellArg(command, goos)
		if !ok {
			return "This binary's path has a double quote, which the hint cannot quote. Run setup again with --yes."
		}
		program = quoted
		if goos == "windows" {
			program = "& " + quoted
		}
	}
	return "Run: " + program + " " + strings.Join(args, " ")
}

// askSetupReader writes question on stderr and reads one answer line from r. An empty answer, "y", or "yes" is
// true; any other answer or EOF is false.
func askSetupReader(stderr io.Writer, r *bufio.Reader, question string) bool {
	return askSetupReaderDefault(stderr, r, question, true)
}

// askSetupReaderDefaultNo is askSetupReader with a default of no, for questions that opt into a change.
func askSetupReaderDefaultNo(stderr io.Writer, r *bufio.Reader, question string) bool {
	return askSetupReaderDefault(stderr, r, question, false)
}

// askSetupReaderDefault asks question and reads one answer line. An empty answer returns defaultYes.
func askSetupReaderDefault(stderr io.Writer, r *bufio.Reader, question string, defaultYes bool) bool {
	hint := "[y/N]"
	if defaultYes {
		hint = "[Y/n]"
	}
	_, _ = fmt.Fprintf(stderr, "%s %s ", question, hint)
	line, err := r.ReadString('\n')
	if err != nil && line == "" {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "":
		return defaultYes
	case "y", "yes":
		return true
	default:
		return false
	}
}
