package shell

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/xichan96/cortex/pkg/csync"
)

// DefaultBackgroundMaxOutputBytes is the per-stream cap applied by
// NewBackgroundShellManager when no option overrides it. A background shell can
// run for hours; without a cap its buffers grow without bound and leak process
// memory. Callers that genuinely need unbounded capture can pass
// WithBackgroundMaxOutputBytes(0).
const DefaultBackgroundMaxOutputBytes = 4 << 20 // 4 MiB per stream

// BackgroundTruncationMarker is appended to a stream that hit the output cap.
// It is deliberately ASCII so it survives any encoding the command emitted.
const BackgroundTruncationMarker = "\n...[output truncated]"

// ErrBackgroundManagerClosed is returned by Start once the manager has been
// closed. A closed manager never accepts new work, which prevents tasks from
// being started after (and therefore leaking past) shutdown.
var ErrBackgroundManagerClosed = errors.New("background shell manager is closed")

// DefaultBackgroundCloseTimeout bounds how long Close/Cleanup wait for a
// background shell to exit after its context has been cancelled. A shell that
// ignores cancellation (e.g. a wedged subprocess) must not block shutdown
// forever.
const DefaultBackgroundCloseTimeout = 10 * time.Second

// syncBuffer is an io.Writer backed by a bytes.Buffer whose reads and writes
// are serialized. A background command writes output from its own goroutine
// while callers poll it via GetOutput; a plain bytes.Buffer would race.
//
// maxBytes > 0 caps the retained bytes. Once the cap is reached further writes
// are discarded (the writer still reports success so the command keeps
// running) and String appends BackgroundTruncationMarker exactly once.
type syncBuffer struct {
	mu        sync.Mutex
	buf       bytes.Buffer
	maxBytes  int
	truncated bool
}

func newSyncBuffer(maxBytes int) *syncBuffer {
	return &syncBuffer{maxBytes: maxBytes}
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.maxBytes <= 0 {
		return b.buf.Write(p)
	}
	remaining := b.maxBytes - b.buf.Len()
	if remaining <= 0 {
		b.truncated = true
		return len(p), nil
	}
	if len(p) > remaining {
		b.buf.Write(trimIncompleteUTF8(p[:remaining]))
		b.truncated = true
		// Report the full length: the command must not see a short write just
		// because we deliberately stopped retaining its output.
		return len(p), nil
	}
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.truncated {
		return b.buf.String() + BackgroundTruncationMarker
	}
	return b.buf.String()
}

// trimIncompleteUTF8 drops the trailing bytes of an incomplete UTF-8 sequence
// so a byte-boundary truncation does not leave a broken rune at the end.
func trimIncompleteUTF8(b []byte) []byte {
	for i := 0; i < utf8.UTFMax && len(b) > 0 && !utf8.Valid(b); i++ {
		b = b[:len(b)-1]
	}
	return b
}

// BackgroundShell represents a running background shell command.
type BackgroundShell struct {
	ID        string
	Cmd       string
	Args      []string
	StartedAt time.Time

	stdout  *syncBuffer
	stderr  *syncBuffer
	done    chan struct{}
	cancel  context.CancelFunc
	exitErr error
}

// BackgroundShellManager manages background shell commands.
type BackgroundShellManager struct {
	shells         *csync.Map[string, *BackgroundShell]
	maxOutputBytes int

	// mu guards closed/closeDone/closeErr and serializes Start's closed check
	// with Close's snapshot, so a Start that raced Close cannot register a
	// shell the closer will never see.
	mu        sync.Mutex
	closed    bool
	closeDone chan struct{}
	closeErr  error
}

// BackgroundShellManagerOption customizes a BackgroundShellManager.
type BackgroundShellManagerOption func(*BackgroundShellManager)

// WithBackgroundMaxOutputBytes caps each captured stream at n bytes. n <= 0
// disables the cap (legacy unbounded behavior). The default is
// DefaultBackgroundMaxOutputBytes.
func WithBackgroundMaxOutputBytes(n int) BackgroundShellManagerOption {
	return func(m *BackgroundShellManager) {
		if n <= 0 {
			m.maxOutputBytes = 0
			return
		}
		m.maxOutputBytes = n
	}
}

// NewBackgroundShellManager creates a new BackgroundShellManager.
func NewBackgroundShellManager(opts ...BackgroundShellManagerOption) *BackgroundShellManager {
	m := &BackgroundShellManager{
		shells:         csync.NewMap[string, *BackgroundShell](),
		maxOutputBytes: DefaultBackgroundMaxOutputBytes,
		closeDone:      make(chan struct{}),
	}
	for _, opt := range opts {
		opt(m)
	}
	return m
}

// --- Manager injection through context -------------------------------------
//
// The builtin runtime tools are shared across every session (the registry is
// built once), but background shells are per-session resources: closing a
// session must terminate only the shells that session started. The factory
// therefore installs its per-session manager on the session context and the
// tools prefer it over their package-level fallback. Hosts that execute tools
// without a session context can install their own manager the same way.

type backgroundManagerContextKey struct{}

// WithBackgroundShellManager returns ctx carrying mgr. A nil manager or ctx
// leaves ctx unchanged.
func WithBackgroundShellManager(ctx context.Context, mgr *BackgroundShellManager) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if mgr == nil {
		return ctx
	}
	return context.WithValue(ctx, backgroundManagerContextKey{}, mgr)
}

// BackgroundShellManagerFromContext returns the manager installed by
// WithBackgroundShellManager, if any.
func BackgroundShellManagerFromContext(ctx context.Context) (*BackgroundShellManager, bool) {
	if ctx == nil {
		return nil, false
	}
	mgr, ok := ctx.Value(backgroundManagerContextKey{}).(*BackgroundShellManager)
	if !ok || mgr == nil {
		return nil, false
	}
	return mgr, true
}

// Start starts a new background shell command.
//
// cmd is a shell script. Any args are appended to it as quoted positional
// words, so Start(ctx, dir, nil, "python", "script.py") runs "python script.py".
func (m *BackgroundShellManager) Start(ctx context.Context, workingDir string, blockFuncs []BlockFunc, cmd string, args ...string) (*BackgroundShell, error) {
	// Generate a unique ID
	id := uuid.New().String()

	// Create cancellation context
	ctx, cancel := context.WithCancel(ctx)

	bs := &BackgroundShell{
		ID:        id,
		Cmd:       cmd,
		Args:      args,
		StartedAt: time.Now(),
		stdout:    newSyncBuffer(m.maxOutputBytes),
		stderr:    newSyncBuffer(m.maxOutputBytes),
		done:      make(chan struct{}),
		cancel:    cancel,
	}

	// Registering the shell and checking closed must be atomic with respect to
	// Close's snapshot: otherwise a Start racing Close could register a shell
	// after the snapshot and leak it past shutdown.
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		cancel()
		return nil, ErrBackgroundManagerClosed
	}
	m.shells.Set(id, bs)
	m.mu.Unlock()

	fullCmd := joinCommand(cmd, args)

	// Start execution in goroutine
	go func() {
		defer close(bs.done)

		shell := NewShell(&Options{
			WorkingDir: workingDir,
			BlockFuncs: blockFuncs,
			Env:        EnvironNonInteractive(),
		})

		// Use ExecStream to capture output
		err := shell.ExecStream(ctx, fullCmd, bs.stdout, bs.stderr)
		bs.exitErr = err
	}()

	return bs, nil
}

// joinCommand appends args to the command script as quoted words.
func joinCommand(cmd string, args []string) string {
	if len(args) == 0 {
		return cmd
	}
	var b strings.Builder
	b.WriteString(cmd)
	for _, arg := range args {
		b.WriteByte(' ')
		b.WriteString(quoteCommandArg(arg))
	}
	return b.String()
}

// quoteCommandArg returns arg unchanged when it is a safe shell word, and
// otherwise single-quotes it (POSIX style) so the interpreter sees it verbatim.
func quoteCommandArg(arg string) string {
	if arg == "" {
		return "''"
	}
	safe := true
	for _, r := range arg {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == '-', r == '_', r == '.', r == '/', r == ':', r == '=', r == '@', r == '+', r == ',':
		default:
			safe = false
		}
		if !safe {
			break
		}
	}
	if safe {
		return arg
	}
	return "'" + strings.ReplaceAll(arg, "'", `'\''`) + "'"
}

// Get retrieves a background shell by ID.
func (m *BackgroundShellManager) Get(id string) (*BackgroundShell, bool) {
	return m.shells.Get(id)
}

// Kill terminates a background shell.
func (m *BackgroundShellManager) Kill(id string) error {
	bs, ok := m.shells.Get(id)
	if !ok {
		return fmt.Errorf("background shell %s not found", id)
	}

	bs.cancel()
	m.shells.Del(id)
	return nil
}

// List returns all running background shells.
func (m *BackgroundShellManager) List() []*BackgroundShell {
	var shells []*BackgroundShell
	for _, bs := range m.shells.Seq2() {
		shells = append(shells, bs)
	}
	return shells
}

// Close cancels every background shell, waits for them to exit (bounded by
// ctx) and removes them from the manager. It is idempotent: concurrent and
// repeated calls observe the same result, and Start returns
// ErrBackgroundManagerClosed afterwards.
//
// The wait is bounded: if ctx expires before every shell has exited, Close
// returns ctx.Err() and the remaining shells stay cancelled but untracked.
// Callers that must not block forever should pass a deadline.
func (m *BackgroundShellManager) Close(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}

	m.mu.Lock()
	if m.closed {
		done := m.closeDone
		m.mu.Unlock()
		select {
		case <-done:
			return m.closeErr
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	m.closed = true
	m.mu.Unlock()

	err := m.cancelAndWait(ctx)

	// Publish the result before unblocking the other Close waiters: the
	// channel receive below is what makes closeErr visible.
	m.mu.Lock()
	m.closeErr = err
	close(m.closeDone)
	m.mu.Unlock()
	return err
}

// Cleanup cancels every background shell, waits for them to exit (bounded by
// DefaultBackgroundCloseTimeout) and removes them. Unlike Close it leaves the
// manager reusable, preserving the historical semantics. Cleanup's error is
// intentionally discarded: it has no way to report a timeout, and callers
// that need one should use Close.
func (m *BackgroundShellManager) Cleanup() {
	ctx, cancel := context.WithTimeout(context.Background(), DefaultBackgroundCloseTimeout)
	defer cancel()
	_ = m.cancelAndWait(ctx)
}

// cancelAndWait cancels the current shells, waits for them (bounded by ctx)
// and deletes them from the map. It does not change the closed flag.
func (m *BackgroundShellManager) cancelAndWait(ctx context.Context) error {
	// Snapshot first: Seq2 copies the map, so concurrent Start/Get are safe.
	shells := m.List()
	for _, bs := range shells {
		if bs.cancel != nil {
			bs.cancel()
		}
	}

	done := make(chan struct{})
	go func() {
		var wg sync.WaitGroup
		for _, bs := range shells {
			wg.Add(1)
			go func(bs *BackgroundShell) {
				defer wg.Done()
				<-bs.done
			}(bs)
		}
		wg.Wait()
		close(done)
	}()

	var err error
	select {
	case <-done:
	case <-ctx.Done():
		err = ctx.Err()
	}

	// Delete only the shells we cancelled; do not replace the map field, which
	// concurrent Get/List readers access without holding a lock.
	for _, bs := range shells {
		m.shells.Del(bs.ID)
	}
	return err
}

// GetOutput returns the current output of a background shell.
func (bs *BackgroundShell) GetOutput() (stdout string, stderr string, done bool, err error) {
	select {
	case <-bs.done:
		return bs.stdout.String(), bs.stderr.String(), true, bs.exitErr
	default:
		return bs.stdout.String(), bs.stderr.String(), false, nil
	}
}

// IsDone checks if the background shell has finished execution.
func (bs *BackgroundShell) IsDone() bool {
	select {
	case <-bs.done:
		return true
	default:
		return false
	}
}

// Wait blocks until the background shell completes.
func (bs *BackgroundShell) Wait() {
	<-bs.done
}
