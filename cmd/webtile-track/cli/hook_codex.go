package cli

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Codex rollout reads. Codex sends the result of a Bash call to PostToolUse as a plain string with no exit status, so
// the status comes from the session rollout that transcript_path names. The rollout is written while Codex runs, and
// the record of a command that just finished can lag the hook, so the read waits a short bounded time for it.
const (
	// codexRolloutTailBytes bounds how much of the end of the rollout is searched.
	codexRolloutTailBytes = 4 << 20
)

// codexFlushRetries and codexFlushWait bound the wait for the rollout record of the command that just finished.
var (
	codexFlushRetries = 4
	codexFlushWait    = 25 * time.Millisecond
)

// codexExitPatterns match the exit status that a function_call_output text states.
var codexExitPatterns = []*regexp.Regexp{
	regexp.MustCompile(`Process exited with code (-?\d+)`),
	regexp.MustCompile(`(?m)^Exit code: (-?\d+)`),
}

// isCodexShellTool reports whether name is the Codex tool that runs a shell command. Codex names every other tool
// differently (apply_patch, for one, answers with a text that merely starts like an exit line), and none of them has
// an exit status to recover.
func isCodexShellTool(name string) bool {
	return strings.TrimSpace(name) == "Bash"
}

// enrichCodexCommand gives a Codex Bash result its exit status. The rollout record of the tool call is the source. When
// there is no rollout to read, as in an ephemeral session, or the call is not in it, the payload becomes a lookup-only
// result: the output may still match a recorded failure, but nothing may be learned from a status that is unknown.
func (p *hookPayload) enrichCodexCommand() {
	if code, ok := readCodexCommandExit(p.transcriptPath, p.toolUseID); ok {
		p.exitCode, p.hasExit = code, true
		return
	}
	p.lookupOnly = true
}

// readCodexCommandExit finds the exit status of the tool call callID in the Codex rollout at path, waiting a bounded
// time for a record that is not flushed yet. It reports false when there is no rollout, no call id, or no record.
func readCodexCommandExit(path, callID string) (int, bool) {
	if path == "" || callID == "" {
		return 0, false
	}
	for attempt := 0; ; attempt++ {
		code, found, exists := scanCodexRollout(path, callID)
		if found {
			return code, true
		}
		if !exists || attempt >= codexFlushRetries {
			return 0, false
		}
		time.Sleep(codexFlushWait)
	}
}

// codexRolloutLine is the part of one rollout record that carries a command's exit status. Codex writes the finished
// command as an item_completed event holding a CommandExecution item, and older and newer versions also write an
// exec_command_end event or the function_call_output of the call.
type codexRolloutLine struct {
	Type    string `json:"type"`
	Payload struct {
		Type     string `json:"type"`
		CallID   string `json:"call_id"`
		Output   string `json:"output"`
		ExitCode *int   `json:"exit_code"`
		Item     struct {
			Type     string `json:"type"`
			ID       string `json:"id"`
			ExitCode *int   `json:"exit_code"`
		} `json:"item"`
	} `json:"payload"`
}

// exitFor returns the exit status that the record states for callID.
func (l codexRolloutLine) exitFor(callID string) (int, bool) {
	p := l.Payload
	switch {
	case p.Type == "item_completed" && p.Item.Type == "CommandExecution" && p.Item.ID == callID && p.Item.ExitCode != nil:
		return *p.Item.ExitCode, true
	case (p.Type == "exec_command_end" || p.Type == "ExecCommandEnd") && p.CallID == callID && p.ExitCode != nil:
		return *p.ExitCode, true
	case p.Type == "function_call_output" && p.CallID == callID:
		for _, re := range codexExitPatterns {
			if m := re.FindStringSubmatch(p.Output); m != nil {
				if n, err := strconv.Atoi(m[1]); err == nil {
					return n, true
				}
			}
		}
	}
	return 0, false
}

// scanCodexRollout searches the end of the rollout for the exit status of callID. exists reports whether the rollout
// is a readable regular file, so the caller can tell a missing file from a record that is not written yet.
func scanCodexRollout(path, callID string) (code int, found, exists bool) {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return 0, false, false
	}
	f, err := os.Open(path) //nolint:gosec // G304: transcript_path is provided by the local Codex harness.
	if err != nil {
		return 0, false, false
	}
	defer func() { _ = f.Close() }()
	start := int64(0)
	if info.Size() > codexRolloutTailBytes {
		start = info.Size() - codexRolloutTailBytes
		if _, err := f.Seek(start, io.SeekStart); err != nil {
			return 0, false, true
		}
	}
	data, err := io.ReadAll(io.LimitReader(f, codexRolloutTailBytes+1))
	if err != nil {
		return 0, false, true
	}
	lines := bytes.Split(data, []byte("\n"))
	first := 0
	if start > 0 && len(lines) > 1 {
		// Drop the partial leading line that the tail seek cut.
		first = 1
	}
	needle := []byte(callID)
	for i := len(lines) - 1; i >= first; i-- {
		line := bytes.TrimSpace(lines[i])
		if len(line) == 0 || line[0] != '{' || !bytes.Contains(line, needle) {
			continue
		}
		var rec codexRolloutLine
		if err := json.Unmarshal(line, &rec); err != nil {
			continue
		}
		if n, ok := rec.exitFor(callID); ok {
			return n, true, true
		}
	}
	return 0, false, true
}
