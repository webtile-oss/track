package cli

import (
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/webtile-oss/track/internal/model"
)

// Rollout records as Codex 0.177.4 writes them for a finished shell command: the item_completed event of a
// CommandExecution item, and later the function_call_output of the call.
func codexCommandExecutionLine(callID string, exitCode int, output string) string {
	return `{"timestamp":"2026-12-15T23:19:16.571Z","ordinal":12,"type":"event_msg","payload":{"type":"item_completed","item":{"type":"CommandExecution","id":"` +
		callID + `","process_id":"40391","command":["/bin/bash","-lc","make"],"source":"unified_exec_startup","status":"failed","aggregated_output":"` +
		output + `","exit_code":` + strconv.Itoa(exitCode) + `,"duration":{"secs":0,"nanos":3566}},"thread_id":"t1","turn_id":"u1"}}`
}

func codexFunctionCallOutputLine(callID, text string) string {
	return `{"timestamp":"2026-12-15T23:19:16.572Z","ordinal":14,"type":"response_item","payload":{"type":"function_call_output","id":"fco_1","call_id":"` +
		callID + `","output":"` + text + `"}}`
}

func writeCodexRollout(t *testing.T, lines ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "rollout-2026-12-16T02-19-16-01a27c00.jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatalf("write rollout: %v", err)
	}
	return path
}

// codexBashPayload is a Codex PostToolUse event of a Bash call: tool_response is a plain string.
func codexBashPayload(ws, rollout, callID, output string) map[string]any {
	payload := map[string]any{
		"session_id": "019a", "turn_id": "u1", "cwd": ws, "hook_event_name": "PostToolUse", "model": "gpt-5.5",
		"tool_name": "Bash", "tool_input": map[string]any{"command": "make"}, "tool_response": output, "tool_use_id": callID,
	}
	if rollout != "" {
		payload["transcript_path"] = rollout
	} else {
		payload["transcript_path"] = nil
	}
	return payload
}

func codexRequest(t *testing.T, payload map[string]any) model.HookEventRequest {
	t.Helper()
	fake := &fakeBackend{}
	code, stdout, stderr := runHookCLI(t, fake, hookStdin(t, payload), "--harness", "codex", "--phase", "post")
	if code != exitOK || stdout != "" {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	var got model.HookEventRequest
	fake.locked(func() {
		if len(fake.hookReqs) != 1 {
			t.Fatalf("backend saw %d hook events, want 1", len(fake.hookReqs))
		}
		got = fake.hookReqs[0]
	})
	return got
}

func TestCodexBashExitCodeComesFromTheRolloutRecordOfTheSameCall(t *testing.T) {
	ws := t.TempDir()
	rollout := writeCodexRollout(t,
		codexCommandExecutionLine("call_other", 0, "other\\n"),
		codexCommandExecutionLine("call_fail_cmd", 2, "ERR_42: boom\\n"),
	)
	got := codexRequest(t, codexBashPayload(ws, rollout, "call_fail_cmd", "ERR_42: boom\n"))
	want := model.HookEventRequest{
		Workspace: ws, SessionID: "019a", Phase: "post", ToolName: "Bash", Command: "make",
		ExitCode: 2, HasExit: true, Output: "ERR_42: boom",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("request = %+v\nwant      %+v", got, want)
	}

	pass := codexRequest(t, codexBashPayload(ws, writeCodexRollout(t, codexCommandExecutionLine("call_pass", 0, "all good\\n")), "call_pass", "all good\n"))
	if !pass.HasExit || pass.ExitCode != 0 || pass.LookupOnly {
		t.Fatalf("passing call = %+v, want exit 0", pass)
	}
}

func TestCodexBashExitCodeFallsBackToTheFunctionCallOutputText(t *testing.T) {
	ws := t.TempDir()
	rollout := writeCodexRollout(t, codexFunctionCallOutputLine("call_fail_cmd", "Chunk ID: 2cd6e6\\nWall time: 0.0000 seconds\\nProcess exited with code 3\\nOriginal token count: 22\\nOutput:\\nboom\\n"))
	got := codexRequest(t, codexBashPayload(ws, rollout, "call_fail_cmd", "boom\n"))
	if !got.HasExit || got.ExitCode != 3 || got.LookupOnly {
		t.Fatalf("request = %+v, want exit 3 from the call output", got)
	}
}

func TestCodexBashWithoutARolloutIsALookupOnlyResult(t *testing.T) {
	saveRetries, saveWait := codexFlushRetries, codexFlushWait
	codexFlushRetries, codexFlushWait = 1, time.Millisecond
	t.Cleanup(func() { codexFlushRetries, codexFlushWait = saveRetries, saveWait })
	ws := t.TempDir()

	for name, rollout := range map[string]string{
		"ephemeral session with a null transcript_path": "",
		"rollout file that does not exist":              filepath.Join(t.TempDir(), "gone.jsonl"),
		"rollout without the call":                      writeCodexRollout(t, codexCommandExecutionLine("call_other", 1, "x\\n")),
	} {
		t.Run(name, func(t *testing.T) {
			got := codexRequest(t, codexBashPayload(ws, rollout, "call_fail_cmd", "ERR_42: boom\n"))
			if got.HasExit || !got.LookupOnly || got.Output != "ERR_42: boom" {
				t.Fatalf("request = %+v, want a lookup-only result that carries the output and no exit status", got)
			}
		})
	}
}

func TestCodexRolloutRecordFlushedLateIsStillRead(t *testing.T) {
	saveRetries, saveWait := codexFlushRetries, codexFlushWait
	codexFlushRetries, codexFlushWait = 20, 10*time.Millisecond
	t.Cleanup(func() { codexFlushRetries, codexFlushWait = saveRetries, saveWait })
	ws := t.TempDir()
	rollout := writeCodexRollout(t, codexCommandExecutionLine("call_other", 0, "x\\n"))
	go func() {
		time.Sleep(40 * time.Millisecond)
		_ = os.WriteFile(rollout, []byte(codexCommandExecutionLine("call_other", 0, "x\\n")+"\n"+codexCommandExecutionLine("call_late", 1, "late\\n")+"\n"), 0o600)
	}()
	got := codexRequest(t, codexBashPayload(ws, rollout, "call_late", "late\n"))
	if !got.HasExit || got.ExitCode != 1 || got.LookupOnly {
		t.Fatalf("request = %+v, want exit 1 once the record is flushed", got)
	}
}

func TestCodexOnlyBashToolReadsTheRollout(t *testing.T) {
	ws := t.TempDir()
	rollout := writeCodexRollout(t, codexCommandExecutionLine("call_patch", 1, "x\\n"))
	patch := map[string]any{
		"hook_event_name": "PostToolUse", "cwd": ws, "tool_name": "apply_patch", "tool_use_id": "call_patch", "transcript_path": rollout,
		"tool_input":    map[string]any{"command": "*** Begin Patch\n*** Update File: main.go\n*** End Patch"},
		"tool_response": "Exit code: 0\nWall time: 0 seconds\nOutput:\nSuccess. Updated the following files:\nM main.go\n",
	}
	got := codexRequest(t, patch)
	if got.HasExit || got.LookupOnly || !reflect.DeepEqual(got.Files, []string{"main.go"}) {
		t.Fatalf("apply_patch request = %+v, want an edit of main.go with no exit status and no lookup", got)
	}

	// The same string result under another harness is not read as a Codex Bash result.
	fake := &fakeBackend{}
	bash := codexBashPayload(ws, rollout, "call_patch", "text\n")
	if code, _, _ := runHookCLI(t, fake, hookStdin(t, bash), "--harness", "generic", "--phase", "post"); code != exitOK {
		t.Fatalf("generic exit %d", code)
	}
	fake.locked(func() {
		if len(fake.hookReqs) != 1 || fake.hookReqs[0].HasExit || fake.hookReqs[0].LookupOnly {
			t.Fatalf("generic harness request = %+v, want no rollout read", fake.hookReqs)
		}
	})
}
