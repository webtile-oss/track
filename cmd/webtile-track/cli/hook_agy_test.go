package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/webtile-oss/track/internal/model"
)

// agyCommandContent renders the transcript content of a finished shell command step.
func agyCommandContent(code int, output string) string {
	return "Created At: 2026-12-15T21:00:00Z\nCommand exited with code " + string(rune('0'+code)) + ".\n\nCommand output:\n" + output
}

// writeAgyTranscript writes one JSON record per line.
func writeAgyTranscript(t *testing.T, path string, records ...map[string]any) {
	t.Helper()
	var lines []string
	for _, rec := range records {
		data, err := json.Marshal(rec)
		if err != nil {
			t.Fatalf("marshal transcript record: %v", err)
		}
		lines = append(lines, string(data))
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatalf("write transcript: %v", err)
	}
}

// agyPostRequest runs the Antigravity post hook for payload and returns the one request that the backend saw.
func agyPostRequest(t *testing.T, payload map[string]any) model.HookEventRequest {
	t.Helper()
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	fake := &fakeBackend{}
	code, stdout, stderr := runCLIWithStdin(t, hookStdin(t, payload), standaloneDeps(fake), "hook", "--standalone", "--harness", "agy", "--phase", "post")
	if code != exitOK || strings.TrimSpace(stdout) != "{}" {
		t.Fatalf("agy post = (%d, %q, %q), want (0, {}, '')", code, stdout, stderr)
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

// agyCommandPayload is a PostToolUse event of a run_command step.
func agyCommandPayload(ws string, stepIdx int, extra map[string]any) map[string]any {
	payload := map[string]any{
		"conversationId": "c-1", "hookEventName": "PostToolUse", "cwd": ws, "stepIdx": stepIdx,
		"toolCall": map[string]any{"id": "t1", "name": "run_command", "args": map[string]any{"CommandLine": "go test ./..."}},
	}
	for k, v := range extra {
		payload[k] = v
	}
	return payload
}

func TestAgyRunCommandResultStringCarriesTheExitCodeAndOutput(t *testing.T) {
	ws := t.TempDir()
	failed := agyPostRequest(t, agyCommandPayload(ws, 5, map[string]any{
		"result": "Created At: 2026-12-15T21:00:00Z\nCommand exited with code 1.\n\nCommand output:\n./main.go:5:2: undefined: FooBar\n",
	}))
	if !failed.HasExit || failed.ExitCode != 1 || failed.Command != "go test ./..." || failed.Output != "./main.go:5:2: undefined: FooBar" {
		t.Fatalf("failing run_command with a result string = %+v, want exit 1 and the command output", failed)
	}

	passed := agyPostRequest(t, agyCommandPayload(ws, 6, map[string]any{
		"result": "Created At: 2026-12-15T21:00:00Z\nCommand exited with code 0.\n\nCommand output:\nok\texample.com/t\t0.002s\n",
	}))
	if !passed.HasExit || passed.ExitCode != 0 || passed.Output != "ok\texample.com/t\t0.002s" {
		t.Fatalf("passing run_command with a result string = %+v, want exit 0", passed)
	}
}

func TestAgyEditNeverAdoptsAnEarlierCommandFailure(t *testing.T) {
	ws := t.TempDir()
	transcript := filepath.Join(ws, "transcript.jsonl")
	writeAgyTranscript(t, transcript,
		map[string]any{"step_index": 5, "type": "GENERIC", "status": "DONE", "content": agyCommandContent(1, "./main.go:5:2: undefined: FooBar\n")},
		map[string]any{"step_index": 6, "type": "GENERIC", "status": "DONE", "content": "Edited main.go successfully."},
	)
	for _, tool := range []string{"edit_file", "write_file", "read_file"} {
		got := agyPostRequest(t, map[string]any{
			"conversationId": "c-edit", "hookEventName": "PostToolUse", "cwd": ws, "stepIdx": 6, "transcriptPath": transcript,
			"toolCall": map[string]any{"id": "t2", "name": tool, "args": map[string]any{"Path": filepath.Join(ws, "main.go")}},
		})
		if got.HasExit || got.Output != "" {
			t.Fatalf("%s took the exit of an earlier command: %+v", tool, got)
		}
		if len(got.Files) != 1 || got.Files[0] != filepath.Join(ws, "main.go") {
			t.Fatalf("%s files = %v, want the edited file so the episode can attach it", tool, got.Files)
		}
	}
}

func TestAgyCommandStepThatIsNotFlushedDoesNotTakeAnOlderRecord(t *testing.T) {
	saveRetries, saveWait := agyFlushRetries, agyFlushWait
	agyFlushRetries, agyFlushWait = 2, time.Millisecond
	t.Cleanup(func() { agyFlushRetries, agyFlushWait = saveRetries, saveWait })

	ws := t.TempDir()
	transcript := filepath.Join(ws, "transcript.jsonl")
	writeAgyTranscript(t, transcript,
		map[string]any{"step_index": 5, "type": "GENERIC", "status": "DONE", "content": agyCommandContent(1, "./main.go:5:2: undefined: FooBar\n")},
	)
	got := agyPostRequest(t, agyCommandPayload(ws, 12, map[string]any{"transcriptPath": transcript}))
	if got.HasExit || got.Output != "" {
		t.Fatalf("step 12 that is not in the transcript took step 5's failure: %+v", got)
	}
}

func TestAgyCommandStepIsFoundOnceFlushedWithinTheRetryWindow(t *testing.T) {
	saveRetries, saveWait := agyFlushRetries, agyFlushWait
	agyFlushRetries, agyFlushWait = 20, 10*time.Millisecond
	t.Cleanup(func() { agyFlushRetries, agyFlushWait = saveRetries, saveWait })

	ws := t.TempDir()
	transcript := filepath.Join(ws, "transcript.jsonl")
	writeAgyTranscript(t, transcript, map[string]any{"step_index": 11, "type": "PLANNER_RESPONSE", "status": "DONE"})
	go func() {
		time.Sleep(40 * time.Millisecond)
		writeAgyTranscriptFile(transcript,
			map[string]any{"step_index": 11, "type": "PLANNER_RESPONSE", "status": "DONE"},
			map[string]any{"step_index": 12, "type": "GENERIC", "status": "DONE", "content": agyCommandContent(1, "FAIL TestFoo: got 1 want 2\n")},
		)
	}()
	got := agyPostRequest(t, agyCommandPayload(ws, 12, map[string]any{"transcriptPath": transcript}))
	if !got.HasExit || got.ExitCode != 1 || !strings.Contains(got.Output, "FAIL TestFoo") {
		t.Fatalf("step flushed 40ms late = %+v, want its own failure", got)
	}
}

// writeAgyTranscriptFile is writeAgyTranscript for goroutines, which must not call t.Fatalf.
func writeAgyTranscriptFile(path string, records ...map[string]any) {
	var lines []string
	for _, rec := range records {
		data, _ := json.Marshal(rec)
		lines = append(lines, string(data))
	}
	tmp := path + ".tmp"
	_ = os.WriteFile(tmp, []byte(strings.Join(lines, "\n")+"\n"), 0o600)
	_ = os.Rename(tmp, path)
}

func TestAgyReadsTheFullTranscriptWhenTheCompactOneIsTruncated(t *testing.T) {
	ws := t.TempDir()
	var head, tail strings.Builder
	for i := range 60 {
		head.WriteString("=== RUN TestHead" + string(rune('A'+i%26)) + "\n--- PASS\n")
		tail.WriteString("=== RUN TestTail" + string(rune('A'+i%26)) + "\n--- PASS\n")
	}
	const mid = "ConnectionResetError: [Errno 104] Connection reset by peer\n"
	full := agyCommandContent(1, head.String()+mid+tail.String())
	cut := len(full) / 2
	compact := full[:cut-400] + "\n<truncated 800 bytes>\n" + full[cut+400:]
	if strings.Contains(compact, "ConnectionResetError") {
		t.Fatal("fixture error: the compact record must not hold the middle line")
	}
	writeAgyTranscript(t, filepath.Join(ws, "transcript.jsonl"),
		map[string]any{"step_index": 10, "type": "GENERIC", "content": compact, "truncated_fields": []string{"content"}})
	writeAgyTranscript(t, filepath.Join(ws, "transcript_full.jsonl"),
		map[string]any{"step_index": 10, "type": "GENERIC", "content": full})

	got := agyPostRequest(t, agyCommandPayload(ws, 10, map[string]any{"transcriptPath": filepath.Join(ws, "transcript.jsonl")}))
	if !got.HasExit || got.ExitCode != 1 || !strings.Contains(got.Output, "ConnectionResetError: [Errno 104]") {
		t.Fatalf("compact transcript cut the error line and the full transcript was not read: %+v", got)
	}

	// Pointing at the full transcript directly works the same.
	direct := agyPostRequest(t, agyCommandPayload(ws, 10, map[string]any{"transcriptPath": filepath.Join(ws, "transcript_full.jsonl")}))
	if !strings.Contains(direct.Output, "ConnectionResetError") {
		t.Fatalf("full transcript output = %q", direct.Output)
	}
}

func TestAgyReadsTheStepOutputFileForABannerAndNeverFollowsALinkOutOfTheConversation(t *testing.T) {
	ws := t.TempDir()
	stepDir := filepath.Join(ws, "steps", "7")
	if err := os.MkdirAll(stepDir, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(stepDir, "output.txt"), []byte("lots of output\npanic: runtime error: index out of range [3] with length 3\n"), 0o600); err != nil {
		t.Fatalf("write output file: %v", err)
	}
	banner := "Created At: 2026-12-15T21:00:00Z\nCommand exited with code 2.\n\nCommand output:\nOutput was too long, see steps/7/output.txt\n"
	writeAgyTranscript(t, filepath.Join(ws, "transcript.jsonl"),
		map[string]any{"step_index": 7, "type": "GENERIC", "content": banner})

	got := agyPostRequest(t, agyCommandPayload(ws, 7, map[string]any{"transcriptPath": filepath.Join(ws, "transcript.jsonl")}))
	if !got.HasExit || got.ExitCode != 2 || !strings.Contains(got.Output, "panic: runtime error: index out of range") {
		t.Fatalf("output file behind the banner was not read: %+v", got)
	}

	outside := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(outside, []byte("SECRET-OUTSIDE-THE-CONVERSATION"), 0o600); err != nil {
		t.Fatalf("write outside file: %v", err)
	}
	linkDir := filepath.Join(ws, "steps", "8")
	if err := os.MkdirAll(linkDir, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.Symlink(outside, filepath.Join(linkDir, "output.txt")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	writeAgyTranscript(t, filepath.Join(ws, "transcript.jsonl"),
		map[string]any{"step_index": 8, "type": "GENERIC", "content": strings.Replace(banner, "steps/7", "steps/8", 1)})
	linked := agyPostRequest(t, agyCommandPayload(ws, 8, map[string]any{"transcriptPath": filepath.Join(ws, "transcript.jsonl")}))
	if strings.Contains(linked.Output, "SECRET-OUTSIDE") {
		t.Fatalf("a link in steps/8 led out of the conversation directory: %q", linked.Output)
	}
}
