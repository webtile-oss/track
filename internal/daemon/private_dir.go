package daemon

import (
	"errors"
	"fmt"
	"io/fs"
	"os"

	"github.com/webtile-oss/track/internal/terr"
)

// ensurePrivateDir creates dir with mode 0700 when missing, or verifies that an existing path is a real
// directory private to the current user (never a symlink or a group- or world-accessible directory).
func ensurePrivateDir(dir string) error {
	info, err := os.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return terr.Wrap(terr.CodeDaemonUnavailable, "daemon: create directory "+dir, err)
		}
		info, err = os.Lstat(dir)
		if err != nil {
			return terr.Wrap(terr.CodeDaemonUnavailable, "daemon: inspect directory "+dir, err)
		}
		if info.Mode()&fs.ModeSymlink != 0 || !info.IsDir() {
			return terr.New(terr.CodeDaemonUnavailable, fmt.Sprintf("daemon: %s is not a directory", dir))
		}
		if err := checkPrivateDir(dir, info); err != nil {
			return terr.New(terr.CodeDaemonUnavailable, err.Error())
		}
		if err := os.Chmod(dir, 0o700); err != nil { //nolint:gosec // G302: directories require the execute bit; 0700 is owner-only.
			return terr.Wrap(terr.CodeDaemonUnavailable, "daemon: restrict directory "+dir, err)
		}
		return nil
	}
	if err != nil {
		return terr.Wrap(terr.CodeDaemonUnavailable, "daemon: inspect directory "+dir, err)
	}
	if info.Mode()&fs.ModeSymlink != 0 || !info.IsDir() {
		return terr.New(terr.CodeDaemonUnavailable, fmt.Sprintf("daemon: %s is not a directory", dir))
	}
	if err := checkPrivateDir(dir, info); err != nil {
		return terr.New(terr.CodeDaemonUnavailable, err.Error())
	}
	return nil
}
