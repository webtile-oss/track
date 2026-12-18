//go:build !windows

package workdir

// Resolve returns dir unchanged. Only Windows limits the length of a process working directory, so program is unused.
func Resolve(_, dir string) (string, error) {
	return dir, nil
}
