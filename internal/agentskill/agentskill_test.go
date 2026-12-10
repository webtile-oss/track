package agentskill

import (
	"bytes"
	"io/fs"
	"strings"
	"testing"
)

func TestSkillNameAndFileName(t *testing.T) {
	t.Parallel()
	if got := SkillName(); got != "webtile-track" {
		t.Fatalf("SkillName() = %q, want webtile-track", got)
	}
	if FileName != "SKILL.md" {
		t.Fatalf("FileName = %q, want SKILL.md", FileName)
	}
}

func TestSkillFSHoldsOnlySkillFolder(t *testing.T) {
	t.Parallel()
	data, err := fs.ReadFile(SkillFS(), SkillName()+"/"+FileName)
	if err != nil {
		t.Fatalf("read embedded skill: %v", err)
	}
	if !bytes.Equal(data, Markdown()) {
		t.Fatal("SkillFS content differs from Markdown()")
	}
}

func TestMarkdownFrontmatterAndTools(t *testing.T) {
	t.Parallel()
	md := string(Markdown())
	if !strings.HasPrefix(md, "---\nname: webtile-track\n") {
		t.Fatalf("frontmatter must name the skill webtile-track, got prefix %q", md[:min(len(md), 40)])
	}
	for _, tool := range []string{"`lookup`", "`record`", "`feedback`", "`inspect`", "`precheck`"} {
		if !strings.Contains(md, tool) {
			t.Errorf("SKILL.md does not mention tool %s", tool)
		}
	}
	for _, phrase := range []string{
		"advisory: true",
		"executed_by_server: false",
		"`found`",
		"`none`",
		"`unknown`",
		"Do not read `none` as proof",
	} {
		if !strings.Contains(md, phrase) {
			t.Errorf("SKILL.md missing required guidance %q", phrase)
		}
	}
}

func TestRenderDefaultMatchesMarkdown(t *testing.T) {
	t.Parallel()
	for _, command := range []string{"", "webtile-track"} {
		got := Render(command)
		if !bytes.Equal(got, Markdown()) {
			t.Fatalf("Render(%q) changed the canonical content", command)
		}
		if strings.Contains(string(got), "On this machine, run it as") {
			t.Fatalf("Render(%q) added an absolute-path note", command)
		}
	}
}

func TestRenderAbsoluteCommandAddsNote(t *testing.T) {
	t.Parallel()
	custom := Render("/opt/bin/webtile-track")
	if !Managed(custom) {
		t.Fatal("custom rendered SKILL.md should stay Managed")
	}
	if !bytes.Contains(custom, []byte("`/opt/bin/webtile-track`")) {
		t.Fatalf("custom path note missing from rendered skill")
	}
	if strings.Count(string(custom), "# Webtile Track\n\n") != 1 {
		t.Fatal("heading must stay unique after the note")
	}
}

func TestRenderCommandWithBacktickUsesDoubleQuotes(t *testing.T) {
	t.Parallel()
	got := string(Render("/opt/`odd`/webtile-track"))
	if !strings.Contains(got, `"/opt/`+"`odd`"+`/webtile-track"`) {
		t.Fatal("command containing a backtick must be quoted with double quotes")
	}
}

func TestManagedDetection(t *testing.T) {
	t.Parallel()
	if !Managed(Markdown()) {
		t.Fatal("canonical SKILL.md should be Managed")
	}
	if Managed([]byte("# User custom skill\n")) {
		t.Fatal("unmarked file should not be Managed")
	}
	late := append(bytes.Repeat([]byte("x\n"), 3000), Markdown()...)
	if Managed(late) {
		t.Fatal("marker beyond the scan window should not count")
	}
	if Managed([]byte("<!-- webtile-focus:managed v1 -->\n")) {
		t.Fatal("a sibling product marker must not count as webtile-track")
	}
}
