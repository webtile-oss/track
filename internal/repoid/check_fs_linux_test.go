//go:build linux

package repoid

import (
	"path/filepath"
	"testing"

	"github.com/webtile-oss/track/internal/terr"
)

func TestNetworkFilesystemNameIdentifiesNetworkMagicNumbers(t *testing.T) {
	cases := []struct {
		name   string
		magic  uint32
		want   string
		wantOK bool
	}{
		{name: "nfs", magic: 0x6969, want: "nfs", wantOK: true},
		{name: "smb", magic: 0x517B, want: "smb", wantOK: true},
		{name: "cifs", magic: 0xFF534D42, want: "cifs", wantOK: true},
		{name: "smb2", magic: 0xFE534D42, want: "smb2", wantOK: true},
		{name: "fuse", magic: 0x65735546, want: "fuse (including sshfs)", wantOK: true},
		{name: "9p", magic: 0x01021997, want: "9p", wantOK: true},
		{name: "afs", magic: 0x5346414F, want: "afs", wantOK: true},
		{name: "ext4 is local", magic: 0xEF53, wantOK: false},
		{name: "tmpfs is local", magic: 0x01021994, wantOK: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := networkFilesystemName(tc.magic)
			if ok != tc.wantOK || got != tc.want {
				t.Fatalf("networkFilesystemName(%#x) = (%q, %v), want (%q, %v)", tc.magic, got, ok, tc.want, tc.wantOK)
			}
		})
	}
}

func TestCheckLocalFSAcceptsLocalDirectory(t *testing.T) {
	if err := CheckLocalFS(t.TempDir()); err != nil {
		t.Fatalf("CheckLocalFS(temp dir) = %v, want nil; the test temp directory must be on a local filesystem", err)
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
