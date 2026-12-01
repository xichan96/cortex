package shell

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/xichan96/cortex/pkg/csync"
)

// syncBuffer is an io.Writer backed by a bytes.Buffer whose reads and writes
// are serialized. A background command writes output from its own goroutine
// while callers poll it via GetOutput; a plain bytes.Buffer would race.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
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
	shells *csync.Map[string, *BackgroundShell]
}

// NewBackgroundShellManager creates a new BackgroundShellManager.
func NewBackgroundShellManager() *BackgroundShellManager {
	return &BackgroundShellManager{
		shells: csync.NewMap[string, *BackgroundShell](),
	}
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
		stdout:    &syncBuffer{},
		stderr:    &syncBuffer{},
		done:      make(chan struct{}),
		cancel:    cancel,
	}

	// Store in map
	m.shells.Set(id, bs)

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

// Cleanup cancels every background shell and waits for them to exit.
func (m *BackgroundShellManager) Cleanup() {
	// Snapshot first: Seq2 copies the map, so concurrent Start/Get are safe.
	shells := m.List()

	var wg sync.WaitGroup
	for _, shell := range shells {
		wg.Add(1)
		go func(bs *BackgroundShell) {
			defer wg.Done()
			bs.cancel()
			// Wait for it to finish
			<-bs.done
		}(shell)
	}
	wg.Wait()

	// Delete only the shells we waited for; do not replace the map field,
	// which concurrent Get/List readers access without holding a lock.
	for _, bs := range shells {
		m.shells.Del(bs.ID)
	}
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
