// Package miner mines Pattern Cards deterministically from git history, local agent transcripts,
// and existing memory exports, and runs every candidate card through the shared ingest pipeline.
// This file scans local Claude Code, Codex, and Pi JSONL transcripts for mechanical fail -> edit ->
// pass episodes of one normalized command and keeps the verbatim user corrections that followed.
package miner

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/webtile-oss/track/internal/model"
	"github.com/webtile-oss/track/internal/signature"
)

// Transcript scanning bounds.
const (
	maxSessionFiles     = 500
	maxWalkEntries      = 20000
	maxTranscriptLine   = 16 << 20
	maxEditRunes        = 80
	maxDescribeRunes    = 200
	maxCorrections      = 3
	maxCorrectionRunes  = 200
	minCorrectionRunes  = 4
	maxCommandDescRunes = 60
)

// reExitCode matches the exit status line that agent shell tools print for a finished command.
var reExitCode = regexp.MustCompile(`(?im)^\s*(?:exit code|exit status|exited with code)\s*:?\s*(-?\d+)`)

// SessionResult summarizes one MineSessions run.
type SessionResult struct {
	// FilesScanned is the number of transcript files read.
	FilesScanned int
	// CardsCreated is the number of new episode cards stored.
	CardsCreated int
	// CardsDeduped is the number of episode cards merged into an existing card.
	CardsDeduped int
	// Quarantined is the number of episode cards blocked by injection screening.
	Quarantined int
	// Skipped counts paths that could not be read and transcripts that were too large to scan.
	Skipped int
}

// fileEdit is one applied edit to a single file, as the agent issued it.
type fileEdit struct {
	file    string
	oldText string
	newText string
}

// pendingCall is a tool call waiting for its result, keyed by the call ID in the transcript.
type pendingCall struct {
	bash    bool
	command string
	edits   []fileEdit
}

// eventKind classifies one resolved transcript event.
type eventKind int

const (
	eventUserText eventKind = iota
	eventBash
	eventEdit
)

// transcriptEvent is one resolved event: a user message, a finished shell command, or an applied edit.
type transcriptEvent struct {
	kind    eventKind
	line    int
	at      time.Time
	text    string
	command string
	output  string
	failed  bool
	edit    fileEdit
}

// MineSessions scans the transcript files at paths (files, or directories searched for *.jsonl files)
// and stores one mined Pattern Card per mechanical episode: a command that failed, then was edited one
// or more times while it kept failing, and then passed after at least one edit. The failing output is
// fingerprinted, the intermediate failed edits become dead ends, the passing command becomes the confirm
// command, and verbatim user corrections written after the failure are kept. Transcript text is screened
// for injection and scrubbed for secrets before storage. Edited files outside repoRoot are dropped.
func MineSessions(ctx context.Context, repoRoot string, st model.Store, paths []string) (SessionResult, error) {
	files, skipped := expandSessionPaths(paths)
	result := SessionResult{Skipped: skipped}
	for _, file := range files {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		result.FilesScanned++
		episodes, err := scanTranscript(ctx, file)
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return result, ctxErr
			}
			result.Skipped++
			continue
		}
		for _, ep := range episodes {
			card, anchors := episodeCard(repoRoot, file, ep)
			outcome, err := Ingest(ctx, st, card, anchors)
			if err != nil {
				return result, err
			}
			switch {
			case outcome.Quarantined:
				result.Quarantined++
			case outcome.Deduplicated:
				result.CardsDeduped++
			default:
				result.CardsCreated++
			}
		}
	}
	return result, nil
}

// expandSessionPaths returns the distinct transcript files named by paths. A directory contributes the
// *.jsonl files beneath it, walked up to maxWalkEntries entries and maxSessionFiles files. Unreadable
// paths are counted as skipped.
func expandSessionPaths(paths []string) ([]string, int) {
	var files []string
	skipped := 0
	add := func(p string) {
		if !slices.Contains(files, p) && len(files) < maxSessionFiles {
			files = append(files, p)
		}
	}
	for _, p := range paths {
		info, err := os.Stat(p)
		if err != nil {
			skipped++
			continue
		}
		if !info.IsDir() {
			add(p)
			continue
		}
		visited := 0
		walkErr := filepath.WalkDir(p, func(name string, d fs.DirEntry, err error) error {
			visited++
			if visited > maxWalkEntries || len(files) >= maxSessionFiles {
				return fs.SkipAll
			}
			if err != nil {
				skipped++
				return nil //nolint:nilerr // skip unreadable entries while scanning session directories
			}
			if !d.IsDir() && d.Type().IsRegular() && strings.HasSuffix(name, ".jsonl") {
				add(name)
			}
			return nil
		})
		if walkErr != nil {
			skipped++
		}
	}
	return files, skipped
}

// scanTranscript reads one transcript file and returns its completed mechanical episodes in order.
func scanTranscript(ctx context.Context, file string) ([]completedEpisode, error) {
	f, err := os.Open(file) //nolint:gosec // G304: transcript paths are supplied by the operator and opened read-only.
	if err != nil {
		return nil, fmt.Errorf("open transcript %s: %w", file, err)
	}
	defer func() { _ = f.Close() }()

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64<<10), maxTranscriptLine)
	parser := newTranscriptParser()
	machine := newEpisodeMachine()
	lineNo := 0
	for scanner.Scan() {
		if lineNo%1024 == 0 {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
		lineNo++
		parser.parseLine(scanner.Bytes(), lineNo, machine.consume)
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("scan transcript %s: %w", file, err)
	}
	return machine.episodes, nil
}

// rawLine is the subset of a transcript line that the three supported formats share or branch on.
type rawLine struct {
	Type      string          `json:"type"`
	Timestamp string          `json:"timestamp"`
	Message   json.RawMessage `json:"message"`
	Payload   json.RawMessage `json:"payload"`
}

// transcriptParser resolves tool calls to their results across lines and emits events in order.
type transcriptParser struct {
	pending map[string]pendingCall
}

// newTranscriptParser returns a parser with no pending calls.
func newTranscriptParser() *transcriptParser {
	return &transcriptParser{pending: make(map[string]pendingCall)}
}

// parseLine decodes one transcript line and emits the events it contains. Lines that are not JSON, or
// that belong to no supported format, emit nothing.
func (p *transcriptParser) parseLine(line []byte, lineNo int, emit func(transcriptEvent)) {
	var raw rawLine
	if err := json.Unmarshal(line, &raw); err != nil {
		return
	}
	at, _ := time.Parse(time.RFC3339Nano, raw.Timestamp)
	switch {
	case len(raw.Payload) > 0:
		p.parseCodex(raw.Payload, lineNo, at, emit)
	case raw.Type == "message":
		p.parsePi(raw.Message, lineNo, at, emit)
	case raw.Type == "user" || raw.Type == "assistant":
		p.parseClaude(raw.Type, raw.Message, lineNo, at, emit)
	}
}

// claudeMessage is the message of a Claude Code transcript line.
type claudeMessage struct {
	Content json.RawMessage `json:"content"`
}

// claudeBlock is one content block of a Claude Code message.
type claudeBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	Content   json.RawMessage `json:"content"`
	IsError   bool            `json:"is_error"`
}

// parseClaude handles Claude Code user and assistant lines: text blocks, tool_use calls, and tool_result
// blocks that resolve earlier calls.
func (p *transcriptParser) parseClaude(kind string, message json.RawMessage, lineNo int, at time.Time, emit func(transcriptEvent)) {
	var msg claudeMessage
	if err := json.Unmarshal(message, &msg); err != nil {
		return
	}
	if text, ok := jsonString(msg.Content); ok {
		if kind == "user" {
			emit(transcriptEvent{kind: eventUserText, line: lineNo, at: at, text: text})
		}
		return
	}
	var blocks []claudeBlock
	if err := json.Unmarshal(msg.Content, &blocks); err != nil {
		return
	}
	for _, b := range blocks {
		switch {
		case kind == "assistant" && b.Type == "tool_use":
			p.registerCall(b.ID, b.Name, b.Input)
		case kind == "user" && b.Type == "tool_result":
			p.resolve(b.ToolUseID, contentText(b.Content), b.IsError, lineNo, at, emit)
		case kind == "user" && b.Type == "text":
			emit(transcriptEvent{kind: eventUserText, line: lineNo, at: at, text: b.Text})
		}
	}
}

// registerCall records a shell or edit tool call under its ID so that its result can be matched later.
// Tool names are compared case-insensitively. Unknown tools are ignored.
func (p *transcriptParser) registerCall(id, name string, input json.RawMessage) {
	if id == "" {
		return
	}
	switch strings.ToLower(name) {
	case "bash", "shell", "exec_command", "shell_command":
		if cmd := commandFromInput(input); cmd != "" {
			p.pending[id] = pendingCall{bash: true, command: cmd}
		}
	case "edit", "multiedit", "write":
		if edits := editsFromInput(strings.ToLower(name), input); len(edits) > 0 {
			p.pending[id] = pendingCall{edits: edits}
		}
	}
}

// resolve matches a result to its pending call. A shell result becomes a bash event. An edit result
// becomes one edit event per file when the edit was applied.
func (p *transcriptParser) resolve(id, output string, isError bool, lineNo int, at time.Time, emit func(transcriptEvent)) {
	call, ok := p.pending[id]
	if !ok {
		return
	}
	delete(p.pending, id)
	if call.bash {
		emit(transcriptEvent{kind: eventBash, line: lineNo, at: at, command: call.command, output: output, failed: bashFailed(isError, output)})
		return
	}
	if isError {
		return
	}
	for _, e := range call.edits {
		emit(transcriptEvent{kind: eventEdit, line: lineNo, at: at, edit: e})
	}
}

// piMessage is the message of a Pi transcript line.
type piMessage struct {
	Role       string          `json:"role"`
	Content    json.RawMessage `json:"content"`
	ToolCallID string          `json:"toolCallId"`
	IsError    bool            `json:"isError"`
}

// piBlock is one content block of a Pi message.
type piBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

// parsePi handles Pi message lines: user text, assistant toolCall blocks, and toolResult messages that
// resolve earlier calls.
func (p *transcriptParser) parsePi(message json.RawMessage, lineNo int, at time.Time, emit func(transcriptEvent)) {
	var msg piMessage
	if err := json.Unmarshal(message, &msg); err != nil {
		return
	}
	switch msg.Role {
	case "user":
		if text, ok := jsonString(msg.Content); ok {
			emit(transcriptEvent{kind: eventUserText, line: lineNo, at: at, text: text})
			return
		}
		for _, b := range piBlocks(msg.Content) {
			if b.Type == "text" {
				emit(transcriptEvent{kind: eventUserText, line: lineNo, at: at, text: b.Text})
			}
		}
	case "assistant":
		for _, b := range piBlocks(msg.Content) {
			if b.Type == "toolCall" {
				p.registerCall(b.ID, b.Name, b.Arguments)
			}
		}
	case "toolResult":
		p.resolve(msg.ToolCallID, contentText(msg.Content), msg.IsError, lineNo, at, emit)
	}
}

// piBlocks decodes a Pi content array, returning nothing for a plain string or malformed content.
func piBlocks(raw json.RawMessage) []piBlock {
	var blocks []piBlock
	if err := json.Unmarshal(raw, &blocks); err != nil {
		return nil
	}
	return blocks
}

// codexPayload is the payload of a Codex rollout line.
type codexPayload struct {
	Type      string `json:"type"`
	Role      string `json:"role"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
	Input     string `json:"input"`
	CallID    string `json:"call_id"`
	Output    string `json:"output"`
	Message   string `json:"message"`
	Content   []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"content"`
}

// parseCodex handles Codex rollout payloads: user messages, shell and apply_patch calls with their
// outputs, and the custom apply_patch tool.
func (p *transcriptParser) parseCodex(raw json.RawMessage, lineNo int, at time.Time, emit func(transcriptEvent)) {
	var pl codexPayload
	if err := json.Unmarshal(raw, &pl); err != nil {
		return
	}
	switch pl.Type {
	case "user_message":
		emit(transcriptEvent{kind: eventUserText, line: lineNo, at: at, text: pl.Message})
	case "message":
		if pl.Role != "user" {
			return
		}
		for _, c := range pl.Content {
			if c.Text != "" {
				emit(transcriptEvent{kind: eventUserText, line: lineNo, at: at, text: c.Text})
			}
		}
	case "function_call":
		if cmd := codexCommand(pl.Arguments); cmd != "" {
			p.pending[pl.CallID] = pendingCall{bash: true, command: cmd}
		}
	case "function_call_output":
		call, ok := p.pending[pl.CallID]
		if !ok || !call.bash {
			return
		}
		output, exit := codexOutput(pl.Output)
		delete(p.pending, pl.CallID)
		failed := (exit != nil && *exit != 0) || (exit == nil && bashFailed(false, output))
		emit(transcriptEvent{kind: eventBash, line: lineNo, at: at, command: call.command, output: output, failed: failed})
	case "custom_tool_call":
		if pl.Name == "apply_patch" {
			p.pending[pl.CallID] = pendingCall{edits: parsePatch(pl.Input)}
		}
	case "custom_tool_call_output":
		call, ok := p.pending[pl.CallID]
		if !ok {
			return
		}
		delete(p.pending, pl.CallID)
		if patchFailed(pl.Output) {
			return
		}
		for _, e := range call.edits {
			emit(transcriptEvent{kind: eventEdit, line: lineNo, at: at, edit: e})
		}
	}
}

// codexCommand returns the shell command of a Codex function call. The arguments are JSON with the
// command as a string or an argv array, under "command" or "cmd". Argv forms run through a shell are
// reduced to the script.
func codexCommand(arguments string) string {
	var args struct {
		Command json.RawMessage `json:"command"`
		Cmd     string          `json:"cmd"`
	}
	if err := json.Unmarshal([]byte(arguments), &args); err != nil {
		return ""
	}
	if args.Cmd != "" {
		return args.Cmd
	}
	if s, ok := jsonString(args.Command); ok {
		return s
	}
	var argv []string
	if err := json.Unmarshal(args.Command, &argv); err != nil || len(argv) == 0 {
		return ""
	}
	if len(argv) >= 3 && (argv[0] == "bash" || argv[0] == "sh" || argv[0] == "zsh") && strings.HasPrefix(argv[1], "-") {
		return argv[len(argv)-1]
	}
	return strings.Join(argv, " ")
}

// codexOutput returns the text of a Codex function output and its exit code when the output wraps one
// in JSON metadata, or the exit line of plain text. exit is nil when no status is recorded.
func codexOutput(output string) (string, *int) {
	var wrapped struct {
		Output   string `json:"output"`
		Metadata struct {
			ExitCode *int `json:"exit_code"`
		} `json:"metadata"`
	}
	if strings.HasPrefix(strings.TrimSpace(output), "{") && json.Unmarshal([]byte(output), &wrapped) == nil && wrapped.Metadata.ExitCode != nil {
		return wrapped.Output, wrapped.Metadata.ExitCode
	}
	if m := reExitCode.FindStringSubmatch(output); m != nil {
		var code int
		if _, err := fmt.Sscanf(m[1], "%d", &code); err == nil {
			return output, &code
		}
	}
	return output, nil
}

// bashFailed reports whether a shell result failed: the tool flagged an error, or its output states a
// non-zero exit code.
func bashFailed(isError bool, output string) bool {
	if isError {
		return true
	}
	if m := reExitCode.FindStringSubmatch(output); m != nil {
		return m[1] != "0"
	}
	return false
}

// patchFailed reports whether an apply_patch output states that the patch did not apply.
func patchFailed(output string) bool {
	lower := strings.ToLower(strings.TrimSpace(output))
	return strings.HasPrefix(lower, "error") || strings.Contains(lower, "verification failed") || strings.HasPrefix(lower, "failed")
}

// parsePatch extracts one edit per file section of a Codex apply_patch body. Removed lines become the old
// text and added lines the new text. Added files have no old text.
func parsePatch(body string) []fileEdit {
	var edits []fileEdit
	var current *fileEdit
	var oldLines, newLines []string
	flush := func() {
		if current != nil {
			current.oldText = strings.Join(oldLines, "\n")
			current.newText = strings.Join(newLines, "\n")
			edits = append(edits, *current)
		}
		current, oldLines, newLines = nil, nil, nil
	}
	for line := range strings.SplitSeq(body, "\n") {
		switch {
		case strings.HasPrefix(line, "*** Update File: "), strings.HasPrefix(line, "*** Add File: "):
			flush()
			_, name, _ := strings.Cut(line, ": ")
			current = &fileEdit{file: strings.TrimSpace(name)}
		case strings.HasPrefix(line, "*** Delete File: "), strings.HasPrefix(line, "*** End Patch"), strings.HasPrefix(line, "*** Begin Patch"):
			flush()
		case current == nil:
		case strings.HasPrefix(line, "-") && !strings.HasPrefix(line, "---"):
			oldLines = append(oldLines, line[1:])
		case strings.HasPrefix(line, "+") && !strings.HasPrefix(line, "+++"):
			newLines = append(newLines, line[1:])
		}
	}
	flush()
	return edits
}

// commandFromInput returns the command of a shell tool input. Claude Code and Pi use a "command" string.
func commandFromInput(input json.RawMessage) string {
	var in struct {
		Command string `json:"command"`
		Cmd     string `json:"cmd"`
	}
	if err := json.Unmarshal(input, &in); err != nil {
		return ""
	}
	if in.Command != "" {
		return in.Command
	}
	return in.Cmd
}

// editsFromInput returns the file edits of a Claude Code or Pi edit tool input. Claude Code names the file
// file_path and uses old_string/new_string (MultiEdit carries an edits list); Pi names it path and uses
// oldText/newText. Write creates a file, so its old text is empty.
func editsFromInput(tool string, input json.RawMessage) []fileEdit {
	var in struct {
		FilePath  string `json:"file_path"`
		Path      string `json:"path"`
		OldString string `json:"old_string"`
		NewString string `json:"new_string"`
		OldText   string `json:"oldText"`
		NewText   string `json:"newText"`
		Content   string `json:"content"`
		Edits     []struct {
			OldString string `json:"old_string"`
			NewString string `json:"new_string"`
		} `json:"edits"`
	}
	if err := json.Unmarshal(input, &in); err != nil {
		return nil
	}
	file := in.FilePath
	if file == "" {
		file = in.Path
	}
	if file == "" {
		return nil
	}
	switch tool {
	case "write":
		return []fileEdit{{file: file, newText: in.Content}}
	case "multiedit":
		var edits []fileEdit
		for _, e := range in.Edits {
			edits = append(edits, fileEdit{file: file, oldText: e.OldString, newText: e.NewString})
		}
		return edits
	}
	oldText, newText := in.OldString, in.NewString
	if oldText == "" && newText == "" {
		oldText, newText = in.OldText, in.NewText
	}
	return []fileEdit{{file: file, oldText: oldText, newText: newText}}
}

// jsonString decodes raw as a JSON string.
func jsonString(raw json.RawMessage) (string, bool) {
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return "", false
	}
	return s, true
}

// contentText returns the text of a tool result, which is either a string or an array of text blocks.
func contentText(raw json.RawMessage) string {
	if s, ok := jsonString(raw); ok {
		return s
	}
	var blocks []struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &blocks); err != nil {
		return ""
	}
	parts := make([]string, 0, len(blocks))
	for _, b := range blocks {
		if b.Text != "" {
			parts = append(parts, b.Text)
		}
	}
	return strings.Join(parts, "\n")
}

// completedEpisode is one fail -> edit -> pass sequence ready to become a card.
type completedEpisode struct {
	failCommand string
	failOutput  string
	passCommand string
	passLine    int
	passAt      time.Time
	attempts    [][]fileEdit
	fix         []fileEdit
	corrections []string
}

// openEpisode is a command that has failed and not yet passed.
type openEpisode struct {
	failCommand string
	failOutput  string
	failures    int
	attempts    [][]fileEdit
	pending     []fileEdit
	corrections []string
}

// episodeMachine applies the mechanical episode rules to resolved events in transcript order. A command
// opens an episode on its first failure. Edits made after a failure are pending. The next failure of the
// same command turns the pending edits into a failed attempt. A pass closes the episode and emits it only
// when at least one edit happened after the last failure; a pass without an edit is a flaky run and is
// discarded.
type episodeMachine struct {
	open     map[string]*openEpisode
	episodes []completedEpisode
}

// newEpisodeMachine returns a machine with no open episodes.
func newEpisodeMachine() *episodeMachine {
	return &episodeMachine{open: make(map[string]*openEpisode)}
}

// consume applies one event to the machine.
func (m *episodeMachine) consume(ev transcriptEvent) {
	switch ev.kind {
	case eventBash:
		m.bash(ev)
	case eventEdit:
		for _, ep := range m.open {
			ep.pending = append(ep.pending, ev.edit)
		}
	case eventUserText:
		m.correction(ev.text)
	}
}

// bash applies a finished shell command to the episode of its normalized command.
func (m *episodeMachine) bash(ev transcriptEvent) {
	key := normalizeCommand(ev.command)
	if key == "" {
		return
	}
	ep := m.open[key]
	if ev.failed {
		if ep == nil {
			m.open[key] = &openEpisode{failCommand: ev.command, failOutput: ev.output, failures: 1}
			return
		}
		if len(ep.pending) > 0 {
			ep.attempts = append(ep.attempts, ep.pending)
		}
		ep.pending = nil
		ep.failures++
		ep.failCommand = ev.command
		ep.failOutput = ev.output
		return
	}
	if ep == nil {
		return
	}
	delete(m.open, key)
	if len(ep.pending) == 0 {
		return
	}
	m.episodes = append(m.episodes, completedEpisode{
		failCommand: ep.failCommand,
		failOutput:  ep.failOutput,
		passCommand: ev.command,
		passLine:    ev.line,
		passAt:      ev.at,
		attempts:    ep.attempts,
		fix:         ep.pending,
		corrections: ep.corrections,
	})
}

// correction keeps a verbatim user line written while an episode is open after a failure. Short lines
// and slash commands are not corrections.
func (m *episodeMachine) correction(text string) {
	line := firstLine(text)
	if len([]rune(line)) < minCorrectionRunes || strings.HasPrefix(line, "/") {
		return
	}
	line = truncateText(line, maxCorrectionRunes)
	for _, ep := range m.open {
		if ep.failures > 0 && len(ep.corrections) < maxCorrections && !slices.Contains(ep.corrections, line) {
			ep.corrections = append(ep.corrections, line)
		}
	}
}

// firstLine returns the first non-empty trimmed line of text.
func firstLine(text string) string {
	for line := range strings.SplitSeq(text, "\n") {
		if t := strings.TrimSpace(line); t != "" {
			return t
		}
	}
	return ""
}

// normalizeCommand returns the comparison key of a shell command: whitespace collapsed and a leading
// "cd <dir> &&" removed, so the same check run from different directories is one command.
func normalizeCommand(cmd string) string {
	c := strings.TrimSpace(cmd)
	if strings.HasPrefix(c, "cd ") {
		if _, rest, ok := strings.Cut(c, "&&"); ok {
			c = rest
		}
	}
	return strings.Join(strings.Fields(c), " ")
}

// episodeCard turns one completed episode into a mined card and its anchors. Edited files and the raise
// site are anchored only when they exist in the repository, so the card never anchors a path that a
// transcript merely mentioned.
func episodeCard(repoRoot, transcript string, ep completedEpisode) (model.Card, []model.Anchor) {
	sig := signature.Extract(signature.Input{RawOutput: ep.failOutput, RepoRoot: repoRoot})
	id := stableID("pat_", string(model.SourceSessionMine), transcript, fmt.Sprint(ep.passLine))

	files := editedFiles(repoRoot, ep.fix)
	raiseFile, _, _ := strings.Cut(sig.RaiseSite, ":")
	raiseFile, raiseOK := existingFile(repoRoot, raiseFile)

	var deadEnds []string
	for _, attempt := range ep.attempts {
		deadEnds = append(deadEnds, "tried "+describeEdits(attempt)+"; command still failed")
	}

	var rootParts []string
	if sig.RaiseSite != "" {
		rootParts = append(rootParts, "raise site "+sig.RaiseSite)
	}
	for _, c := range ep.corrections {
		rootParts = append(rootParts, "user correction: "+c)
	}

	card := model.Card{
		ID:     id,
		Tier:   model.TierMined,
		Source: model.SourceSessionMine,
		Title:  episodeTitle(ep.failCommand, sig.ErrorPattern),
		Signature: model.Signature{
			AlgoVersion:  model.SignatureAlgoVersion,
			FPApp:        sig.FPApp,
			FPAll:        sig.FPAll,
			DiagCode:     sig.DiagCode,
			ErrorPattern: sig.ErrorPattern,
			Category:     sig.Category,
			Files:        files,
			Symbols:      sig.Symbols,
		},
		RootCause:  strings.Join(rootParts, "; "),
		DeadEnds:   deadEnds,
		FixPattern: "fix: " + describeEdits(ep.fix),
		Verify:     model.Verify{Repro: strings.TrimSpace(ep.failCommand), Confirm: strings.TrimSpace(ep.passCommand)},
		Provenance: model.Provenance{
			Freshness: model.FreshnessFresh,
			CreatedAt: ep.passAt,
			UpdatedAt: ep.passAt,
		},
	}

	var anchors []model.Anchor
	for _, f := range files {
		anchors = append(anchors, model.Anchor{CardID: id, Role: model.AnchorFix, Path: f})
	}
	if raiseOK && !slices.Contains(files, raiseFile) {
		anchors = append(anchors, model.Anchor{CardID: id, Role: model.AnchorRaise, Path: raiseFile})
	}
	return card, anchors
}

// episodeTitle names the failing command and the first signature line of its failure.
func episodeTitle(command, errorPattern string) string {
	head := truncateText(strings.TrimSpace(command), maxCommandDescRunes)
	if errorPattern == "" {
		return head
	}
	return head + ": " + truncateText(errorPattern, maxCommandDescRunes)
}

// editedFiles returns the distinct repository files named by edits that exist in the repository.
func editedFiles(repoRoot string, edits []fileEdit) []string {
	var files []string
	for _, e := range edits {
		if rel, ok := existingFile(repoRoot, e.file); ok && !slices.Contains(files, rel) {
			files = append(files, rel)
		}
	}
	return files
}

// existingFile returns the repository-relative form of file and reports whether it names an existing
// regular file under repoRoot.
func existingFile(repoRoot, file string) (string, bool) {
	rel, ok := repoRelative(repoRoot, file)
	if !ok {
		return "", false
	}
	info, err := os.Stat(filepath.Join(repoRoot, filepath.FromSlash(rel)))
	if err != nil || !info.Mode().IsRegular() {
		return "", false
	}
	return rel, true
}

// repoRelative returns file as a clean slash-separated path inside repoRoot. Absolute paths are made
// relative to repoRoot; paths that are empty or escape the repository are rejected.
func repoRelative(repoRoot, file string) (string, bool) {
	p := strings.TrimSpace(file)
	if p == "" {
		return "", false
	}
	if filepath.IsAbs(p) {
		rel, err := filepath.Rel(repoRoot, p)
		if err != nil {
			return "", false
		}
		p = rel
	}
	cleaned := path.Clean(filepath.ToSlash(p))
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") || path.IsAbs(cleaned) {
		return "", false
	}
	return cleaned, true
}

// describeEdits renders edits as "edit <file>: <old> -> <new>" entries joined by "; ", each side cut
// to maxEditRunes and the whole text to maxDescribeRunes. A write without old text reads as a creation.
func describeEdits(edits []fileEdit) string {
	parts := make([]string, 0, len(edits))
	for _, e := range edits {
		newText := squash(e.newText, maxEditRunes)
		if e.oldText == "" {
			parts = append(parts, fmt.Sprintf("write %s: %s", e.file, newText))
			continue
		}
		parts = append(parts, fmt.Sprintf("edit %s: %s -> %s", e.file, squash(e.oldText, maxEditRunes), newText))
	}
	return truncateText(strings.Join(parts, "; "), maxDescribeRunes)
}

// squash collapses whitespace runs in s to single spaces and cuts the result to limit runes.
func squash(s string, limit int) string {
	return truncateText(strings.Join(strings.Fields(s), " "), limit)
}
