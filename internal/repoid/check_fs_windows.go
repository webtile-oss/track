//go:build windows

// Package repoid resolves a workspace directory to the stable repository identity that keys its
// SQLite store, so the main checkout, every linked git worktree, and every subdirectory or symlinked
// path of one repository share a single store.
package repoid

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"

	"github.com/webtile-oss/track/internal/terr"
)

// CheckLocalFS returns a terr.CodeStoreUnavailable error when dir resides on a UNC share or mapped
// network drive (DRIVE_REMOTE), where SQLite WAL is unsafe. It also fails closed when the directory
// does not exist or its volume cannot be inspected.
func CheckLocalFS(dir string) error {
	if isUNCPath(dir) {
		return terr.New(terr.CodeStoreUnavailable,
			fmt.Sprintf("%q is on a network filesystem (UNC/SMB); SQLite WAL requires a local filesystem", dir))
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return terr.Wrap(terr.CodeStoreUnavailable, fmt.Sprintf("resolve path %q", dir), err)
	}
	if isUNCPath(abs) {
		return terr.New(terr.CodeStoreUnavailable,
			fmt.Sprintf("%q is on a network filesystem (UNC/SMB); SQLite WAL requires a local filesystem", dir))
	}
	if _, err := os.Stat(abs); err != nil {
		return terr.Wrap(terr.CodeStoreUnavailable, fmt.Sprintf("inspect filesystem of %q", dir), err)
	}
	target := abs
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		if isUNCPath(resolved) {
			return terr.New(terr.CodeStoreUnavailable,
				fmt.Sprintf("%q resolves to a network filesystem (UNC/SMB); SQLite WAL requires a local filesystem", dir))
		}
		target = resolved
	}
	root, err := volumeRootPath(target)
	if err != nil {
		return terr.Wrap(terr.CodeStoreUnavailable, fmt.Sprintf("inspect filesystem of %q", dir), err)
	}
	rootPtr, err := windows.UTF16PtrFromString(root)
	if err != nil {
		return terr.Wrap(terr.CodeStoreUnavailable, fmt.Sprintf("inspect filesystem of %q", dir), err)
	}
	switch windows.GetDriveType(rootPtr) {
	case windows.DRIVE_REMOTE:
		return terr.New(terr.CodeStoreUnavailable,
			fmt.Sprintf("%q is on a network filesystem (remote drive); SQLite WAL requires a local filesystem", dir))
	case windows.DRIVE_FIXED, windows.DRIVE_REMOVABLE, windows.DRIVE_RAMDISK:
		return nil
	default:
		return terr.New(terr.CodeStoreUnavailable,
			fmt.Sprintf("%q is on an unsupported or unknown filesystem; SQLite WAL requires a local filesystem", dir))
	}
}

func volumeRootPath(abs string) (string, error) {
	inPtr, err := windows.UTF16PtrFromString(abs)
	if err != nil {
		return "", err
	}
	bufLen := max(len(abs)+16, windows.MAX_PATH+1)
	buf := make([]uint16, bufLen)
	if err := windows.GetVolumePathName(inPtr, &buf[0], uint32(len(buf))); err == nil { //nolint:gosec // G115: path buffer length fits in uint32.
		root := windows.UTF16ToString(buf)
		if root != "" {
			if !strings.HasSuffix(root, `\`) {
				root += `\`
			}
			return root, nil
		}
	}
	vol := filepath.VolumeName(abs)
	if vol == "" {
		return "", fmt.Errorf("no volume root for %q", abs)
	}
	if !strings.HasSuffix(vol, `\`) {
		vol += `\`
	}
	return vol, nil
}

func isUNCPath(p string) bool {
	if strings.HasPrefix(p, `\\?\UNC\`) || strings.HasPrefix(p, `\\?\unc\`) {
		return true
	}
	if strings.HasPrefix(p, `\\?\`) || strings.HasPrefix(p, `\\.\`) {
		return false
	}
	return strings.HasPrefix(p, `\\`) || strings.HasPrefix(p, "//")
}
