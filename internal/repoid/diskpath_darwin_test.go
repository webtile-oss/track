//go:build darwin

package repoid

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// caseInsensitive reports whether the volume under dir treats names that differ only in case as one entry.
func caseInsensitive(t *testing.T, dir string) bool {
	t.Helper()
	probe := filepath.Join(dir, "CaseProbe")
	if err := os.WriteFile(probe, nil, 0o600); err != nil {
		t.Fatalf("write probe: %v", err)
	}
	_, err := os.Stat(filepath.Join(dir, "caseprobe"))
	return err == nil
}

func TestCanonicalDiskPathSpellsEveryCaseOfADirectoryTheSame(t *testing.T) {
	base := t.TempDir()
	if !caseInsensitive(t, base) {
		t.Skip("the temporary directory is on a case-sensitive volume")
	}
	repo := filepath.Join(base, "myRepo", "Sub")
	if err := os.MkdirAll(repo, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	want := CanonicalDiskPath(repo)
	for _, spelling := range []string{
		filepath.Join(base, "MYREPO", "SUB"),
		filepath.Join(base, "myrepo", "sub"),
		filepath.Join(base, "MyRepo", "Sub"),
	} {
		if got := CanonicalDiskPath(spelling); got != want {
			t.Errorf("CanonicalDiskPath(%q) = %q, want %q", spelling, got, want)
		}
	}
	if !strings.HasSuffix(want, filepath.Join("myRepo", "Sub")) {
		t.Fatalf("canonical path %q does not keep the stored spelling myRepo/Sub", want)
	}
}

func TestCanonicalDiskPathKeepsTheMissingPartAsGiven(t *testing.T) {
	base := t.TempDir()
	if err := os.MkdirAll(filepath.Join(base, "myRepo"), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	got := CanonicalDiskPath(filepath.Join(base, "myRepo", "NotThere", "File.go"))
	if !strings.HasSuffix(got, filepath.Join("myRepo", "NotThere", "File.go")) {
		t.Fatalf("CanonicalDiskPath of a missing file = %q, want the stored directory plus the name as given", got)
	}
}

func TestResolveGivesOneIdentityToEveryCaseOfAWorkspaceOnMacOS(t *testing.T) {
	requireGit(t)
	base := t.TempDir()
	if !caseInsensitive(t, base) {
		t.Skip("the temporary directory is on a case-sensitive volume")
	}
	isolateGit(t, base)

	repo := newRepo(t, base)
	upper := filepath.Join(base, strings.ToUpper(filepath.Base(repo)))
	gitID, err := Resolve(t.Context(), repo)
	if err != nil {
		t.Fatalf("Resolve(%q): %v", repo, err)
	}
	gitUpper, err := Resolve(t.Context(), upper)
	if err != nil {
		t.Fatalf("Resolve(%q): %v", upper, err)
	}
	if gitID.ID != gitUpper.ID || gitID.Root != gitUpper.Root || gitID.CommonDir != gitUpper.CommonDir {
		t.Fatalf("git repository identity differs by case:\n %+v\n %+v", gitID, gitUpper)
	}

	plain := filepath.Join(base, "noGitDir")
	if err := os.MkdirAll(plain, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	plainID, err := Resolve(t.Context(), plain)
	if err != nil {
		t.Fatalf("Resolve(%q): %v", plain, err)
	}
	plainUpper, err := Resolve(t.Context(), filepath.Join(base, "NOGITDIR"))
	if err != nil {
		t.Fatalf("Resolve upper: %v", err)
	}
	if plainID.ID != plainUpper.ID || plainID.Root != plainUpper.Root {
		t.Fatalf("non-git identity differs by case:\n %+v\n %+v", plainID, plainUpper)
	}
}

func TestResolveReportsTheVarFoldersWorkspaceUnderPrivate(t *testing.T) {
	base := t.TempDir()
	if !strings.HasPrefix(base, "/var/") {
		t.Skipf("the temporary directory %q is not under /var", base)
	}
	id, err := Resolve(t.Context(), base)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if !strings.HasPrefix(id.Root, "/private/var/") {
		t.Fatalf("Root = %q, want the /private/var spelling that the kernel stores", id.Root)
	}
}
