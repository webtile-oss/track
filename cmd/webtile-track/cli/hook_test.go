package cli

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/webtile-oss/track/internal/brand"
	"github.com/webtile-oss/track/internal/model"
)

// runHookCLI runs "webtile-track hook --standalone" with args and stdin against backend.
func runHookCLI(t *testing.T, backend *fakeBackend, stdin string, args ...string) (int, string, string) {
	t.Helper()
	isolateUserDirs(t)
	return runCLIWithStdin(t, stdin, standaloneDeps(backend), append([]string{"hook", "--standalone"}, args...)...)
}

// hookStdin encodes fields as one hook event document.
func hookStdin(t *testing.T, fields map[string]any) string {
	t.Helper()
	data, err := json.Marshal(fields)
	if err != nil {
		t.Fatalf("marshal hook payload: %v", err)
	}
	return string(data)
}

// decodeHookOutput decodes one JSON hook output document.
func decodeHookOutput(t *testing.T, stdout string) map[string]any {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal([]byte(stdout), &doc); err != nil {
		t.Fatalf("hook output is not one JSON document: %v (%q)", err, stdout)
	}
	return doc
}

// TestHookExtractsEventFieldsAcrossHarnesses checks that one parser maps the Claude Code, Codex, Pi, and opencode
// payload shapes onto the same backend request.
func TestHookExtractsEventFieldsAcrossHarnesses(t *testing.T) {
	ws := t.TempDir()
	cases := []struct {
		name    string
		harness string
		payload map[string]any
		want    model.HookEventRequest
	}{
		{
			name:    "claude post bash failure",
			harness: "claude",
			payload: map[string]any{
				"session_id":      "s-1",
				"cwd":             ws,
				"hook_event_name": "PostToolUse",
				"tool_name":       "Bash",
				"tool_input":      map[string]any{"command": "go test ./..."},
				"tool_response":   map[string]any{"stdout": "FAIL", "stderr": "boom", "exit_code": 1},
			},
			want: model.HookEventRequest{
				Workspace: ws, SessionID: "s-1", Phase: "post", ToolName: "Bash",
				Command: "go test ./...", ExitCode: 1, HasExit: true, Output: "FAIL\nboom",
			},
		},
		{
			name:    "claude pre edit without exit status",
			harness: "claude",
			payload: map[string]any{
				"hook_event_name": "PreToolUse",
				"tool_name":       "Edit",
				"tool_input":      map[string]any{"file_path": "internal/a.go", "old_string": "x"},
			},
			want: model.HookEventRequest{Workspace: ws, Phase: "pre", ToolName: "Edit", Files: []string{"internal/a.go"}},
		},
		{
			name:    "codex apply_patch names every touched file",
			harness: "codex",
			payload: map[string]any{
				"hook_event_name": "PostToolUse",
				"tool_name":       "apply_patch",
				"tool_input": map[string]any{
					"command": "*** Begin Patch\n*** Update File: cmd/a.go\n*** Add File: b/c.go\n*** End Patch",
				},
			},
			want: model.HookEventRequest{
				Workspace: ws, Phase: "post", ToolName: "apply_patch",
				Command: "*** Begin Patch\n*** Update File: cmd/a.go\n*** Add File: b/c.go\n*** End Patch",
				Files:   []string{"cmd/a.go", "b/c.go"},
			},
		},
		{
			name:    "pi tool result reporting an error",
			harness: "pi",
			payload: map[string]any{
				"toolName": "bash",
				"input":    map[string]any{"command": "make test"},
				"content":  []any{map[string]any{"type": "text", "text": "exit 2"}},
				"isError":  true,
			},
			want: model.HookEventRequest{
				Workspace: ws, Phase: "post", ToolName: "bash", Command: "make test",
				Output: "exit 2", ExitCode: 1, HasExit: true,
			},
		},
		{
			name:    "opencode after-hook with metadata exit",
			harness: "opencode",
			payload: map[string]any{
				"event":     "tool.execute.after",
				"tool":      "edit",
				"sessionID": "ses_9",
				"args":      map[string]any{"filePath": "x/y.go"},
				"output":    map[string]any{"output": "ok", "metadata": map[string]any{"exit": 0}},
			},
			want: model.HookEventRequest{
				Workspace: ws, SessionID: "ses_9", Phase: "post", ToolName: "edit",
				Files: []string{"x/y.go"}, Output: "ok", ExitCode: 0, HasExit: true,
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake := &fakeBackend{}
			code, stdout, stderr := runHookCLI(t, fake, hookStdin(t, tc.payload), "--harness", tc.harness, "--workspace", ws)
			if code != exitOK || stdout != "" {
				t.Fatalf("exit %d, stdout %q, stderr %q", code, stdout, stderr)
			}
			fake.locked(func() {
				if len(fake.hookReqs) != 1 {
					t.Fatalf("backend saw %d hook events, want 1", len(fake.hookReqs))
				}
				if got := fake.hookReqs[0]; !reflect.DeepEqual(got, tc.want) {
					t.Fatalf("request = %+v\nwant      %+v", got, tc.want)
				}
			})
		})
	}
}

// TestHookWritesNothingOnMiss checks the silent-unless-hit contract for every harness: a silent or empty action
// writes zero bytes to stdout.
func TestHookWritesNothingOnMiss(t *testing.T) {
	payload := hookStdin(t, map[string]any{"tool_name": "Bash", "tool_input": map[string]any{"command": "ls"}})
	for _, harness := range []string{"claude", "codex", "pi", "opencode", "generic"} {
		for _, action := range []string{"silent", ""} {
			fake := &fakeBackend{hookResp: &model.HookEventResponse{Action: action, Message: "must not appear"}}
			code, stdout, _ := runHookCLI(t, fake, payload, "--harness", harness)
			if code != exitOK || stdout != "" {
				t.Fatalf("%s/%q: exit %d, stdout %q; want zero bytes", harness, action, code, stdout)
			}
		}
	}
}

// TestHookInjectsAdditionalContextPerHarness checks the harness-native envelope. No output ever carries a decision
// field, so a hook cannot block a tool call.
func TestHookInjectsAdditionalContextPerHarness(t *testing.T) {
	payload := hookStdin(t, map[string]any{"hook_event_name": "PostToolUse", "tool_name": "Bash", "tool_input": map[string]any{"command": "make"}})
	const message = "Known fix: guard the nil map before the write."
	for _, harness := range []string{"claude", "codex"} {
		fake := &fakeBackend{hookResp: &model.HookEventResponse{Action: "inject_card", Message: message}}
		code, stdout, _ := runHookCLI(t, fake, payload, "--harness", harness)
		if code != exitOK {
			t.Fatalf("%s: exit %d", harness, code)
		}
		doc := decodeHookOutput(t, stdout)
		specific, ok := doc["hookSpecificOutput"].(map[string]any)
		if !ok || specific["hookEventName"] != "PostToolUse" || specific["additionalContext"] != message {
			t.Fatalf("%s: envelope = %q", harness, stdout)
		}
		if strings.Contains(stdout, "decision") || strings.Contains(stdout, "block") {
			t.Fatalf("%s: output may block a tool call: %q", harness, stdout)
		}
	}
	for _, harness := range []string{"pi", "opencode"} {
		fake := &fakeBackend{hookResp: &model.HookEventResponse{Action: "inject_card", Message: message}}
		code, stdout, _ := runHookCLI(t, fake, payload, "--harness", harness)
		if code != exitOK || decodeHookOutput(t, stdout)["additionalContext"] != message {
			t.Fatalf("%s: exit %d, stdout %q", harness, code, stdout)
		}
		if _, nested := decodeHookOutput(t, stdout)["hookSpecificOutput"]; nested {
			t.Fatalf("%s: unexpected hookSpecificOutput envelope: %q", harness, stdout)
		}
	}
	fake := &fakeBackend{hookResp: &model.HookEventResponse{Action: "inject_card", Message: message}}
	code, stdout, _ := runHookCLI(t, fake, payload, "--harness", "generic")
	if code != exitOK || stdout != message+"\n" {
		t.Fatalf("generic: exit %d, stdout %q", code, stdout)
	}
}

// TestHookPreTooluseUsesPreEventName checks that a pre-phase warning names PreToolUse.
func TestHookPreTooluseUsesPreEventName(t *testing.T) {
	payload := hookStdin(t, map[string]any{"hook_event_name": "PreToolUse", "tool_name": "Edit", "tool_input": map[string]any{"file_path": "a.go"}})
	fake := &fakeBackend{hookResp: &model.HookEventResponse{Action: "precheck_warn", Message: "dead end: tried X"}}
	code, stdout, _ := runHookCLI(t, fake, payload, "--harness", "claude")
	if code != exitOK {
		t.Fatalf("exit %d", code)
	}
	specific, _ := decodeHookOutput(t, stdout)["hookSpecificOutput"].(map[string]any)
	if specific["hookEventName"] != "PreToolUse" {
		t.Fatalf("envelope = %q", stdout)
	}
}

// TestHookCapsMessageAtTwentyLines checks that a long backend message is cut, with the cut marked.
func TestHookCapsMessageAtTwentyLines(t *testing.T) {
	lines := make([]string, 40)
	for i := range lines {
		lines[i] = "line " + string(rune('a'+i%26))
	}
	payload := hookStdin(t, map[string]any{"tool_name": "Bash", "tool_input": map[string]any{"command": "x"}})
	fake := &fakeBackend{hookResp: &model.HookEventResponse{Action: "inject_card", Message: strings.Join(lines, "\n")}}
	code, stdout, _ := runHookCLI(t, fake, payload, "--harness", "generic")
	if code != exitOK {
		t.Fatalf("exit %d", code)
	}
	got := strings.Split(strings.TrimSuffix(stdout, "\n"), "\n")
	if len(got) != hookMaxLines {
		t.Fatalf("output has %d lines, want %d", len(got), hookMaxLines)
	}
	if got[len(got)-1] != "... (output truncated)" {
		t.Fatalf("last line = %q", got[len(got)-1])
	}
}

// TestHookFramesCardsAsUntrustedData checks that cards render through the untrusted frame, and that a card longer
// than the cap still ends with its closing tag.
func TestHookFramesCardsAsUntrustedData(t *testing.T) {
	payload := hookStdin(t, map[string]any{"tool_name": "Bash", "tool_input": map[string]any{"command": "x"}})
	card := model.Card{ID: "pat_1", Title: "Nil map write", Tier: model.TierVerified}
	fake := &fakeBackend{hookResp: &model.HookEventResponse{
		Action: "inject_card",
		Cards:  []model.RetrievedCard{{Card: card, Advisory: true}},
	}}
	code, stdout, _ := runHookCLI(t, fake, payload, "--harness", "generic")
	if code != exitOK {
		t.Fatalf("exit %d", code)
	}
	for _, want := range []string{`id="pat_1"`, `advisory="true"`, `executed_by_server="false"`, "</untrusted_pattern_card>"} {
		if !strings.Contains(stdout, want) {
			t.Fatalf("card frame lacks %q: %q", want, stdout)
		}
	}

	long := card
	for i := range 30 {
		long.DeadEnds = append(long.DeadEnds, "dead end "+string(rune('a'+i%26)))
	}
	fake = &fakeBackend{hookResp: &model.HookEventResponse{
		Action: "inject_card",
		Cards:  []model.RetrievedCard{{Card: long, Advisory: true}},
	}}
	code, stdout, _ = runHookCLI(t, fake, payload, "--harness", "generic")
	if code != exitOK {
		t.Fatalf("exit %d", code)
	}
	got := strings.Split(strings.TrimSuffix(stdout, "\n"), "\n")
	if len(got) != hookMaxLines || got[len(got)-1] != "</untrusted_pattern_card>" {
		t.Fatalf("long card: %d lines, last %q; want %d lines ending with the closing tag", len(got), got[len(got)-1], hookMaxLines)
	}
}

// TestHookMalformedOrEmptyInputIsSilent checks that unparseable or event-less input exits 0 without calling the
// backend.
func TestHookMalformedOrEmptyInputIsSilent(t *testing.T) {
	for _, input := range []string{"", "   ", "not json", "[]", `{"unrelated":true}`} {
		fake := &fakeBackend{}
		code, stdout, _ := runHookCLI(t, fake, input)
		if code != exitOK || stdout != "" {
			t.Fatalf("input %q: exit %d, stdout %q", input, code, stdout)
		}
		fake.locked(func() {
			if len(fake.hookReqs) != 0 {
				t.Fatalf("input %q reached the backend", input)
			}
		})
	}
}

// TestHookBackendFailureIsSilent checks that a backend error never reaches stdout or the exit code.
func TestHookBackendFailureIsSilent(t *testing.T) {
	payload := hookStdin(t, map[string]any{"tool_name": "Bash", "tool_input": map[string]any{"command": "x"}})
	fake := &fakeBackend{err: errors.New("store unavailable")}
	code, stdout, _ := runHookCLI(t, fake, payload)
	if code != exitOK || stdout != "" {
		t.Fatalf("exit %d, stdout %q", code, stdout)
	}
}

// TestHookTimeoutIsBoundedAndSilent checks that a backend that never answers is abandoned at the hook timeout.
func TestHookTimeoutIsBoundedAndSilent(t *testing.T) {
	t.Setenv(brand.EnvVar("HOOK_TIMEOUT"), "50ms")
	payload := hookStdin(t, map[string]any{"tool_name": "Bash", "tool_input": map[string]any{"command": "x"}})
	fake := &fakeBackend{hookFn: func(ctx context.Context, _ model.HookEventRequest) (*model.HookEventResponse, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}}
	start := time.Now()
	code, stdout, _ := runHookCLI(t, fake, payload)
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("hook took %s with a 50ms timeout", elapsed)
	}
	if code != exitOK || stdout != "" {
		t.Fatalf("exit %d, stdout %q", code, stdout)
	}
}

// TestHookNeverExitsNonZero checks that bad hook flags and a bad phase exit 0, because exit 2 would block a
// PreToolUse tool call.
func TestHookNeverExitsNonZero(t *testing.T) {
	payload := hookStdin(t, map[string]any{"tool_name": "Bash", "tool_input": map[string]any{"command": "x"}})
	cases := [][]string{
		{"--harness", "bogus"},
		{"--phase", "sideways"},
		{"--no-such-flag"},
	}
	for _, args := range cases {
		fake := &fakeBackend{}
		code, stdout, stderr := runHookCLI(t, fake, payload, args...)
		if code != exitOK || stdout != "" {
			t.Fatalf("%v: exit %d, stdout %q", args, code, stdout)
		}
		if stderr == "" {
			t.Fatalf("%v: the problem was not reported on stderr", args)
		}
	}
}

// TestHookPhaseFlagOverridesPayload checks that an explicit --phase wins over the payload's event name.
func TestHookPhaseFlagOverridesPayload(t *testing.T) {
	payload := hookStdin(t, map[string]any{"hook_event_name": "PreToolUse", "tool_name": "Edit", "tool_input": map[string]any{"file_path": "a.go"}})
	fake := &fakeBackend{}
	if code, _, _ := runHookCLI(t, fake, payload, "--phase", "post"); code != exitOK {
		t.Fatalf("exit %d", code)
	}
	fake.locked(func() {
		if len(fake.hookReqs) != 1 || fake.hookReqs[0].Phase != "post" {
			t.Fatalf("requests = %+v, want one post-phase event", fake.hookReqs)
		}
	})
}

// TestHookUnknownActionWritesNothing checks that an action the hook does not know about stays silent.
func TestHookUnknownActionWritesNothing(t *testing.T) {
	payload := hookStdin(t, map[string]any{"tool_name": "Bash", "tool_input": map[string]any{"command": "x"}})
	fake := &fakeBackend{hookResp: &model.HookEventResponse{Action: "mystery", Message: "must not appear"}}
	code, stdout, _ := runHookCLI(t, fake, payload, "--harness", "claude")
	if code != exitOK || stdout != "" {
		t.Fatalf("exit %d, stdout %q", code, stdout)
	}
}

// TestHookIgnoresTerminalStdin checks that a terminal (here the null device, a character device) yields no input,
// so the hook never waits for a person and never calls the backend.
func TestHookIgnoresTerminalStdin(t *testing.T) {
	isolateUserDirs(t)
	device, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatalf("open null device: %v", err)
	}
	defer func() { _ = device.Close() }()
	fake := &fakeBackend{}
	var stdout, stderr syncBuffer
	code := Run([]string{"hook", "--standalone"}, device, &stdout, &stderr, standaloneDeps(fake))
	if code != exitOK || stdout.String() != "" {
		t.Fatalf("exit %d, stdout %q", code, stdout.String())
	}
	fake.locked(func() {
		if len(fake.hookReqs) != 0 {
			t.Fatal("hook read a terminal and called the backend")
		}
	})
}
