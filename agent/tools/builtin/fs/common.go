package fs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/xichan96/cortex/agent/types"
	"github.com/xichan96/cortex/pkg/file"
)

var ErrOutsideWorkspace = errors.New("path outside workspace")

type pathApproveCtxKey struct{}

type prefixApproveCtxKey struct{}

func ContextWithApprovedPrefix(ctx context.Context, dir string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	d := filepath.Clean(dir)
	if d == "" || d == "." {
		return ctx
	}
	var list []string
	if existing, ok := ctx.Value(prefixApproveCtxKey{}).([]string); ok {
		list = append(list, existing...)
	}
	list = append(list, d)
	return context.WithValue(ctx, prefixApproveCtxKey{}, list)
}

func isUnderApprovedPrefix(ctx context.Context, abs string) bool {
	prefixes, ok := ctx.Value(prefixApproveCtxKey{}).([]string)
	if !ok || len(prefixes) == 0 {
		return false
	}
	realAbs, err := file.ResolveExistingPrefix(abs)
	if err != nil {
		realAbs = filepath.Clean(abs)
	}
	for _, pref := range prefixes {
		pref = filepath.Clean(pref)
		if pref == "" {
			continue
		}
		realPref, err := file.ResolveExistingPrefix(pref)
		if err != nil {
			realPref = pref
		}
		if realAbs == realPref {
			return true
		}
		rel, err := filepath.Rel(realPref, realAbs)
		if err != nil {
			continue
		}
		if rel == "." {
			return true
		}
		if !strings.HasPrefix(rel, "..") && !filepath.IsAbs(rel) {
			return true
		}
	}
	return false
}

func ContextWithApprovedPath(ctx context.Context, abs string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	clean := filepath.Clean(abs)
	var m map[string]struct{}
	if existing, ok := ctx.Value(pathApproveCtxKey{}).(map[string]struct{}); ok {
		m = make(map[string]struct{}, len(existing)+1)
		for k := range existing {
			m[k] = struct{}{}
		}
	} else {
		m = make(map[string]struct{})
	}
	m[clean] = struct{}{}
	return context.WithValue(ctx, pathApproveCtxKey{}, m)
}

func isPathApproved(ctx context.Context, abs string) bool {
	if ctx == nil {
		return false
	}
	m, ok := ctx.Value(pathApproveCtxKey{}).(map[string]struct{})
	if !ok {
		return false
	}
	_, ok = m[filepath.Clean(abs)]
	return ok
}

func IsUnderWorkspaceRoot(absWorkspace, absRequested string) bool {
	rel, err := filepath.Rel(absWorkspace, absRequested)
	if err != nil {
		return false
	}
	if strings.HasPrefix(rel, "..") || filepath.IsAbs(rel) {
		return false
	}
	return true
}

// WithinWorkspace reports whether absRequested stays inside absWorkspace after
// resolving symlinks in the existing prefix of both paths. Both arguments must
// be absolute, lexically cleaned paths (see ResolveAbsRequested).
//
// Resolving symlinks is required: a link inside the workspace that points
// outside it would otherwise pass a plain filepath.Rel containment check.
func WithinWorkspace(absWorkspace, absRequested string) (bool, error) {
	realWorkspace, err := file.ResolveExistingPrefix(absWorkspace)
	if err != nil {
		return false, fmt.Errorf("resolve workspace path: %w", err)
	}
	realRequested, err := file.ResolveExistingPrefix(absRequested)
	if err != nil {
		return false, fmt.Errorf("resolve requested path: %w", err)
	}
	return IsUnderWorkspaceRoot(realWorkspace, realRequested), nil
}

func ResolveAbsRequested(workspace, requested string) (absWorkspace string, absRequested string, err error) {
	if workspace == "*" {
		return "", "", nil
	}
	absWorkspace, err = filepath.Abs(workspace)
	if err != nil {
		return "", "", fmt.Errorf("invalid workspace path: %w", err)
	}
	if filepath.IsAbs(requested) {
		absRequested = filepath.Clean(requested)
	} else {
		absRequested = filepath.Clean(filepath.Join(absWorkspace, requested))
	}
	return absWorkspace, absRequested, nil
}

func defaultWorkspace(workspace string) string {
	if workspace == "" {
		return "."
	}
	return workspace
}

func EffectiveWorkingDir(workspace string) string {
	if workspace == "*" {
		if wd, err := os.Getwd(); err == nil {
			return wd
		}
		return "."
	}
	return workspace
}

func SafePath(ctx context.Context, workspace, requested string) (string, error) {
	if workspace == "*" {
		if strings.TrimSpace(requested) == "" {
			return "", fmt.Errorf("path required")
		}
		if filepath.IsAbs(requested) {
			return filepath.Clean(requested), nil
		}
		wd, err := os.Getwd()
		if err != nil {
			return "", fmt.Errorf("invalid workspace path: %w", err)
		}
		return filepath.Clean(filepath.Join(wd, requested)), nil
	}
	absWorkspace, absRequested, err := ResolveAbsRequested(workspace, requested)
	if err != nil {
		return "", err
	}
	inside, err := WithinWorkspace(absWorkspace, absRequested)
	if err != nil {
		return "", err
	}
	if inside {
		return absRequested, nil
	}
	if isPathApproved(ctx, absRequested) || isUnderApprovedPrefix(ctx, absRequested) {
		return absRequested, nil
	}
	return "", fmt.Errorf("%w: %s", ErrOutsideWorkspace, requested)
}

func schemaObject(properties map[string]interface{}, required []string) map[string]interface{} {
	return map[string]interface{}{
		"type":       "object",
		"properties": properties,
		"required":   required,
	}
}

// pathMutationLocks serializes read-modify-write operations per absolute path
// across concurrent tool calls and subagents in the same process. Reads do not
// take the lock: Edit/Write publish via temp-file rename, so readers only ever
// see the old or the new complete file.
var pathMutationLocks sync.Map // abs path -> *sync.Mutex

func lockPathMutation(absPath string) func() {
	v, _ := pathMutationLocks.LoadOrStore(absPath, &sync.Mutex{})
	mu := v.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

// fileReadHashes records the content a path had when it was last read or
// written in this process. Edit refuses to apply onto content that changed
// since that snapshot, mirroring Claude's "file modified since read" guard.
var fileReadHashes sync.Map // abs path -> sha256 hex

func contentHash(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func recordFileRead(absPath string, content []byte) {
	fileReadHashes.Store(absPath, contentHash(content))
}

func recordFileWrite(absPath string, content []byte) {
	recordFileRead(absPath, content)
}

func checkFileUnchanged(absPath string, current []byte) error {
	v, ok := fileReadHashes.Load(absPath)
	if !ok {
		return nil
	}
	if v.(string) != contentHash(current) {
		return fmt.Errorf("file changed since it was read; read it again before editing: %s", absPath)
	}
	return nil
}

func metadataFS(sourceNodeName string) types.ToolMetadata {
	return types.ToolMetadata{
		SourceNodeName: sourceNodeName,
		IsFromToolkit:  false,
		ToolType:       "fs",
	}
}

// metadataFSNoCache marks a filesystem tool as uncacheable. Read resolves live
// filesystem state, so a cached observation can only go stale after a write.
func metadataFSNoCache(sourceNodeName string) types.ToolMetadata {
	m := metadataFS(sourceNodeName)
	m.Extra = map[string]interface{}{"no_cache": true}
	// Read-only filesystem calls may run concurrently with sibling calls.
	m.ConcurrencySafe = true
	m.ExecutionMode = types.ExecutionModeParallel
	return m
}

// metadataFSInvalidating marks a mutating filesystem tool: it is never cached
// itself and its successful execution invalidates every cached tool result.
func metadataFSInvalidating(sourceNodeName string) types.ToolMetadata {
	m := metadataFS(sourceNodeName)
	m.Extra = map[string]interface{}{
		"no_cache":          true,
		"invalidates_cache": true,
	}
	// Mutating calls are barriers: never run alongside siblings.
	m.ConcurrencySafe = false
	m.ExecutionMode = types.ExecutionModeSequential
	return m
}

// pathArg returns the file path argument, preferring the Claude-aligned
// "file_path" key and falling back to the legacy "path" key for in-process
// callers.
func pathArg(input map[string]interface{}) string {
	if p, ok := input["file_path"].(string); ok && p != "" {
		return p
	}
	if p, ok := input["path"].(string); ok {
		return p
	}
	return ""
}
