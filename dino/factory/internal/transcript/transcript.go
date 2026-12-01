// Package transcript owns the JSONL transcript wiring used by dino's session
// factory: the live dual-write mirror, the P7-A "transcript as source of
// truth" memory provider, and export/import helpers.
//
// Manager keeps per-session writers behind a single leaf mutex. Callers may
// hold their own session-factory lock while calling Start/Stop: Manager never
// calls back into the factory.
package transcript

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"time"

	"github.com/xichan96/cortex/agent/transcript"
	"github.com/xichan96/cortex/agent/types"
	"github.com/xichan96/cortex/dino/factory/internal/memadapter"
	"github.com/xichan96/cortex/dino/session"
	"github.com/xichan96/cortex/pkg/logger"
)

// Options is the narrow configuration the factory passes to NewManager.
type Options struct {
	// Enabled starts the live dual-write mirror for every session.
	Enabled bool
	// SourceOfTruth makes the per-session JSONL the only memory backend.
	SourceOfTruth bool
	// Dir is the explicit transcript directory (Config.Transcript.Dir).
	Dir string
	// SessionsDir is the agent-home sessions directory, used when Dir is empty.
	SessionsDir string
	// PersistDir is Config.Memory.PersistDirectory; transcripts live in
	// <PersistDir>/transcripts when no higher-priority directory is set.
	PersistDir string
	// WorkspaceRoot is recorded in the transcript header.
	WorkspaceRoot string
	// MaxHistory windows the source-of-truth provider's GetChatHistory.
	MaxHistory int
}

// Manager owns the live writers and source-of-truth providers for one factory.
type Manager struct {
	opts Options

	// mu is a leaf lock: holding it must never call back into the factory.
	mu sync.Mutex
	// live holds the per-session live dual-write writers.
	live map[string]*liveTranscript
	// sources holds the per-session source-of-truth providers.
	sources map[string]*Provider
}

// NewManager builds a manager. It does not touch the filesystem.
func NewManager(opts Options) *Manager {
	return &Manager{
		opts:    opts,
		live:    make(map[string]*liveTranscript),
		sources: make(map[string]*Provider),
	}
}

// Dir resolves where exported/live JSONL transcripts live. Explicit config
// wins; otherwise the agent-home sessions directory, then the memory
// persistence directory, then the legacy dino_sessions location.
func (m *Manager) Dir() string {
	if m != nil {
		if dir := strings.TrimSpace(m.opts.Dir); dir != "" {
			return dir
		}
		if m.opts.SessionsDir != "" {
			return m.opts.SessionsDir
		}
		if dir := strings.TrimSpace(m.opts.PersistDir); dir != "" {
			return filepath.Join(dir, "transcripts")
		}
	}
	return filepath.Join("dino_sessions", "transcripts")
}

// SafeName maps a session id onto a filesystem-safe file base name.
func SafeName(sessionID string) string {
	name := strings.TrimSpace(sessionID)
	name = strings.ReplaceAll(name, "/", "-")
	name = strings.ReplaceAll(name, "\\", "-")
	name = strings.ReplaceAll(name, ":", "-")
	if name == "" {
		name = "session"
	}
	return name
}

// Export writes the session's current chat history as a new JSONL transcript
// and returns its path. The export is a point-in-time copy: it reads through
// the session's MemoryProvider, not the live engine.
//
// The target file is replaced atomically via a temporary file + rename, so a
// concurrent reader never sees a half-written transcript. Live writers and
// source-of-truth providers are flushed in place instead (replacing their file
// would orphan the open descriptor).
func (m *Manager) Export(ctx context.Context, sessionID string, mem types.MemoryProvider) (string, error) {
	messages, err := mem.GetChatHistory(ctx)
	if err != nil {
		return "", fmt.Errorf("export transcript: read history: %w", err)
	}

	// Source-of-truth (P7-A): the memory provider's file is already canonical;
	// flush it and return the path. Replacing it below (temp + rename) would
	// detach the provider's open descriptor.
	if src := m.SourceFor(sessionID); src != nil {
		if err := src.Sync(); err != nil {
			return "", fmt.Errorf("export transcript: flush source transcript: %w", err)
		}
		return src.Path(), nil
	}

	// Live dual-write (P5-A): when the session already streams into
	// <dir>/<name>.jsonl, flush that file and return it. Replacing the file
	// below (temp file + rename) would detach the live writer's open
	// descriptor, so its later appends would vanish from the path. The live
	// file is already the canonical copy; export just needs to ensure it is
	// on disk.
	if lt := m.liveFor(sessionID); lt != nil {
		if path, ok, err := lt.exportPath(ctx, mem); err != nil {
			return "", fmt.Errorf("export transcript: flush live transcript: %w", err)
		} else if ok {
			return path, nil
		}
	}

	dir := m.Dir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("export transcript: create dir %s: %w", dir, err)
	}
	finalPath := filepath.Join(dir, SafeName(sessionID)+".jsonl")
	tmp, err := os.CreateTemp(dir, ".transcript-*.jsonl")
	if err != nil {
		return "", fmt.Errorf("export transcript: temp file: %w", err)
	}
	tmpPath := tmp.Name()
	_ = tmp.Close()
	_ = os.Remove(tmpPath)

	log, err := transcript.Open(tmpPath, transcript.OpenOptions{
		Create: true,
		Header: transcript.Header{
			ID:        sessionID,
			CWD:       m.workspaceRoot(),
			Timestamp: time.Now().UTC(),
		},
	})
	if err != nil {
		_ = os.Remove(tmpPath)
		_ = os.Remove(tmpPath + ".lock")
		return "", fmt.Errorf("export transcript: open temp: %w", err)
	}
	defer os.Remove(tmpPath + ".lock")
	for _, msg := range messages {
		if _, err := log.AppendMessage(msg); err != nil {
			_ = log.Close()
			_ = os.Remove(tmpPath)
			return "", fmt.Errorf("export transcript: append message: %w", err)
		}
	}
	if err := log.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return "", fmt.Errorf("export transcript: close temp: %w", err)
	}
	// Rename replaces the destination on Unix; remove first for Windows.
	_ = os.Remove(finalPath)
	if err := os.Rename(tmpPath, finalPath); err != nil {
		_ = os.Remove(tmpPath)
		return "", fmt.Errorf("export transcript: publish %s: %w", finalPath, err)
	}
	return finalPath, nil
}

func (m *Manager) workspaceRoot() string {
	if m == nil {
		return ""
	}
	return m.opts.WorkspaceRoot
}

// Import rebuilds the model-visible messages from a JSONL transcript. It is
// read-only and does not attach the transcript to a session.
func Import(ctx context.Context, path string) ([]types.Message, error) {
	log, err := transcript.Open(path, transcript.OpenOptions{ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("import transcript: open %s: %w", path, err)
	}
	defer log.Close()

	messages, _, err := log.BuildContext(ctx, transcript.DefaultBuildOptions())
	if err != nil {
		return nil, fmt.Errorf("import transcript: rebuild context: %w", err)
	}
	return messages, nil
}

// liveTranscript continuously mirrors a session's MemoryProvider chat history
// into the session's JSONL transcript file.
//
// The writer is incremental: it remembers how many history messages were
// already appended and only writes the tail on each sync. The transcript is a
// trusted copy of what the model saw, not a replacement for the memory store.
//
// Locking: the manager keeps its per-session live writers in live under mu.
// mu is a leaf lock (no code path may call back into the factory while holding
// it), so the factory's CreateSession/CloseSession — which hold the factory
// lock — can safely start/stop writers without deadlocking. The writer's own
// mu serializes syncs; session observer callbacks can fire from concurrent
// turns, and without it two Done events could interleave appends.
type liveTranscript struct {
	mu sync.Mutex

	log      *transcript.Log
	path     string
	appended int
	// last is the last message handed to the log. It detects a history window
	// that rolled forward (same length, different content) without shrinking.
	last types.Message
}

// StartLive opens (or reopens) the JSONL transcript for sessionID and
// subscribes to the session's events. Failures are logged and degrade to "no
// live transcript": a broken transcript must never block a session.
//
// The caller may hold the factory lock; this method only takes m.mu.
func (m *Manager) StartLive(sess *session.Session, sessionID string) {
	if m == nil || sess == nil || !m.opts.Enabled || m.opts.SourceOfTruth {
		return
	}

	dir := m.Dir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		logger.Warn("[DinoFactory] live transcript: create dir",
			slog.String("session_id", sessionID),
			slog.String("dir", dir),
			slog.String("error", err.Error()))
		return
	}
	path := filepath.Join(dir, SafeName(sessionID)+".jsonl")

	// Create: an existing file is appended to (Open validates the header and
	// repairs a torn tail). A stale file from a previous process is kept;
	// history is mirrored from appended=0, which can leave older entries
	// ahead of the new batch — see syncLocked for the duplicate risk.
	log, err := transcript.Open(path, transcript.OpenOptions{
		Create: true,
		Header: transcript.Header{
			ID:        sessionID,
			CWD:       m.workspaceRoot(),
			Timestamp: time.Now().UTC(),
		},
	})
	if err != nil {
		logger.Warn("[DinoFactory] live transcript: open",
			slog.String("session_id", sessionID),
			slog.String("path", path),
			slog.String("error", err.Error()))
		return
	}

	lt := &liveTranscript{log: log, path: path}
	mem := sess.GetMemory()

	subID := sess.Subscribe(session.ObserverFunc(func(ev *session.Event) {
		if ev == nil {
			return
		}
		// Done closes a turn (memory was already written by the engine).
		// Error is synced too so an aborted turn still records its user
		// message; Message/ToolResult are not used because Message fires for
		// every streamed chunk.
		if ev.IsDone() || ev.IsError() {
			lt.sync(context.Background(), mem)
		}
	}))

	m.mu.Lock()
	if m.live == nil {
		m.live = make(map[string]*liveTranscript)
	}
	if _, exists := m.live[sessionID]; exists {
		// Defensive: CreateSession returns early for existing sessions, so a
		// duplicate should not happen. Close the new writer instead of leaking
		// it.
		m.mu.Unlock()
		sess.Unsubscribe(subID)
		_ = log.Close()
		logger.Warn("[DinoFactory] live transcript: duplicate writer",
			slog.String("session_id", sessionID))
		return
	}
	m.live[sessionID] = lt
	m.mu.Unlock()

	logger.Info("[DinoFactory] live transcript enabled",
		slog.String("session_id", sessionID),
		slog.String("path", path))
}

// StopLive flushes and closes the live writer for sessionID and removes it
// from the registry. Safe to call when no writer exists.
//
// The caller may hold the factory lock; this method only takes m.mu.
func (m *Manager) StopLive(sessionID string, sess *session.Session) {
	if m == nil {
		return
	}
	m.mu.Lock()
	lt := m.live[sessionID]
	delete(m.live, sessionID)
	m.mu.Unlock()
	if lt == nil {
		return
	}

	var mem types.MemoryProvider
	if sess != nil {
		mem = sess.GetMemory()
	}
	if err := lt.close(context.Background(), mem); err != nil {
		logger.Warn("[DinoFactory] live transcript: close",
			slog.String("session_id", sessionID),
			slog.String("path", lt.path),
			slog.String("error", err.Error()))
	}
}

// StopAllLive flushes and closes every live writer.
func (m *Manager) StopAllLive() {
	if m == nil {
		return
	}
	m.mu.Lock()
	writers := m.live
	m.live = make(map[string]*liveTranscript)
	m.mu.Unlock()

	for sid, lt := range writers {
		if lt == nil {
			continue
		}
		if err := lt.close(context.Background(), nil); err != nil {
			logger.Warn("[DinoFactory] live transcript: close",
				slog.String("session_id", sid),
				slog.String("path", lt.path),
				slog.String("error", err.Error()))
		}
	}
}

// liveFor returns the active live writer for sessionID, or nil.
func (m *Manager) liveFor(sessionID string) *liveTranscript {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.live[sessionID]
}

// sync mirrors the current chat history into the JSONL file.
func (lt *liveTranscript) sync(ctx context.Context, mem types.MemoryProvider) {
	lt.mu.Lock()
	defer lt.mu.Unlock()
	lt.syncLocked(ctx, mem)
}

// syncLocked is sync with lt.mu held.
//
// Window handling: GetChatHistory returns a windowed view (MaxHistoryMessages
// + optional summary), so the history can shrink or roll forward when memory
// is compressed. We detect both by length and by the last-appended message.
// On a rollback we restart from index 0 and rewrite the visible window, which
// may duplicate messages that were appended before the rollback (the JSONL is
// append-only by design; duplicates are preferable to silently dropping the
// current context). A genuine append failure only logs a warning and leaves
// `appended` where it was, so the next Done retries from the same point.
func (lt *liveTranscript) syncLocked(ctx context.Context, mem types.MemoryProvider) {
	if lt.log == nil || mem == nil {
		return
	}
	history, err := mem.GetChatHistory(ctx)
	if err != nil {
		logger.Warn("[DinoFactory] live transcript: read history",
			slog.String("path", lt.path),
			slog.String("error", err.Error()))
		return
	}
	if lt.appended > len(history) || (lt.appended > 0 && !messagesEqual(history[lt.appended-1], lt.last)) {
		lt.appended = 0
	}
	for _, msg := range history[lt.appended:] {
		if _, err := lt.log.AppendMessage(msg); err != nil {
			logger.Warn("[DinoFactory] live transcript: append",
				slog.String("path", lt.path),
				slog.String("error", err.Error()))
			return
		}
		lt.appended++
		lt.last = msg
	}
}

// close syncs, fsyncs and closes the log. Subsequent syncs are no-ops.
func (lt *liveTranscript) close(ctx context.Context, mem types.MemoryProvider) error {
	lt.mu.Lock()
	defer lt.mu.Unlock()
	if lt.log == nil {
		return nil
	}
	lt.syncLocked(ctx, mem)
	syncErr := lt.log.Sync()
	closeErr := lt.log.Close()
	lt.log = nil
	return errors.Join(syncErr, closeErr)
}

// exportPath syncs the live file and returns its path. ok is false when the
// writer is already closed or no history is available, in which case the
// caller falls back to the regular point-in-time export.
//
// Export must not replace the live file (its atomic rename would orphan the
// writer's open descriptor), so a live session is exported by flushing the
// existing file instead.
func (lt *liveTranscript) exportPath(ctx context.Context, mem types.MemoryProvider) (string, bool, error) {
	lt.mu.Lock()
	defer lt.mu.Unlock()
	if lt.log == nil {
		return "", false, nil
	}
	lt.syncLocked(ctx, mem)
	if err := lt.log.Sync(); err != nil {
		return "", false, err
	}
	return lt.path, true, nil
}

// messagesEqual reports whether two history snapshots represent the same
// message. Used only for window-rollover detection.
func messagesEqual(a, b types.Message) bool {
	return a.Role == b.Role &&
		a.Content == b.Content &&
		a.Name == b.Name &&
		a.ToolCallID == b.ToolCallID &&
		reflect.DeepEqual(a.ToolCalls, b.ToolCalls) &&
		reflect.DeepEqual(a.Parts, b.Parts)
}

// Provider is the P7-A "transcript as source of truth" memory provider.
// Unlike the live dual-write mirror, this provider is the session's only
// memory: every SaveContext appends to the JSONL log and every GetChatHistory
// rebuilds the model-visible context from it. Nothing is mirrored from
// chatstore, so there is exactly one writer and one source.
//
// The provider also implements AddMessage / ReplayMessages so dino's memory
// adapter and types.MemoryReplay paths can write through it without routing
// back through chatstore.
//
// Locking: p.mu serializes log replacement (Clear) with appends and reads.
// The transcript.Log has its own mutex; p.mu is always taken first.
type Provider struct {
	mu sync.Mutex

	path string
	// header is the session header used when Clear recreates the file. Keeping
	// the original ID keeps the on-disk identity stable across a replay.
	header transcript.Header
	// maxHistory windows GetChatHistory like chatstore's MaxHistoryMessages.
	// <= 0 returns the full branch.
	maxHistory int

	log *transcript.Log
}

// OpenProvider opens (or creates) <dir>/<safe session id>.jsonl and returns a
// provider backed by it. A corrupt/unsupported existing file is returned as an
// error instead of being silently rewritten.
func OpenProvider(dir, sessionID, cwd string, maxHistory int) (*Provider, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("create transcript dir %s: %w", dir, err)
	}
	path := filepath.Join(dir, SafeName(sessionID)+".jsonl")
	header := transcript.Header{
		ID:        sessionID,
		CWD:       cwd,
		Timestamp: time.Now().UTC(),
	}
	log, err := transcript.Open(path, transcript.OpenOptions{
		Create: true,
		Header: header,
	})
	if err != nil {
		return nil, fmt.Errorf("open transcript %s: %w", path, err)
	}
	return &Provider{
		path:       path,
		header:     log.Header(),
		maxHistory: maxHistory,
		log:        log,
	}, nil
}

// LoadMemoryVariables implements types.MemoryProvider. Transcript memory has
// no key/value variables.
func (p *Provider) LoadMemoryVariables(context.Context) (map[string]interface{}, error) {
	return nil, nil
}

// SaveContext implements types.MemoryProvider by reusing the shared dino
// memory adapter conversion (input/output map -> messages) with this provider
// as the write target. That keeps the serialized shape identical across both
// backends.
func (p *Provider) SaveContext(ctx context.Context, input, output map[string]interface{}) error {
	return memadapter.NewDirect(p).SaveContext(ctx, input, output)
}

// Clear implements types.MemoryProvider as "start a new log": the append-only
// file cannot express a deletion, so the current file is closed and recreated
// with the same path/header. ReplayMessages is the only caller that needs
// replace semantics (snapshot restore); regular turns never call Clear.
func (p *Provider) Clear(context.Context) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.log == nil {
		return errors.New("transcript memory: log is closed")
	}
	closeErr := p.log.Close()
	p.log = nil
	// Remove after Close released the flock; the ".lock" file stays and is
	// reused by the reopened log.
	removeErr := os.Remove(p.path)
	if removeErr != nil && !os.IsNotExist(removeErr) {
		return errors.Join(closeErr, fmt.Errorf("reset transcript %s: %w", p.path, removeErr))
	}
	log, err := transcript.Open(p.path, transcript.OpenOptions{
		Create: true,
		Header: p.header,
	})
	if err != nil {
		return errors.Join(closeErr, fmt.Errorf("reopen transcript %s: %w", p.path, err))
	}
	p.log = log
	return closeErr
}

// GetChatHistory implements types.MemoryProvider from the active transcript
// branch. maxHistory mirrors chatstore's windowing contract so prompts do not
// grow without bound; compaction itself is not performed here (see
// CompressMemory).
func (p *Provider) GetChatHistory(ctx context.Context) ([]types.Message, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.log == nil {
		return nil, errors.New("transcript memory: log is closed")
	}
	messages, _, err := p.log.BuildContext(ctx, transcript.DefaultBuildOptions())
	if err != nil {
		return nil, err
	}
	if p.maxHistory > 0 && len(messages) > p.maxHistory {
		messages = messages[len(messages)-p.maxHistory:]
	}
	return messages, nil
}

// CompressMemory is a no-op for now (P7-A grayscale). The design's compaction
// step appends a CompactionEntry and rebuilds from its firstKeptEntryId; that
// lands in a later phase. Until then the log is append-only and
// GetChatHistory windows by MaxHistoryMessages, so a no-op is safe and the
// engine's own token-budget trimming still applies.
func (p *Provider) CompressMemory(context.Context, types.LLMProvider, int) error {
	return nil
}

// StoredMessageCount reports the number of model-visible messages on the
// active branch. The engine uses it for compression gating.
func (p *Provider) StoredMessageCount(ctx context.Context) (int, error) {
	messages, err := p.GetChatHistory(ctx)
	if err != nil {
		return 0, err
	}
	return len(messages), nil
}

// AddMessage appends one message to the transcript. Used by the memory adapter
// (via type assertion) and by ReplayMessages.
func (p *Provider) AddMessage(ctx context.Context, msg types.Message) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if p.log == nil {
		return errors.New("transcript memory: log is closed")
	}
	_, err := p.log.AppendMessage(msg)
	return err
}

// ReplayMessages implements types.MemoryReplay by resetting the log and
// appending the supplied messages in order.
func (p *Provider) ReplayMessages(ctx context.Context, messages []types.Message) error {
	if err := p.Clear(ctx); err != nil {
		return err
	}
	for _, msg := range messages {
		if err := p.AddMessage(ctx, msg); err != nil {
			return err
		}
	}
	return nil
}

// Sync flushes the underlying log to disk.
func (p *Provider) Sync() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.log == nil {
		return nil
	}
	return p.log.Sync()
}

// Path returns the transcript file path.
func (p *Provider) Path() string { return p.path }

// Close flushes and closes the log. Safe to call more than once.
func (p *Provider) Close() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.log == nil {
		return nil
	}
	err := p.log.Close()
	p.log = nil
	return err
}

// RegisterSource records the session's source-of-truth provider.
func (m *Manager) RegisterSource(sessionID string, src *Provider) error {
	if m == nil {
		return errors.New("transcript manager is nil")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.sources == nil {
		m.sources = make(map[string]*Provider)
	}
	if _, exists := m.sources[sessionID]; exists {
		return fmt.Errorf("transcript source: session %q already registered", sessionID)
	}
	m.sources[sessionID] = src
	return nil
}

// SourceFor returns the session's source-of-truth provider, or nil.
func (m *Manager) SourceFor(sessionID string) *Provider {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.sources[sessionID]
}

// StopSource syncs, closes and unregisters the session's source-of-truth
// transcript. Safe when no provider is registered.
func (m *Manager) StopSource(sessionID string) {
	if m == nil {
		return
	}
	m.mu.Lock()
	src := m.sources[sessionID]
	delete(m.sources, sessionID)
	m.mu.Unlock()
	if src == nil {
		return
	}
	if err := src.Close(); err != nil {
		logger.Warn("[DinoFactory] transcript source: close",
			slog.String("session_id", sessionID),
			slog.String("path", src.Path()),
			slog.String("error", err.Error()))
	}
}

// StopAllSources closes every source-of-truth transcript.
func (m *Manager) StopAllSources() {
	if m == nil {
		return
	}
	m.mu.Lock()
	sources := m.sources
	m.sources = make(map[string]*Provider)
	m.mu.Unlock()
	for sid, src := range sources {
		if src == nil {
			continue
		}
		if err := src.Close(); err != nil {
			logger.Warn("[DinoFactory] transcript source: close",
				slog.String("session_id", sid),
				slog.String("path", src.Path()),
				slog.String("error", err.Error()))
		}
	}
}
