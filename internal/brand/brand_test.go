package brand

import (
	"path/filepath"
	"testing"
)

func TestCatalogAndIdentity(t *testing.T) {
	cat := Catalog()
	if len(cat) != 4 {
		t.Fatalf("expected 4 catalog products, got %d", len(cat))
	}
	seenPorts := map[int]string{}
	for _, p := range cat {
		if prev, dup := seenPorts[p.DefaultPort]; dup {
			t.Fatalf("duplicate port %d for %s and %s", p.DefaultPort, prev, p.ID)
		}
		seenPorts[p.DefaultPort] = p.ID
	}
	if MCPServerName() != "webtile-track" {
		t.Fatalf("unexpected MCPServerName: %q", MCPServerName())
	}
	if EnvVar("AUTH_TOKEN") != "WEBTILE_TRACK_AUTH_TOKEN" {
		t.Fatalf("unexpected EnvVar: %q", EnvVar("AUTH_TOKEN"))
	}
	if ToolTitle("Lookup") != "Webtile Track Lookup" {
		t.Fatalf("unexpected ToolTitle: %q", ToolTitle("Lookup"))
	}
	wantDir := filepath.Join("/base", "webtile", "track", "repos")
	if got := DirPath("/base", "repos"); got != wantDir {
		t.Fatalf("DirPath = %q, want %q", got, wantDir)
	}
}
