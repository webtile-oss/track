//go:build windows

package repoid

import (
	"path/filepath"
	"testing"

	"github.com/webtile-oss/track/internal/terr"
)

func TestCheckLocalFSAcceptsLocalDirectory(t *testing.T) {
	if err := CheckLocalFS(t.TempDir()); err != nil {
		t.Fatalf("CheckLocalFS(temp dir) = %v, want nil; the test temp directory must be on a local filesystem", err)
	}
}

func TestCheckLocalFSRejectsUNCPaths(t *testing.T) {
	for _, p := range []string{
		`\\filesrv\share\repo`,
		`//filesrv/share/repo`,
		`\\?\UNC\filesrv\share\repo`,
	} {
		err := CheckLocalFS(p)
		code, ok := terr.CodeOf(err)
		if !ok || code != terr.CodeStoreUnavailable {
			t.Fatalf("CheckLocalFS(%q) = %v, want %s", p, err, terr.CodeStoreUnavailable)
		}
	}
}

func TestCheckLocalFSFailsClosedWhenDirectoryCannotBeInspected(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "absent")

	err := CheckLocalFS(missing)
	code, ok := terr.CodeOf(err)
	if !ok || code != terr.CodeStoreUnavailable {
		t.Fatalf("CheckLocalFS(missing) = %v, want %s", err, terr.CodeStoreUnavailable)
	}
}
