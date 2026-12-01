package file

import (
	"os"
	"path/filepath"
)

// ResolveExistingPrefix returns an absolute, cleaned path in which every
// existing component has been resolved through symlinks. Components that do not
// exist yet are appended verbatim, so the result can still be used to create a
// new file or directory.
//
// Containment checks that compare a raw absolute path against a root are
// bypassable via symlinks (a link inside the root can point outside it).
// Resolving the existing prefix before comparing closes that hole while still
// allowing writes to paths that do not exist yet.
//
// The check is not TOCTOU-free: a symlink may be replaced between this call and
// the subsequent file operation. Callers that need stronger guarantees must
// open files relative to a directory descriptor (openat-style).
func ResolveExistingPrefix(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}

	missing := make([]string, 0, 4)
	cur := abs
	for {
		resolved, err := filepath.EvalSymlinks(cur)
		if err == nil {
			for i := len(missing) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, missing[i])
			}
			return filepath.Clean(resolved), nil
		}
		if !os.IsNotExist(err) {
			return "", err
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			// The volume root itself does not resolve; fall back to the
			// lexically cleaned absolute path.
			return filepath.Clean(abs), nil
		}
		missing = append(missing, filepath.Base(cur))
		cur = parent
	}
}
