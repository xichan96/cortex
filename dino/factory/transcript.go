package factory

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
	"github.com/xichan96/cortex/dino/session"
	"github.com/xichan96/cortex/pkg/logger"
)

// transcriptDir resolves where exported JSONL transcripts live. Explicit
// config wins; otherwise the agent-home sessions directory, then the memory
// persistence directory, then the legacy dino_sessions location.
func (f *dinoFactory) transcriptDir() string {
	if dir := strings.TrimSpace(f.config.Transcript.Dir); dir != "" {
		return dir
	}
	if f.home != nil && f.home.paths.SessionsDir != "" {
		return f.home.paths.SessionsDir
	}
	if dir := strings.TrimSpace(f.config.Memory.PersistDirectory); dir != "" {
		return filepath.Join(dir, "transcripts")
	}
	return filepath.Join("dino_sessions", "transcripts")
}

// ExportSessionTranscript writes the session's current chat history as a new
// JSONL transcript and returns its path. The export is a point-in-time copy:
// it reads through the session's MemoryProvider, not the live engine.
//
// The target file is replaced atomically via a temporary file + rename, so a
// concurrent reader never sees a half-written transcript.
func (f *dinoFactory) ExportSessionTranscript(ctx context.Context, sessionID string) (string, error) {
	if strings.TrimSpace(sessionID) == "" {
		return "", fmt.Errorf("export transcript: empty session id")
	}
	s := f.GetSession(sessionID)
	if s == nil {
		return "", fmt.Errorf("export transcript: session %q not found", sessionID)
	}
	mem := s.GetMemory()
	if mem == nil {
		return "", fmt.Errorf("export transcript: session %q has no memory provider", sessionID)
	}
	messages, err := mem.GetChatHistory(ctx)
	if err != nil {
		return "", fmt.Errorf("export transcript: read history: %w", err)
	}

	// Source-of-truth (P7-A): the memory provider's file is already canonical;
	// flush it and return the path. Replacing it below (temp + rename) would
	// detach the provider's open descriptor.
	if src := f.transcriptSourceFor(sessionID); src != nil {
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
	if lt := f.liveTranscriptFor(sessionID); lt != nil {
		if path, ok, err := lt.exportPath(ctx, mem); err != nil {
			return "", fmt.Errorf("export transcript: flush live transcript: %w", err)
		} else if ok {
			return path, nil
		}
	}

	dir := f.transcriptDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("export transcript: create dir %s: %w", dir, err)
	}
	finalPath := filepath.Join(dir, safeTranscriptName(sessionID)+".jsonl")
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
			CWD:       f.config.WorkspaceRoot,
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

// ImportSessionTranscript rebuilds the model-visible messages from a JSONL
// transcript. It is read-only and does not attach the transcript to a session.
func (f *dinoFactory) ImportSessionTranscript(ctx context.Context, path string) ([]types.Message, error) {
	if strings.TrimSpace(path) == "" {
		return nil, fmt.Errorf("import transcript: empty path")
	}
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

func safeTranscriptName(sessionID string) string {
	name := strings.TrimSpace(sessionID)
	name = strings.ReplaceAll(name, "/", "-")
	name = strings.ReplaceAll(name, "\\", "-")
	name = strings.ReplaceAll(name, ":", "-")
	if name == "" {
		name = "session"
	}
	return name
}

// liveTranscript continuously mirrors a session's MemoryProvider chat history
// into the session's JSONL transcript file.
//
// The writer is incremental: it remembers how many history messages were
// already appended and only writes the tail on each sync. The transcript is a
// trusted copy of what the model saw, not a replacement for the memory store.
//
// Locking: the factory keeps its per-session live writers in
// liveTranscripts under transcriptMu. transcriptMu is a leaf lock (no code
// path may acquire f.mu while holding it), so CreateSession/CloseSession —
// which hold f.mu — can safely start/stop writers without deadlocking. The
// writer's own mu serializes syncs; session observer callbacks can fire from
// concurrent turns, and without it two Done events could interleave appends.
type liveTranscript struct {
	mu sync.Mutex

	log      *transcript.Log
	path     string
	appended int
	// last is the last message handed to the log. It detects a history window
	// that rolled forward (same length, different content) without shrinking.
	last types.Message
}

// startLiveTranscript opens (or reopens) the JSONL transcript for sessionID and
// subscribes to the session's events. Failures are logged and degrade to "no
// live transcript": a broken transcript must never block a session.
//
// Caller must hold f.mu (CreateSession does); this function only takes
// transcriptMu, never f.mu.
func (f *dinoFactory) startLiveTranscript(sess *session.Session, sessionID string) {
	if f == nil || sess == nil || !f.config.Transcript.Enabled {
		return
	}

	dir := f.transcriptDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		logger.Warn("[DinoFactory] live transcript: create dir",
			slog.String("session_id", sessionID),
			slog.String("dir", dir),
			slog.String("error", err.Error()))
		return
	}
	path := filepath.Join(dir, safeTranscriptName(sessionID)+".jsonl")

	// Create: an existing file is appended to (Open validates the header and
	// repairs a torn tail). A stale file from a previous process is kept;
	// history is mirrored from appended=0, which can leave older entries
	// ahead of the new batch — see syncLocked for the duplicate risk.
	log, err := transcript.Open(path, transcript.OpenOptions{
		Create: true,
		Header: transcript.Header{
			ID:        sessionID,
			CWD:       f.config.WorkspaceRoot,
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

	f.transcriptMu.Lock()
	if f.liveTranscripts == nil {
		f.liveTranscripts = make(map[string]*liveTranscript)
	}
	if _, exists := f.liveTranscripts[sessionID]; exists {
		// Defensive: CreateSession returns early for existing sessions, so a
		// duplicate should not happen. Close the new writer instead of leaking
		// it.
		f.transcriptMu.Unlock()
		sess.Unsubscribe(subID)
		_ = log.Close()
		logger.Warn("[DinoFactory] live transcript: duplicate writer",
			slog.String("session_id", sessionID))
		return
	}
	f.liveTranscripts[sessionID] = lt
	f.transcriptMu.Unlock()

	logger.Info("[DinoFactory] live transcript enabled",
		slog.String("session_id", sessionID),
		slog.String("path", path))
}

// stopLiveTranscript flushes and closes the live writer for sessionID and
// removes it from the registry. Safe to call when no writer exists.
//
// Caller may hold f.mu (CloseSession does); this function only takes
// transcriptMu.
func (f *dinoFactory) stopLiveTranscript(sessionID string, sess *session.Session) {
	if f == nil {
		return
	}
	f.transcriptMu.Lock()
	lt := f.liveTranscripts[sessionID]
	delete(f.liveTranscripts, sessionID)
	f.transcriptMu.Unlock()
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

// stopAllLiveTranscripts flushes and closes every live writer. Used by
// CloseAll and Shutdown.
func (f *dinoFactory) stopAllLiveTranscripts() {
	if f == nil {
		return
	}
	f.transcriptMu.Lock()
	writers := f.liveTranscripts
	f.liveTranscripts = make(map[string]*liveTranscript)
	f.transcriptMu.Unlock()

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

// liveTranscriptFor returns the active live writer for sessionID, or nil.
func (f *dinoFactory) liveTranscriptFor(sessionID string) *liveTranscript {
	if f == nil {
		return nil
	}
	f.transcriptMu.Lock()
	defer f.transcriptMu.Unlock()
	return f.liveTranscripts[sessionID]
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
// ExportSessionTranscript must not replace the live file (its atomic rename
// would orphan the writer's open descriptor), so a live session is exported
// by flushing the existing file instead.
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

// transcriptMemoryProvider is the P7-A "transcript as source of truth"
// memory provider. Unlike the live dual-write mirror (transcript_live.go),
// this provider is the session's only memory: every SaveContext appends to
// the JSONL log and every GetChatHistory rebuilds the model-visible context
// from it. Nothing is mirrored from chatstore, so there is exactly one writer
// and one source.
//
// The provider also implements AddMessage / ReplayMessages so dino's
// memProvSaver and types.MemoryReplay paths can write through it without
// routing back through chatstore.
//
// Locking: p.mu serializes log replacement (Clear) with appends and reads.
// The transcript.Log has its own mutex; p.mu is always taken first.
type transcriptMemoryProvider struct {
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

// newTranscriptMemoryProvider opens (or creates) <dir>/<safe session id>.jsonl
// and returns a provider backed by it. A corrupt/unsupported existing file is
// returned as an error instead of being silently rewritten.
func newTranscriptMemoryProvider(dir, sessionID, cwd string, maxHistory int) (*transcriptMemoryProvider, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("create transcript dir %s: %w", dir, err)
	}
	path := filepath.Join(dir, safeTranscriptName(sessionID)+".jsonl")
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
	return &transcriptMemoryProvider{
		path:       path,
		header:     log.Header(),
		maxHistory: maxHistory,
		log:        log,
	}, nil
}

// LoadMemoryVariables implements types.MemoryProvider. Transcript memory has
// no key/value variables.
func (p *transcriptMemoryProvider) LoadMemoryVariables(context.Context) (map[string]interface{}, error) {
	return nil, nil
}

// SaveContext implements types.MemoryProvider by reusing dino's memoryAdapter
// conversion (input/output map -> messages) with this provider as the write
// target. That keeps the serialized shape identical across both backends.
func (p *transcriptMemoryProvider) SaveContext(ctx context.Context, input, output map[string]interface{}) error {
	return (&memoryAdapter{direct: p}).SaveContext(ctx, input, output)
}

// Clear implements types.MemoryProvider as "start a new log": the append-only
// file cannot express a deletion, so the current file is closed and recreated
// with the same path/header. ReplayMessages is the only caller that needs
// replace semantics (snapshot restore); regular turns never call Clear.
func (p *transcriptMemoryProvider) Clear(context.Context) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.log == nil {
		return fmt.Errorf("transcript memory: log is closed")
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
func (p *transcriptMemoryProvider) GetChatHistory(ctx context.Context) ([]types.Message, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.log == nil {
		return nil, fmt.Errorf("transcript memory: log is closed")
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
func (p *transcriptMemoryProvider) CompressMemory(context.Context, types.LLMProvider, int) error {
	return nil
}

// StoredMessageCount reports the number of model-visible messages on the
// active branch. The engine uses it for compression gating.
func (p *transcriptMemoryProvider) StoredMessageCount(ctx context.Context) (int, error) {
	messages, err := p.GetChatHistory(ctx)
	if err != nil {
		return 0, err
	}
	return len(messages), nil
}

// AddMessage appends one message to the transcript. Used by memProvSaver (via
// type assertion) and by ReplayMessages.
func (p *transcriptMemoryProvider) AddMessage(ctx context.Context, msg types.Message) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if p.log == nil {
		return fmt.Errorf("transcript memory: log is closed")
	}
	_, err := p.log.AppendMessage(msg)
	return err
}

// ReplayMessages implements types.MemoryReplay by resetting the log and
// appending the supplied messages in order.
func (p *transcriptMemoryProvider) ReplayMessages(ctx context.Context, messages []types.Message) error {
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
func (p *transcriptMemoryProvider) Sync() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.log == nil {
		return nil
	}
	return p.log.Sync()
}

// Path returns the transcript file path.
func (p *transcriptMemoryProvider) Path() string { return p.path }

// Close flushes and closes the log. Safe to call more than once.
func (p *transcriptMemoryProvider) Close() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.log == nil {
		return nil
	}
	err := p.log.Close()
	p.log = nil
	return err
}

// registerTranscriptSource records the session's source-of-truth provider.
// transcriptMu is a leaf lock (see liveTranscripts); callers may hold f.mu.
func (f *dinoFactory) registerTranscriptSource(sessionID string, src *transcriptMemoryProvider) error {
	f.transcriptMu.Lock()
	defer f.transcriptMu.Unlock()
	if f.transcriptSources == nil {
		f.transcriptSources = make(map[string]*transcriptMemoryProvider)
	}
	if _, exists := f.transcriptSources[sessionID]; exists {
		return fmt.Errorf("transcript source: session %q already registered", sessionID)
	}
	f.transcriptSources[sessionID] = src
	return nil
}

// transcriptSourceFor returns the session's source-of-truth provider, or nil.
func (f *dinoFactory) transcriptSourceFor(sessionID string) *transcriptMemoryProvider {
	if f == nil {
		return nil
	}
	f.transcriptMu.Lock()
	defer f.transcriptMu.Unlock()
	return f.transcriptSources[sessionID]
}

// stopTranscriptSource syncs, closes and unregisters the session's
// source-of-truth transcript. Safe when no provider is registered.
func (f *dinoFactory) stopTranscriptSource(sessionID string) {
	if f == nil {
		return
	}
	f.transcriptMu.Lock()
	src := f.transcriptSources[sessionID]
	delete(f.transcriptSources, sessionID)
	f.transcriptMu.Unlock()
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

// stopAllTranscriptSources closes every source-of-truth transcript. Used by
// CloseAll and Shutdown.
func (f *dinoFactory) stopAllTranscriptSources() {
	if f == nil {
		return
	}
	f.transcriptMu.Lock()
	sources := f.transcriptSources
	f.transcriptSources = make(map[string]*transcriptMemoryProvider)
	f.transcriptMu.Unlock()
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
