//go:build linux

// Package repoid resolves a workspace directory to the stable repository identity that keys its
// SQLite store, so the main checkout, every linked git worktree, and every subdirectory or symlinked
// path of one repository share a single store.
package repoid

import (
	"fmt"

	"golang.org/x/sys/unix"

	"github.com/webtile-oss/track/internal/terr"
)

// networkFilesystems maps the statfs f_type magic numbers of network filesystems to their names.
// FUSE is listed as a whole because statfs reports only FUSE_SUPER_MAGIC for every FUSE mount,
// including sshfs.
var networkFilesystems = map[uint32]string{
	0x6969:     "nfs",
	0x517B:     "smb",
	0xFF534D42: "cifs",
	0xFE534D42: "smb2",
	0x65735546: "fuse (including sshfs)",
	0x01021997: "9p",
	0x5346414F: "afs",
}

// networkFilesystemName returns the name of the network filesystem identified by the statfs f_type
// magic number fsType, and false when fsType is not a known network filesystem.
func networkFilesystemName(fsType uint32) (string, bool) {
	name, ok := networkFilesystems[fsType]
	return name, ok
}

// CheckLocalFS returns a terr.CodeStoreUnavailable error when dir resides on a network filesystem
// (NFS, SMB/CIFS, FUSE including sshfs, 9p, or AFS), where SQLite WAL is unsafe. It also returns that
// code when the filesystem cannot be inspected, so an unverified location fails closed.
func CheckLocalFS(dir string) error {
	var st unix.Statfs_t
	if err := unix.Statfs(dir, &st); err != nil {
		return terr.Wrap(terr.CodeStoreUnavailable, fmt.Sprintf("inspect filesystem of %q", dir), err)
	}
	if name, ok := networkFilesystemName(uint32(st.Type)); ok { //nolint:gosec // G115: statfs f_type magic numbers are 32-bit; the truncating conversion preserves them.
		return terr.New(terr.CodeStoreUnavailable, fmt.Sprintf("%q is on a network filesystem (%s); SQLite WAL requires a local filesystem", dir, name))
	}
	return nil
}
