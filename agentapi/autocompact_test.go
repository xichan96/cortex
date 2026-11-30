package agentapi

import (
	"context"
	"testing"
	"time"

	cortextypes "github.com/xichan96/cortex/agent/types"
	"github.com/xichan96/cortex/dino/session"
)

type fakeMemory struct {
	cortextypes.MemoryProvider
	history []cortextypes.Message
}

func (f fakeMemory) GetChatHistory(context.Context) ([]cortextypes.Message, error) {
	return f.history, nil
}

type fakeCompactSession struct {
	history      []cortextypes.Message
	result       *session.CompactResult
	compactErr   error
	compactCalls int
	notified     []session.CompactResult
}

func (*fakeCompactSession) Context() context.Context { return context.Background() }
func (f *fakeCompactSession) GetMemory() cortextypes.MemoryProvider {
	return fakeMemory{history: f.history}
}
func (f *fakeCompactSession) Compact(context.Context) (*session.CompactResult, error) {
	f.compactCalls++
	return f.result, f.compactErr
}
func (f *fakeCompactSession) NotifyCompaction(_ string, result session.CompactResult) {
	f.notified = append(f.notified, result)
}

func historyOf(tokens int) []cortextypes.Message {
	// RoughTokensForMessage is content-driven; repeat ASCII text until the
	// estimate is comfortably above the small thresholds used here.
	text := make([]byte, tokens*4)
	for i := range text {
		text[i] = 'x'
	}
	return []cortextypes.Message{{Role: "user", Content: string(text)}}
}

func TestAutoCompactorSkipsBelowThreshold(t *testing.T) {
	sess := &fakeCompactSession{history: historyOf(10)}
	a := NewAutoCompactor(AutoCompactConfig{Enabled: true, ThresholdTokens: 1_000_000})
	out, err := a.CompactIfNeeded("c1", sess)
	if err != nil {
		t.Fatal(err)
	}
	if out.Attempted || sess.compactCalls != 0 {
		t.Fatalf("outcome=%+v calls=%d", out, sess.compactCalls)
	}
	if out.TokensBefore <= 0 {
		t.Fatalf("tokens = %d", out.TokensBefore)
	}
}

func TestAutoCompactorCompactsAndNotifies(t *testing.T) {
	result := &session.CompactResult{Compacted: 3, Kept: 2, SummaryLen: 12, UsedLLM: true}
	sess := &fakeCompactSession{history: historyOf(10), result: result}
	a := NewAutoCompactor(AutoCompactConfig{Enabled: true, ThresholdTokens: 1})
	out, err := a.CompactIfNeeded("c1", sess)
	if err != nil {
		t.Fatal(err)
	}
	if !out.Attempted || sess.compactCalls != 1 {
		t.Fatalf("outcome=%+v calls=%d", out, sess.compactCalls)
	}
	if len(sess.notified) != 1 || sess.notified[0].Compacted != 3 {
		t.Fatalf("notified = %+v", sess.notified)
	}
}

func TestAutoCompactorCooldownOnlyAfterAttempt(t *testing.T) {
	sess := &fakeCompactSession{history: historyOf(10), result: &session.CompactResult{Compacted: 1}}
	a := NewAutoCompactor(AutoCompactConfig{
		Enabled: true, ThresholdTokens: 1, Cooldown: time.Hour,
	})
	if out, _ := a.CompactIfNeeded("c1", sess); !out.Attempted {
		t.Fatal("first attempt should compact")
	}
	if out, _ := a.CompactIfNeeded("c1", sess); out.Attempted {
		t.Fatal("cooldown must suppress the second attempt")
	}
	if sess.compactCalls != 1 {
		t.Fatalf("compact calls = %d", sess.compactCalls)
	}
	// A below-threshold check does not start the cooldown.
	small := NewAutoCompactor(AutoCompactConfig{
		Enabled: true, ThresholdTokens: 1_000_000, Cooldown: time.Hour,
	})
	if out, _ := small.CompactIfNeeded("c2", sess); out.Attempted {
		t.Fatal("below-threshold check must not attempt")
	}
	if _, ok := small.states["c2"]; ok {
		// State may exist, but lastAttempt must stay zero.
		if !small.states["c2"].lastAttempt.IsZero() {
			t.Fatal("below-threshold check must not set cooldown")
		}
	}
}

func TestAutoCompactorThresholdCapsAtWindow(t *testing.T) {
	a := NewAutoCompactor(AutoCompactConfig{
		Enabled: true, ThresholdTokens: 100000,
		ContextWindow: func(string) int { return 64000 },
	})
	if got := a.Threshold("c1"); got != 57600 {
		t.Fatalf("threshold = %d, want 57600", got)
	}
	if NewAutoCompactor(AutoCompactConfig{Enabled: false}) != nil {
		t.Fatal("disabled compactor must be nil")
	}
}

func TestEstimateHistoryTokens(t *testing.T) {
	if got := EstimateHistoryTokens(nil); got != 0 {
		t.Fatalf("nil history = %d, want 0", got)
	}
	history := []cortextypes.Message{
		{Role: "user", Content: "abcd"},
		{Role: "assistant", Content: "你好"},
	}
	// RoughTokensForMessage: ASCII text by bytes/4, CJK runes count double.
	if got := EstimateHistoryTokens(history); got <= 0 {
		t.Fatalf("tokens = %d, want > 0", got)
	}
}

func TestEstimateHistoryTokensChargesImagesFixed(t *testing.T) {
	bigImage := make([]byte, 3<<20)
	history := []cortextypes.Message{
		{Role: "user", Content: "abcd", Parts: []cortextypes.MessagePart{
			cortextypes.TextPart{Text: "look"},
			cortextypes.ImageDataPart{Data: bigImage, MIMEType: "image/png"},
		}},
	}
	got := EstimateHistoryTokens(history)
	want := cortextypes.ImageEstimateTokens + 1 + 1
	if got != want {
		t.Fatalf("tokens = %d, want %d (image must be charged %d)", got, want, cortextypes.ImageEstimateTokens)
	}
	urlHistory := []cortextypes.Message{
		{Role: "user", Parts: []cortextypes.MessagePart{
			cortextypes.ImageURLPart{URL: "https://example.com/" + string(make([]byte, 200000))},
		}},
	}
	if got := EstimateHistoryTokens(urlHistory); got != cortextypes.ImageEstimateTokens {
		t.Fatalf("url image tokens = %d, want %d", got, cortextypes.ImageEstimateTokens)
	}
}
