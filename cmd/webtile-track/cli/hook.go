package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/webtile-oss/track/internal/brand"
	"github.com/webtile-oss/track/internal/config"
	"github.com/webtile-oss/track/internal/model"
	"github.com/webtile-oss/track/internal/safety"
)

// Hook limits: the stdin read cap, the additionalContext line cap, and the file cap per event.
const (
	hookMaxStdinBytes = 1 << 20
	hookMaxLines      = 20
	hookMaxFiles      = 32
)

// hookHarnesses lists the --harness values hook accepts.
var hookHarnesses = []string{"claude", "codex", "pi", "opencode", "generic"}

// hookPathKeys are the input fields that name a file a tool reads or edits.
var hookPathKeys = []string{"file_path", "filePath", "path", "file", "notebook_path", "target_file", "filename"}

// hookPatchHeaders are the apply_patch lines that name the files a patch touches.
var hookPatchHeaders = []string{"*** Add File: ", "*** Update File: ", "*** Delete File: ", "*** Move to: "}

// hookExitKeys are the fields that carry a tool's exit status.
var hookExitKeys = []string{"exit_code", "exitCode", "exit_status", "exitStatus", "exit"}

// hookCommandKeys are the fields that carry a shell command or apply_patch text.
var hookCommandKeys = []string{"command", "cmd", "input"}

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
	phase     string
	sessionID string
	workspace string
	toolName  string
	command   string
	exitCode  int
	hasExit   bool
	output    string
	files     []string
}

// runHook implements "webtile-track hook". It reads one harness hook event from stdin, asks the backend, and writes
// additionalContext only when the backend has something to say. A hook never blocks a tool call: every failure exits 0,
// and only additionalContext reaches stdout.
func runHook(ctx context.Context, args []string, e runEnv) int {
	fs := newFlagSet("hook", "hook [flags]", e.stderr)
	harness := fs.String("harness", "claude", "output format: claude, codex, pi, opencode, or generic")
	phase := fs.String("phase", "", "pre or post; empty reads the phase from the payload and defaults to post")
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
		return hookDiagnostic(e.stderr, fmt.Errorf("--harness must be claude, codex, pi, opencode, or generic, got %q", *harness))
	}
	phaseName := strings.ToLower(strings.TrimSpace(*phase))
	if phaseName != "" && phaseName != "pre" && phaseName != "post" {
		return hookDiagnostic(e.stderr, fmt.Errorf("--phase must be pre or post, got %q", *phase))
	}

	raw, err := readHookInput(e.stdin)
	if err != nil {
		return exitOK
	}
	payload, ok := parseHookPayload(raw)
	if !ok {
		return exitOK
	}
	if phaseName != "" {
		payload.phase = phaseName
	}
	if payload.phase == "" {
		payload.phase = "post"
	}

	ws := strings.TrimSpace(*workspace)
	if ws == "" {
		ws = payload.workspace
	}
	ws, err = resolveWorkspace(ws)
	if err != nil {
		return hookDiagnostic(e.stderr, err)
	}

	cfg, err := config.FromEnv(e.getenv)
	if err != nil {
		return hookDiagnostic(e.stderr, err)
	}
	cfg.LogLevel = "error"

	hookCtx, cancel := context.WithTimeout(ctx, cfg.HookTimeout)
	defer cancel()
	b, done, err := connectBackend(hookCtx, cf.resolve(fs, e.getenv), cfg, e)
	if err != nil {
		return exitOK
	}
	defer func() { _ = done() }()

	resp, err := b.HandleHookEvent(hookCtx, payload.request(ws))
	if err != nil {
		return exitOK
	}
	_ = writeHookResponse(e.stdout, harnessName, payload.phase, resp)
	return exitOK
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

// parseHookPayload decodes raw as one JSON object and extracts the hook fields. ok is false when the input is empty,
// malformed, not an object, or carries no event information.
func parseHookPayload(raw []byte) (hookPayload, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return hookPayload{}, false
	}
	root, ok := decodeObjectBytes(trimmed)
	if !ok {
		return hookPayload{}, false
	}
	p := extractHookPayload(root)
	return p, p.hasSignal()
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
	}
}

// extractHookPayload maps one harness hook object onto hookPayload. An explicit exit status in the tool response wins
// over one at the top level. A Pi tool result that reports isError with no status is recorded as exit 1.
func extractHookPayload(root map[string]any) hookPayload {
	inputs := inputObjects(root, "tool_input", "toolInput", "input", "args", "arguments")
	response := firstValue(root, "tool_response", "toolResponse", "tool_output", "toolOutput", "output", "result", "response", "content")
	p := hookPayload{
		phase:     hookPhaseOf(root),
		sessionID: firstString(root, "session_id", "sessionId", "sessionID"),
		workspace: firstString(root, "cwd", "workspace", "working_directory", "workingDirectory", "directory", "project_dir", "projectDir"),
		toolName:  firstString(root, "tool_name", "toolName", "tool"),
		command:   commandOf(root, inputs),
		output:    outputText(response),
	}
	if code, ok := exitCodeOf(response); ok {
		p.exitCode, p.hasExit = code, true
	} else if code, ok := exitCodeOf(root); ok {
		p.exitCode, p.hasExit = code, true
	} else if toolFailed(root) || toolFailed(response) {
		p.exitCode, p.hasExit = 1, true
	}
	p.files = filesOf(root, inputs, p.command)
	return p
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

// normalizeHookPhase maps harness event names onto "pre", "post", or "" when the name is unknown.
func normalizeHookPhase(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "pre", "pretooluse", "pre_tool_use", "before", "tool.execute.before", "tool_call":
		return "pre"
	case "post", "posttooluse", "post_tool_use", "after", "tool.execute.after", "tool_result":
		return "post"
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

// exitCodeOf returns the explicit exit status of a tool response object, looking through metadata and details.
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
	for _, key := range []string{"metadata", "details"} {
		if code, ok := exitCodeOf(m[key]); ok {
			return code, true
		}
	}
	return 0, false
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

// writeHookResponse writes the additionalContext for resp in the output format of harness. Silent actions and empty
// responses write nothing, so a miss produces zero bytes.
func writeHookResponse(w io.Writer, harness, phase string, resp *model.HookEventResponse) error {
	text := hookContext(resp)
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
			HookEventName:     hookEventName(phase),
			AdditionalContext: text,
		}})
	}
}

// hookEventName returns the harness event name that matches phase.
func hookEventName(phase string) string {
	if phase == "pre" {
		return "PreToolUse"
	}
	return "PostToolUse"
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
	hookFrameName  = "untrusted_pattern_card"
	hookFrameOpen  = `<untrusted_pattern_card advisory="true" executed_by_server="false">`
	hookFrameClose = "</untrusted_pattern_card>"
)

// frameTagPattern matches the frame tag in either direction and in any letter case, so that no spelling of it can
// close the frame early.
var frameTagPattern = regexp.MustCompile(`(?i)<(/?` + hookFrameName + `)`)

// frameHookMessage returns msg inside one client-owned untrusted frame. Even if the backend already returned an
// <untrusted_pattern_card ...> envelope, the opening tag is discarded and replaced with hookFrameOpen so a
// spoofed responder can never inject attacker-chosen attributes such as advisory="false".
func frameHookMessage(msg string) string {
	body := msg
	if isCompleteHookFrame(msg) {
		if gt := strings.IndexByte(msg, '>'); gt > 0 {
			body = strings.TrimSpace(strings.TrimSuffix(msg[gt+1:], hookFrameClose))
		}
	}
	body = frameTagPattern.ReplaceAllString(body, "&lt;$1")
	return hookFrameOpen + "\n" + body + "\n" + hookFrameClose
}

// isCompleteHookFrame reports whether msg is exactly one untrusted frame: it begins with the opening tag, ends with the
// closing tag, and holds no other frame tag in any letter case.
func isCompleteHookFrame(msg string) bool {
	return strings.HasPrefix(msg, "<"+hookFrameName) && strings.HasSuffix(msg, hookFrameClose) &&
		len(frameTagPattern.FindAllString(msg, -1)) == 2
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
