package agent

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/xichan96/cortex/agent/hooks"
	"github.com/xichan96/cortex/agent/types"
)

func TestMailboxUnsubscribeAllAndNilSafety(t *testing.T) {
	mb := NewMailbox(4, 0)
	fired := 0
	id := mb.SubscribeAll(func() { fired++ })
	if id == "" {
		t.Fatal("SubscribeAll returned an empty id")
	}
	if err := mb.Put("t1", testResult("completed")); err != nil {
		t.Fatalf("Put: %v", err)
	}
	if fired != 1 {
		t.Fatalf("global subscriber fired %d times, want 1", fired)
	}
	mb.UnsubscribeAll(id)
	if err := mb.Put("t2", testResult("completed")); err != nil {
		t.Fatalf("Put: %v", err)
	}
	if fired != 1 {
		t.Fatalf("unsubscribed callback fired again (total %d)", fired)
	}

	// Empty id and nil mailbox are no-ops.
	mb.UnsubscribeAll("")
	mb.Unsubscribe("t1", "")

	var nilMB *Mailbox
	if got := nilMB.SubscribeAll(func() {}); got != "" {
		t.Errorf("nil SubscribeAll = %q, want empty", got)
	}
	nilMB.UnsubscribeAll("x") // must not panic
	if err := nilMB.Put("t", testResult("completed")); err != nil {
		t.Errorf("nil Put = %v", err)
	}
	_ = nilMB.Put("", testResult("completed")) // no-op even with a body
	if got := nilMB.Peek("t"); got != nil {
		t.Errorf("nil Peek = %v", got)
	}
	if got := nilMB.Drain("t"); got != nil {
		t.Errorf("nil Drain = %v", got)
	}
	if got := nilMB.DrainAll(); got != nil {
		t.Errorf("nil DrainAll = %v", got)
	}
	if got := nilMB.Len(); got != 0 {
		t.Errorf("nil Len = %d", got)
	}
	nilMB.Drop() // must not panic
}

func TestMailboxFullErrorClassifier(t *testing.T) {
	if IsMailboxFullError(nil) {
		t.Error("nil error classified as full")
	}
	if IsMailboxFullError(errors.New("other")) {
		t.Error("unrelated error classified as full")
	}
	if !IsMailboxFullError(&mailboxFullError{}) {
		t.Error("mailboxFullError not classified as full")
	}

	mb := NewMailbox(1, 0)
	if err := mb.Put("a", testResult("completed")); err != nil {
		t.Fatalf("first Put: %v", err)
	}
	// Re-putting the same task updates the entry instead of growing the map.
	if err := mb.Put("a", testResult("error")); err != nil {
		t.Fatalf("same-task Put: %v", err)
	}
	err := mb.Put("b", testResult("completed"))
	if !IsMailboxFullError(err) {
		t.Fatalf("overflow Put = %v, want mailbox-full", err)
	}
}

func TestItoa(t *testing.T) {
	if got := itoa(0); got != "0" {
		t.Errorf("itoa(0) = %q", got)
	}
	if got := itoa(7); got != "7" {
		t.Errorf("itoa(7) = %q", got)
	}
	if got := itoa(12345); got != "12345" {
		t.Errorf("itoa(12345) = %q", got)
	}
}

func TestDelegateResultEnvelopeHelpers(t *testing.T) {
	errEnv := NewErrorDelegateResult("general", errors.New("boom"))
	if errEnv.Status != DelegateStatusError || !strings.Contains(errEnv.Error, "boom") {
		t.Fatalf("error envelope = %+v", errEnv)
	}
	if errEnv.TimestampMS == 0 {
		t.Error("error envelope missing timestamp")
	}

	if got := DelegateResultFromResult("general", nil, nil); got.Status != DelegateStatusCompleted || got.Output != "" {
		t.Fatalf("nil result envelope = %+v", got)
	}

	result := &Result{
		Status:       "",
		Error:        errors.New("partial failure"),
		FilesChanged: []string{"a.go"},
		Iterations:   3,
		Usage:        types.Usage{TotalTokens: 9},
		Duration:     1500 * time.Millisecond,
	}
	env := DelegateResultFromResult("general", result, nil)
	if env.Status != DelegateStatusError {
		t.Errorf("derived status = %q, want error", env.Status)
	}
	if env.DurationMS != 1500 {
		t.Errorf("duration = %d, want 1500", env.DurationMS)
	}
	if env.Iterations != 3 || env.Usage.TotalTokens != 9 || len(env.FilesChanged) != 1 {
		t.Errorf("structured fields lost: %+v", env)
	}
	if !strings.Contains(env.Error, "partial failure") {
		t.Errorf("error text = %q", env.Error)
	}

	// An explicit status wins over the derived one.
	env = DelegateResultFromResult("general", &Result{Status: "custom", Duration: 0}, nil)
	if env.Status != "custom" || env.DurationMS != 0 {
		t.Errorf("explicit status envelope = %+v", env)
	}
}

func TestDelegateResultTruncated(t *testing.T) {
	var nilEnv *DelegateResult
	if got := nilEnv.Truncated(10); got != "" {
		t.Errorf("nil Truncated = %q", got)
	}

	env := &DelegateResult{
		Agent:      "general",
		Status:     DelegateStatusCompleted,
		AgentPath:  "/root/general",
		ParentPath: "/root",
	}
	text := env.Truncated(0) // default limit
	if !strings.Contains(text, "Task name: /root") || !strings.Contains(text, "Sender: /root/general") {
		t.Fatalf("path fields not used: %q", text)
	}
	if !strings.Contains(text, "(no output)") {
		t.Fatalf("empty payload = %q, want placeholder", text)
	}

	env = &DelegateResult{Agent: "general", Status: DelegateStatusCompleted, Output: "abcdefghij"}
	text = env.Truncated(4)
	if !strings.Contains(text, "abcd…(truncated)") {
		t.Fatalf("truncated payload = %q", text)
	}
	// Fallback path naming when the path fields are empty.
	if !strings.Contains(text, "/root/general") || !strings.Contains(text, "Task name: /root") {
		t.Fatalf("fallback naming missing: %q", text)
	}

	errEnv := &DelegateResult{Agent: "general", Status: DelegateStatusError, Error: "kaboom"}
	if text := errEnv.Truncated(100); !strings.Contains(text, "Agent errored: kaboom") {
		t.Fatalf("error truncation = %q", text)
	}
}

func TestDelegateContextAndAgentInput(t *testing.T) {
	tests := []struct {
		name string
		req  *Request
		want string
	}{
		{"both", &Request{Prompt: "p", Input: "i"}, "p\n\ni"},
		{"prompt only", &Request{Prompt: "p"}, "p"},
		{"input only", &Request{Input: "i"}, "i"},
		{"empty", &Request{}, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := delegateContext(tc.req); got != tc.want {
				t.Fatalf("delegateContext = %q, want %q", got, tc.want)
			}
		})
	}

	// No files: a plain text input.
	in := buildAgentInput(&Request{Input: "  hello  "})
	if in.Text != "hello" || len(in.Parts) != 0 {
		t.Fatalf("plain input = %+v", in)
	}
	if in := buildAgentInput(&Request{}); in.Text != "" {
		t.Fatalf("empty input = %+v", in)
	}

	// Files-only and text+files produce parts, truncating large attachments.
	big := strings.Repeat("x", subagentMaxFileBytes+5)
	in = buildAgentInput(&Request{Files: []FileAttachment{{Path: "p.txt", Name: "p.txt", Content: []byte(big)}}})
	if len(in.Parts) != 1 {
		t.Fatalf("files-only parts = %d, want 1", len(in.Parts))
	}
	body := in.Parts[0].(types.TextPart).Text
	if !strings.Contains(body, "--- file: p.txt (p.txt) ---") || !strings.Contains(body, "…(truncated)") {
		t.Fatalf("attachment body = %q", body)
	}

	in = buildAgentInput(&Request{Input: "text", Files: []FileAttachment{{Path: "a", Name: "a", Content: []byte("small")}}})
	if len(in.Parts) != 2 {
		t.Fatalf("text+file parts = %d, want 2", len(in.Parts))
	}
}

func TestStatusAndFilesChangedHelpers(t *testing.T) {
	if got := statusFromStreamError(nil); got != DelegateStatusError {
		t.Errorf("nil → %q", got)
	}
	if got := statusFromStreamError(context.DeadlineExceeded); got != DelegateStatusTimeout {
		t.Errorf("deadline → %q", got)
	}
	if got := statusFromStreamError(context.Canceled); got != DelegateStatusCancelled {
		t.Errorf("cancel → %q", got)
	}
	if got := statusFromStreamError(errors.New("other")); got != DelegateStatusError {
		t.Errorf("other → %q", got)
	}

	tests := []struct {
		name string
		ev   *types.ToolEvent
		want string
	}{
		{"nil event", nil, ""},
		{"nil input", &types.ToolEvent{ToolName: "Write", Event: types.StreamEventToolInputStart}, ""},
		{"other tool", &types.ToolEvent{ToolName: "Bash", Event: types.StreamEventToolInputStart, Input: map[string]interface{}{"file_path": "x"}}, ""},
		{"wrong phase", &types.ToolEvent{ToolName: "Edit", Event: "tool_call", Input: map[string]interface{}{"file_path": "x"}}, ""},
		{"file_path", &types.ToolEvent{ToolName: "Write", Event: types.StreamEventToolInputStart, Input: map[string]interface{}{"file_path": "a.go"}}, "a.go"},
		{"path fallback", &types.ToolEvent{ToolName: "Edit", Event: types.StreamEventToolInputStart, Input: map[string]interface{}{"path": "b.go"}}, "b.go"},
		{"empty path", &types.ToolEvent{ToolName: "Write", Event: types.StreamEventToolInputStart, Input: map[string]interface{}{"file_path": ""}}, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := filesChangedFromToolEvent(tc.ev); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestSubagentBuildConfigAndTracer(t *testing.T) {
	info := &Info{
		Name:        "general",
		Mode:        ModeSubagent,
		Prompt:      "be helpful",
		Temperature: floatPtr(0.3),
		TopP:        floatPtr(0.9),
	}
	sa, err := NewSubagent(info, newSubagentMockLLMProvider([]string{"x"}), nil, 0)
	if err != nil {
		t.Fatalf("NewSubagent: %v", err)
	}
	impl := sa.(*subagentImpl)

	cfg := impl.buildConfig(&Request{})
	if !strings.Contains(cfg.SystemMessage, SubagentSystemGuidelines) || !strings.Contains(cfg.SystemMessage, "be helpful") {
		t.Errorf("system message = %q", cfg.SystemMessage)
	}
	if cfg.Temperature != float32(0.3) || cfg.TopP != float32(0.9) {
		t.Errorf("temperature/topP = %v/%v", cfg.Temperature, cfg.TopP)
	}
	if cfg.MaxIterations != subagentMaxIterations || cfg.Timeout != subagentExecuteTimeout {
		t.Errorf("limits = %d/%v", cfg.MaxIterations, cfg.Timeout)
	}
	if cfg.EnableMemoryCompress || cfg.MaxHistoryMessages != 48 {
		t.Errorf("memory settings = %+v", cfg)
	}

	// Without prompt/temperature/topP the defaults stay untouched.
	plain := &subagentImpl{info: &Info{Name: "general", Mode: ModeSubagent}}
	cfg = plain.buildConfig(&Request{})
	if cfg.SystemMessage != SubagentSystemGuidelines {
		t.Errorf("plain system message = %q", cfg.SystemMessage)
	}
	// types.NewAgentConfig defaults survive when the Info fields are nil.
	if cfg.Temperature != 0.7 || cfg.TopP != 1 {
		t.Errorf("plain temperature/topP = %v/%v, want library defaults", cfg.Temperature, cfg.TopP)
	}

	// WithTracer returns the same impl.
	tracer := recordingTracer{}
	if got := impl.WithTracer(tracer); got != impl || impl.tracer == nil {
		t.Fatal("WithTracer did not install the tracer")
	}
}

func TestLoadPrompt(t *testing.T) {
	if got := loadPrompt("general"); got == "" {
		t.Error("general prompt is empty")
	}
	if got := loadPrompt("does-not-exist"); got != "" {
		t.Errorf("missing prompt = %q, want empty", got)
	}
}

type recordingTracer struct{}

func (recordingTracer) Record(hooks.TraceEvent) {}
func (recordingTracer) Flush() error            { return nil }
func (recordingTracer) Close() error            { return nil }

func TestSubagentManagerExecuteAndNilSafety(t *testing.T) {
	sm := newTestSubagentManager(t, newSubagentMockLLMProvider([]string{"task output"}))
	res, err := sm.Execute(context.Background(), "general", "do it")
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if res.Output != "task output" {
		t.Errorf("output = %q", res.Output)
	}

	if _, err := sm.ExecuteWithSession(context.Background(), "sess", "nonexistent", "x"); err == nil {
		t.Error("unknown agent must fail")
	}

	var nilSM *SubagentManager
	if res, err := nilSM.ExecuteWithSession(context.Background(), "", "general", "x"); res != nil || err != nil {
		t.Errorf("nil ExecuteWithSession = %v, %v", res, err)
	}
	if res, err := nilSM.Execute(context.Background(), "general", "x"); res != nil || err != nil {
		t.Errorf("nil Execute = %v, %v", res, err)
	}
	nilSM.Close()
	nilSM.CloseSession("sess")
	nilSM.SetNotifier(nil)
	nilSM.SetMaxConcurrentSpawns(0)
	nilSM.SetSessionTracer("sess", nil)
	nilSM.attachSessionTracer("sess", nil)
	nilSM.registerSubagentCancel("", "", nil)
	nilSM.unregisterSubagentCancel("", "")
	nilSM.cancelSessionAll("")
	if h, err := nilSM.Spawn(context.Background(), "sess", &Request{AgentName: "general"}, RootAgentPath(), nil, SpawnOptions{}); h != nil || err != nil {
		t.Errorf("nil Spawn = %v, %v", h, err)
	}

	empty := &SubagentManager{}
	if h, err := empty.Spawn(context.Background(), "sess", &Request{AgentName: "general"}, RootAgentPath(), nil, SpawnOptions{}); h != nil || err != nil {
		t.Errorf("manager-less Spawn = %v, %v", h, err)
	}
}

func TestSubagentManagerSpawnEdges(t *testing.T) {
	t.Run("model override rejected", func(t *testing.T) {
		sm := newTestSubagentManager(t, newSubagentMockLLMProvider([]string{"x"}))
		if _, err := sm.Spawn(context.Background(), "s", &Request{AgentName: "general"}, RootAgentPath(), nil, SpawnOptions{Model: "other"}); err == nil {
			t.Fatal("model override must be rejected")
		}
	})

	t.Run("unknown agent", func(t *testing.T) {
		sm := newTestSubagentManager(t, newSubagentMockLLMProvider([]string{"x"}))
		if _, err := sm.Spawn(context.Background(), "s", &Request{AgentName: "nope"}, RootAgentPath(), nil, SpawnOptions{}); err == nil {
			t.Fatal("unknown agent must fail")
		}
		sm.mu.RLock()
		registered := len(sm.sessionCancels)
		sm.mu.RUnlock()
		if registered != 0 {
			t.Fatalf("cancel leaked after failed Spawn: %d buckets", registered)
		}
	})

	t.Run("mailbox fallback without notifier", func(t *testing.T) {
		sm := newTestSubagentManager(t, newSubagentMockLLMProvider([]string{"fallback output"}))
		mb := NewMailbox(0, 0)
		h, err := sm.Spawn(context.Background(), "s", &Request{AgentName: "general", Input: "go"}, RootAgentPath(), mb, SpawnOptions{TimeoutMS: 5000})
		if err != nil {
			t.Fatalf("Spawn: %v", err)
		}
		<-h.Done
		if got := mb.Peek(h.TaskID); got == nil || got.Output != "fallback output" {
			t.Fatalf("mailbox result = %+v", got)
		}
		if h.AgentPath.String() != "/root/general" {
			t.Errorf("agent path = %q", h.AgentPath.String())
		}
	})

	t.Run("cancelled parent while semaphore is full", func(t *testing.T) {
		sm := newTestSubagentManager(t, newSubagentMockLLMProvider([]string{"never"}))
		sm.spawnSem = make(chan struct{}, 1)
		sm.spawnSem <- struct{}{} // occupy the only slot
		mb := NewMailbox(0, 0)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		h, err := sm.Spawn(ctx, "s", &Request{AgentName: "general", Input: "go"}, RootAgentPath(), mb, SpawnOptions{})
		if err != nil {
			t.Fatalf("Spawn: %v", err)
		}
		<-h.Done
		if got := mb.Peek(h.TaskID); got != nil {
			t.Fatalf("cancelled spawn delivered a result: %+v", got)
		}
	})
}

func TestSubagentManagerSessionTracerAndSpawnsConfig(t *testing.T) {
	sm := newTestSubagentManager(t, newSubagentMockLLMProvider([]string{"x"}))
	sm.SetMaxConcurrentSpawns(0)
	if cap(sm.spawnSem) != DefaultMaxConcurrentSpawns {
		t.Fatalf("semaphore capacity = %d, want default %d", cap(sm.spawnSem), DefaultMaxConcurrentSpawns)
	}
	sm.SetMaxConcurrentSpawns(2)
	if cap(sm.spawnSem) != 2 {
		t.Fatalf("semaphore capacity = %d, want 2", cap(sm.spawnSem))
	}

	tracer := recordingTracer{}
	sm.SetSessionTracer("sess", tracer)
	if got := sm.sessionTracer("sess"); got == nil {
		t.Fatal("session tracer not stored")
	}
	sa, err := sm.manager.GetSubagent("general")
	if err != nil {
		t.Fatalf("GetSubagent: %v", err)
	}
	sm.attachSessionTracer("sess", sa)
	if impl, ok := sa.(*subagentImpl); !ok || impl.tracer == nil {
		t.Fatal("tracer not attached to the subagent")
	}
	// A non-subagent implementation is ignored, as is a nil one.
	sm.attachSessionTracer("sess", nil)
	sm.attachSessionTracer("missing", sa)

	sm.SetSessionTracer("sess", nil)
	if got := sm.sessionTracer("sess"); got != nil {
		t.Fatal("nil tracer did not clear the session entry")
	}
}

type captureMemory struct {
	savedInputs  []map[string]interface{}
	savedOutputs []map[string]interface{}
}

func (m *captureMemory) LoadMemoryVariables(context.Context) (map[string]interface{}, error) {
	return nil, nil
}
func (m *captureMemory) SaveContext(_ context.Context, in, out map[string]interface{}) error {
	m.savedInputs = append(m.savedInputs, in)
	m.savedOutputs = append(m.savedOutputs, out)
	return nil
}
func (m *captureMemory) Clear(context.Context) error { return nil }
func (m *captureMemory) GetChatHistory(context.Context) ([]types.Message, error) {
	return nil, nil
}
func (m *captureMemory) CompressMemory(context.Context, types.LLMProvider, int) error { return nil }

func TestSubagentToolDescriptionAndReplay(t *testing.T) {
	if got := NewSubagentTool(nil).Description(); got == "" {
		t.Fatal("empty Description")
	}

	sm := newTestSubagentManager(t, newSubagentMockLLMProvider([]string{"x"}))
	sm.config.ReplayToParentMemory = true
	tool := NewSubagentTool(sm)

	// No parent memory in the context: replay is a no-op.
	tool.maybeReplayToParentMemory(context.Background(), "general", "task", &Result{Output: "o"})

	mem := &captureMemory{}
	longTask := strings.Repeat("t", replayTaskMax+10)
	longOutput := strings.Repeat("o", replayOutputMax+10)
	ctx := WithParentMemory(context.Background(), &ParentMemoryContext{SessionID: "sess", Memory: mem})
	tool.maybeReplayToParentMemory(ctx, "general", longTask, &Result{Output: longOutput})

	if len(mem.savedInputs) != 1 || len(mem.savedOutputs) != 1 {
		t.Fatalf("replay saved %d/%d entries, want 1", len(mem.savedInputs), len(mem.savedOutputs))
	}
	input, _ := mem.savedInputs[0]["input"].(string)
	if !strings.HasPrefix(input, "[subagent general] t") || !strings.HasSuffix(input, "…") {
		t.Fatalf("replay input = %q", input)
	}
	output, _ := mem.savedOutputs[0]["output"].(string)
	if len(output) != replayOutputMax+len("…") || !strings.HasSuffix(output, "…") {
		t.Fatalf("replay output length = %d, want truncated", len(output))
	}

	// A parent memory context without a provider is ignored.
	tool.maybeReplayToParentMemory(WithParentMemory(context.Background(), &ParentMemoryContext{SessionID: "sess"}), "general", "t", &Result{})
}

func TestSpawnAgentToolEdges(t *testing.T) {
	nilTool := NewSpawnAgentTool(nil, nil, nil, nil)
	out, err := nilTool.Execute(context.Background(), map[string]interface{}{"agent": "general", "task": "x"})
	if err != nil {
		t.Fatalf("nil manager Execute error: %v", err)
	}
	if m, ok := out.(map[string]interface{}); !ok || m["error"] == nil {
		t.Fatalf("nil manager output = %v", out)
	}

	sm := newTestSubagentManager(t, newSubagentMockLLMProvider([]string{"spawned"}))
	tool := NewSpawnAgentTool(sm, func() *Mailbox { return nil }, nil, nil)
	if _, err := tool.Execute(context.Background(), map[string]interface{}{"agent": "general"}); err == nil {
		t.Fatal("missing task must fail")
	}

	// A manager without an inner manager reports spawn unavailable.
	broken := NewSpawnAgentTool(&SubagentManager{}, nil, nil, nil)
	out, err = broken.Execute(context.Background(), map[string]interface{}{"agent": "general", "task": "x"})
	if err != nil {
		t.Fatalf("broken manager Execute error: %v", err)
	}
	if m := out.(map[string]interface{}); m["error"] != "spawn unavailable" {
		t.Fatalf("broken manager output = %v", out)
	}

	// timeout_ms is accepted as both int64 and int; nil path/sessionID fall back
	// to the root path and an empty session.
	for _, timeout := range []interface{}{int64(5000), 5000} {
		mb := NewMailbox(0, 0)
		spawnTool := NewSpawnAgentTool(sm, func() *Mailbox { return mb }, nil, nil)
		out, err := spawnTool.Execute(context.Background(), map[string]interface{}{
			"agent": "general", "task": "do", "task_name": "named", "timeout_ms": timeout,
		})
		if err != nil {
			t.Fatalf("timeout %T: Execute: %v", timeout, err)
		}
		m := out.(map[string]interface{})
		taskID, _ := m["task_id"].(string)
		if taskID == "" || m["task_name"] != "named" {
			t.Fatalf("timeout %T output = %v", timeout, m)
		}
		wait := NewWaitAgentTool(sm, func() *Mailbox { return mb }, time.Second)
		got, err := wait.Execute(context.Background(), map[string]interface{}{"task_id": taskID})
		if err != nil {
			t.Fatalf("wait: %v", err)
		}
		if wm := got.(map[string]interface{}); wm["completed"] != true {
			t.Fatalf("wait output = %v", wm)
		}
	}
}

func TestWaitAgentToolEdges(t *testing.T) {
	noMailbox := NewWaitAgentTool(nil, func() *Mailbox { return nil }, 0)
	if noMailbox.defaultTimeout != DefaultWaitAgentTimeout {
		t.Fatalf("default timeout = %v", noMailbox.defaultTimeout)
	}
	if _, err := noMailbox.Execute(context.Background(), map[string]interface{}{}); err == nil {
		t.Fatal("missing task_id must fail")
	}
	out, err := noMailbox.Execute(context.Background(), map[string]interface{}{"task_id": "t"})
	if err != nil {
		t.Fatalf("no mailbox Execute: %v", err)
	}
	if m := out.(map[string]interface{}); m["timed_out"] != true {
		t.Fatalf("no mailbox output = %v", m)
	}

	// A prefilled mailbox takes the fast path; timeout_ms is decoded but unused.
	mb := NewMailbox(0, 0)
	if err := mb.Put("t1", &DelegateResult{Agent: "general", Status: DelegateStatusCompleted, Output: "done"}); err != nil {
		t.Fatal(err)
	}
	sm := &SubagentManager{config: &SubagentConfig{Enabled: true, CompletionMaxRunes: 5}}
	wait := NewWaitAgentTool(sm, func() *Mailbox { return mb }, time.Second)
	for _, timeout := range []interface{}{int64(1000), 1000} {
		_ = mb.Put("t1", &DelegateResult{Agent: "general", Status: DelegateStatusCompleted, Output: "done"})
		out, err := wait.Execute(context.Background(), map[string]interface{}{"task_id": "t1", "timeout_ms": timeout})
		if err != nil {
			t.Fatalf("timeout %T: %v", timeout, err)
		}
		m := out.(map[string]interface{})
		if m["completed"] != true {
			t.Fatalf("timeout %T output = %v", timeout, m)
		}
	}

	// Without a manager the default truncation limit applies.
	plain := NewWaitAgentTool(nil, func() *Mailbox { return mb }, time.Second)
	_ = mb.Put("t2", &DelegateResult{Agent: "general", Status: DelegateStatusCompleted, Output: strings.Repeat("z", DefaultDelegateTruncatedRunes+10)})
	out, err = plain.Execute(context.Background(), map[string]interface{}{"task_id": "t2"})
	if err != nil {
		t.Fatalf("plain wait: %v", err)
	}
	msg, _ := out.(map[string]interface{})["message"].(string)
	if !strings.Contains(msg, "…(truncated)") {
		t.Fatalf("message = %q, want default truncation", msg)
	}
}

func TestSpawnToolContractsAndClosers(t *testing.T) {
	sm := newTestSubagentManager(t, newSubagentMockLLMProvider([]string{"x"}))
	tools := []types.Tool{
		NewSpawnAgentTool(sm, nil, nil, nil),
		NewWaitAgentTool(sm, nil, time.Second),
	}
	for _, tool := range tools {
		if tool.Name() == "" || tool.Description() == "" || tool.Schema() == nil {
			t.Errorf("%s: incomplete tool contract", tool.Name())
		}
		if meta := tool.Metadata(); meta.Extra["no_cache"] != true {
			t.Errorf("%s: no_cache metadata missing: %+v", tool.Name(), meta)
		}
	}

	// Closing a subagent implementation is a no-op; closing an unknown agent is
	// a safe no-op too.
	sa, err := sm.manager.GetSubagent("general")
	if err != nil {
		t.Fatalf("GetSubagent: %v", err)
	}
	sa.Close()
	sm.manager.CloseAgent("missing")

	ctx := context.Background()
	if got := WithParentMemory(ctx, nil); got != ctx {
		t.Error("WithParentMemory(nil) must return the original context")
	}
}

func TestManagerResultFromSessionEdges(t *testing.T) {
	if got := managerResultFromSession(nil); got != nil {
		t.Fatalf("nil result = %+v", got)
	}
	errRes := managerResultFromSession(&Result{Error: errors.New("boom")})
	if errRes.Status != "error" || !strings.Contains(errRes.Error, "boom") {
		t.Fatalf("error result = %+v", errRes)
	}
	okRes := managerResultFromSession(&Result{Output: "hi", Duration: time.Second, FilesChanged: []string{"a"}})
	if okRes.Status != "completed" || okRes.DurationMS != 1000 || len(okRes.FilesChanged) != 1 {
		t.Fatalf("completed result = %+v", okRes)
	}
	custom := managerResultFromSession(&Result{Status: "custom"})
	if custom.Status != "custom" {
		t.Fatalf("explicit status = %q", custom.Status)
	}
}
