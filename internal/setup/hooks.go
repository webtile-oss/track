package setup

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"

	"github.com/webtile-oss/track/internal/brand"
)

// hooksOn is the Options.Hooks value that wires the silent PreToolUse, PostToolUse, and PostToolUseFailure hooks.
const hooksOn = "on"

// jsonHookHarness describes a harness whose hooks live in a JSON settings file that uses the Claude Code
// schema: an object from event name to matcher groups, each group holding handler commands.
type jsonHookHarness struct {
	// name is the --harness value and the argument passed to "webtile-track hook".
	name string
	// bin is the harness executable, used to tell whether the harness is installed.
	bin string
	// envDirVar optionally names an environment variable that overrides the harness config dir.
	envDirVar string
	// dir and file locate the settings file under the user's home directory.
	dir  string
	file string
	// namedKey selects Antigravity's named-hook schema (top-level key -> {event: [groups]}) when non-empty.
	namedKey string
	// preMatcher and postMatcher filter tool names for the PreToolUse and PostToolUse events.
	preMatcher  string
	postMatcher string
	// failureMatcher filters tool names for PostToolUseFailure, the event that Claude Code fires instead of
	// PostToolUse when a tool call fails, and adds a handler for it when non-empty.
	failureMatcher string
	// preInvokeTimeout adds a flat PreInvocation handler with this timeout when > 0 (Antigravity hooks.json).
	preInvokeTimeout int
	// timeout optionally sets handler timeout seconds.
	timeout int
	// note is an extra step the user must take in the harness after setup writes the hooks.
	note string
}

// jsonHookHarnesses lists the harnesses whose documented hook settings setup writes.
var jsonHookHarnesses = []jsonHookHarness{
	{
		name:        "claude",
		bin:         "claude",
		envDirVar:   "CLAUDE_CONFIG_DIR",
		dir:         ".claude",
		file:        "settings.json",
		preMatcher:  "Edit|Write|MultiEdit|NotebookEdit",
		postMatcher: "Bash|Edit|Write|MultiEdit|NotebookEdit",
		// A Bash command that exits non-zero fires PostToolUseFailure and never PostToolUse.
		failureMatcher: "Bash",
		timeout:        10,
	},
	{
		name:             "agy",
		bin:              "agy",
		dir:              filepath.Join(".gemini", "config"),
		file:             "hooks.json",
		namedKey:         brand.BinaryName,
		preMatcher:       "edit_file|write_file|edit_notebook|write_to_file|replace_file_content|multi_replace_file_content",
		postMatcher:      "run_command|edit_file|write_file|edit_notebook|write_to_file|replace_file_content|multi_replace_file_content",
		preInvokeTimeout: 5,
		timeout:          10,
	},
	{
		name:        "codex",
		bin:         "codex",
		envDirVar:   "CODEX_HOME",
		dir:         ".codex",
		file:        "hooks.json",
		preMatcher:  "apply_patch|Edit|Write",
		postMatcher: "Bash|apply_patch|Edit|Write",
		note:        "Codex asks you to review the new hook in its /hooks menu before it first runs",
	},
}

// manualHookHarnesses are harnesses whose hook settings setup does not write. Setup prints the commands to
// wire by hand instead.
var manualHookHarnesses = []string{"opencode"}

// hookEntry is one handler that setup manages: a command under one event (grouped with matcher, or flat when flat=true).
type hookEntry struct {
	event   string
	matcher string
	command string
	flat    bool
	timeout int
}

// harnessSelected reports whether the harness named name is among tools.
func harnessSelected(tools []setupTool, name string) bool {
	for _, tool := range tools {
		if tool.name == name {
			return true
		}
	}
	return false
}

// planHooks plans silent-hook wiring for the selected harnesses. With wire set it plans the hooks and
// managed Pi extension to add and prints the commands for harnesses setup cannot write, skipping any
// harness that setup skipped. With wire unset it plans the removal of the hooks and extension setup owns.
func (r setupRun) planHooks(tools []setupTool, skipped map[string]bool, wire bool) []setupPlan {
	var plans []setupPlan
	for _, h := range jsonHookHarnesses {
		if harnessSelected(tools, h.name) {
			plans = append(plans, r.planJSONHook(h, wire, skipped[h.name]))
		}
	}
	if harnessSelected(tools, "pi") {
		plans = append(plans, r.planPiExtension(wire, skipped["pi"]))
	}
	if wire {
		for _, name := range manualHookHarnesses {
			if harnessSelected(tools, name) {
				if skipped[name] {
					plans = append(plans, setupPlan{
						label:  harnessLabel(name) + " hooks",
						state:  setupSkipped,
						detail: name + " is not installed",
					})
					continue
				}
				plans = append(plans, r.manualHookPlan(name))
			}
		}
	}
	return plans
}

// planJSONHook plans the webtile-track handlers in one harness's JSON settings file. Entries that setup does
// not own are never changed.
func (r setupRun) planJSONHook(h jsonHookHarness, wire, skipped bool) setupPlan {
	p := setupPlan{label: harnessLabel(h.name) + " hooks"}
	if wire && skipped {
		p.state = setupSkipped
		p.detail = h.bin + " is not installed"
		return p
	}
	dir := ""
	if h.envDirVar != "" {
		dir = r.envConfigDir(h.envDirVar)
	}
	if dir == "" {
		if r.env.Home == "" {
			p.state = setupSkipped
			p.detail = "the home directory is unknown, so " + h.file + " cannot be found"
			return p
		}
		dir = filepath.Join(r.env.Home, h.dir)
	}
	path := filepath.Join(dir, h.file)
	file, err := loadJSONDoc(path)
	if err != nil {
		return failedPlan(p, err.Error())
	}
	var desired []hookEntry
	if wire {
		desired, err = h.entries(r.command)
		if err != nil {
			return failedPlan(p, err.Error())
		}
	}
	next, shifted, err := h.applyOwned(file.doc, desired)
	if err != nil {
		return failedPlan(p, err.Error())
	}
	if reflect.DeepEqual(file.doc, next) {
		p.state = setupUnchanged
		if wire {
			p.detail = "already wired in " + path + ", not touched"
		} else {
			p.detail = "not added, nothing to remove"
		}
		return p
	}
	removedOnly, _, err := h.applyOwned(file.doc, nil)
	if err != nil {
		return failedPlan(p, err.Error())
	}
	hadOwned := !reflect.DeepEqual(file.doc, removedOnly)

	p.state = setupChange
	p.detail = path
	switch {
	case !wire:
		p.verb = "remove"
	case hadOwned:
		p.verb = "update"
	default:
		p.verb = "add"
	}
	if wire && h.note != "" {
		p.detail = path + "; " + h.note
	}
	if !wire && h.name == "codex" && shifted {
		p.notes = append(p.notes, "removing "+brand.BinaryName+" hooks shifts later entries in "+path+"; Codex tracks hook approvals by array index in [hooks.state], so review and re-approve remaining hooks in /hooks")
	}
	show := "write " + brand.BinaryName + " hooks to " + path
	if !wire {
		show = "remove " + brand.BinaryName + " hooks from " + path
	}
	p.steps = []setupStep{r.jsonHookStep(h, path, desired, show)}
	return p
}

// jsonHookStep returns the setupStep that replaces the webtile-track handlers in the JSON file at path with
// desired. An empty desired list removes them. The file is reloaded first so the edit starts from current content.
func (r setupRun) jsonHookStep(h jsonHookHarness, path string, desired []hookEntry, show string) setupStep {
	now := r.env.now()
	return setupStep{
		show: show,
		run: func(context.Context) error {
			current, err := loadJSONDoc(path)
			if err != nil {
				return err
			}
			withoutOwned, _, err := h.applyOwned(current.doc, nil)
			if err != nil {
				return err
			}
			// What this setup run writes, applied to the current file, tells whether the file's own entries are
			// exactly setup's (see onlySetupContent). It is computed for undo too, where desired is empty. When the
			// entries cannot be built (a command that cannot be quoted), the file keeps its backup and undo still runs.
			ownedOnly := isEmptyContainer(current.doc)
			if entries, err := h.entries(r.command); err == nil {
				withSetup, _, err := h.applyOwned(current.doc, entries)
				if err != nil {
					return err
				}
				ownedOnly = onlySetupContent(current.doc, withoutOwned, withSetup)
			}
			updated, _, err := h.applyOwned(current.doc, desired)
			if err != nil {
				return err
			}
			current.doc = updated
			_, err = current.save(now, ownedOnly)
			return err
		},
	}
}

func (h jsonHookHarness) applyOwned(doc map[string]any, desired []hookEntry) (map[string]any, bool, error) {
	if h.namedKey != "" {
		out, err := withOwnedNamedHooks(doc, h.namedKey, desired, h.timeout)
		return out, false, err
	}
	return withOwnedHooks(doc, desired)
}

// entries returns the PreToolUse, PostToolUse, and optional PostToolUseFailure and PreInvocation handlers that run
// command for this harness.
func (h jsonHookHarness) entries(command string) ([]hookEntry, error) {
	pre, err := hookCommand(command, h.name, "pre")
	if err != nil {
		return nil, err
	}
	post, err := hookCommand(command, h.name, "post")
	if err != nil {
		return nil, err
	}
	out := []hookEntry{
		{event: "PreToolUse", matcher: h.preMatcher, command: pre, timeout: h.timeout},
		{event: "PostToolUse", matcher: h.postMatcher, command: post, timeout: h.timeout},
	}
	if h.failureMatcher != "" {
		out = append(out, hookEntry{event: "PostToolUseFailure", matcher: h.failureMatcher, command: post, timeout: h.timeout})
	}
	if h.preInvokeTimeout > 0 {
		preInvoke, err := hookCommand(command, h.name, "pre-invoke")
		if err != nil {
			return nil, err
		}
		out = append(out, hookEntry{
			event:   "PreInvocation",
			command: preInvoke,
			flat:    true,
			timeout: h.preInvokeTimeout,
		})
	}
	return out, nil
}

// manualHookPlan prints the hook commands for a harness whose hook settings setup does not write.
func (r setupRun) manualHookPlan(name string) setupPlan {
	p := setupPlan{label: harnessLabel(name) + " hooks", state: setupManual}
	pre, err := hookCommand(r.command, name, "pre")
	if err != nil {
		return failedPlan(p, err.Error())
	}
	post, err := hookCommand(r.command, name, "post")
	if err != nil {
		return failedPlan(p, err.Error())
	}
	p.detail = "setup does not write " + name + "'s hook settings; after tool calls, run " + pre + " and " + post + " from its hook configuration"
	return p
}

// hookCommand returns the shell command that runs the silent hook of harness for phase ("pre" or "post").
func hookCommand(command, harness, phase string) (string, error) {
	program := command
	if command != setupBareCommand {
		quoted, ok := setupQuoteShellArg(command, runtime.GOOS)
		if !ok {
			return "", fmt.Errorf("the binary path %q has a double quote, which a hook command cannot quote", command)
		}
		program = quoted
	}
	return program + " hook --harness " + harness + " --phase " + phase, nil
}

// ownedHookCommand reports whether a hook command was written by webtile-track setup: a webtile-track program,
// with or without the Windows .exe suffix, followed by the "hook --harness" arguments.
func ownedHookCommand(command string) bool {
	head, _, found := strings.Cut(command, " hook --harness ")
	if !found {
		return false
	}
	return strings.TrimSuffix(programBase(strings.Trim(head, `"'`)), ".exe") == brand.BinaryName
}

// programBase returns the last path element of program, splitting on both slash styles.
func programBase(program string) string {
	if i := strings.LastIndexAny(program, `/\`); i >= 0 {
		return program[i+1:]
	}
	return program
}

// isOwnedHandler reports whether one JSON hook handler is a command that setup wrote.
func isOwnedHandler(handler any) bool {
	obj, ok := handler.(map[string]any)
	if !ok || obj["type"] != "command" {
		return false
	}
	command, ok := obj["command"].(string)
	return ok && ownedHookCommand(command)
}

// hookObjectField returns doc[key] as an object, or an empty object when the key is absent or null.
func hookObjectField(doc map[string]any, key string) (map[string]any, error) {
	raw, ok := doc[key]
	if !ok || raw == nil {
		return map[string]any{}, nil
	}
	obj, ok := raw.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s is not a JSON object; setup changed nothing", key)
	}
	return obj, nil
}

func buildHookHandler(want hookEntry, defaultTimeout int) map[string]any {
	handler := map[string]any{"type": "command", "command": want.command}
	effTimeout := want.timeout
	if effTimeout <= 0 {
		effTimeout = defaultTimeout
	}
	if effTimeout > 0 {
		handler["timeout"] = json.Number(strconv.Itoa(effTimeout))
	}
	return handler
}

func buildHookGroup(want hookEntry, defaultTimeout int) any {
	handler := buildHookHandler(want, defaultTimeout)
	if want.flat {
		return handler
	}
	return map[string]any{
		"matcher": want.matcher,
		"hooks":   []any{handler},
	}
}

// withOwnedHooks updates or removes webtile-track entries in doc.hooks while preserving the array slot
// index of any existing owned group so other tools' indices (and Codex [hooks.state] hashes) remain
// stable across updates. It reports shifted=true when removing an owned group shifts at least one
// subsequent non-owned group to a lower index.
func withOwnedHooks(doc map[string]any, desired []hookEntry) (map[string]any, bool, error) {
	out, err := cloneDoc(doc)
	if err != nil {
		return nil, false, err
	}
	hooks, err := hookObjectField(out, "hooks")
	if err != nil {
		return nil, false, err
	}
	desiredByEvent := make(map[string][]hookEntry, len(desired))
	var desiredOrder []string
	for _, w := range desired {
		if _, seen := desiredByEvent[w.event]; !seen {
			desiredOrder = append(desiredOrder, w.event)
		}
		desiredByEvent[w.event] = append(desiredByEvent[w.event], w)
	}

	anyRemoved := false
	shifted := false
	placedEvents := make(map[string]bool, len(desiredByEvent))

	for event, raw := range hooks {
		groups, ok := raw.([]any)
		if !ok {
			return nil, false, fmt.Errorf("hooks.%s is not a JSON array; setup changed nothing", event)
		}
		wantForEvent := desiredByEvent[event]
		kept := make([]any, 0, len(groups)+len(wantForEvent))
		removed := false
		removedSlotBeforeNonOwned := false
		sawRemovedGroup := false

		for _, item := range groups {
			group, ok := item.(map[string]any)
			if !ok {
				if sawRemovedGroup {
					removedSlotBeforeNonOwned = true
				}
				kept = append(kept, item)
				continue
			}
			handlers, ok := group["hooks"].([]any)
			if !ok {
				if sawRemovedGroup {
					removedSlotBeforeNonOwned = true
				}
				kept = append(kept, group)
				continue
			}
			remaining := make([]any, 0, len(handlers))
			for _, handler := range handlers {
				if !isOwnedHandler(handler) {
					remaining = append(remaining, handler)
				}
			}
			if len(remaining) == len(handlers) {
				if sawRemovedGroup {
					removedSlotBeforeNonOwned = true
				}
				kept = append(kept, group)
				continue
			}
			removed = true
			if len(remaining) == 0 {
				// Purely owned group: replace in-place at its original slot when updating.
				if len(wantForEvent) > 0 && !placedEvents[event] {
					for _, w := range wantForEvent {
						kept = append(kept, buildHookGroup(w, 0))
					}
					placedEvents[event] = true
				} else {
					sawRemovedGroup = true
				}
				continue
			}
			// Mixed group: keep non-owned handlers in place.
			group["hooks"] = remaining
			kept = append(kept, group)
		}
		if removedSlotBeforeNonOwned {
			shifted = true
		}
		if !removed {
			continue
		}
		anyRemoved = true
		if len(kept) == 0 {
			delete(hooks, event)
			continue
		}
		hooks[event] = kept
	}

	for _, event := range desiredOrder {
		if placedEvents[event] {
			continue
		}
		existing, _ := hooks[event].([]any)
		for _, want := range desiredByEvent[event] {
			existing = append(existing, buildHookGroup(want, 0))
		}
		hooks[event] = existing
	}

	switch {
	case len(hooks) > 0:
		out["hooks"] = hooks
	case anyRemoved:
		delete(out, "hooks")
	}
	return out, shifted, nil
}

// withOwnedNamedHooks updates a top-level named-hook entry (Antigravity hooks.json format:
// {"<namedKey>": {"PreToolUse": [...], "PostToolUse": [...]}}) while preserving existing slot order
// and leaving every other top-level named hook untouched. Removing all owned handlers deletes the
// namedKey entry even if only an "enabled" metadata flag remains.
func withOwnedNamedHooks(doc map[string]any, namedKey string, desired []hookEntry, timeout int) (map[string]any, error) {
	out, err := cloneDoc(doc)
	if err != nil {
		return nil, err
	}
	entry, err := hookObjectField(out, namedKey)
	if err != nil {
		return nil, err
	}
	desiredByEvent := make(map[string][]hookEntry, len(desired))
	var desiredOrder []string
	for _, w := range desired {
		if _, seen := desiredByEvent[w.event]; !seen {
			desiredOrder = append(desiredOrder, w.event)
		}
		desiredByEvent[w.event] = append(desiredByEvent[w.event], w)
	}

	anyRemoved := false
	placedEvents := make(map[string]bool, len(desiredByEvent))

	for event, raw := range entry {
		if event == "enabled" {
			continue
		}
		groups, ok := raw.([]any)
		if !ok {
			return nil, fmt.Errorf("%s.%s is not a JSON array; setup changed nothing", namedKey, event)
		}
		wantForEvent := desiredByEvent[event]
		kept := make([]any, 0, len(groups)+len(wantForEvent))
		removed := false
		for _, item := range groups {
			if isOwnedHandler(item) {
				removed = true
				if len(wantForEvent) > 0 && !placedEvents[event] {
					for _, w := range wantForEvent {
						kept = append(kept, buildHookGroup(w, timeout))
					}
					placedEvents[event] = true
				}
				continue
			}
			group, ok := item.(map[string]any)
			if !ok {
				kept = append(kept, item)
				continue
			}
			handlers, ok := group["hooks"].([]any)
			if !ok {
				kept = append(kept, group)
				continue
			}
			remaining := make([]any, 0, len(handlers))
			for _, handler := range handlers {
				if !isOwnedHandler(handler) {
					remaining = append(remaining, handler)
				}
			}
			if len(remaining) == len(handlers) {
				kept = append(kept, group)
				continue
			}
			removed = true
			if len(remaining) == 0 {
				if len(wantForEvent) > 0 && !placedEvents[event] {
					for _, w := range wantForEvent {
						kept = append(kept, buildHookGroup(w, timeout))
					}
					placedEvents[event] = true
				}
				continue
			}
			group["hooks"] = remaining
			kept = append(kept, group)
		}
		if !removed {
			continue
		}
		anyRemoved = true
		if len(kept) == 0 {
			delete(entry, event)
			continue
		}
		entry[event] = kept
	}

	for _, event := range desiredOrder {
		if placedEvents[event] {
			continue
		}
		existing, _ := entry[event].([]any)
		for _, want := range desiredByEvent[event] {
			existing = append(existing, buildHookGroup(want, timeout))
		}
		entry[event] = existing
	}

	hasNonMetadata := false
	for k := range entry {
		if k != "enabled" {
			hasNonMetadata = true
			break
		}
	}
	switch {
	case hasNonMetadata:
		out[namedKey] = entry
	case anyRemoved:
		delete(out, namedKey)
	case len(entry) > 0:
		out[namedKey] = entry
	}
	return out, nil
}
