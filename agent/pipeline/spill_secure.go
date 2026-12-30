package pipeline

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// secureSpillDirPerm and secureSpillFilePerm keep spilled tool output private
// to the host user: the directory is 0700 and each file is 0600.
const (
	secureSpillDirPerm  = 0o700
	secureSpillFilePerm = 0o600
)

// SecureSessionSpillWriter writes oversized tool output to a session-private
// directory with unpredictable file names.
//
// It differs from SessionSpillWriter in three ways that matter for hosts that
// hand the model a path to read back:
//
//   - directories are 0700 and files are 0600, so other local users cannot
//     read spilled tool output;
//   - file names are random instead of the tool call ID, so a model cannot
//     guess another call's spill path;
//   - files are created with O_EXCL and never follow a symlink, so a
//     pre-existing path (for example one planted in the workspace) is never
//     overwritten and the write fails instead.
type SecureSessionSpillWriter struct {
	Dir string
	// SessionKey maps a pipeline Call.SessionID to the spill directory name.
	// nil uses the id as-is.
	SessionKey func(sessionID string) string
	// Remote reports sessions whose tools execute outside the host. When true
	// Spill returns an error instead of writing an unreachable local path.
	Remote func(sessionID string) bool
}

var _ SpillWriter = SecureSessionSpillWriter{}

func (w SecureSessionSpillWriter) Spill(_ context.Context, c *Call, content string) (string, error) {
	root := strings.TrimSpace(w.Dir)
	if root == "" {
		return "", errors.New("spill: empty directory")
	}
	sessionID := ""
	if c != nil {
		sessionID = c.SessionID
	}
	if w.SessionKey != nil {
		sessionID = w.SessionKey(sessionID)
	}
	if w.Remote != nil && w.Remote(sessionID) {
		return "", errors.New("spill: session executes on an edge device")
	}
	if err := os.MkdirAll(root, secureSpillDirPerm); err != nil {
		return "", err
	}
	dir := filepath.Join(root, SafeSpillSegment(sessionID))
	// Lstat, not Stat: a symlink planted at the session directory must not be
	// followed, otherwise a spill would write outside the spill root.
	if info, err := os.Lstat(dir); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return "", errors.New("spill: session directory is a symlink")
		}
		if !info.IsDir() {
			return "", errors.New("spill: session path is not a directory")
		}
	} else if !os.IsNotExist(err) {
		return "", err
	}
	if err := os.MkdirAll(dir, secureSpillDirPerm); err != nil {
		return "", err
	}
	// MkdirAll does not tighten an existing directory; do it explicitly so a
	// directory created by an older version (0750) is not left group-readable.
	if err := os.Chmod(dir, secureSpillDirPerm); err != nil {
		return "", err
	}
	name, err := randomSpillName()
	if err != nil {
		return "", err
	}
	path := filepath.Join(dir, name+".txt")
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, secureSpillFilePerm)
	if err != nil {
		return "", err
	}
	if _, err := f.WriteString(content); err != nil {
		_ = f.Close()
		_ = os.Remove(path)
		return "", err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(path)
		return "", err
	}
	if abs, err := filepath.Abs(path); err == nil {
		return abs, nil
	}
	return path, nil
}

// randomSpillName returns 16 random hex characters (64 bits). Collisions are
// handled by O_EXCL: a collision makes the write fail and the pipeline falls
// back to in-context truncation rather than clobbering an existing file.
func randomSpillName() (string, error) {
	var buf [8]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf[:]), nil
}
