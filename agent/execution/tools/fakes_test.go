package tools

import (
	"context"
	"sync"
	"testing"

	"github.com/xichan96/cortex/agent/execution"
	"github.com/xichan96/cortex/agent/types"
)

// fakeBackend is an execution.Backend double. Nil callbacks fall back to
// benign defaults so each test only configures the behaviour it exercises.
// Calls are recorded for assertions.
type fakeBackend struct {
	id   execution.BackendID
	kind execution.Kind

	execFn  func(context.Context, execution.ExecRequest) (execution.ExecResult, error)
	readFn  func(context.Context, string, int64, int) ([]byte, bool, error)
	writeFn func(context.Context, string, []byte, int64) error
	statFn  func(context.Context, string) (execution.FileInfo, error)

	mu       sync.Mutex
	execs    []execution.ExecRequest
	writes   []fakeWrite
	reads    []fakeRead
	statArgs []string
}

type fakeWrite struct {
	path      string
	data      []byte
	baseMTime int64
}

type fakeRead struct {
	path   string
	offset int64
	limit  int
}

func (f *fakeBackend) ID() execution.BackendID { return f.id }

func (f *fakeBackend) Kind() execution.Kind {
	if f.kind == "" {
		return execution.KindLocal
	}
	return f.kind
}

func (f *fakeBackend) Manifest(context.Context) (execution.Manifest, error) {
	return execution.Manifest{BackendID: f.id, Kind: f.Kind()}, nil
}

func (f *fakeBackend) Exec(_ context.Context, req execution.ExecRequest) (execution.ExecResult, error) {
	f.mu.Lock()
	f.execs = append(f.execs, req)
	f.mu.Unlock()
	if f.execFn != nil {
		return f.execFn(context.Background(), req)
	}
	return execution.ExecResult{BackendID: f.id}, nil
}

func (f *fakeBackend) ReadFile(_ context.Context, path string, offset int64, limit int) ([]byte, bool, error) {
	f.mu.Lock()
	f.reads = append(f.reads, fakeRead{path: path, offset: offset, limit: limit})
	f.mu.Unlock()
	if f.readFn != nil {
		return f.readFn(context.Background(), path, offset, limit)
	}
	return nil, false, nil
}

func (f *fakeBackend) WriteFile(_ context.Context, path string, data []byte, baseMTime int64) error {
	f.mu.Lock()
	f.writes = append(f.writes, fakeWrite{path: path, data: append([]byte(nil), data...), baseMTime: baseMTime})
	f.mu.Unlock()
	if f.writeFn != nil {
		return f.writeFn(context.Background(), path, data, baseMTime)
	}
	return nil
}

func (f *fakeBackend) Stat(_ context.Context, path string) (execution.FileInfo, error) {
	f.mu.Lock()
	f.statArgs = append(f.statArgs, path)
	f.mu.Unlock()
	if f.statFn != nil {
		return f.statFn(context.Background(), path)
	}
	return execution.FileInfo{Path: path}, nil
}

func (f *fakeBackend) List(context.Context, string) ([]execution.FileInfo, error) {
	return nil, nil
}

func (f *fakeBackend) Cancel(context.Context, string) error { return nil }

func (f *fakeBackend) execCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.execs)
}

func (f *fakeBackend) statCalls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.statArgs...)
}

func (f *fakeBackend) lastExec(t *testing.T) execution.ExecRequest {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.execs) == 0 {
		t.Fatal("no exec call recorded")
	}
	return f.execs[len(f.execs)-1]
}

func (f *fakeBackend) lastWrite(t *testing.T) fakeWrite {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.writes) == 0 {
		t.Fatal("no write call recorded")
	}
	return f.writes[len(f.writes)-1]
}

func (f *fakeBackend) writeCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.writes)
}

func (f *fakeBackend) readCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.reads)
}

// fakeEdgeBackend is a KindEdge backend that also exposes the optional
// Workspace/MaxReadBytes extensions the tool adapter looks for.
type fakeEdgeBackend struct {
	fakeBackend
	workspace    string
	maxReadBytes int64
}

func newEdgeBackend(id execution.BackendID) *fakeEdgeBackend {
	return &fakeEdgeBackend{fakeBackend: fakeBackend{id: id, kind: execution.KindEdge}}
}

func (f *fakeEdgeBackend) Workspace() string   { return f.workspace }
func (f *fakeEdgeBackend) MaxReadBytes() int64 { return f.maxReadBytes }

// fakeTool is a types.Tool double that records invocations.
type fakeTool struct {
	name  string
	out   any
	err   error
	calls int
	args  map[string]any
}

func (t *fakeTool) Name() string                   { return t.name }
func (t *fakeTool) Description() string            { return "fake tool" }
func (t *fakeTool) Schema() map[string]interface{} { return nil }
func (t *fakeTool) Metadata() types.ToolMetadata   { return types.ToolMetadata{} }
func (t *fakeTool) Execute(_ context.Context, input map[string]interface{}) (interface{}, error) {
	t.calls++
	t.args = input
	if t.err != nil {
		return nil, t.err
	}
	return t.out, nil
}

func newRouter(t *testing.T, backends ...execution.Backend) *execution.Router {
	t.Helper()
	r := execution.NewRouter()
	for _, b := range backends {
		if err := r.Register(b); err != nil {
			t.Fatalf("register %s: %v", b.ID(), err)
		}
	}
	return r
}

// mustMap asserts v is the map-shaped tool result and returns it.
func mustMap(t *testing.T, v any) map[string]any {
	t.Helper()
	m, ok := v.(map[string]any)
	if !ok {
		t.Fatalf("result type = %T, want map[string]any", v)
	}
	return m
}

// resultString fetches a string field from a map-shaped result.
func resultString(t *testing.T, m map[string]any, key string) string {
	t.Helper()
	s, ok := m[key].(string)
	if !ok {
		t.Fatalf("result[%q] = %v (%T), want string", key, m[key], m[key])
	}
	return s
}
