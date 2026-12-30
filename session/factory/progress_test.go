package factory

import (
	"context"
	"testing"
	"time"

	agentutils "github.com/xichan96/cortex/agent/utils"
	"github.com/xichan96/cortex/session"
	sessionTools "github.com/xichan96/cortex/session/tools"
)

func TestWithProgressJudge_DisabledByDefault(t *testing.T) {
	f := newTestFactory(t, getTestConfig())
	if f.progressJudge != nil {
		t.Fatal("progress judge must be nil by default")
	}
	inner := &deferredMockTool{name: "Bash"}
	if got := f.wrapProgressJudge(inner, "sess-1"); got != inner {
		t.Fatal("wrapProgressJudge must be a no-op without a judge")
	}
}

func TestWithProgressJudge_InstallsJudge(t *testing.T) {
	cfg := getTestConfig()
	judge := agentutils.ProgressJudgeFunc(func(context.Context, agentutils.ProgressJudgeSnapshot) (string, string, error) {
		return "continue", "", nil
	})
	raw, err := New(cfg, WithProgressJudge(judge))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(raw.CloseAll)
	f := raw.(*sessionFactory)
	if f.progressJudge == nil {
		t.Fatal("WithProgressJudge must install the judge")
	}
	inner := &deferredMockTool{name: "Bash"}
	wrapped := f.wrapProgressJudge(inner, "sess-1")
	if wrapped == inner {
		t.Fatal("wrapProgressJudge must wrap when a judge is installed")
	}
	if f.progressMonitors["sess-1"] == nil {
		t.Fatal("wrapProgressJudge must create the per-session monitor")
	}
}

func TestProgressMonitorFor_ReusesAndForgets(t *testing.T) {
	f := newTestFactory(t, getTestConfig())
	m1 := f.progressMonitorFor("sess-1")
	m2 := f.progressMonitorFor("sess-1")
	if m1 != m2 {
		t.Fatal("progressMonitorFor must reuse the per-session monitor")
	}
	if f.progressMonitorFor("sess-2") == m1 {
		t.Fatal("different sessions must not share a monitor")
	}
	f.forgetProgressMonitor("sess-1")
	if f.progressMonitors["sess-1"] != nil {
		t.Fatal("forgetProgressMonitor must drop the monitor")
	}
	if f.progressMonitorFor("sess-1") == m1 {
		t.Fatal("a forgotten session must get a fresh monitor")
	}
}

func TestSetProgressGoal_NoJudgeIsNoop(t *testing.T) {
	f := newTestFactory(t, getTestConfig())
	f.SetProgressGoal("sess-1", "do the thing")
	if len(f.progressMonitors) != 0 {
		t.Fatal("SetProgressGoal must not allocate monitors without a judge")
	}
}

func TestSetProgressGoal_RecordsGoal(t *testing.T) {
	judge := agentutils.ProgressJudgeFunc(func(context.Context, agentutils.ProgressJudgeSnapshot) (string, string, error) {
		return "continue", "", nil
	})
	f := newTestFactory(t, getTestConfig())
	f.progressJudge = judge
	m := f.progressMonitorFor("sess-1")
	f.SetProgressGoal("sess-1", "  fix the failing test  ")
	for i := 0; i < agentutils.ProgressJudgeMinCalls; i++ {
		m.Record("Bash", map[string]interface{}{"command": "make"}, "out", false)
	}
	snap, ok := m.Begin()
	if !ok {
		t.Fatal("expected judge snapshot")
	}
	if snap.Request != "fix the failing test" {
		t.Fatalf("request = %q", snap.Request)
	}
}

func TestOnProgressJudgeEvent_UnknownSessionIgnored(t *testing.T) {
	f := newTestFactory(t, getTestConfig())
	// Must not panic or block when the session is gone.
	f.onProgressJudgeEvent("missing", sessionTools.ProgressJudgeEvent{Action: "stop", Message: "x"})
}

func TestOnProgressJudgeEvent_WarnSteersRunningSession(t *testing.T) {
	f := newTestFactory(t, getTestConfig())
	sess := session.NewSession(session.SessionOptions{ID: "sess-warn", Ctx: context.Background()})
	f.mu.Lock()
	f.sessions["sess-warn"] = sess
	f.mu.Unlock()

	// No turn is running, so TrySteer reports ErrSteerInactive; the handler must
	// swallow it rather than panic or block.
	f.onProgressJudgeEvent("sess-warn", sessionTools.ProgressJudgeEvent{
		Action:  "warn",
		Reason:  "repetitive",
		Message: "please change approach",
	})
}

func TestOnProgressJudgeEvent_StopEmitsAndCancels(t *testing.T) {
	f := newTestFactory(t, getTestConfig())
	sess := session.NewSession(session.SessionOptions{ID: "sess-stop", Ctx: context.Background()})
	events := make(chan *session.Event, 4)
	sess.Subscribe(session.ObserverFunc(func(ev *session.Event) {
		select {
		case events <- ev:
		default:
		}
	}))
	f.mu.Lock()
	f.sessions["sess-stop"] = sess
	f.mu.Unlock()

	f.onProgressJudgeEvent("sess-stop", sessionTools.ProgressJudgeEvent{
		Action:  "stop",
		Reason:  "stuck",
		Message: "Progress monitor stopped the turn: stuck",
	})

	select {
	case ev := <-events:
		if ev.Type != session.EventTypeProgressStop {
			t.Fatalf("event type = %q, want %q", ev.Type, session.EventTypeProgressStop)
		}
		if ev.Content != "Progress monitor stopped the turn: stuck" {
			t.Fatalf("event content = %q", ev.Content)
		}
	case <-time.After(time.Second):
		t.Fatal("expected a progress_stop event")
	}
}

func TestEmitProgressStop_NilSession(t *testing.T) {
	var s *session.Session
	s.EmitProgressStop("reason") // must not panic
}
