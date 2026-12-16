//go:build darwin

package repoid

import (
	"path/filepath"
	"unsafe"

	"golang.org/x/sys/unix"
)

// pathBufLen is MAXPATHLEN, the size of the buffer that F_GETPATH fills.
const pathBufLen = 1024

// CanonicalDiskPath returns p spelled the way the file system stores it. APFS and HFS+ volumes are case-insensitive
// by default, and they keep the case of the name that created each entry, so "MyRepo" and "myrepo" name one
// directory while a string comparison tells them apart. Asking the kernel for the path of the open file
// (F_GETPATH) returns the stored spelling and resolves symbolic links and firmlinks, so every spelling of one
// directory yields one string. A path that does not exist yet is spelled through its nearest existing ancestor, and
// the part that is not there is kept as given. The result is p itself when the kernel cannot answer.
func CanonicalDiskPath(p string) string {
	rest := ""
	for cur := p; ; {
		if disk, ok := fileDiskPath(cur); ok {
			return filepath.Join(disk, rest)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return p
		}
		rest = filepath.Join(filepath.Base(cur), rest)
		cur = parent
	}
}

// fileDiskPath opens path read-only without blocking, so a named pipe cannot stall it, and asks the kernel for the
// stored path of the open file.
func fileDiskPath(path string) (string, bool) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return "", false
	}
	defer func() { _ = unix.Close(fd) }()

	// F_GETPATH writes a NUL-terminated path of at most MAXPATHLEN bytes through the pointer it is given. FcntlFlock
	// is the x/sys entry that passes a pointer through fcntl, so the buffer travels as a *Flock_t that is large enough
	// for the path.
	buf := new([pathBufLen]byte)
	if err := unix.FcntlFlock(uintptr(fd), unix.F_GETPATH, (*unix.Flock_t)(unsafe.Pointer(buf))); err != nil { //nolint:gosec // G103: F_GETPATH fills a MAXPATHLEN byte buffer passed through fcntl.
		return "", false
	}
	for i, b := range buf {
		if b == 0 {
			if i == 0 {
				return "", false
			}
			return string(buf[:i]), true
		}
	}
	return "", false
}
