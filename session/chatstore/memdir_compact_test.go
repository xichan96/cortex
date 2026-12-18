package chatstore

import (
	"strings"
	"testing"
	"time"

	agenttypes "github.com/xichan96/cortex/agent/types"
)

func TestMemDirCRUD(t *testing.T) {
	m := NewMemDir()
	if got := DirectoryWriteGuidance(); got == "" {
		t.Fatal("DirectoryWriteGuidance must not be empty")
	}

	if err := m.AddEntry(nil); err == nil {
		t.Fatal("nil entry must fail")
	}
	if err := m.AddEntry(&MemoryEntry{Title: "t"}); err == nil {
		t.Fatal("missing hook must fail")
	}

	entry := &MemoryEntry{Title: "Build setup", Hook: "how to build", Content: "run make", Tags: []string{"go"}}
	if err := m.AddEntry(entry); err != nil {
		t.Fatalf("AddEntry: %v", err)
	}
	if entry.ID == "" || entry.Type != MemoryTypeProject {
		t.Fatalf("entry defaults = %+v", entry)
	}
	if entry.CreatedAt.IsZero() || entry.UpdatedAt.IsZero() {
		t.Fatalf("timestamps = %+v", entry)
	}

	got, err := m.GetEntry(entry.ID)
	if err != nil {
		t.Fatalf("GetEntry: %v", err)
	}
	if got.Title != "Build setup" {
		t.Fatalf("entry = %+v", got)
	}
	got.Title = "mutated"
	again, _ := m.GetEntry(entry.ID)
	if again.Title != "Build setup" {
		t.Fatal("GetEntry must return a copy")
	}
	if _, err := m.GetEntry("missing"); err == nil {
		t.Fatal("missing entry must fail")
	}

	// Partial update keeps existing fields.
	if err := m.UpdateEntry(&MemoryEntry{ID: entry.ID, Hook: "new hook"}); err != nil {
		t.Fatalf("UpdateEntry: %v", err)
	}
	updated, _ := m.GetEntry(entry.ID)
	if updated.Hook != "new hook" || updated.Title != "Build setup" {
		t.Fatalf("updated = %+v", updated)
	}
	if err := m.UpdateEntry(nil); err == nil {
		t.Fatal("nil update must fail")
	}
	if err := m.UpdateEntry(&MemoryEntry{}); err == nil {
		t.Fatal("update without id must fail")
	}
	if err := m.UpdateEntry(&MemoryEntry{ID: "missing"}); err == nil {
		t.Fatal("update of missing entry must fail")
	}

	results, err := m.Search("", 0)
	if err != nil || len(results) != 1 {
		t.Fatalf("empty search = (%v, %v)", results, err)
	}
	results, _ = m.Search("BUILD", 10)
	if len(results) != 1 {
		t.Fatalf("case-insensitive search = %v", results)
	}
	results, _ = m.Search("run make", 1)
	if len(results) != 1 {
		t.Fatalf("content search = %v", results)
	}
	results, _ = m.Search("nothing-here", 10)
	if len(results) != 0 {
		t.Fatalf("no-match search = %v", results)
	}

	if err := m.DeleteEntry("missing"); err == nil {
		t.Fatal("delete missing must fail")
	}
	if err := m.DeleteEntry(entry.ID); err != nil {
		t.Fatalf("DeleteEntry: %v", err)
	}
	if _, err := m.GetEntry(entry.ID); err == nil {
		t.Fatal("entry should be deleted")
	}
}

func TestMemDirIndexOrderAndTruncation(t *testing.T) {
	m := NewMemDir()
	old := &MemoryEntry{Title: "B older", Hook: "h", UpdatedAt: time.Now().Add(-time.Hour)}
	newer := &MemoryEntry{Title: "A newer", Hook: "h"}
	for _, e := range []*MemoryEntry{old, newer} {
		if err := m.AddEntry(e); err != nil {
			t.Fatalf("AddEntry: %v", err)
		}
	}
	idx, err := m.GetIndex(0)
	if err != nil {
		t.Fatalf("GetIndex: %v", err)
	}
	if !strings.Contains(idx, "A newer") || !strings.Contains(idx, "B older") {
		t.Fatalf("index = %q", idx)
	}
	if strings.Index(idx, "A newer") > strings.Index(idx, "B older") {
		t.Fatalf("newest entry should sort first: %q", idx)
	}

	// Force truncation: the guidance block alone can exceed a tiny budget.
	short, err := m.GetIndex(3)
	if err != nil {
		t.Fatalf("GetIndex(3): %v", err)
	}
	if !strings.Contains(short, "truncated") && strings.Contains(short, "B older") {
		t.Fatalf("small budget should truncate: %q", short)
	}
}

func TestTrimTailToolResults(t *testing.T) {
	msgs := []Message{
		{Role: "tool", Content: "r1"},
		{Role: "assistant", Content: "a"},
		{Role: "tool", Content: "r2"},
		{Role: "tool", Content: ""},
	}
	out := trimTailToolResults(msgs, -1)
	if out[0].Content != omittedToolResult || out[2].Content != omittedToolResult {
		t.Fatalf("all tool results should be omitted: %+v", out)
	}
	if out[3].Content != "" {
		t.Fatalf("empty tool result must stay empty: %+v", out[3])
	}
}

func TestSplitTailUserMessagesEdges(t *testing.T) {
	msgs := []Message{
		{Role: "user", Content: "u1"},
		{Role: "assistant", Content: "a1"},
		{Role: "user", Content: "u2"},
	}
	for _, keep := range []int{0, 1} {
		tail, older := splitTailUserMessages(msgs, keep, 0)
		if len(tail) != 3 || len(older) != 0 {
			t.Fatalf("keepRecent=%d tail=%v older=%v", keep, tail, older)
		}
	}
}

func TestDeterministicCompactContent(t *testing.T) {
	if got := DeterministicCompact("prev", nil, DefaultCompactConfig()); got != "prev" {
		t.Fatalf("empty messages = %q", got)
	}
	msgs := []Message{
		{Role: "user", Content: "please TODO fix /tmp/project/main.go"},
		{Role: "assistant", Content: "Using Bash\nrun tests"},
		{Role: "tool", Content: "Tool: Write\noutput"},
		{Role: "assistant", Content: "current work " + strings.Repeat("x", 400)},
	}
	out := DeterministicCompact("old summary", msgs, DefaultCompactConfig())
	for _, want := range []string{
		"<previous_summary>", "old summary", "<scope>", "1 user", "2 assistant", "1 tool messages",
		"<tools_mentioned>", "<recent_user_requests>", "TODO",
		"<pending_work>", "<key_files>", "/tmp/project/main.go", "<current_work>", "...",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("summary missing %q:\n%s", want, out)
		}
	}
}

func TestExtractHelpers(t *testing.T) {
	if got := extractToolNameFromContent("Using tool: Bash"); got != "Bash" {
		t.Fatalf("tool name = %q", got)
	}
	if got := extractToolNameFromContent("unrelated text\nmore"); got != "" {
		t.Fatalf("tool name = %q", got)
	}

	pending := make([]Message, 0, 8)
	for i := 0; i < 8; i++ {
		pending = append(pending, Message{Role: "user", Content: "TODO item " + string(rune('a'+i))})
	}
	if got := extractPendingWork(pending); len(got) != 5 {
		t.Fatalf("pending = %v", got)
	}

	files := make([]Message, 0, 25)
	for i := 0; i < 25; i++ {
		files = append(files, Message{Role: "user", Content: "/tmp/file" + string(rune('a'+i)) + ".go"})
	}
	got := extractKeyFiles(files)
	if len(got) != 20 {
		t.Fatalf("files = %d, want 20", len(got))
	}
	if got[0] != "/tmp/filef.go" {
		t.Fatalf("files should keep the newest 20, first = %q", got[0])
	}

	if got := truncateLine("  a\nb  ", 10); got != "a b" {
		t.Fatalf("truncateLine = %q", got)
	}
	if got := truncateLine("0123456789", 4); got != "0123..." {
		t.Fatalf("truncateLine = %q", got)
	}
}

func TestSplitTailUserMessages_SingleLongToolTurn(t *testing.T) {
	// 单轮长任务：一条 user + assistant(tool_calls) + 大量 tool 结果。
	// tail 至少保留最近 keepRecent 条，但不能因为唯一的 user 在第 0 条就把
	// 所有工具结果都吸进 tail（否则 older 为空，摘要调用没有输入）。
	msgs := []Message{{Role: "user", Content: "review the project"}}
	msgs = append(msgs, Message{Role: "assistant", Content: "", ToolCalls: []agenttypes.ToolCall{{ID: "tc1"}}})
	for i := 0; i < 30; i++ {
		msgs = append(msgs, Message{Role: "tool", Content: strings.Repeat("x", 4000), ToolCallID: "tc1"})
	}
	tail, older := splitTailUserMessages(msgs, 10, 20000)
	if len(older) == 0 {
		t.Fatalf("expected non-empty older for single long turn, tail=%d", len(tail))
	}
	if older[0].Role != "user" {
		t.Fatalf("older should start with the user request, got %q", older[0].Role)
	}
	if len(tail) != 10 {
		t.Fatalf("tail should be last 10 messages, got %d", len(tail))
	}
	if len(tail)+len(older) != len(msgs) {
		t.Fatalf("tail+older mismatch: %d+%d != %d", len(tail), len(older), len(msgs))
	}
}
