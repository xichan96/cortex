package pipeline

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// SessionSpillWriter spills oversized tool output into one directory per
// session. The host supplies the directory and decides which sessions may
// spill; remote/edge sessions usually return an error so the pipeline falls
// back to truncation (the local path is not readable by the model).
type SessionSpillWriter struct {
	Dir string
	// SessionKey maps a pipeline Call.SessionID to the spill directory name.
	// nil uses the id as-is. Hosts use it to strip prefixes (for example a
	// task:<id> session session key).
	SessionKey func(sessionID string) string
	// Remote reports sessions whose tools execute outside the host. When true
	// Spill returns an error instead of writing an unreachable local path.
	Remote func(sessionID string) bool
}

var _ SpillWriter = SessionSpillWriter{}

func (w SessionSpillWriter) Spill(ctx context.Context, c *Call, content string) (string, error) {
	dir := strings.TrimSpace(w.Dir)
	if dir == "" {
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
	return DirSpillWriter{Dir: filepath.Join(dir, SafeSpillSegment(sessionID))}.Spill(ctx, c, content)
}

// SafeSpillSegment makes a session id safe as one directory name.
func SafeSpillSegment(sessionID string) string {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return "_unknown"
	}
	var b strings.Builder
	for _, r := range sessionID {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9',
			r == '-', r == '_', r == '.':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
		if b.Len() >= 64 {
			break
		}
	}
	segment := b.String()
	if segment == "" || segment == "." || segment == ".." {
		return "_unknown"
	}
	return segment
}

// CleanupSessionSpill removes files older than retention under dir and drops
// empty session/root directories. It returns the number of removed files.
func CleanupSessionSpill(dir string, retention time.Duration, now time.Time) int {
	dir = strings.TrimSpace(dir)
	if dir == "" || retention <= 0 {
		return 0
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	cutoff := now.Add(-retention)
	removed := 0
	for _, entry := range entries {
		path := filepath.Join(dir, entry.Name())
		if entry.IsDir() {
			files, err := os.ReadDir(path)
			if err != nil {
				continue
			}
			for _, file := range files {
				if file.IsDir() {
					continue
				}
				removed += removeIfExpired(filepath.Join(path, file.Name()), cutoff)
			}
			_ = os.Remove(path)
			continue
		}
		removed += removeIfExpired(path, cutoff)
	}
	_ = os.Remove(dir)
	return removed
}

func removeIfExpired(path string, cutoff time.Time) int {
	info, err := os.Stat(path)
	if err != nil || info.ModTime().After(cutoff) {
		return 0
	}
	if err := os.Remove(path); err == nil {
		return 1
	}
	return 0
}
