package factory

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xichan96/cortex/agent/types"
)

// stubTypesTool is a minimal types.Tool whose behavior is injectable.
type stubTypesTool struct {
	name    string
	desc    string
	schema  map[string]interface{}
	meta    types.ToolMetadata
	execOut interface{}
	execErr error
	calls   int
}

func (s *stubTypesTool) Name() string                   { return s.name }
func (s *stubTypesTool) Description() string            { return s.desc }
func (s *stubTypesTool) Schema() map[string]interface{} { return s.schema }
func (s *stubTypesTool) Metadata() types.ToolMetadata   { return s.meta }
func (s *stubTypesTool) Execute(context.Context, map[string]interface{}) (interface{}, error) {
	s.calls++
	return s.execOut, s.execErr
}

func TestDefinedToolBasics(t *testing.T) {
	params := map[string]interface{}{"type": "object"}
	var gotTitle string
	dt := NewDefinedTool("id-1", "tool", "desc", func(args map[string]interface{}, tc ToolContext) (*ToolResult, error) {
		gotTitle = "T"
		tc.Metadata(gotTitle, map[string]interface{}{"k": "v"})
		if tc.Abort == nil {
			t.Error("Abort channel is nil for a non-nil context")
		}
		if err := tc.Ask(PermissionRequest{}); !errors.Is(err, ErrApprovalNotAvailable) {
			t.Errorf("Ask = %v", err)
		}
		return &ToolResult{Title: "T", Metadata: map[string]interface{}{"a": 1}, Output: "done",
			Attachments: []FileAttachment{{Name: "f"}}}, nil
	}).WithParameters(params)

	if dt.Name() != "tool" || dt.Description() != "desc" {
		t.Fatalf("identity = %q/%q", dt.Name(), dt.Description())
	}
	if got := dt.Schema(); got["type"] != "object" {
		t.Fatalf("schema = %+v", got)
	}
	if md := dt.Metadata(); md.ToolType != "builtin" {
		t.Fatalf("metadata = %+v", md)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	out, err := dt.Execute(ctx, map[string]interface{}{"x": 1})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	m := out.(map[string]interface{})
	if m["title"] != "T" || m["output"] != "done" {
		t.Fatalf("result = %+v", m)
	}
	if gotTitle != "T" {
		t.Fatalf("metadata callback = %q", gotTitle)
	}

	// No executor: Execute fails; empty schema when no parameters.
	noExec := NewDefinedTool("id-2", "noexec", "d", nil)
	if _, err := noExec.Execute(context.Background(), nil); err == nil || !strings.Contains(err.Error(), "no executor") {
		t.Fatalf("no executor err = %v", err)
	}
	if len(noExec.Schema()) != 0 {
		t.Fatalf("empty schema = %+v", noExec.Schema())
	}

	// Executor errors propagate.
	failing := NewDefinedTool("id-3", "failing", "d", func(map[string]interface{}, ToolContext) (*ToolResult, error) {
		return nil, errors.New("exec failed")
	})
	if _, err := failing.Execute(nil, nil); err == nil {
		t.Fatal("executor error not propagated")
	}

	adapter := dt.ToAgentTool()
	if adapter.Name() != "tool" || adapter.Description() != "desc" || adapter.Schema() == nil ||
		adapter.Metadata().ToolType != "builtin" {
		t.Fatalf("adapter = %+v", adapter)
	}
	if _, err := adapter.Execute(ctx, nil); err != nil {
		t.Fatalf("adapter Execute: %v", err)
	}
}

func TestDefinedToolSerialization(t *testing.T) {
	agentTool := &stubTypesTool{
		name: "agenttool", desc: "d", schema: map[string]interface{}{"type": "object"},
		meta: types.ToolMetadata{SourceNodeName: "src"},
	}
	dt := DefinedToolFromAgent(agentTool)
	if dt.Name() != "agenttool" || dt.definition.ID != "src" || dt.Schema()["type"] != "object" {
		t.Fatalf("defined = %+v", dt.definition)
	}
	if _, err := dt.Execute(context.Background(), nil); err == nil {
		t.Fatal("adapted tool must not have an executor")
	}

	withoutSource := DefinedToolFromAgent(&stubTypesTool{name: "plain", desc: "d"})
	if withoutSource.definition.ID != "plain" {
		t.Fatalf("id = %q", withoutSource.definition.ID)
	}

	jsonStr, err := dt.ToJSON()
	if err != nil || !strings.Contains(jsonStr, "src") {
		t.Fatalf("ToJSON = %q, %v", jsonStr, err)
	}
	roundTrip, err := DefinedToolFromJSON(jsonStr)
	if err != nil || roundTrip.Name() != "agenttool" || roundTrip.definition.ID != "src" {
		t.Fatalf("round trip = %+v, %v", roundTrip, err)
	}
	if _, err := DefinedToolFromJSON("{bad"); err == nil {
		t.Fatal("invalid JSON must fail")
	}
}

func TestApprovalStoreExtras(t *testing.T) {
	if got := NewApprovalStore(-time.Second).timeout; got != 5*time.Minute {
		t.Fatalf("negative timeout = %v, want 5m", got)
	}
	if got := NewApprovalStore(0).timeout; got != 0 {
		t.Fatalf("zero timeout = %v", got)
	}

	store := NewApprovalStore(time.Second)
	if store.Respond("unknown", true) {
		t.Fatal("unknown request must not be delivered")
	}
	if store.RespondWithReason("unknown", false, "x") {
		t.Fatal("unknown request must not be delivered")
	}

	// Clear drains pending waiters with a deny.
	store.mu.Lock()
	ch := make(chan approvalReply, 1)
	store.pending["req"] = ch
	store.mu.Unlock()
	store.Clear()
	select {
	case reply := <-ch:
		if reply.approved {
			t.Fatal("Clear must answer deny")
		}
	default:
		t.Fatal("Clear did not answer the waiter")
	}
	store.mu.Lock()
	pending := len(store.pending)
	store.mu.Unlock()
	if pending != 0 {
		t.Fatalf("pending after Clear = %d", pending)
	}

	// A nil sender fails closed.
	if _, _, err := store.RequestApprovalWithReason(context.Background(), "s", "Bash", "{}"); !errors.Is(err, ErrApprovalNotAvailable) {
		t.Fatalf("nil sender err = %v", err)
	}

	// SetSessionEmitter(nil) unregisters.
	store.SetSessionEmitter("s", func(string, string, string) {})
	store.SetSessionEmitter("s", nil)
	store.mu.Lock()
	_, exists := store.emitters["s"]
	store.mu.Unlock()
	if exists {
		t.Fatal("nil emitter did not unregister")
	}
}

func TestApprovalToolWrapper(t *testing.T) {
	inner := &stubTypesTool{name: "danger", desc: "d", execOut: "ran", schema: map[string]interface{}{}}
	store := NewApprovalStore(0)
	store.SetSender(&noopSender{})
	tool := NewApprovalTool(inner, "s", store, map[string]bool{"danger": true})
	if tool.Name() != "danger" || tool.Description() != "d" || tool.Schema() == nil ||
		!tool.RequiresApproval() {
		t.Fatalf("tool metadata = %+v", tool)
	}
	if md := tool.Metadata(); md.ToolType != "" {
		t.Fatalf("metadata = %+v", md)
	}

	// Non-dangerous calls pass straight through.
	free := NewApprovalTool(inner, "s", store, nil)
	out, err := free.Execute(context.Background(), nil)
	if err != nil || out != "ran" {
		t.Fatalf("passthrough = %v, %v", out, err)
	}

	// Approved dangerous calls execute.
	approvedStore := NewApprovalStore(0)
	approvedStore.SetSender(&autoApproveSender{store: approvedStore})
	dangerous := NewApprovalTool(inner, "s", approvedStore, map[string]bool{"danger": true})
	out, err = dangerous.Execute(context.Background(), map[string]interface{}{"a": 1})
	if err != nil || out != "ran" {
		t.Fatalf("approved = %v, %v", out, err)
	}

	// Unmarshalable args fail before asking.
	bad := NewApprovalTool(inner, "s", approvedStore, map[string]bool{"danger": true})
	if _, err := bad.Execute(context.Background(), map[string]interface{}{"fn": func() {}}); err == nil ||
		!strings.Contains(err.Error(), "marshal") {
		t.Fatalf("marshal err = %v", err)
	}

	// Denied calls surface the veto.
	denyStore := NewApprovalStore(0)
	denyStore.SetSender(&capturingApprovalSender{store: denyStore, approve: false})
	denied := NewApprovalTool(inner, "s", denyStore, map[string]bool{"danger": true})
	_, err = denied.Execute(context.Background(), nil)
	var rejected *ApprovalRejectedError
	if !errors.As(err, &rejected) {
		t.Fatalf("denied err = %v", err)
	}

	// No sender: the approval channel error is wrapped as a plain error.
	noSender := NewApprovalStore(0)
	failing := NewApprovalTool(inner, "s", noSender, map[string]bool{"danger": true})
	if _, err := failing.Execute(context.Background(), nil); err == nil ||
		!strings.Contains(err.Error(), "approval request failed") {
		t.Fatalf("no sender err = %v", err)
	}
}

func TestCollectOutsideAbsPaths(t *testing.T) {
	workspace := t.TempDir()
	outside := filepath.Join(t.TempDir(), "outside.txt")
	if err := os.WriteFile(outside, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	inside := filepath.Join(workspace, "inside.txt")
	if err := os.WriteFile(inside, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	if got, err := collectOutsideAbsPaths("*", "Read", map[string]interface{}{"file_path": outside}); err != nil || got != nil {
		t.Fatalf("wildcard workspace = %v, %v", got, err)
	}
	if got, err := collectOutsideAbsPaths("  ", "Read", map[string]interface{}{"file_path": outside}); err != nil || got != nil {
		t.Fatalf("blank workspace = %v, %v", got, err)
	}

	cases := []struct {
		tool  string
		input map[string]interface{}
		want  int
	}{
		{"Read", map[string]interface{}{"file_path": inside}, 0},
		{"Read", map[string]interface{}{"file_path": outside}, 1},
		{"Write", map[string]interface{}{"path": outside}, 1},
		{"Edit", map[string]interface{}{"path": inside}, 0},
		{"Edit", map[string]interface{}{}, 0},
		{"Glob", map[string]interface{}{"path": outside}, 1},
		{"Glob", map[string]interface{}{"pattern": "*.go"}, 0},
		{"Grep", map[string]interface{}{"path": outside}, 1},
		{"Grep", map[string]interface{}{"path": ""}, 0},
		{"file", map[string]interface{}{"path": outside, "target_path": outside}, 1}, // deduped
		{"file", map[string]interface{}{"target_path": outside}, 1},
		{"file", map[string]interface{}{}, 0},
		{"Bash", map[string]interface{}{"path": outside}, 0},
	}
	for _, tc := range cases {
		got, err := collectOutsideAbsPaths(workspace, tc.tool, tc.input)
		if err != nil {
			t.Fatalf("%s %v: %v", tc.tool, tc.input, err)
		}
		if len(got) != tc.want {
			t.Fatalf("%s %v = %v, want %d", tc.tool, tc.input, got, tc.want)
		}
	}
}

func TestExternalPathApprovalToolVariants(t *testing.T) {
	workspace := t.TempDir()
	outsideDir := t.TempDir()
	outsideFile := filepath.Join(outsideDir, "f.txt")
	if err := os.WriteFile(outsideFile, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	inner := &stubTypesTool{name: "Read", desc: "d", execOut: "ok", schema: map[string]interface{}{}}
	store := NewApprovalStore(0)
	store.SetSender(&autoApproveSender{store: store})

	// Wildcard workspace: straight passthrough.
	wild := NewExternalPathApprovalTool(inner, "*", "s", store)
	if out, err := wild.Execute(context.Background(), map[string]interface{}{"file_path": outsideFile}); err != nil || out != "ok" {
		t.Fatalf("wildcard = %v, %v", out, err)
	}

	tool := NewExternalPathApprovalTool(inner, workspace, "s", store)
	if got := tool.Name(); got != "Read" {
		t.Fatalf("name = %q", got)
	}
	if tool.Description() != "d" || tool.Schema() == nil || tool.Metadata().ToolType != "" {
		t.Fatal("tool metadata passthrough failed")
	}
	// Inside the workspace: no approval.
	if _, err := tool.Execute(context.Background(), map[string]interface{}{"file_path": filepath.Join(workspace, "a")}); err != nil {
		t.Fatalf("inside = %v", err)
	}
	// Outside file: approved and executed.
	if out, err := tool.Execute(context.Background(), map[string]interface{}{"file_path": outsideFile}); err != nil || out != "ok" {
		t.Fatalf("outside file = %v, %v", out, err)
	}
	// Outside directory: approved prefix path.
	if out, err := tool.Execute(context.Background(), map[string]interface{}{"file_path": outsideDir}); err != nil || out != "ok" {
		t.Fatalf("outside dir = %v, %v", out, err)
	}
	// Wildcard pattern: approved prefix of the parent dir.
	pattern := filepath.Join(outsideDir, "*.txt")
	if out, err := tool.Execute(context.Background(), map[string]interface{}{"file_path": pattern}); err != nil || out != "ok" {
		t.Fatalf("glob pattern = %v, %v", out, err)
	}

	// Denied: veto surfaces.
	denyStore := NewApprovalStore(0)
	denyStore.SetSender(&capturingApprovalSender{store: denyStore, approve: false})
	denyTool := NewExternalPathApprovalTool(inner, workspace, "s", denyStore)
	_, err := denyTool.Execute(context.Background(), map[string]interface{}{"file_path": outsideFile})
	var rejected *ApprovalRejectedError
	if !errors.As(err, &rejected) {
		t.Fatalf("denied err = %v", err)
	}

	// No sender: wrapped approval error.
	noSender := NewApprovalStore(0)
	failTool := NewExternalPathApprovalTool(inner, workspace, "s", noSender)
	if _, err := failTool.Execute(context.Background(), map[string]interface{}{"file_path": outsideFile}); err == nil ||
		!strings.Contains(err.Error(), "workspace path approval") {
		t.Fatalf("no sender err = %v", err)
	}
}

func TestUnderAnyRootAndNormalize(t *testing.T) {
	roots := normalizeRoots([]string{" /a/b/ ", "", "/c"})
	if len(roots) != 2 || roots[0] != "/a/b" || roots[1] != "/c" {
		t.Fatalf("roots = %v", roots)
	}
	if !underAnyRoot("/a/b", roots) || !underAnyRoot("/a/b/c", roots) || underAnyRoot("/a/bc", roots) || underAnyRoot("/d", roots) {
		t.Fatal("underAnyRoot wrong")
	}
}

func TestMarshalJSONAndRequestID(t *testing.T) {
	if got, err := marshalJSON(nil); err != nil || got != "" {
		t.Fatalf("nil = %q, %v", got, err)
	}
	if _, err := marshalJSON(map[string]interface{}{"bad": make(chan int)}); err == nil {
		t.Fatal("unmarshalable value must fail")
	}
	id1, id2 := generateRequestID(), generateRequestID()
	if id1 == "" || id1 == id2 {
		t.Fatalf("request ids = %q/%q", id1, id2)
	}
}
