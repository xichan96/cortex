package task

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	agenttypes "github.com/xichan96/cortex/agent/types"
	"github.com/xichan96/cortex/session"
)

func TestNewIsolatedTaskSessionID(t *testing.T) {
	t.Parallel()

	tests := []struct {
		prefix     string
		wantPrefix string
	}{
		{prefix: "session-1", wantPrefix: "session-1-i-"},
		{prefix: "", wantPrefix: "-i-"},
		{prefix: "a-b-c", wantPrefix: "a-b-c-i-"},
	}

	for _, tt := range tests {
		tt := tt
		t.Run("prefix="+tt.prefix, func(t *testing.T) {
			t.Parallel()

			id := NewIsolatedTaskSessionID(tt.prefix)
			if !strings.HasPrefix(id, tt.wantPrefix) {
				t.Fatalf("id = %q, want prefix %q", id, tt.wantPrefix)
			}
			suffix := strings.TrimPrefix(id, tt.wantPrefix)
			nanos, err := strconv.ParseInt(suffix, 10, 64)
			if err != nil {
				t.Fatalf("suffix %q is not an int64 UNIX nano: %v", suffix, err)
			}
			if nanos <= 0 {
				t.Fatalf("suffix = %d, want a positive timestamp", nanos)
			}
		})
	}
}

func TestPlanJSONRoundTrip(t *testing.T) {
	t.Parallel()

	original := Plan{
		Goal: "fix the failing test",
		Steps: []PlanStep{
			{
				Index:     1,
				Tool:      "shell",
				Input:     map[string]interface{}{"command": "go test ./..."},
				Reasoning: "run the tests first",
			},
			{Index: 2, Tool: "text", Input: map[string]interface{}{"path": "a.go"}},
		},
		Reasoning: "smallest change first",
		Approved:  true,
	}

	raw, err := json.Marshal(original)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}

	var decoded Plan
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}

	if decoded.Goal != original.Goal || decoded.Reasoning != original.Reasoning || decoded.Approved != original.Approved {
		t.Fatalf("decoded = %+v, want %+v", decoded, original)
	}
	if len(decoded.Steps) != len(original.Steps) {
		t.Fatalf("len(Steps) = %d, want %d", len(decoded.Steps), len(original.Steps))
	}
	for i := range original.Steps {
		if decoded.Steps[i].Index != original.Steps[i].Index ||
			decoded.Steps[i].Tool != original.Steps[i].Tool ||
			decoded.Steps[i].Reasoning != original.Steps[i].Reasoning {
			t.Fatalf("step %d = %+v, want %+v", i, decoded.Steps[i], original.Steps[i])
		}
		if got := decoded.Steps[i].Input["command"]; got != original.Steps[i].Input["command"] {
			t.Fatalf("step %d command = %v, want %v", i, got, original.Steps[i].Input["command"])
		}
	}
	if got := decoded.Steps[1].Input["path"]; got != "a.go" {
		t.Fatalf("step 1 path = %v, want a.go", got)
	}
}

func TestPlanJSONOmitsEmptyFields(t *testing.T) {
	t.Parallel()

	raw, err := json.Marshal(Plan{})
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	if string(raw) != "{}" {
		t.Fatalf("Marshal(empty Plan) = %s, want {}", raw)
	}
}

func TestPlanStepInputSerializesAsNullWhenNil(t *testing.T) {
	t.Parallel()

	raw, err := json.Marshal(PlanStep{Index: 1, Tool: "shell"})
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	var decoded map[string]interface{}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if _, ok := decoded["input"]; !ok {
		t.Fatalf("input field missing from %s", raw)
	}
	if decoded["input"] != nil {
		t.Fatalf("input = %v, want null", decoded["input"])
	}
}

func TestTaskStatusValues(t *testing.T) {
	t.Parallel()

	tests := []struct {
		status TaskStatus
		want   string
	}{
		{TaskStatusPending, "pending"},
		{TaskStatusRunning, "running"},
		{TaskStatusCompleted, "completed"},
		{TaskStatusFailed, "failed"},
	}
	for _, tt := range tests {
		if string(tt.status) != tt.want {
			t.Errorf("status = %q, want %q", tt.status, tt.want)
		}
	}
}

func TestStopReasonsAreDistinct(t *testing.T) {
	t.Parallel()

	reasons := []StopReason{
		StopReasonCompleted,
		StopReasonAgentIdle,
		StopReasonMaxTurnsReached,
		StopReasonMaxOuterIterations,
		StopReasonMaxBudgetReached,
		StopReasonContextOverflow,
		StopReasonTimeout,
		StopReasonFailed,
		StopReasonUserCancelled,
		StopReasonVerificationFailed,
	}
	seen := make(map[StopReason]bool, len(reasons))
	for _, r := range reasons {
		if seen[r] {
			t.Fatalf("duplicate StopReason value %d", r)
		}
		seen[r] = true
	}
	if StopReasonCompleted != 0 {
		t.Fatalf("StopReasonCompleted = %d, want 0 (zero value must mean completed)", StopReasonCompleted)
	}
}

func TestTaskConfigAndProgressAreIndependentValues(t *testing.T) {
	t.Parallel()

	cfg := TaskConfig{
		MaxBudgetTokens:        1000,
		MaxTurns:               5,
		MaxOuterIterations:     2,
		Timeout:                time.Minute,
		RetryLimit:             3,
		StallWindow:            2,
		CheckpointKeepVersions: 4,
		CompactEveryNTurns:     6,
		ContextWindow:          200000,
		ModelID:                "model-x",
		Isolated:               true,
		PreferContextReset:     true,
		CompletionMarker:       "DONE",
		ArtifactDir:            "/tmp/artifacts",
		VerifyCommand:          "go test ./...",
		VerifyTextMustContain:  "ok",
		VerifyLLMSystemPrompt:  "judge",
	}
	if cfg.MaxTurns != 5 || cfg.Timeout != time.Minute || !cfg.Isolated || cfg.VerifyLLMSystemPrompt != "judge" {
		t.Fatalf("TaskConfig did not preserve values: %+v", cfg)
	}

	progress := TaskProgress{
		CurrentTurn:      1,
		OuterIteration:   2,
		VerifyRetryCount: 3,
		ConsumedTokens:   4,
		LastCheckpoint:   time.Unix(10, 0),
		LastCompactTurn:  5,
		CompactCount:     6,
		CompactHistory:   []string{"a"},
	}
	if progress.CurrentTurn != 1 || progress.CompactCount != 6 || progress.CompactHistory[0] != "a" {
		t.Fatalf("TaskProgress did not preserve values: %+v", progress)
	}
}

func TestTurnSnapshotHoldsUsagePointer(t *testing.T) {
	t.Parallel()

	usage := &agenttypes.Usage{PromptTokens: 10, CompletionTokens: 20}
	exit := 1
	snap := TurnSnapshot{
		AssistantText:   "text",
		Usage:           usage,
		HadError:        true,
		ErrorMessage:    "boom",
		VerifyExitCode:  &exit,
		EngineStopCause: "max_turns",
	}
	if snap.Usage != usage || snap.Usage.PromptTokens != 10 || snap.Usage.CompletionTokens != 20 {
		t.Fatalf("usage = %+v, want %+v", snap.Usage, usage)
	}
	if snap.VerifyExitCode == nil || *snap.VerifyExitCode != 1 {
		t.Fatalf("VerifyExitCode = %v, want 1", snap.VerifyExitCode)
	}
}

type ctxKey struct{}

func TestTaskHooksInvokeInOrder(t *testing.T) {
	t.Parallel()

	ctx := context.WithValue(context.Background(), ctxKey{}, "session")
	progress := &TaskProgress{}
	var order []string

	hooks := TaskHooks{
		BeforeTurn: func(got context.Context, p *TaskProgress) error {
			if got.Value(ctxKey{}) != "session" {
				return errors.New("context value lost")
			}
			p.CurrentTurn++
			order = append(order, "before")
			return nil
		},
		AfterTurn: func(_ context.Context, p *TaskProgress, res *TaskResult) error {
			if res == nil || p.CurrentTurn != 1 {
				return errors.New("unexpected state in AfterTurn")
			}
			order = append(order, "after")
			return nil
		},
	}

	if err := hooks.BeforeTurn(ctx, progress); err != nil {
		t.Fatalf("BeforeTurn: %v", err)
	}
	result := &TaskResult{FinalSnapshot: &TurnSnapshot{AssistantText: "done"}}
	if err := hooks.AfterTurn(ctx, progress, result); err != nil {
		t.Fatalf("AfterTurn: %v", err)
	}

	if strings.Join(order, ",") != "before,after" {
		t.Fatalf("order = %v, want [before after]", order)
	}
	if progress.CurrentTurn != 1 {
		t.Fatalf("CurrentTurn = %d, want 1", progress.CurrentTurn)
	}
}

type fakeSwapper struct {
	current  *session.Session
	handoffs []*Task
	err      error
}

func (f *fakeSwapper) Current() *session.Session { return f.current }

func (f *fakeSwapper) Handoff(ctx context.Context, t *Task) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f.handoffs = append(f.handoffs, t)
	return f.err
}

var _ SessionSwapper = (*fakeSwapper)(nil)

func TestSessionSwapperContract(t *testing.T) {
	t.Parallel()

	sw := &fakeSwapper{}
	if sw.Current() != nil {
		t.Fatal("Current() should return the unset session")
	}

	task := &Task{ID: "t1"}
	if err := sw.Handoff(context.Background(), task); err != nil {
		t.Fatalf("Handoff: %v", err)
	}
	if len(sw.handoffs) != 1 || sw.handoffs[0] != task {
		t.Fatalf("handoffs = %v, want [%p]", sw.handoffs, task)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := sw.Handoff(ctx, &Task{ID: "t2"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("Handoff with cancelled ctx = %v, want context.Canceled", err)
	}
	if len(sw.handoffs) != 1 {
		t.Fatalf("cancelled Handoff must not record a handoff, got %d", len(sw.handoffs))
	}
}

type memStore struct {
	sessions map[string]*TaskSession
}

func (m *memStore) Save(_ context.Context, s *TaskSession) error {
	if m.sessions == nil {
		m.sessions = map[string]*TaskSession{}
	}
	m.sessions[s.TaskID] = s
	return nil
}

func (m *memStore) Load(_ context.Context, taskID string) (*TaskSession, error) {
	s, ok := m.sessions[taskID]
	if !ok {
		return nil, errors.New("not found")
	}
	return s, nil
}

func (m *memStore) Delete(_ context.Context, taskID string) error {
	delete(m.sessions, taskID)
	return nil
}

func (m *memStore) List(_ context.Context, sessionID string) ([]*TaskSession, error) {
	var out []*TaskSession
	for _, s := range m.sessions {
		if s.SessionID == sessionID {
			out = append(out, s)
		}
	}
	return out, nil
}

var _ SessionStore = (*memStore)(nil)

func TestSessionStoreContract(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := &memStore{}
	session := &TaskSession{TaskID: "t1", SessionID: "s1", State: "running", Messages: []string{"m"}}
	if err := store.Save(ctx, session); err != nil {
		t.Fatalf("Save: %v", err)
	}
	loaded, err := store.Load(ctx, "t1")
	if err != nil || loaded != session {
		t.Fatalf("Load = %v, %v; want %p, nil", loaded, err, session)
	}
	list, err := store.List(ctx, "s1")
	if err != nil || len(list) != 1 {
		t.Fatalf("List = %v, %v; want one session", list, err)
	}
	if err := store.Delete(ctx, "t1"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := store.Load(ctx, "t1"); err == nil {
		t.Fatal("Load after Delete succeeded, want error")
	}
}
