package manager

import (
	"context"
	"errors"
	"testing"

	"github.com/xichan96/cortex/agent/types"
)

// fakeBackend records calls and returns canned results. It replaces the old
// session-backed implementation so the L2 manager can be tested without L3.
type fakeBackend struct {
	result     *Result
	execErr    error
	tool       types.Tool
	execCalls  int
	syncCalls  []string
	lastSess   string
	lastAgent  string
	lastInput  string
	closed     int
	sessClosed []string
}

func (b *fakeBackend) ExecuteWithSession(
	_ context.Context, sessionID, agentName, input string,
) (*Result, error) {
	b.execCalls++
	b.lastSess, b.lastAgent, b.lastInput = sessionID, agentName, input
	return b.result, b.execErr
}

func (b *fakeBackend) SyncTool(sessionID string) types.Tool {
	b.syncCalls = append(b.syncCalls, sessionID)
	return b.tool
}

func (b *fakeBackend) Close() { b.closed++ }

func (b *fakeBackend) CloseSession(sessionID string) {
	b.sessClosed = append(b.sessClosed, sessionID)
}

type stubSyncTool struct {
	name string
}

func (t stubSyncTool) Name() string                   { return t.name }
func (t stubSyncTool) Description() string            { return "sync delegate" }
func (t stubSyncTool) Schema() map[string]interface{} { return nil }
func (t stubSyncTool) Metadata() types.ToolMetadata {
	return types.ToolMetadata{Extra: map[string]interface{}{"no_cache": true}}
}

func (stubSyncTool) Execute(context.Context, map[string]interface{}) (interface{}, error) {
	return "ok", nil
}

func TestNewRequiresBackend(t *testing.T) {
	if _, err := New(nil, Config{}); !errors.Is(err, ErrNilBackend) {
		t.Fatalf("nil backend error = %v, want ErrNilBackend", err)
	}
}

func TestNewBuildsReadonlyManager(t *testing.T) {
	backend := &fakeBackend{
		result: &Result{Output: "child", Status: StatusCompleted},
		tool:   stubSyncTool{name: "delegate_to_agent"},
	}
	m, err := New(backend, Config{ReadonlyTools: []string{"Read", "Grep"}})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(m.Close)

	if got := m.ReadonlyTools(); !equalStrings(got, []string{"Read", "Grep"}) {
		t.Fatalf("ReadonlyTools = %v", got)
	}

	res, err := m.ExecuteWithSession(context.Background(), "session-1", "general", "task")
	if err != nil || res == nil || res.Output != "child" {
		t.Fatalf("ExecuteWithSession = (%+v, %v)", res, err)
	}
	if backend.lastSess != "session-1" || backend.lastAgent != "general" || backend.lastInput != "task" {
		t.Fatalf("backend args = %q/%q/%q", backend.lastSess, backend.lastAgent, backend.lastInput)
	}

	tool := m.SyncTool("session-2")
	if tool == nil || tool.Name() != "delegate_to_agent" {
		t.Fatalf("SyncTool = %+v", tool)
	}
	if len(backend.syncCalls) != 1 || backend.syncCalls[0] != "session-2" {
		t.Fatalf("sync sessions = %v", backend.syncCalls)
	}

	m.CloseSession("session-1")
	m.Close()
	if len(backend.sessClosed) != 1 || backend.sessClosed[0] != "session-1" || backend.closed != 1 {
		t.Fatalf("close forwarding = %v / %d", backend.sessClosed, backend.closed)
	}
}

func TestNewDefaultsToDefaultReadonlyTools(t *testing.T) {
	m, err := New(&fakeBackend{}, Config{})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(m.Close)
	if got := m.ReadonlyTools(); !equalStrings(got, DefaultReadonlyTools) {
		t.Fatalf("default ReadonlyTools = %v, want %v", got, DefaultReadonlyTools)
	}
}

func TestReadonlyToolsAreCopied(t *testing.T) {
	src := []string{"Read"}
	m, err := New(&fakeBackend{}, Config{ReadonlyTools: src})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	src[0] = "Write"
	got := m.ReadonlyTools()
	if got[0] != "Read" {
		t.Fatalf("manager aliased caller slice: %v", got)
	}
	got[0] = "Bash"
	if m.ReadonlyTools()[0] != "Read" {
		t.Fatal("ReadonlyTools did not return a copy")
	}
}

func TestExecutePropagatesBackendError(t *testing.T) {
	want := errors.New("child failed")
	m, err := New(&fakeBackend{execErr: want}, Config{})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if _, err := m.Execute(context.Background(), "general", "x"); !errors.Is(err, want) {
		t.Fatalf("err = %v, want %v", err, want)
	}
}

func TestNilManagerIsSafe(t *testing.T) {
	var m *Manager
	if m.ReadonlyTools() != nil {
		t.Fatal("nil manager ReadonlyTools must be nil")
	}
	if m.SyncTool("s") != nil {
		t.Fatal("nil manager SyncTool must be nil")
	}
	res, err := m.ExecuteWithSession(nil, "s", "general", "task")
	if res != nil || err != nil {
		t.Fatalf("nil manager ExecuteWithSession = (%v, %v)", res, err)
	}
	m.Close()
	m.CloseSession("s")
}
