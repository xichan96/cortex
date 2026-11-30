package workspace

import (
	"os"
	"path/filepath"
	"strings"
	"time"
)

// CleanupUploads removes files older than retention under <root>/uploads and
// any empty per-conversation directories. It returns the number removed.
func CleanupUploads(root string, retention time.Duration, now time.Time) int {
	root = trimSpace(root)
	if root == "" || retention <= 0 {
		return 0
	}
	base := filepath.Join(root, UploadsDir)
	entries, err := os.ReadDir(base)
	if err != nil {
		return 0
	}
	cutoff := now.Add(-retention)
	removed := 0
	for _, entry := range entries {
		if !entry.IsDir() {
			removed += RemoveIfExpired(filepath.Join(base, entry.Name()), cutoff)
			continue
		}
		convDir := filepath.Join(base, entry.Name())
		files, err := os.ReadDir(convDir)
		if err != nil {
			continue
		}
		count := 0
		for _, file := range files {
			if file.IsDir() {
				continue
			}
			count += RemoveIfExpired(filepath.Join(convDir, file.Name()), cutoff)
		}
		removed += count
		_ = os.Remove(convDir)
	}
	return removed
}

// CleanupTrash removes entries older than retention under <root>/.trash.
// A directory expires only when its newest file is old enough.
func CleanupTrash(root string, retention time.Duration, now time.Time) int {
	root = trimSpace(root)
	if root == "" || retention <= 0 {
		return 0
	}
	base := filepath.Join(root, TrashDir)
	entries, err := os.ReadDir(base)
	if err != nil {
		return 0
	}
	cutoff := now.Add(-retention)
	removed := 0
	for _, entry := range entries {
		full := filepath.Join(base, entry.Name())
		if !TrashEntryExpired(full, cutoff) {
			continue
		}
		if err := os.RemoveAll(full); err == nil {
			removed++
		}
	}
	if removed > 0 {
		_ = os.Remove(base)
	}
	return removed
}

// TrashEntryExpired reports whether a trash entry's newest mtime is before cutoff.
func TrashEntryExpired(full string, cutoff time.Time) bool {
	newest := time.Time{}
	err := filepath.Walk(full, func(_ string, info os.FileInfo, err error) error {
		if err != nil || info == nil {
			return nil
		}
		if info.ModTime().After(newest) {
			newest = info.ModTime()
		}
		return nil
	})
	if err != nil || newest.IsZero() {
		return false
	}
	return !newest.After(cutoff)
}

// RemoveIfExpired removes one non-directory file whose mtime is at or before
// cutoff and returns 1 on success.
func RemoveIfExpired(full string, cutoff time.Time) int {
	info, err := os.Stat(full)
	if err != nil || info.IsDir() || info.ModTime().After(cutoff) {
		return 0
	}
	if err := os.Remove(full); err == nil {
		return 1
	}
	return 0
}

func trimSpace(s string) string {
	return strings.TrimSpace(s)
}
