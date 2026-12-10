package selfupdate

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestApplyReplacesExecutableWithVerifiedBinary(t *testing.T) {
	t.Parallel()
	exe := writeExecutable(t, filepath.Join(t.TempDir(), "webtile-track"), []byte("old-binary"))
	fg := newFakeGitHub(t, standardRelease(t))
	c := newTestClient(fg, exe)

	rel, err := c.ByTag(t.Context(), "v1.2.3")
	if err != nil {
		t.Fatalf("ByTag: %v", err)
	}
	if err := c.Apply(t.Context(), rel); err != nil {
		t.Fatalf("Apply: %v", err)
	}

	got, err := os.ReadFile(exe) //nolint:gosec // G304: exe is a test file under t.TempDir.
	if err != nil {
		t.Fatalf("read replaced executable: %v", err)
	}
	if !bytes.Equal(got, testPayload) {
		t.Fatalf("executable = %s, want %s", describeBytes(got), describeBytes(testPayload))
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(exe)
		if err != nil {
			t.Fatalf("stat replaced executable: %v", err)
		}
		if info.Mode().Perm()&0o111 == 0 {
			t.Fatalf("replaced executable mode %v is not executable", info.Mode().Perm())
		}
	}
	if n := dirEntryCount(t, filepath.Dir(exe)); n != 1 {
		t.Fatalf("temp files left beside executable: %d entries", n)
	}
}

func TestApplyRejectsChecksumMismatchAndKeepsExecutable(t *testing.T) {
	t.Parallel()
	exe := writeExecutable(t, filepath.Join(t.TempDir(), "webtile-track"), []byte("old-binary"))
	rel := standardRelease(t)
	rel.checksums = "0000000000000000000000000000000000000000000000000000000000000000  " + testArchiveName + "\n"
	fg := newFakeGitHub(t, rel)
	c := newTestClient(fg, exe)

	release, err := c.ByTag(t.Context(), "v1.2.3")
	if err != nil {
		t.Fatalf("ByTag: %v", err)
	}
	err = c.Apply(t.Context(), release)
	requireErrContains(t, err, "checksum mismatch")

	got, readErr := os.ReadFile(exe) //nolint:gosec // G304: exe is a test file under t.TempDir.
	if readErr != nil {
		t.Fatalf("read executable: %v", readErr)
	}
	if string(got) != "old-binary" {
		t.Fatalf("executable changed after checksum failure: %s", describeBytes(got))
	}
	if n := dirEntryCount(t, filepath.Dir(exe)); n != 1 {
		t.Fatalf("temp files left after checksum failure: %d entries", n)
	}
}

func TestApplyRefusesMissingChecksumLine(t *testing.T) {
	t.Parallel()
	exe := writeExecutable(t, filepath.Join(t.TempDir(), "webtile-track"), []byte("old-binary"))
	rel := standardRelease(t)
	rel.checksums = "abc  webtile-track_1.2.3_other_arch.tar.gz\n"
	fg := newFakeGitHub(t, rel)
	c := newTestClient(fg, exe)

	release, err := c.ByTag(t.Context(), "v1.2.3")
	if err != nil {
		t.Fatalf("ByTag: %v", err)
	}
	requireErrContains(t, c.Apply(t.Context(), release), "has no line for "+testArchiveName)
}

func TestApplyRefusesSymlinkWithoutNetwork(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	target := writeExecutable(t, filepath.Join(dir, "real-webtile-track"), []byte("old-binary"))
	link := filepath.Join(dir, "webtile-track")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	fg := newFakeGitHub(t, standardRelease(t))
	c := newTestClient(fg, link)

	err := c.Apply(t.Context(), &Release{Tag: "v1.2.3"})
	requireErrContains(t, err, "is a symlink")
	if fg.Requests() != 0 {
		t.Fatalf("symlink refusal made %d network requests, want 0", fg.Requests())
	}
	info, err := os.Lstat(link)
	if err != nil {
		t.Fatalf("lstat link: %v", err)
	}
	if info.Mode()&os.ModeSymlink == 0 {
		t.Fatal("symlink was replaced")
	}
}

func TestApplyRefusesPackageManagedPathWithoutNetwork(t *testing.T) {
	t.Parallel()
	fg := newFakeGitHub(t, standardRelease(t))
	c := newTestClient(fg, "/usr/bin/webtile-track")

	err := c.Apply(t.Context(), &Release{Tag: "v1.2.3"})
	if !errors.Is(err, ErrManagedInstall) {
		t.Fatalf("Apply error = %v, want ErrManagedInstall", err)
	}
	if fg.Requests() != 0 {
		t.Fatalf("managed refusal made %d network requests, want 0", fg.Requests())
	}
}

func TestApplyForceReplacesPackageManagedPath(t *testing.T) {
	t.Parallel()
	exe := writeExecutable(t, filepath.Join(t.TempDir(), "go", "bin", "webtile-track"), []byte("old-binary"))
	fg := newFakeGitHub(t, standardRelease(t))
	c := newTestClient(fg, exe)

	rel, err := c.ByTag(t.Context(), "v1.2.3")
	if err != nil {
		t.Fatalf("ByTag: %v", err)
	}
	requireErrContains(t, c.Apply(t.Context(), rel), "installed by go install")

	c.Force = true
	if err := c.Apply(t.Context(), rel); err != nil {
		t.Fatalf("forced Apply: %v", err)
	}
	got, err := os.ReadFile(exe) //nolint:gosec // G304: exe is a test file under t.TempDir.
	if err != nil {
		t.Fatalf("read executable: %v", err)
	}
	if !bytes.Equal(got, testPayload) {
		t.Fatalf("forced Apply did not replace the executable: %s", describeBytes(got))
	}
}

func TestApplyNilReleaseRejected(t *testing.T) {
	t.Parallel()
	c := &Client{ExePath: filepath.Join(t.TempDir(), "webtile-track")}
	requireErrContains(t, c.Apply(context.Background(), nil), "nil release")
}
