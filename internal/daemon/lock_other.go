//go:build !unix && !windows

package daemon

import "path/filepath"

// AcquireLock takes the lock by exclusively creating path on platforms without a native file lock. It creates
// the parent directory when needed and returns ErrLocked if the lock file already exists.
func AcquireLock(path string) (release func() error, err error) {
	if err := ensurePrivateDir(filepath.Dir(path)); err != nil {
		return nil, err
	}
	return createLockFile(path)
}
