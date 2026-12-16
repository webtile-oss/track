package cli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/webtile-oss/track/internal/brand"
	"github.com/webtile-oss/track/internal/config"
	"github.com/webtile-oss/track/internal/daemon"
	"github.com/webtile-oss/track/internal/model"
	"github.com/webtile-oss/track/internal/safety"
)

// Hook limits: the stdin read cap, the additionalContext line cap, and the file cap per event.
const (
	hookMaxStdinBytes      = 1 << 20
	hookMaxLines           = 20
	hookMaxFiles           = 32
	agyPendingTTL          = 5 * time.Minute
	agyTranscriptTailBytes = 128 << 10
	// agyFullTranscriptTailBytes bounds how much of the end of transcript_full.jsonl is searched for a step. A step that
	// printed more than this is read from its output file instead.
	agyFullTranscriptTailBytes = 8 << 20
	// agyStepOutputBytes bounds one steps/<N>/output.txt read.
	agyStepOutputBytes     = 1 << 20
	agyTranscriptOutputCap = 256 << 10
)

// agyFlushRetries and agyFlushWait bound the wait for Antigravity to flush the transcript record of the step that
// just finished. The hook runs before the record is always written, and a record that is not there yet must not be
// replaced by an older one.
var (
	agyFlushRetries = 3
	agyFlushWait    = 50 * time.Millisecond
)

// agyCommandTools are the Antigravity tools that run a shell command.
var agyCommandTools = []string{"run_command", "shell_exec"}

// hookHarnesses lists the --harness values hook accepts.
var hookHarnesses = []string{"claude", "agy", "codex", "pi", "opencode", "generic"}

// hookPathKeys are the input fields that name a file a tool reads or edits.
var hookPathKeys = []string{"file_path", "filePath", "FilePath", "path", "Path", "file", "notebook_path", "target_file", "targetFile", "TargetFile", "AbsolutePath", "filename"}

// hookPatchHeaders are the apply_patch lines that name the files a patch touches.
var hookPatchHeaders = []string{"*** Add File: ", "*** Update File: ", "*** Delete File: ", "*** Move to: "}

// hookExitKeys are the fields that carry a tool's exit status.
var hookExitKeys = []string{"exit_code", "exitCode", "exit_status", "exitStatus", "exit"}

// hookCommandKeys are the fields that carry a shell command or apply_patch text.
var hookCommandKeys = []string{"command", "Command", "CommandLine", "commandLine", "cmd", "input"}

// agyPreToolOutput matches Antigravity PreToolUse hook stdout. Decision is always "allow" so
// advisory memory hooks never block a tool call.
type agyPreToolOutput struct {
	Decision string `json:"decision"`
	Reason   string `json:"reason,omitempty"`
}

// agyPreInvocationEnvelope matches Antigravity PreInvocation hook stdout.
type agyPreInvocationEnvelope struct {
	InjectSteps []agyInjectStep `json:"injectSteps"`
}

type agyInjectStep struct {
	SystemMessage agySystemMessage `json:"systemMessage"`
}

type agySystemMessage struct {
	SystemMessage string `json:"systemMessage"`
}

// hookOutputEnvelope matches the Claude Code and Codex hook output that carries additionalContext. It never sets a
// decision field, so the hook cannot block a tool call.
type hookOutputEnvelope struct {
	HookSpecificOutput hookSpecificOutput `json:"hookSpecificOutput"`
}

// hookSpecificOutput is the body of hookOutputEnvelope.
type hookSpecificOutput struct {
	HookEventName     string `json:"hookEventName"`
	AdditionalContext string `json:"additionalContext"`
}

// additionalContextEnvelope is the top-level additionalContext document used by Pi and opencode hooks.
type additionalContextEnvelope struct {
	AdditionalContext string `json:"additionalContext"`
}

// hookPayload is the normalized form of one harness hook event. The extractor accepts the field names of Claude
// Code, Codex, Pi, and opencode, so one parser serves every --harness value.
type hookPayload struct {
	phase string
	// event is the canonical hook event the payload names: PreToolUse, PostToolUse, or PostToolUseFailure. It is
	// empty when the payload names none or names another event.
	event          string
	sessionID      string
	workspace      string
	toolName       string
	command        string
	exitCode       int
	hasExit        bool
	output         string
	files          []string
	transcriptPath string
	stepIdx        int
	// toolUseID names the tool call, which Codex uses to find the call in its rollout.
	toolUseID string
	// lookupOnly marks a command result whose exit status is unknown and cannot be recovered.
	lookupOnly bool
}

// runHook implements "webtile-track hook". It reads one harness hook event from stdin, asks the backend, and writes
// additionalContext only when the backend has something to say. A hook never blocks a tool call: every failure exits 0,
// and only additionalContext reaches stdout.
func runHook(ctx context.Context, args []string, e runEnv) int {
	fs := newFlagSet("hook", "hook [flags]", e.stderr)
	harness := fs.String("harness", "claude", "output format: claude, agy, codex, pi, opencode, or generic")
	phase := fs.String("phase", "", "pre, post, or pre-invoke; empty reads the phase from the payload and defaults to post")
	workspace := fs.String("workspace", "", "repository directory (overrides the payload's cwd)")
	cf := bindConnectFlags(fs, true)
	if code, done := parseFlags(fs, args); done {
		// A non-zero exit from a PreToolUse hook blocks the tool call, so a malformed hook command exits 0.
		if code == exitUsage {
			return exitOK
		}
		return code
	}

	harnessName := strings.ToLower(strings.TrimSpace(*harness))
	if !slices.Contains(hookHarnesses, harnessName) {
		return hookDiagnostic(e.stderr, fmt.Errorf("--harness must be claude, agy, codex, pi, opencode, or generic, got %q", *harness))
	}
	phaseName := normalizeHookPhase(*phase)
	if strings.TrimSpace(*phase) != "" && phaseName == "" {
		return hookDiagnostic(e.stderr, fmt.Errorf("--phase must be pre, post, or pre-invoke, got %q", *phase))
	}

	raw, err := readHookInput(e.stdin)
	if err != nil {
		if harnessName == "agy" {
			writeAgyEmptyFallback(e.stdout, phaseName)
		}
		return exitOK
	}
	payload, decoded, ok := decodeHookPayload(raw, harnessName)
	effectivePhase := phaseName
	if effectivePhase == "" {
		effectivePhase = payload.phase
	}
	if effectivePhase == "" {
		effectivePhase = "post"
	}

	// Fast-path Antigravity PreInvocation: drain staged pattern cards without touching SQLite or the daemon.
	if effectivePhase == "pre-invoke" {
		if harnessName == "agy" {
			if msg := drainAgyPending(e.getenv, payload.sessionID); msg != "" {
				_ = writeCompactJSON(e.stdout, agyPreInvocationEnvelope{
					InjectSteps: []agyInjectStep{{
						SystemMessage: agySystemMessage{SystemMessage: msg},
					}},
				})
				return exitOK
			}
			_, _ = fmt.Fprintln(e.stdout, "{}")
		}
		return exitOK
	}

	if !decoded || !ok {
		if harnessName == "agy" {
			writeAgyEmptyFallback(e.stdout, effectivePhase)
		}
		return exitOK
	}
	payload.phase = effectivePhase

	// On Antigravity PostToolUse, a shell command reports its exit code and output in the result string or, when the
	// result is absent, in the transcript. Only shell commands take part: an edit or a read has no exit code of its own
	// and must stay an edit, whatever an earlier command in the transcript did.
	if harnessName == "agy" && payload.phase == "post" && isAgyCommandTool(payload.toolName) {
		payload.enrichAgyCommand()
	}

	// A Codex Bash result is a plain string with no exit status. Only Bash is read this way.
	if harnessName == "codex" && payload.phase == "post" && isCodexShellTool(payload.toolName) && !payload.hasExit {
		payload.enrichCodexCommand()
	}

	ws := strings.TrimSpace(*workspace)
	if ws == "" {
		ws = payload.workspace
	}
	ws, err = resolveWorkspace(ws)
	if err != nil {
		if harnessName == "agy" {
			writeAgyEmptyFallback(e.stdout, payload.phase)
		}
		return hookDiagnostic(e.stderr, err)
	}

	cfg, err := config.FromEnv(e.getenv)
	if err != nil {
		if harnessName == "agy" {
			writeAgyEmptyFallback(e.stdout, payload.phase)
		}
		return hookDiagnostic(e.stderr, err)
	}
	cfg.LogLevel = "error"

	hookCtx, cancel := context.WithTimeout(ctx, cfg.HookTimeout)
	defer cancel()
	settings := cf.resolve(fs, e.getenv)
	req := payload.request(ws)
	resp, err := sendHookEvent(hookCtx, settings, cfg, e, req)
	if err != nil {
		if harnessName == "agy" {
			writeAgyEmptyFallback(e.stdout, payload.phase)
		}
		return exitOK
	}
	_ = writeHookResponse(e.stdout, e.getenv, harnessName, payload.phase, payload.event, payload.sessionID, resp)
	return exitOK
}

// sendHookEvent dispatches req to the backend. When a Unix daemon socket already exists on disk, it skips the
// preflight /healthz dial and posts directly to save a round trip, falling back to EnsureRunning if the socket is
// stale or unreachable.
func sendHookEvent(ctx context.Context, s connectSettings, cfg config.Config, e runEnv, req model.HookEventRequest) (*model.HookEventResponse, error) {
	if !s.standalone && s.socket != "" {
		if info, err := os.Stat(s.socket); err == nil && info.Mode()&os.ModeSocket != 0 {
			if c, err := daemon.NewClient(daemon.ClientOptions{SocketPath: s.socket, AuthToken: s.authToken}); err == nil {
				resp, callErr := c.HandleHookEvent(ctx, req)
				_ = c.Close()
				if callErr == nil || !errors.Is(callErr, daemon.ErrDaemonUnreachable) {
					return resp, callErr
				}
			}
		}
	}
	b, done, err := connectBackend(ctx, s, cfg, e)
	if err != nil {
		return nil, err
	}
	defer func() { _ = done() }()
	return b.HandleHookEvent(ctx, req)
}

// hookDiagnostic reports a hook-level problem on stderr and returns exitOK, because a hook never exits non-zero.
func hookDiagnostic(stderr io.Writer, err error) int {
	_, _ = fmt.Fprintf(stderr, "%s: hook: %v\n", brand.BinaryName, err)
	return exitOK
}

// readHookInput reads at most hookMaxStdinBytes from r. A nil reader or a terminal yields no input, so the hook never
// waits for a person.
func readHookInput(r io.Reader) ([]byte, error) {
	if r == nil {
		return nil, nil
	}
	if f, ok := r.(*os.File); ok {
		if info, err := f.Stat(); err == nil && info.Mode()&os.ModeCharDevice != 0 {
			return nil, nil
		}
	}
	return io.ReadAll(io.LimitReader(r, hookMaxStdinBytes))
}

// decodeHookPayload decodes raw as one JSON object, distinguishing a valid JSON object (decoded=true) from
// whether it has tool/file signal (hasSignal=true). PreInvocation payloads are valid objects without tool signal.
func decodeHookPayload(raw []byte, harness string) (hookPayload, bool, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return hookPayload{}, false, false
	}
	root, ok := decodeObjectBytes(trimmed)
	if !ok {
		return hookPayload{}, false, false
	}
	p := extractHookPayload(root, harness)
	return p, true, p.hasSignal()
}

// hasSignal reports whether the payload carries anything worth sending to the backend.
func (p hookPayload) hasSignal() bool {
	return p.toolName != "" || p.command != "" || p.output != "" || p.hasExit || len(p.files) > 0
}

// request converts p into the backend hook event for workspace.
func (p hookPayload) request(workspace string) model.HookEventRequest {
	return model.HookEventRequest{
		Workspace: workspace,
		SessionID: p.sessionID,
		Phase:     p.phase,
		ToolName:  p.toolName,
		Command:   p.command,
		ExitCode:  p.exitCode,
		HasExit:   p.hasExit,
		Output:    p.output,
		Files:     p.files,
		// LookupOnly is set for a Codex result whose exit status could not be recovered.
		LookupOnly: p.lookupOnly,
	}
}

// extractHookPayload maps one harness hook object onto hookPayload. An explicit exit status in the tool response wins
// over one at the top level. A Pi tool result that reports isError with no status is recorded as exit 1. For Claude
// Code, whose Bash results carry no exit status, a PostToolUseFailure event is a failing command and an
// uninterrupted PostToolUse Bash result is a passing one.
func extractHookPayload(root map[string]any, harness string) hookPayload {
	inputs := inputObjects(root, "tool_input", "toolInput", "input", "args", "arguments")
	toolName := firstString(root, "tool_name", "toolName", "tool")
	if tc, ok := root["toolCall"].(map[string]any); ok {
		if toolName == "" {
			toolName = firstString(tc, "name", "toolName")
		}
		inputs = append(inputs, inputObjects(tc, "args", "arguments", "input")...)
	}
	response := firstValue(root, "tool_response", "toolResponse", "tool_output", "toolOutput", "output", "result", "response", "content")
	workspace := firstString(root, "cwd", "workspace", "working_directory", "workingDirectory", "directory", "project_dir", "projectDir")
	if workspace == "" {
		if wsPaths, ok := root["workspacePaths"].([]any); ok {
			for _, item := range wsPaths {
				if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
					workspace = strings.TrimSpace(s)
					break
				}
			}
		}
	}
	p := hookPayload{
		phase:          hookPhaseOf(root),
		event:          hookEventOf(root),
		sessionID:      firstString(root, "session_id", "sessionId", "sessionID", "conversationId", "conversation_id"),
		workspace:      workspace,
		toolName:       toolName,
		command:        commandOf(root, inputs),
		output:         outputText(response),
		transcriptPath: firstString(root, "transcriptPath", "transcript_path"),
		toolUseID:      firstString(root, "tool_use_id", "toolUseId", "tool_call_id", "toolCallId"),
	}
	if out := structuredOutput(root); out != "" {
		p.output = out
	}
	if idx, ok := intValue(firstValue(root, "stepIdx", "step_index", "stepIndex")); ok && idx > 0 {
		p.stepIdx = idx
	}
	p.applyExit(root, response, harness)
	p.files = filesOf(root, inputs, p.command)
	return p
}

// applyExit sets the exit status of the payload from the tool response, the top level, or the error text, in that
// order, and for Claude Code from the event that fired.
func (p *hookPayload) applyExit(root map[string]any, response any, harness string) {
	switch {
	case harness == "claude" && p.event == hookEventPostToolUseFailure:
		p.applyClaudeToolFailure(root)
	case harness == "claude" && p.event == hookEventPostToolUse && strings.EqualFold(p.toolName, "Bash") && claudeBashPassed(root, response):
		p.exitCode, p.hasExit = 0, true
	default:
		if code, ok := exitCodeOf(response); ok {
			p.exitCode, p.hasExit = code, true
		} else if code, ok := exitCodeOf(root); ok {
			p.exitCode, p.hasExit = code, true
		} else if errMsg := firstString(root, "error"); errMsg != "" {
			p.exitCode, p.hasExit = parseExitStatusString(errMsg), true
			if p.output == "" {
				p.output = errMsg
			}
		} else if toolFailed(root) || toolFailed(response) {
			p.exitCode, p.hasExit = 1, true
		}
	}
}

// Hook event names that webtile-track tells apart.
const (
	hookEventPreToolUse         = "PreToolUse"
	hookEventPostToolUse        = "PostToolUse"
	hookEventPostToolUseFailure = "PostToolUseFailure"
)

// hookEventOf returns the canonical event name that the payload names, or "" when it names none of the tool events.
func hookEventOf(root map[string]any) string {
	for _, key := range []string{"hook_event_name", "hookEventName"} {
		s, ok := root[key].(string)
		if !ok {
			continue
		}
		switch strings.ToLower(strings.TrimSpace(s)) {
		case "pretooluse", "pre_tool_use":
			return hookEventPreToolUse
		case "posttooluse", "post_tool_use":
			return hookEventPostToolUse
		case "posttoolusefailure", "post_tool_use_failure":
			return hookEventPostToolUseFailure
		}
	}
	return ""
}

// claudeExitCodePattern matches the "Exit code N" first line that Claude Code puts at the start of a failed Bash
// call's error text.
var claudeExitCodePattern = regexp.MustCompile(`^\s*Exit code (-?\d+)\s*(?:\n|$)`)

// applyClaudeToolFailure reads a PostToolUseFailure payload. Only a failed Bash call is a command failure: its error
// text starts with "Exit code N", and the rest is the command output. A user interrupt is not a failure of the
// command, and a failed tool other than Bash says nothing about a command, so both leave the payload without an exit
// status.
func (p *hookPayload) applyClaudeToolFailure(root map[string]any) {
	p.output = ""
	if !strings.EqualFold(p.toolName, "Bash") || root["is_interrupt"] == true {
		return
	}
	text := strings.TrimSpace(firstString(root, "error"))
	code := 1
	if m := claudeExitCodePattern.FindStringSubmatch(text); m != nil {
		if n, err := strconv.Atoi(m[1]); err == nil && n != 0 {
			code = n
		}
		text = strings.TrimSpace(text[len(m[0]):])
	}
	p.exitCode, p.hasExit, p.output = code, true, text
}

// claudeBashPassed reports whether a Claude Code PostToolUse Bash result is a command that ran to the end and
// succeeded. Claude fires PostToolUse only for a tool call that did not fail, and the result carries no exit status,
// so a result object that was not interrupted and holds no error and no exit status of its own is a pass. A result
// that is not an object (a plain string or an absent one) says too little to call a pass.
func claudeBashPassed(root map[string]any, response any) bool {
	obj, ok := response.(map[string]any)
	if !ok {
		return false
	}
	if _, explicit := exitCodeOf(obj); explicit {
		return false
	}
	return obj["interrupted"] != true && !toolFailed(obj) && !toolFailed(root) && firstString(root, "error") == ""
}

var exitStatusPattern = regexp.MustCompile(`(?i)exit (?:status|code) (\d+)`)

func parseExitStatusString(errMsg string) int {
	if m := exitStatusPattern.FindStringSubmatch(errMsg); m != nil {
		if n, err := strconv.Atoi(m[1]); err == nil && n != 0 {
			return n
		}
	}
	return 1
}

// hookPhaseOf returns the normalized pre or post phase named by the payload, or "" when none is named.
func hookPhaseOf(root map[string]any) string {
	for _, key := range []string{"hook_event_name", "hookEventName", "event", "phase"} {
		if s, ok := root[key].(string); ok {
			if phase := normalizeHookPhase(s); phase != "" {
				return phase
			}
		}
	}
	return ""
}

// normalizeHookPhase maps harness event names onto "pre", "post", "pre-invoke", or "" when the name is unknown.
func normalizeHookPhase(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "pre", "pretooluse", "pre_tool_use", "before", "tool.execute.before", "tool_call":
		return "pre"
	case "post", "posttooluse", "post_tool_use", "posttoolusefailure", "post_tool_use_failure", "after", "tool.execute.after", "tool_result":
		return "post"
	case "pre-invoke", "preinvoke", "preinvocation", "pre_invocation":
		return "pre-invoke"
	default:
		return ""
	}
}

// firstString returns the first non-blank string value found under keys, trimmed.
func firstString(m map[string]any, keys ...string) string {
	for _, key := range keys {
		if s, ok := m[key].(string); ok {
			if t := strings.TrimSpace(s); t != "" {
				return t
			}
		}
	}
	return ""
}

// firstValue returns the first non-nil value found under keys.
func firstValue(m map[string]any, keys ...string) any {
	for _, key := range keys {
		if v, ok := m[key]; ok && v != nil {
			return v
		}
	}
	return nil
}

// inputObjects returns every object found under keys. A string value is decoded when it holds a JSON object.
func inputObjects(m map[string]any, keys ...string) []map[string]any {
	var out []map[string]any
	for _, key := range keys {
		switch t := m[key].(type) {
		case map[string]any:
			out = append(out, t)
		case string:
			if obj, ok := decodeObject(t); ok {
				out = append(out, obj)
			}
		}
	}
	return out
}

// decodeObject decodes s as one JSON object.
func decodeObject(s string) (map[string]any, bool) {
	return decodeObjectBytes([]byte(s))
}

// decodeObjectBytes decodes data as one JSON object, keeping numbers as json.Number so exit codes stay exact.
func decodeObjectBytes(data []byte) (map[string]any, bool) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil || m == nil {
		return nil, false
	}
	return m, true
}

// commandOf returns the shell command or apply_patch text of the event, preferring the tool input over the top level.
func commandOf(root map[string]any, inputs []map[string]any) string {
	for _, m := range inputs {
		if c := commandText(m, hookCommandKeys...); c != "" {
			return c
		}
	}
	return commandText(root, hookCommandKeys...)
}

// commandText returns the first string value under keys, or the space-joined strings of an array value.
func commandText(m map[string]any, keys ...string) string {
	for _, key := range keys {
		switch t := m[key].(type) {
		case string:
			if s := strings.TrimSpace(t); s != "" {
				return s
			}
		case []any:
			var parts []string
			for _, item := range t {
				if s, ok := item.(string); ok {
					parts = append(parts, s)
				}
			}
			if joined := strings.TrimSpace(strings.Join(parts, " ")); joined != "" {
				return joined
			}
		}
	}
	return ""
}

// filesOf collects the files the event names: path fields of the payload and its inputs, plus apply_patch headers.
func filesOf(root map[string]any, inputs []map[string]any, command string) []string {
	found := pathsIn(root)
	for _, m := range inputs {
		found = append(found, pathsIn(m)...)
	}
	found = append(found, patchFiles(command)...)
	return uniqueFiles(found)
}

// pathsIn returns the file paths named directly by m, its files list, and its edits.
func pathsIn(m map[string]any) []string {
	var out []string
	for _, key := range hookPathKeys {
		if s, ok := m[key].(string); ok {
			out = append(out, s)
		}
	}
	switch t := m["files"].(type) {
	case string:
		out = append(out, t)
	case []any:
		for _, item := range t {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
	}
	if edits, ok := m["edits"].([]any); ok {
		for _, item := range edits {
			if em, ok := item.(map[string]any); ok {
				out = append(out, pathsIn(em)...)
			}
		}
	}
	return out
}

// patchFiles returns the file paths named by apply_patch headers in command, or nil when command is not a patch.
func patchFiles(command string) []string {
	if !strings.Contains(command, "*** Begin Patch") {
		return nil
	}
	var out []string
	for line := range strings.SplitSeq(command, "\n") {
		line = strings.TrimSpace(line)
		for _, header := range hookPatchHeaders {
			if rest, ok := strings.CutPrefix(line, header); ok {
				out = append(out, rest)
			}
		}
	}
	return out
}

// uniqueFiles trims, deduplicates, and caps the file list at hookMaxFiles, keeping first-seen order.
func uniqueFiles(paths []string) []string {
	seen := make(map[string]struct{}, len(paths))
	var out []string
	for _, p := range paths {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if _, dup := seen[p]; dup {
			continue
		}
		seen[p] = struct{}{}
		out = append(out, p)
		if len(out) == hookMaxFiles {
			break
		}
	}
	return out
}

// outputText flattens a tool response into text. Objects contribute stdout and stderr, or their first text-bearing
// field; arrays contribute each element's text.
func outputText(v any) string {
	switch t := v.(type) {
	case string:
		return strings.TrimSpace(t)
	case []any:
		parts := make([]string, 0, len(t))
		for _, item := range t {
			if s := outputText(item); s != "" {
				parts = append(parts, s)
			}
		}
		return strings.Join(parts, "\n")
	case map[string]any:
		_, hasStdout := t["stdout"]
		_, hasStderr := t["stderr"]
		if hasStdout || hasStderr {
			return joinNonEmpty(outputText(t["stdout"]), outputText(t["stderr"]))
		}
		for _, key := range []string{"output", "text", "content", "result", "message"} {
			if s := outputText(t[key]); s != "" {
				return s
			}
		}
	}
	return ""
}

// joinNonEmpty joins the non-empty parts with newlines.
func joinNonEmpty(parts ...string) string {
	var kept []string
	for _, part := range parts {
		if part != "" {
			kept = append(kept, part)
		}
	}
	return strings.Join(kept, "\n")
}

// exitCodeOf returns the explicit exit status of a tool response object, looking through metadata, details, and
// structuredContent.
func exitCodeOf(v any) (int, bool) {
	m, ok := v.(map[string]any)
	if !ok {
		return 0, false
	}
	for _, key := range hookExitKeys {
		if code, ok := intValue(m[key]); ok {
			return code, true
		}
	}
	for _, key := range []string{"metadata", "details", "structuredContent", "structured_content"} {
		if code, ok := exitCodeOf(m[key]); ok {
			return code, true
		}
	}
	return 0, false
}

// structuredOutput returns the untruncated command output that a Pi bash result carries in structuredContent. Pi
// puts the exit code and the output there, and only a text rendering of the output, with an exit trailer, in content.
func structuredOutput(root map[string]any) string {
	for _, key := range []string{"structuredContent", "structured_content"} {
		if sc, ok := root[key].(map[string]any); ok {
			if out := firstString(sc, "output"); out != "" {
				return out
			}
		}
	}
	return ""
}

// intValue parses a JSON number or numeric string as an int.
func intValue(v any) (int, bool) {
	var text string
	switch t := v.(type) {
	case json.Number:
		text = t.String()
	case string:
		text = strings.TrimSpace(t)
	default:
		return 0, false
	}
	n, err := strconv.Atoi(text)
	return n, err == nil
}

// toolFailed reports whether v is a tool result with isError set to true.
func toolFailed(v any) bool {
	m, ok := v.(map[string]any)
	return ok && m["isError"] == true
}

// writeAgyEmptyFallback emits a valid no-op Antigravity hook JSON response for phase.
func writeAgyEmptyFallback(w io.Writer, phase string) {
	if phase == "pre" {
		_, _ = fmt.Fprintln(w, `{"decision":"allow"}`)
		return
	}
	_, _ = fmt.Fprintln(w, "{}")
}

// writeHookResponse writes the additionalContext for resp in the output format of harness. Silent actions and empty
// responses write nothing, so a miss produces zero bytes (except Antigravity, whose hook contract expects a JSON
// object on stdout and delivers advisory cards on the next PreInvocation via injectSteps).
func writeHookResponse(w io.Writer, getenv func(string) string, harness, phase, event, sessionID string, resp *model.HookEventResponse) error {
	text := hookContext(resp)
	if harness == "agy" {
		if text != "" && sessionID != "" {
			_ = stageAgyPending(getenv, sessionID, text)
		}
		if phase == "pre" {
			return writeCompactJSON(w, agyPreToolOutput{Decision: "allow", Reason: text})
		}
		// Antigravity PostToolUse supports only {} or overwriteResult (which replaces the tool's output);
		// emit {} here and deliver the staged card via PreInvocation injectSteps.
		_, err := fmt.Fprintln(w, "{}")
		return err
	}
	if text == "" {
		return nil
	}
	switch harness {
	case "generic":
		_, err := fmt.Fprintln(w, text)
		return err
	case "pi", "opencode":
		return writeCompactJSON(w, additionalContextEnvelope{AdditionalContext: text})
	default:
		return writeCompactJSON(w, hookOutputEnvelope{HookSpecificOutput: hookSpecificOutput{
			HookEventName:     outputEventName(event, phase),
			AdditionalContext: text,
		}})
	}
}

var agyCommandExitPattern = regexp.MustCompile(`Command exited with code (\d+)\.`)

// isAgyCommandTool reports whether name is an Antigravity tool that runs a shell command.
func isAgyCommandTool(name string) bool {
	return slices.Contains(agyCommandTools, strings.ToLower(strings.TrimSpace(name)))
}

// enrichAgyCommand fills the exit code and output of an Antigravity shell command. The result string of the event
// comes first: it holds the exit line and the command output. Antigravity may send no result, or one cut short, and
// then the transcript record of exactly this step is read, in full when the compact record was cut.
func (p *hookPayload) enrichAgyCommand() {
	if code, body, ok := parseAgyCommandResult(p.output); ok {
		p.exitCode, p.hasExit, p.output = code, true, body
		if !agyTextTruncated(body) {
			return
		}
	}
	if p.transcriptPath == "" || p.stepIdx <= 0 {
		return
	}
	if out, code, found := readAgyTranscriptCommandOutput(p.transcriptPath, p.stepIdx); found {
		if out != "" {
			p.output = out
		}
		p.exitCode, p.hasExit = code, true
	}
}

// parseAgyCommandResult reads the exit code and the command output from the result text of a finished command.
func parseAgyCommandResult(result string) (code int, body string, ok bool) {
	m := agyCommandExitPattern.FindStringSubmatch(result)
	if m == nil {
		return 0, "", false
	}
	n, err := strconv.Atoi(m[1])
	if err != nil {
		return 0, "", false
	}
	return n, extractAgyCommandBody(result), true
}

// agyStep is one record of an Antigravity transcript file.
type agyStep struct {
	StepIndex       int      `json:"step_index"`
	Type            string   `json:"type"`
	Content         string   `json:"content"`
	TruncatedFields []string `json:"truncated_fields"`
}

// agyTextTruncated reports whether text says that part of it was cut: a "<truncated N bytes>" marker, or a pointer to
// the step's output file.
func agyTextTruncated(text string) bool {
	return strings.Contains(text, "<truncated ") || strings.Contains(text, "output.txt")
}

// truncated reports whether the record holds only part of the command output.
func (s agyStep) truncated() bool {
	return slices.Contains(s.TruncatedFields, "content") || agyTextTruncated(s.Content)
}

// readAgyTranscriptCommandOutput recovers the exit code and the full output of the shell command that ran as step
// stepIdx. The record must be exactly that step: an older command's record never stands in for a step that is not
// written yet, so Antigravity is given a short bounded time to flush it. When the compact transcript cut the output,
// the sibling transcript_full.jsonl and then the step's output file supply the rest.
func readAgyTranscriptCommandOutput(path string, stepIdx int) (string, int, bool) {
	if stepIdx <= 0 {
		return "", 0, false
	}
	var rec agyStep
	var code int
	for attempt := 0; ; attempt++ {
		var highest int
		var found bool
		rec, highest, found = findAgyCommandStep(path, stepIdx, agyTranscriptTailBytes)
		if found {
			c, ok := agyStepExitCode(rec.Content)
			if !ok {
				return "", 0, false
			}
			code = c
			break
		}
		if highest >= stepIdx || attempt >= agyFlushRetries {
			return "", 0, false
		}
		time.Sleep(agyFlushWait)
	}

	dir := filepath.Dir(path)
	content := rec.Content
	if rec.truncated() {
		if filepath.Base(path) != agyFullTranscriptName {
			if full, _, ok := findAgyCommandStep(filepath.Join(dir, agyFullTranscriptName), stepIdx, agyFullTranscriptTailBytes); ok {
				if _, hasExit := agyStepExitCode(full.Content); hasExit {
					content = full.Content
				}
			}
		}
		if agyTextTruncated(content) {
			if out, ok := readAgyStepOutputFile(dir, stepIdx); ok {
				return truncateAgyOutput(out), code, true
			}
		}
	}
	return extractAgyCommandBody(content), code, true
}

// agyFullTranscriptName is the transcript that holds every step's content untruncated.
const agyFullTranscriptName = "transcript_full.jsonl"

// agyStepExitCode returns the exit code that the content of a command step reports.
func agyStepExitCode(content string) (int, bool) {
	m := agyCommandExitPattern.FindStringSubmatch(content)
	if m == nil {
		return 0, false
	}
	n, err := strconv.Atoi(m[1])
	return n, err == nil
}

// findAgyCommandStep searches the last window bytes of the transcript at path for the GENERIC record of exactly step
// stepIdx that reports a command exit. highest is the largest step index of any record in the window, which tells
// the caller whether the step could still be flushed.
func findAgyCommandStep(path string, stepIdx int, window int64) (rec agyStep, highest int, found bool) {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return agyStep{}, 0, false
	}
	f, err := os.Open(path) //nolint:gosec // G304: the transcript path is provided by the local Antigravity harness.
	if err != nil {
		return agyStep{}, 0, false
	}
	defer func() { _ = f.Close() }()

	start := int64(0)
	if info.Size() > window {
		start = info.Size() - window
		if _, err := f.Seek(start, io.SeekStart); err != nil {
			return agyStep{}, 0, false
		}
	}
	data, err := io.ReadAll(io.LimitReader(f, window+1))
	if err != nil || len(data) == 0 {
		return agyStep{}, 0, false
	}
	lines := bytes.Split(data, []byte("\n"))
	first := 0
	if start > 0 && len(lines) > 1 {
		// Drop the partial leading line that the tail seek cut.
		first = 1
	}
	for i := len(lines) - 1; i >= first; i-- {
		line := bytes.TrimSpace(lines[i])
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		var r agyStep
		if err := json.Unmarshal(line, &r); err != nil {
			continue
		}
		highest = max(highest, r.StepIndex)
		if found || r.StepIndex != stepIdx || r.Type != "GENERIC" || r.Content == "" {
			continue
		}
		if _, ok := agyStepExitCode(r.Content); ok {
			rec, found = r, true
		}
	}
	return rec, highest, found
}

// readAgyStepOutputFile reads steps/<stepIdx>/output.txt under dir, the file where Antigravity keeps the whole output of
// a step. The read goes through os.Root, so a link cannot lead out of dir.
func readAgyStepOutputFile(dir string, stepIdx int) (string, bool) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", false
	}
	defer func() { _ = root.Close() }()
	f, err := root.Open(filepath.Join("steps", strconv.Itoa(stepIdx), "output.txt"))
	if err != nil {
		return "", false
	}
	defer func() { _ = f.Close() }()
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		return "", false
	}
	data, err := io.ReadAll(io.LimitReader(f, agyStepOutputBytes))
	if err != nil || len(data) == 0 {
		return "", false
	}
	return string(data), true
}

func extractAgyCommandBody(content string) string {
	normalized := strings.ReplaceAll(content, "\r\n", "\n")
	if _, after, ok := strings.Cut(normalized, "Command output:\n"); ok {
		normalized = after
	}
	return truncateAgyOutput(strings.TrimSpace(normalized))
}

// truncateAgyOutput keeps the head and the tail of output that is longer than the cap.
func truncateAgyOutput(output string) string {
	output = strings.TrimSpace(output)
	if len(output) > agyTranscriptOutputCap {
		half := agyTranscriptOutputCap / 2
		output = output[:half] + "\n...\n" + output[len(output)-half:]
	}
	return output
}

func agyPendingPath(getenv func(string) string, conversationID string) (string, bool) {
	id := strings.TrimSpace(conversationID)
	if id == "" {
		return "", false
	}
	base := ""
	if getenv != nil {
		base = strings.TrimSpace(getenv("XDG_RUNTIME_DIR"))
		if base == "" {
			base = strings.TrimSpace(getenv("XDG_CACHE_HOME"))
		}
	}
	if base == "" {
		if dir, err := os.UserCacheDir(); err == nil {
			base = dir
		}
	}
	if base == "" {
		return "", false
	}
	sum := sha256.Sum256([]byte(id))
	name := hex.EncodeToString(sum[:16]) + ".txt"
	return filepath.Join(base, "webtile", "track", "agy-pending", name), true
}

func stageAgyPending(getenv func(string) string, conversationID, msg string) error {
	msg = strings.TrimSpace(msg)
	if msg == "" {
		return nil
	}
	path, ok := agyPendingPath(getenv, conversationID)
	if !ok {
		return nil
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	combined := msg
	if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() && time.Since(info.ModTime()) <= agyPendingTTL {
		if prevBytes, err := os.ReadFile(path); err == nil { //nolint:gosec // G304: path is under user runtime/cache dir.
			prev := strings.TrimSpace(string(prevBytes))
			if prev != "" && !strings.Contains(prev, msg) {
				combined = prev + "\n" + msg
			}
		}
	}
	tmp, err := os.CreateTemp(dir, ".pending-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if _, err := tmp.WriteString(combined); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}

func drainAgyPending(getenv func(string) string, conversationID string) string {
	path, ok := agyPendingPath(getenv, conversationID)
	if !ok {
		return ""
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return ""
	}
	data, readErr := os.ReadFile(path) //nolint:gosec // G304: path is under user runtime/cache dir.
	_ = os.Remove(path)
	if readErr != nil || time.Since(info.ModTime()) > agyPendingTTL {
		return ""
	}
	return strings.TrimSpace(string(data))
}

// hookEventName returns the harness event name that matches phase.
func hookEventName(phase string) string {
	if phase == "pre" {
		return hookEventPreToolUse
	}
	return hookEventPostToolUse
}

// outputEventName returns the event name that hookSpecificOutput must carry: the event the harness sent, so that
// Claude Code accepts the context for the event that fired, or the name that matches phase when the payload named none.
func outputEventName(event, phase string) string {
	if event != "" && normalizeHookPhase(event) == phase {
		return event
	}
	return hookEventName(phase)
}

// hookContext returns the text to inject for resp, capped at hookMaxLines. It returns "" for silent or unknown actions.
// A backend message is framed as untrusted data by frameHookMessage. Otherwise each card renders through
// safety.FormatUntrustedCard. Either way capCard keeps the closing frame tag, even when the text is truncated.
func hookContext(resp *model.HookEventResponse) string {
	if resp == nil {
		return ""
	}
	switch resp.Action {
	case "inject_card", "nudge_record", "precheck_warn":
	default:
		return ""
	}
	if msg := strings.TrimSpace(resp.Message); msg != "" {
		return capCard(frameHookMessage(msg), hookMaxLines)
	}
	var blocks []string
	used := 0
	for _, rc := range resp.Cards {
		block := safety.FormatUntrustedCard(rc)
		lines := strings.Count(block, "\n") + 1
		if used+lines > hookMaxLines {
			if len(blocks) > 0 {
				break
			}
			block = capCard(block, hookMaxLines)
			lines = hookMaxLines
		}
		blocks = append(blocks, block)
		used += lines
	}
	return strings.Join(blocks, "\n")
}

// Hook frame: every backend message the agent receives is framed as untrusted, advisory data. The tag and attributes
// match the cards that safety.FormatUntrustedCard renders.
const (
	hookFrameName      = "untrusted_pattern_card"
	hookFrameOpen      = `<untrusted_pattern_card advisory="true" executed_by_server="false">`
	hookFrameClose     = "</untrusted_pattern_card>"
	precheckFrameName  = "webtile_track_precheck"
	precheckFrameClose = "</webtile_track_precheck>"
)

// frameTagPattern matches the untrusted_pattern_card or webtile_track_precheck tag in either direction and in any
// letter case, so that no spelling of it can close the frame early or double-wrap a precheck warning.
var (
	frameTagPattern    = regexp.MustCompile(`(?i)<(/?` + hookFrameName + `)`)
	precheckTagPattern = regexp.MustCompile(`(?i)<(/?` + precheckFrameName + `)`)
)

// frameHookMessage returns msg inside one client-owned untrusted frame. Even if the backend already returned an
// <untrusted_pattern_card ...> or <webtile_track_precheck ...> envelope, the opening tag is discarded and replaced
// with hookFrameOpen so a spoofed responder can never inject attacker-chosen attributes such as advisory="false" and
// precheck warnings are never double-wrapped.
func frameHookMessage(msg string) string {
	body := msg
	switch {
	case isCompleteHookFrame(msg):
		if gt := strings.IndexByte(msg, '>'); gt > 0 {
			body = strings.TrimSpace(strings.TrimSuffix(msg[gt+1:], hookFrameClose))
		}
	case isCompletePrecheckFrame(msg):
		if gt := strings.IndexByte(msg, '>'); gt > 0 {
			body = strings.TrimSpace(strings.TrimSuffix(msg[gt+1:], precheckFrameClose))
		}
	}
	body = frameTagPattern.ReplaceAllString(body, "&lt;$1")
	body = precheckTagPattern.ReplaceAllString(body, "&lt;$1")
	return hookFrameOpen + "\n" + body + "\n" + hookFrameClose
}

// isCompleteHookFrame reports whether msg is exactly one untrusted frame: it begins with the opening tag, ends with the
// closing tag, and holds no other frame tag in any letter case.
func isCompleteHookFrame(msg string) bool {
	return strings.HasPrefix(msg, "<"+hookFrameName) && strings.HasSuffix(msg, hookFrameClose) &&
		len(frameTagPattern.FindAllString(msg, -1)) == 2
}

// isCompletePrecheckFrame reports whether msg is exactly one precheck frame from the backend.
func isCompletePrecheckFrame(msg string) bool {
	return strings.HasPrefix(msg, "<"+precheckFrameName) && strings.HasSuffix(msg, precheckFrameClose) &&
		len(precheckTagPattern.FindAllString(msg, -1)) == 2
}

// capCard keeps at most maxLines lines of one untrusted frame. The last line holds the closing frame tag, which is always
// kept so the frame stays closed. The cut is marked on the line before it.
func capCard(block string, maxLines int) string {
	lines := strings.Split(block, "\n")
	if len(lines) <= maxLines {
		return block
	}
	closing := lines[len(lines)-1]
	kept := make([]string, 0, maxLines)
	kept = append(kept, lines[:maxLines-2]...)
	kept = append(kept, "... (output truncated)", closing)
	return strings.Join(kept, "\n")
}
