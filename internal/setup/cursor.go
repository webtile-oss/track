package setup

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
)

// cursorMCPPath returns the Cursor MCP configuration file under home.
func cursorMCPPath(home string) string {
	return filepath.Join(home, ".cursor", "mcp.json")
}

// cursorEntry builds the mcpServers entry that starts webtile-track for command.
func cursorEntry(command string) map[string]any {
	return map[string]any{"command": command, "args": []any{setupMCPArg}}
}

// serverRegistered reports whether doc's mcpServers object holds setupServerName.
func serverRegistered(doc map[string]any) (bool, error) {
	servers, err := jsonObjectField(doc, "mcpServers")
	if err != nil {
		return false, err
	}
	_, ok := servers[setupServerName]
	return ok, nil
}

// withMCPServer returns a copy of doc with mcpServers[setupServerName] set to entry, or removed when entry is
// nil. Every other key of doc is kept.
func withMCPServer(doc map[string]any, entry map[string]any) (map[string]any, error) {
	out, err := cloneDoc(doc)
	if err != nil {
		return nil, err
	}
	servers, err := jsonObjectField(out, "mcpServers")
	if err != nil {
		return nil, err
	}
	if entry == nil {
		delete(servers, setupServerName)
	} else {
		servers[setupServerName] = entry
	}
	out["mcpServers"] = servers
	return out, nil
}

// planCursor plans the Cursor ~/.cursor/mcp.json registration. Cursor has no CLI, so setup edits the file
// directly, and only when the ~/.cursor folder already exists and is not a symlink.
func (r setupRun) planCursor(tool setupTool) setupPlan {
	p := setupPlan{label: tool.label, next: tool.next}
	if h := r.scan.Harness("cursor"); h != nil {
		p.notes = planNotes(h)
	}
	if r.env.Home == "" {
		p.state = setupSkipped
		p.detail = tool.bin + " is not on PATH and the home directory is unknown, so the Cursor configuration cannot be found"
		return p
	}
	dir := filepath.Join(r.env.Home, ".cursor")
	if info, err := os.Lstat(dir); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return failedPlan(p, fmt.Sprintf("refusing symlink directory %s", dir))
		}
		if !info.IsDir() {
			return failedPlan(p, fmt.Sprintf("%s is not a directory", dir))
		}
	} else {
		p.state = setupSkipped
		p.detail = tool.bin + " is not on PATH and " + dir + " does not exist"
		return p
	}
	path := cursorMCPPath(r.env.Home)
	file, err := loadJSONDoc(path)
	if err != nil {
		return failedPlan(p, err.Error())
	}
	registered, err := serverRegistered(file.doc)
	if err != nil {
		return failedPlan(p, err.Error())
	}
	if r.undo {
		if !registered {
			p.state = setupUnchanged
			p.detail = "not added, nothing to remove"
			return p
		}
		p.state, p.verb = setupChange, "remove"
		p.detail = path
		p.steps = []setupStep{r.jsonServerStep(path, nil, "remove "+setupServerName+" from "+path)}
		return p
	}
	if registered {
		if h := r.scan.Harness("cursor"); h != nil {
			if reason := brokenEntryReason(h.User(), r.env.goos()); reason != "" {
				p.state, p.verb = setupChange, "update"
				p.detail = "the registered entry in " + path + " is replaced: " + reason
				p.steps = []setupStep{r.jsonServerStep(path, cursorEntry(r.command), "update "+setupServerName+" in "+path)}
				return p
			}
		}
		p.state = setupUnchanged
		p.detail = "already added to " + path + ", not touched"
		return p
	}
	p.state, p.verb = setupChange, "add"
	p.detail = path
	p.steps = []setupStep{r.jsonServerStep(path, cursorEntry(r.command), "add "+setupServerName+" to "+path)}
	return p
}

// jsonServerStep returns the setupStep that sets (entry non-nil) or removes (entry nil) the webtile-track
// server in the JSON file at path, reloading the file first so the edit starts from the current content.
func (r setupRun) jsonServerStep(path string, entry map[string]any, show string) setupStep {
	now := r.env.now()
	return setupStep{
		show: show,
		run: func(context.Context) error {
			current, err := loadJSONDoc(path)
			if err != nil {
				return err
			}
			withoutOwned, err := withMCPServer(current.doc, nil)
			if err != nil {
				return err
			}
			withSetup, err := withMCPServer(current.doc, cursorEntry(r.command))
			if err != nil {
				return err
			}
			updated, err := withMCPServer(current.doc, entry)
			if err != nil {
				return err
			}
			ownedOnly := onlySetupContent(current.doc, withoutOwned, withSetup)
			current.doc = updated
			_, err = current.save(now, ownedOnly)
			return err
		},
	}
}
