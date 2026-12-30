package factory

import (
	"log/slog"
	"time"

	"github.com/xichan96/cortex/agent/types"
	agentutils "github.com/xichan96/cortex/agent/utils"
	"github.com/xichan96/cortex/pkg/logger"
	sessionTools "github.com/xichan96/cortex/session/tools"
)

// progressMonitorFor returns (creating on first use) the per-session progress
// monitor. The map is guarded by f.mu, which callers of wrapSessionTool hold
// for the duration of CreateSession.
func (f *sessionFactory) progressMonitorFor(sessionID string) *agentutils.ProgressMonitor {
	if f.progressMonitors == nil {
		f.progressMonitors = make(map[string]*agentutils.ProgressMonitor)
	}
	m, ok := f.progressMonitors[sessionID]
	if !ok {
		m = agentutils.NewProgressMonitor(time.Now())
		f.progressMonitors[sessionID] = m
	}
	return m
}

// forgetProgressMonitor drops a session's monitor when the session closes.
func (f *sessionFactory) forgetProgressMonitor(sessionID string) {
	delete(f.progressMonitors, sessionID)
}

// SetProgressGoal records the user request the judge compares recent tool
// calls against. Called by the session at the start of every turn; a no-op
// when no judge is installed.
func (f *sessionFactory) SetProgressGoal(sessionID, goal string) {
	if f.progressJudge == nil {
		return
	}
	f.mu.Lock()
	m := f.progressMonitors[sessionID]
	f.mu.Unlock()
	if m != nil {
		m.SetGoal(goal)
	}
}

// wrapProgressJudge adds the semantic progress monitor wrapper when the host
// installed a judge. It is a no-op otherwise, so the default wrapper stack is
// unchanged.
func (f *sessionFactory) wrapProgressJudge(inner types.Tool, sessionID string) types.Tool {
	if f.progressJudge == nil {
		return inner
	}
	return sessionTools.WrapProgressJudge(inner, sessionID, f.progressMonitorFor(sessionID), f.progressJudge, f.onProgressJudgeEvent)
}

// onProgressJudgeEvent turns a judge verdict into session-level action:
//   - warn: inject a corrective reminder into the running turn (Steer), so the
//     model sees it before its next iteration without cancelling anything.
//   - stop: cancel the current turn and surface the reason as an event.
//
// Both are best-effort: a session that already finished is simply ignored.
func (f *sessionFactory) onProgressJudgeEvent(sessionID string, ev sessionTools.ProgressJudgeEvent) {
	f.mu.Lock()
	sess := f.sessions[sessionID]
	f.mu.Unlock()
	if sess == nil {
		return
	}
	switch ev.Action {
	case "warn":
		logger.Warn("[session] progress monitor warning",
			slog.String("session_id", sessionID),
			slog.String("reason", ev.Reason))
		if err := sess.TrySteer(types.AgentInput{Text: ev.Message}); err != nil {
			logger.Info("[session] progress monitor warning not injected",
				slog.String("session_id", sessionID),
				slog.String("error", err.Error()))
		}
	case "stop":
		logger.Warn("[session] progress monitor stopped the turn",
			slog.String("session_id", sessionID),
			slog.String("reason", ev.Reason))
		sess.EmitProgressStop(ev.Message)
		sess.CancelCurrentTurn()
	}
}
