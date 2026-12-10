// Package agentskill holds the agent skill (SKILL.md) that "webtile-track setup" installs for coding
// agents, so an agent knows when to call the webtile-track MCP tools and how to treat their advisory
// output.
package agentskill

import (
	"bytes"
	"embed"
	"io/fs"
	"strings"

	"github.com/webtile-oss/track/internal/brand"
)

// skillDir is the embedded folder that holds the skill, named after the skill.
const skillDir = "webtile-track"

// FileName is the exact skill filename agents discover.
const FileName = "SKILL.md"

// markerPrefix identifies a SKILL.md managed by webtile-track setup.
const markerPrefix = "<!-- webtile-track:managed "

// markerWindow bounds how far into a file the managed marker is searched.
const markerWindow = 4096

// title is the heading after which Render inserts the absolute-command note.
const title = "# Webtile Track\n\n"

//go:embed webtile-track
var skillTree embed.FS

//go:embed webtile-track/SKILL.md
var skillSource string

// SkillName returns the skill and folder name in a skills directory ("webtile-track").
func SkillName() string {
	return skillDir
}

// SkillFS returns the read-only filesystem holding the skill folder. Its only file is
// webtile-track/SKILL.md, so a copy keeps the folder name that agents expect.
func SkillFS() fs.FS {
	return skillTree
}

// Markdown returns the canonical embedded SKILL.md content, as setup writes it when webtile-track is
// on PATH.
func Markdown() []byte {
	return []byte(skillSource)
}

// Render returns the SKILL.md for a machine where command invokes webtile-track. An empty command or
// the bare binary name returns Markdown unchanged; any other command adds a note naming it.
func Render(command string) []byte {
	if command == "" || command == brand.BinaryName {
		return Markdown()
	}
	quoted := "`" + command + "`"
	if strings.Contains(command, "`") {
		quoted = `"` + command + `"`
	}
	note := "On this machine, run it as " + quoted + ": `" + brand.BinaryName + "` is not on PATH as this command. " +
		"Use that path wherever this file says `" + brand.BinaryName + "`.\n\n"
	i := strings.Index(skillSource, title)
	if i < 0 {
		return Markdown()
	}
	cut := i + len(title)
	return []byte(skillSource[:cut] + note + skillSource[cut:])
}

// Managed reports whether data carries the setup-managed marker line near the top of the file.
func Managed(data []byte) bool {
	if len(data) > markerWindow {
		data = data[:markerWindow]
	}
	for line := range bytes.SplitSeq(data, []byte("\n")) {
		if bytes.HasPrefix(bytes.TrimSpace(line), []byte(markerPrefix)) {
			return true
		}
	}
	return false
}
