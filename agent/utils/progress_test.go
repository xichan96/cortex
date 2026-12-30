package utils

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestProgressMonitor_BeginGates(t *testing.T) {
	m := NewProgressMonitor(time.Now())
	if _, ok := m.Begin(); ok {
		t.Fatal("empty monitor must not be judged")
	}
	for i := 0; i < ProgressJudgeMinCalls-1; i++ {
		m.Record("Bash", map[string]interface{}{"command": "ls"}, "out", false)
	}
	if _, ok := m.Begin(); ok {
		t.Fatalf("must not judge before %d calls", ProgressJudgeMinCalls)
	}
	m.Record("Bash", map[string]interface{}{"command": "ls"}, "out", false)
	snap, ok := m.Begin()
	if !ok {
		t.Fatalf("expected judge at %d calls", ProgressJudgeMinCalls)
	}
	if snap.ToolCalls != ProgressJudgeMinCalls {
		t.Fatalf("tool_calls = %d, want %d", snap.ToolCalls, ProgressJudgeMinCalls)
	}
	if len(snap.RecentCalls) != ProgressJudgeMinCalls {
		t.Fatalf("recent window = %d, want %d", len(snap.RecentCalls), ProgressJudgeMinCalls)
	}
	// In-flight guard: a second Begin must be refused until Finish/Abort.
	if _, ok := m.Begin(); ok {
		t.Fatal("Begin must be refused while a judge call is in flight")
	}
	m.Finish("continue", "")
	// After Finish, the next judge needs ProgressJudgeEvery more calls.
	if _, ok := m.Begin(); ok {
		t.Fatal("must not judge again before ProgressJudgeEvery more calls")
	}
	for i := 0; i < ProgressJudgeEvery; i++ {
		m.Record("Bash", map[string]interface{}{"command": "ls"}, "out", false)
	}
	if _, ok := m.Begin(); !ok {
		t.Fatalf("expected judge after %d more calls", ProgressJudgeEvery)
	}
}

func TestProgressMonitor_WindowCapsAndStats(t *testing.T) {
	m := NewProgressMonitor(time.Time{})
	m.SetGoal("  fix the build  ")
	for i := 0; i < ProgressJudgeWindow+5; i++ {
		m.Record("Bash", map[string]interface{}{"command": "make"}, "same failure", false)
	}
	snap, ok := m.Begin()
	if !ok {
		t.Fatal("expected judge")
	}
	if len(snap.RecentCalls) != ProgressJudgeWindow {
		t.Fatalf("window = %d, want %d", len(snap.RecentCalls), ProgressJudgeWindow)
	}
	if snap.Request != "fix the build" {
		t.Fatalf("request = %q", snap.Request)
	}
	if snap.ElapsedSeconds != 0 {
		t.Fatalf("zero start must report 0 elapsed, got %d", snap.ElapsedSeconds)
	}
	if snap.DistinctResults != 1 || snap.MostRepeatedResultCount != ProgressJudgeWindow {
		t.Fatalf("stats = distinct %d most %d", snap.DistinctResults, snap.MostRepeatedResultCount)
	}
	if snap.ConsecutiveSameResults != ProgressJudgeWindow {
		t.Fatalf("consecutive = %d, want %d", snap.ConsecutiveSameResults, ProgressJudgeWindow)
	}
}

func TestProgressMonitor_WaitCallsCounted(t *testing.T) {
	m := NewProgressMonitor(time.Time{})
	for i := 0; i < ProgressJudgeMinCalls; i++ {
		m.Record("Bash", map[string]interface{}{"command": "sleep 5 && gh run view 1"}, "running", false)
	}
	snap, ok := m.Begin()
	if !ok {
		t.Fatal("expected judge")
	}
	if snap.WaitingCalls != ProgressJudgeMinCalls {
		t.Fatalf("waiting_calls = %d, want %d", snap.WaitingCalls, ProgressJudgeMinCalls)
	}
}

func TestProgressMonitor_FinishSemantics(t *testing.T) {
	tests := []struct {
		name      string
		verdicts  []string
		wantActs  []ProgressAction
		wantTexts []string
	}{
		{"continue is silent", []string{"continue"}, []ProgressAction{ProgressActionNone}, []string{""}},
		{"warn warns", []string{"warn"}, []ProgressAction{ProgressActionWarn}, []string{"stuck"}},
		{"first stop warns then stops", []string{"stop", "stop"}, []ProgressAction{ProgressActionWarn, ProgressActionStop}, []string{"stuck", "Progress monitor stopped the turn: stuck"}},
		{"warn then stop stops", []string{"warn", "stop"}, []ProgressAction{ProgressActionWarn, ProgressActionStop}, []string{"stuck", "Progress monitor stopped the turn: stuck"}},
		{"continue resets warning", []string{"warn", "continue", "stop"}, []ProgressAction{ProgressActionWarn, ProgressActionNone, ProgressActionWarn}, []string{"stuck", "", "stuck"}},
		{"unknown verdict is ignored", []string{"maybe"}, []ProgressAction{ProgressActionNone}, []string{""}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			m := NewProgressMonitor(time.Time{})
			for i, v := range tc.verdicts {
				act, msg := m.Finish(v, "stuck")
				if act != tc.wantActs[i] {
					t.Fatalf("verdict %q: action = %q, want %q", v, act, tc.wantActs[i])
				}
				if tc.wantTexts[i] == "" {
					if msg != "" {
						t.Fatalf("verdict %q: message = %q, want empty", v, msg)
					}
					continue
				}
				if !strings.Contains(msg, tc.wantTexts[i]) {
					t.Fatalf("verdict %q: message = %q, want to contain %q", v, msg, tc.wantTexts[i])
				}
			}
		})
	}
}

func TestProgressMonitor_NilSafety(t *testing.T) {
	var m *ProgressMonitor
	m.SetGoal("x")
	m.Record("Bash", nil, "out", false)
	if _, ok := m.Begin(); ok {
		t.Fatal("nil monitor must never judge")
	}
	m.Abort()
	if act, msg := m.Finish("stop", "x"); act != ProgressActionNone || msg != "" {
		t.Fatalf("nil monitor Finish = %q %q", act, msg)
	}
}

func TestParseProgressJudgeVerdict(t *testing.T) {
	tests := []struct {
		name    string
		in      string
		want    string
		wantErr bool
	}{
		{"plain json", `{"verdict":"stop","reason":"same failure 10x"}`, "stop", false},
		{"fenced", "```json\n{\"verdict\":\"warn\",\"reason\":\"repetitive\"}\n```", "warn", false},
		{"prose around", `Here you go: {"verdict":"continue","reason":"ok"} done`, "continue", false},
		{"uppercase", `{"verdict":"STOP","reason":"x"}`, "stop", false},
		{"unknown verdict", `{"verdict":"maybe","reason":"x"}`, "", true},
		{"no json", "I think it is stuck", "", true},
		{"invalid json", `{"verdict":`, "", true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseProgressJudgeVerdict(tc.in)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got %+v", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got.Verdict != tc.want {
				t.Fatalf("verdict = %q, want %q", got.Verdict, tc.want)
			}
		})
	}
}

func TestIsProgressWaitCall(t *testing.T) {
	tests := []struct {
		tool string
		cmd  string
		want bool
	}{
		{"job_output", "", true},
		{"Bash", "sleep 5", true},
		{"Bash", "gh run view 123", true},
		{"Bash", "gh run watch", true},
		{"Bash", "ls -la", false},
		{"Read", "sleep 5", false},
	}
	for _, tc := range tests {
		if got := IsProgressWaitCall(tc.tool, tc.cmd); got != tc.want {
			t.Fatalf("IsProgressWaitCall(%q, %q) = %v, want %v", tc.tool, tc.cmd, got, tc.want)
		}
	}
}

func TestProgressJudgeFunc(t *testing.T) {
	fn := ProgressJudgeFunc(func(ctx context.Context, snap ProgressJudgeSnapshot) (string, string, error) {
		return "continue", "fine", nil
	})
	v, r, err := fn.Judge(context.Background(), ProgressJudgeSnapshot{})
	if err != nil || v != "continue" || r != "fine" {
		t.Fatalf("Judge = %q %q %v", v, r, err)
	}
	var nilFn ProgressJudgeFunc
	if _, _, err := nilFn.Judge(context.Background(), ProgressJudgeSnapshot{}); err == nil {
		t.Fatal("nil ProgressJudgeFunc must error")
	}
}

func TestProgressWarningMessage(t *testing.T) {
	msg := ProgressWarningMessage("same failure")
	if !strings.Contains(msg, "same failure") || !strings.Contains(msg, "progress-monitor") {
		t.Fatalf("unexpected warning message: %q", msg)
	}
}

func TestClipRunes(t *testing.T) {
	if got := ClipRunes("abc", 0); got != "abc" {
		t.Fatalf("max<=0 must not truncate, got %q", got)
	}
	if got := ClipRunes("abcdef", 3); got != "abc" {
		t.Fatalf("ClipRunes = %q", got)
	}
	if got := ClipRunes("你好世界", 2); got != "你好" {
		t.Fatalf("ClipRunes must not split runes, got %q", got)
	}
}

func TestProgressMonitor_RecordTruncatesArgs(t *testing.T) {
	m := NewProgressMonitor(time.Time{})
	long := strings.Repeat("x", ProgressJudgeMaxArgsRunes+50)
	m.Record("Bash", map[string]interface{}{"command": long}, strings.Repeat("y", ProgressJudgeMaxResultRunes+50), false)
	if _, ok := m.Begin(); ok {
		t.Fatal("must not judge on one call")
	}
	m.mu.Lock()
	rec := m.recent[0]
	m.mu.Unlock()
	if len([]rune(rec.Args)) > ProgressJudgeMaxArgsRunes {
		t.Fatalf("args not clipped: %d runes", len([]rune(rec.Args)))
	}
	if len([]rune(rec.Result)) > ProgressJudgeMaxResultRunes {
		t.Fatalf("result not clipped: %d runes", len([]rune(rec.Result)))
	}
}

func TestProgressMonitor_ErrorResultHashesDiffer(t *testing.T) {
	m := NewProgressMonitor(time.Time{})
	m.Record("Bash", map[string]interface{}{"command": "make"}, "boom", false)
	m.Record("Bash", map[string]interface{}{"command": "make"}, "boom", true)
	m.mu.Lock()
	a, b := m.recent[0].hash, m.recent[1].hash
	m.mu.Unlock()
	if a == b {
		t.Fatal("error and non-error results must not share a fingerprint")
	}
}

func TestProgressMonitor_AbortReleasesSlot(t *testing.T) {
	m := NewProgressMonitor(time.Time{})
	for i := 0; i < ProgressJudgeMinCalls; i++ {
		m.Record("Bash", map[string]interface{}{"command": "ls"}, "out", false)
	}
	if _, ok := m.Begin(); !ok {
		t.Fatal("expected judge")
	}
	m.Abort()
	// After Abort the slot is free, but the call counter has not advanced, so
	// the gate still refuses until more calls arrive.
	if _, ok := m.Begin(); ok {
		t.Fatal("gate must still require ProgressJudgeEvery more calls")
	}
	for i := 0; i < ProgressJudgeEvery; i++ {
		m.Record("Bash", map[string]interface{}{"command": "ls"}, "out", false)
	}
	if _, ok := m.Begin(); !ok {
		t.Fatal("expected judge after Abort and more calls")
	}
}

func TestProgressJudgeFunc_Error(t *testing.T) {
	fn := ProgressJudgeFunc(func(ctx context.Context, snap ProgressJudgeSnapshot) (string, string, error) {
		return "", "", errors.New("boom")
	})
	if _, _, err := fn.Judge(context.Background(), ProgressJudgeSnapshot{}); err == nil {
		t.Fatal("expected error")
	}
}
