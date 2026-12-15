//go:build !darwin

package repoid

// CanonicalDiskPath returns p unchanged. Only macOS, whose default volumes are case-insensitive, spells one path in
// several ways that a string comparison tells apart; see the darwin implementation.
func CanonicalDiskPath(p string) string { return p }
