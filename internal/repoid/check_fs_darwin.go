//go:build darwin

// Package repoid resolves a workspace directory to the stable repository identity that keys its
// SQLite store, so the main checkout, every linked git worktree, and every subdirectory or symlinked
// path of one repository share a single store.
package repoid

import (
	"fmt"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/webtile-oss/track/internal/terr"
)

// CheckLocalFS returns a terr.CodeStoreUnavailable error when dir resides on a network or user-space filesystem
// (NFS, SMB, AFP, WebDAV, or a FUSE mount), where SQLite WAL is unsafe. The kernel marks every local mount with
// MNT_LOCAL, so a mount without it is refused, and its type name explains the refusal. It also returns that code when
// the filesystem cannot be inspected, so an unverified location fails closed.
func CheckLocalFS(dir string) error {
	var st unix.Statfs_t
	if err := unix.Statfs(dir, &st); err != nil {
		return terr.Wrap(terr.CodeStoreUnavailable, fmt.Sprintf("inspect filesystem of %q", dir), err)
	}
	if st.Flags&unix.MNT_LOCAL != 0 {
		return nil
	}
	return terr.New(terr.CodeStoreUnavailable,
		fmt.Sprintf("%q is on a network filesystem (%s); SQLite WAL requires a local filesystem", dir, fsTypeName(st.Fstypename[:])))
}

// fsTypeName returns the file system type name that statfs wrote as a NUL-terminated C string.
func fsTypeName(raw []byte) string {
	name, _, _ := strings.Cut(string(raw), "\x00")
	if name == "" {
		return "unknown type"
	}
	return name
}
