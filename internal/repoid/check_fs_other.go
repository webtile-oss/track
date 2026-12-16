//go:build !linux && !darwin

// Package repoid resolves a workspace directory to the stable repository identity that keys its
// SQLite store, so the main checkout, every linked git worktree, and every subdirectory or symlinked
// path of one repository share a single store.
package repoid

// CheckLocalFS accepts every directory on platforms without a filesystem-type probe and always
// returns nil. Only Linux and macOS inspect the filesystem type, so network mounts on other platforms are not
// refused.
func CheckLocalFS(_ string) error {
	return nil
}
