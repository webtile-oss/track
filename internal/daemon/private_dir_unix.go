//go:build unix

package daemon

import (
	"fmt"
	"io/fs"
	"os"
	"syscall"
)

// checkPrivateDir refuses dir unless the current user owns it and no group or other permission bits are set.
func checkPrivateDir(dir string, info fs.FileInfo) error {
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		return fmt.Errorf("daemon: directory %s has mode %04o; it must be 0700", dir, perm)
	}
	return checkOwner("directory", dir, info)
}

// checkPrivateFile refuses file unless the current user owns it and no group or other permission bits are set.
func checkPrivateFile(file string, info fs.FileInfo) error {
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		return fmt.Errorf("daemon: file %s has mode %04o; it must be 0600", file, perm)
	}
	return checkOwner("file", file, info)
}

// checkOwner refuses a path of the given kind that the current user does not own.
func checkOwner(kind, path string, info fs.FileInfo) error {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("daemon: cannot read the owner of %s", path)
	}
	if int64(stat.Uid) != int64(os.Getuid()) {
		return fmt.Errorf("daemon: %s %s is owned by uid %d, not the current user", kind, path, stat.Uid)
	}
	return nil
}
