// Package statedir owns the on-disk layout of session state.
//
// As of v1.75.0 state lives under .cortex/ in the working directory:
//
//	.cortex/sessions              chatstore / memory persistence
//	.cortex/sessions/transcripts  exported and live JSONL transcripts
//	.cortex/traces                context-trace event logs
//
// Before v1.75.0 everything lived under ./dino_sessions. MigrateDefault moves
// the legacy tree once at startup so existing hosts keep their history.
package statedir

import (
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/xichan96/cortex/pkg/logger"
)

const (
	// LegacyRootDir is the pre-v1.75.0 state directory, relative to the
	// working directory.
	LegacyRootDir = "dino_sessions"
	// RootDir is the v1.75.0 state directory, relative to the working
	// directory.
	RootDir = ".cortex"
	// SessionsDir is the default chatstore/memory persistence directory.
	SessionsDir = RootDir + "/sessions"
	// TracesDir is the default context-trace directory.
	TracesDir = RootDir + "/traces"
	// TranscriptsDir is the default transcript directory.
	TranscriptsDir = SessionsDir + "/transcripts"
)

// Migration describes one MigrateLegacy call.
type Migration struct {
	// Moved reports whether the legacy root was renamed.
	Moved bool
	// Conflict reports that both the legacy and the current root existed, so
	// the legacy directory was left untouched.
	Conflict bool
}

// migrateMu serialises migrations inside one process. Cross-process races are
// still possible; os.Rename failing with fs.ErrNotExist is treated as another
// process having won the race.
var migrateMu sync.Mutex

// MigrateDefault migrates ./dino_sessions to .cortex/sessions and hoists a
// migrated traces directory to .cortex/traces.
func MigrateDefault() (Migration, error) {
	return MigrateLegacy(LegacyRootDir, SessionsDir, TracesDir)
}

// MigrateLegacy renames oldRoot to newRoot when newRoot does not exist yet.
// When both exist it leaves the legacy directory in place and logs a warning;
// it never overwrites or merges data. When newRoot exists and the migrated
// tree contains a traces/ directory, that directory is renamed to newTraces
// (if newTraces does not exist) so the historical ./dino_sessions/traces
// location maps onto .cortex/traces.
//
// The operation is idempotent: calling it again after a successful migration
// is a no-op. Paths may be relative (resolved against the working directory)
// or absolute.
func MigrateLegacy(oldRoot, newRoot, newTraces string) (Migration, error) {
	var res Migration

	oldRoot = filepath.Clean(strings.TrimSpace(oldRoot))
	newRoot = filepath.Clean(strings.TrimSpace(newRoot))
	if strings.TrimSpace(oldRoot) == "" || strings.TrimSpace(newRoot) == "" || oldRoot == "." || newRoot == "." {
		return res, nil
	}
	if oldRoot == newRoot {
		return res, nil
	}
	if nested(oldRoot, newRoot) || nested(newRoot, oldRoot) {
		return res, fmt.Errorf("statedir: refusing to migrate %s into or out of %s", oldRoot, newRoot)
	}

	migrateMu.Lock()
	defer migrateMu.Unlock()

	oldInfo, err := os.Stat(oldRoot)
	if errors.Is(err, fs.ErrNotExist) {
		return res, nil
	}
	if err != nil {
		return res, fmt.Errorf("statedir: stat legacy root %s: %w", oldRoot, err)
	}
	if !oldInfo.IsDir() {
		return res, fmt.Errorf("statedir: legacy root %s is not a directory", oldRoot)
	}

	if _, err := os.Stat(newRoot); err == nil {
		res.Conflict = true
		logger.Warn("DEPRECATED: both legacy and current session directories exist; leaving the legacy directory untouched",
			slog.String("legacy", oldRoot), slog.String("current", newRoot))
		return res, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return res, fmt.Errorf("statedir: stat current root %s: %w", newRoot, err)
	}

	if err := os.MkdirAll(filepath.Dir(newRoot), 0o750); err != nil {
		return res, fmt.Errorf("statedir: create %s: %w", filepath.Dir(newRoot), err)
	}
	if err := os.Rename(oldRoot, newRoot); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			// Another process completed the rename first.
			return res, nil
		}
		return res, fmt.Errorf("statedir: migrate %s to %s: %w", oldRoot, newRoot, err)
	}
	res.Moved = true
	logger.Warn("DEPRECATED: moved legacy session state",
		slog.String("from", oldRoot), slog.String("to", newRoot))

	if strings.TrimSpace(newTraces) != "" {
		if err := hoistTraces(newRoot, filepath.Clean(strings.TrimSpace(newTraces))); err != nil {
			return res, err
		}
	}
	return res, nil
}

// hoistTraces moves <newRoot>/traces to newTraces when the source exists and
// the destination does not. It never overwrites an existing destination.
func hoistTraces(newRoot, newTraces string) error {
	src := filepath.Join(newRoot, "traces")
	info, err := os.Stat(src)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("statedir: stat migrated traces %s: %w", src, err)
	}
	if !info.IsDir() {
		return nil
	}
	if _, err := os.Stat(newTraces); err == nil {
		logger.Warn("DEPRECATED: trace directory already exists; leaving migrated traces under the session root",
			slog.String("traces", src), slog.String("current", newTraces))
		return nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("statedir: stat current traces %s: %w", newTraces, err)
	}
	if err := os.MkdirAll(filepath.Dir(newTraces), 0o750); err != nil {
		return fmt.Errorf("statedir: create %s: %w", filepath.Dir(newTraces), err)
	}
	if err := os.Rename(src, newTraces); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("statedir: migrate traces %s to %s: %w", src, newTraces, err)
	}
	logger.Warn("DEPRECATED: moved legacy trace directory",
		slog.String("from", src), slog.String("to", newTraces))
	return nil
}

// nested reports whether child is inside parent (or equal after cleaning).
func nested(parent, child string) bool {
	rel, err := filepath.Rel(parent, child)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}
