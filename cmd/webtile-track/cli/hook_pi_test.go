package cli

import (
	"reflect"
	"testing"

	"github.com/webtile-oss/track/internal/model"
)

// TestPiBashResultReadsStructuredContent checks the Pi 1.10 bash result: the exit code and the full output are in
// structuredContent, and content only renders them as text. A passing run has no isError and no exit text at all.
func TestPiBashResultReadsStructuredContent(t *testing.T) {
	ws := t.TempDir()
	cases := []struct {
		name    string
		payload map[string]any
		want    model.HookEventRequest
	}{
		{
			name: "failing bash keeps the real exit code and the output without the exit trailer",
			payload: map[string]any{
				"type": "tool_result", "toolCallId": "c1", "toolName": "bash", "cwd": ws, "session_id": "pi-s1",
				"input":   map[string]any{"command": "go test ./..."},
				"content": []any{map[string]any{"type": "text", "text": "./main.go:3:1: undefined: MissingSym\n\nCommand exited with code 2"}},
				"details": nil,
				"structuredContent": map[string]any{
					"output": "./main.go:3:1: undefined: MissingSym", "truncated": false, "exit_code": 2, "wall_time_seconds": 0.2,
				},
				"isError": true,
			},
			want: model.HookEventRequest{
				Workspace: ws, SessionID: "pi-s1", Phase: "post", ToolName: "bash", Command: "go test ./...",
				ExitCode: 2, HasExit: true, Output: "./main.go:3:1: undefined: MissingSym",
			},
		},
		{
			name: "passing bash is a pass with exit 0",
			payload: map[string]any{
				"type": "tool_result", "toolCallId": "c3", "toolName": "bash", "cwd": ws, "session_id": "pi-s1",
				"input":   map[string]any{"command": "go test ./..."},
				"content": []any{map[string]any{"type": "text", "text": "ok\texample.com/p\t0.002s"}},
				"details": nil,
				"structuredContent": map[string]any{
					"output": "ok\texample.com/p\t0.002s", "truncated": false, "exit_code": 0, "wall_time_seconds": 0.1,
				},
				"isError": false,
			},
			want: model.HookEventRequest{
				Workspace: ws, SessionID: "pi-s1", Phase: "post", ToolName: "bash", Command: "go test ./...",
				ExitCode: 0, HasExit: true, Output: "ok\texample.com/p\t0.002s",
			},
		},
		{
			name: "snake case structured_content is read as well",
			payload: map[string]any{
				"toolName": "bash", "cwd": ws, "input": map[string]any{"command": "make"},
				"content":            []any{map[string]any{"type": "text", "text": "done"}},
				"structured_content": map[string]any{"output": "done", "exit_code": 0},
			},
			want: model.HookEventRequest{
				Workspace: ws, Phase: "post", ToolName: "bash", Command: "make", ExitCode: 0, HasExit: true, Output: "done",
			},
		},
		{
			name: "an error result without structuredContent is still exit 1",
			payload: map[string]any{
				"toolName": "bash", "cwd": ws, "input": map[string]any{"command": "make test"},
				"content": []any{map[string]any{"type": "text", "text": "exit 2"}}, "isError": true,
			},
			want: model.HookEventRequest{
				Workspace: ws, Phase: "post", ToolName: "bash", Command: "make test", ExitCode: 1, HasExit: true, Output: "exit 2",
			},
		},
		{
			name: "an edit result has no exit status and stays an edit",
			payload: map[string]any{
				"toolName": "edit", "cwd": ws, "input": map[string]any{"path": "main.go"},
				"content": []any{map[string]any{"type": "text", "text": "Successfully replaced 1 block(s) in main.go."}},
				"details": map[string]any{"diff": "", "patch": ""}, "isError": false,
			},
			want: model.HookEventRequest{
				Workspace: ws, Phase: "post", ToolName: "edit", Files: []string{"main.go"},
				Output: "Successfully replaced 1 block(s) in main.go.",
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake := &fakeBackend{}
			code, stdout, stderr := runHookCLI(t, fake, hookStdin(t, tc.payload), "--harness", "pi", "--phase", "post")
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
