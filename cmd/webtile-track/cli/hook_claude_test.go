package cli

import (
	"reflect"
	"testing"

	"github.com/webtile-oss/track/internal/model"
)

// TestClaudeBashHooksReportFailuresAndPasses checks the two events Claude Code fires for a Bash call: a failing call
// arrives as PostToolUseFailure with "Exit code N" in its error text, and a passing call arrives as PostToolUse with a
// result that holds no exit status.
func TestClaudeBashHooksReportFailuresAndPasses(t *testing.T) {
	ws := t.TempDir()
	cases := []struct {
		name    string
		payload map[string]any
		want    model.HookEventRequest
		silent  bool
	}{
		{
			name: "failure event is a non-zero exit with the exit line removed from the output",
			payload: map[string]any{
				"hook_event_name": "PostToolUseFailure", "session_id": "s1", "cwd": ws, "tool_name": "Bash",
				"tool_input": map[string]any{"command": "go test ./..."},
				"error":      "Exit code 2\n./main.go:5:2: undefined: FooBar", "is_interrupt": false,
			},
			want: model.HookEventRequest{
				Workspace: ws, SessionID: "s1", Phase: "post", ToolName: "Bash", Command: "go test ./...",
				ExitCode: 2, HasExit: true, Output: "./main.go:5:2: undefined: FooBar",
			},
		},
		{
			name: "failure event without an exit line still fails with status 1",
			payload: map[string]any{
				"hook_event_name": "PostToolUseFailure", "cwd": ws, "tool_name": "Bash",
				"tool_input": map[string]any{"command": "make"}, "error": "Command failed",
			},
			want: model.HookEventRequest{
				Workspace: ws, Phase: "post", ToolName: "Bash", Command: "make",
				ExitCode: 1, HasExit: true, Output: "Command failed",
			},
		},
		{
			name: "a user interrupt is not a failing command",
			payload: map[string]any{
				"hook_event_name": "PostToolUseFailure", "cwd": ws, "tool_name": "Bash",
				"tool_input": map[string]any{"command": "sleep 100"}, "error": "Exit code 130\n", "is_interrupt": true,
			},
			want: model.HookEventRequest{Workspace: ws, Phase: "post", ToolName: "Bash", Command: "sleep 100"},
		},
		{
			name: "a failed edit is not a failing command",
			payload: map[string]any{
				"hook_event_name": "PostToolUseFailure", "cwd": ws, "tool_name": "Edit",
				"tool_input": map[string]any{"file_path": "a.go"}, "error": "String to replace not found",
			},
			want: model.HookEventRequest{Workspace: ws, Phase: "post", ToolName: "Edit", Files: []string{"a.go"}},
		},
		{
			name: "a Bash result without an exit status is a pass",
			payload: map[string]any{
				"hook_event_name": "PostToolUse", "session_id": "s1", "cwd": ws, "tool_name": "Bash",
				"tool_input": map[string]any{"command": "go test ./..."},
				"tool_response": map[string]any{
					"stdout": "ok\texample.com/t\t0.002s\n", "stderr": "", "interrupted": false, "isImage": false, "noOutputExpected": false,
				},
			},
			want: model.HookEventRequest{
				Workspace: ws, SessionID: "s1", Phase: "post", ToolName: "Bash", Command: "go test ./...",
				ExitCode: 0, HasExit: true, Output: "ok\texample.com/t\t0.002s",
			},
		},
		{
			name: "an interrupted Bash result is neither a pass nor a failure",
			payload: map[string]any{
				"hook_event_name": "PostToolUse", "cwd": ws, "tool_name": "Bash",
				"tool_input":    map[string]any{"command": "sleep 100"},
				"tool_response": map[string]any{"stdout": "", "stderr": "", "interrupted": true},
			},
			want: model.HookEventRequest{Workspace: ws, Phase: "post", ToolName: "Bash", Command: "sleep 100"},
		},
		{
			name: "an explicit exit status in the result still wins",
			payload: map[string]any{
				"hook_event_name": "PostToolUse", "cwd": ws, "tool_name": "Bash",
				"tool_input":    map[string]any{"command": "make"},
				"tool_response": map[string]any{"stdout": "", "stderr": "boom", "exit_code": 3},
			},
			want: model.HookEventRequest{
				Workspace: ws, Phase: "post", ToolName: "Bash", Command: "make", ExitCode: 3, HasExit: true, Output: "boom",
			},
		},
		{
			name: "a passing edit is still an edit and not a command",
			payload: map[string]any{
				"hook_event_name": "PostToolUse", "cwd": ws, "tool_name": "Edit",
				"tool_input":    map[string]any{"file_path": "a.go"},
				"tool_response": map[string]any{"filePath": "a.go"},
			},
			want: model.HookEventRequest{Workspace: ws, Phase: "post", ToolName: "Edit", Files: []string{"a.go"}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake := &fakeBackend{}
			code, stdout, stderr := runHookCLI(t, fake, hookStdin(t, tc.payload), "--harness", "claude", "--phase", "post")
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

// TestClaudeHookKeepsTheEventNameItWasSent checks that the context for a PostToolUseFailure event names that event,
// which Claude Code requires, and that a forced phase never emits a name for the other phase.
func TestClaudeHookKeepsTheEventNameItWasSent(t *testing.T) {
	ws := t.TempDir()
	failure := hookStdin(t, map[string]any{
		"hook_event_name": "PostToolUseFailure", "cwd": ws, "tool_name": "Bash",
		"tool_input": map[string]any{"command": "go test"}, "error": "Exit code 1\nFAIL",
	})
	resp := &model.HookEventResponse{Action: "inject_card", Message: "Known fix."}

	for _, tc := range []struct {
		name, stdin, phase, want string
	}{
		{"failure event", failure, "post", "PostToolUseFailure"},
		{"failure event with no phase flag", failure, "", "PostToolUseFailure"},
		{"failure event forced to the pre phase", failure, "pre", "PreToolUse"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := []string{"--harness", "claude"}
			if tc.phase != "" {
				args = append(args, "--phase", tc.phase)
			}
			code, stdout, stderr := runHookCLI(t, &fakeBackend{hookResp: resp}, tc.stdin, args...)
			if code != exitOK {
				t.Fatalf("exit %d, stderr %q", code, stderr)
			}
			specific, _ := decodeHookOutput(t, stdout)["hookSpecificOutput"].(map[string]any)
			if specific["hookEventName"] != tc.want {
				t.Fatalf("output = %q, want hookEventName %q", stdout, tc.want)
			}
		})
	}
}
