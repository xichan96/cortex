package fork

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestForkFullCopy(t *testing.T) {
	store := newMemStore()
	store.seedSession("src", "u1", "原标题", "model-a", "sys")
	created := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	p1 := store.seedProtocol("src", Message{
		Role:      "user",
		Content:   "hi",
		State:     StateFinal,
		Parts:     `[{"idx":0,"type":"text","content":"hi"}]`,
		CreatedAt: created,
	})
	store.seedMemory("src", Message{Role: "user", Content: `Input: {"input":"hi"}`, State: StateFinal})
	p2 := store.seedProtocol("src", Message{Role: "assistant", Content: "yo", State: StateFinal, ReplyTo: p1})
	store.seedMemory("src", Message{Role: "assistant", Content: "yo", State: StateFinal})

	res, err := Fork(context.Background(), store, Request{OwnerID: "u1", SessionID: "src"})
	mustNoError(t, err)
	mustNotNil(t, res.Session)

	branchID := res.Session.ID
	mustNotEmpty(t, branchID)
	mustTrue(t, branchID != "src")
	mustEqual(t, "u1", res.Session.OwnerID)
	mustEqual(t, "原标题（分支）", res.Session.Title)
	mustEqual(t, "model-a", res.Session.Model)
	mustEqual(t, "sys", res.Session.SystemPrompt)
	mustEqual(t, StateActive, res.Session.State)
	mustEqual(t, int64(2), res.Session.LastReadSeq)

	rows := store.protocolRows(branchID)
	mustLen(t, rows, 2)
	mustEqual(t, int64(1), rows[0].Seq)
	mustEqual(t, int64(2), rows[1].Seq)
	mustEqual(t, OriginChat, rows[0].Origin)
	mustEqual(t, "hi", rows[0].Content)
	mustEqual(t, "yo", rows[1].Content)
	mustEqual(t, created, rows[0].CreatedAt)
	mustTrue(t, rows[0].ID != p1)
	mustEqual(t, rows[0].ID, rows[1].ReplyTo)
	mustTrue(t, rows[1].ID != p2)

	memory := store.memoryRows(branchID)
	mustLen(t, memory, 2)
	mustEqual(t, OriginMemory, memory[0].Origin)
	mustTrue(t, memory[0].Seq >= memorySeqBase)
	mustEqual(t, memory[0].Seq+1, memory[1].Seq)

	mustEqual(t, 2, res.ProtocolCopied)
	mustEqual(t, 2, res.MemoryCopied)
	mustFalse(t, res.UserContextAppended)
	mustEqual(t, int64(2), res.LastSeq)
	mustEqual(t, int64(2), store.lastRead[branchID])
	mustEmpty(t, store.softDeleted)

	// The source conversation is untouched.
	mustLen(t, store.protocolRows("src"), 2)
	mustLen(t, store.memoryRows("src"), 2)
}

func TestForkPrefixByAnchorAndMemoryBoundary(t *testing.T) {
	store := newMemStore()
	store.seedSession("src", "u1", "src", "", "")
	store.seedMemory("src", Message{Role: "user", Content: "ctx-0", State: StateFinal})
	p1 := store.seedProtocol("src", Message{Role: "user", Content: "u1", State: StateFinal})
	store.seedMemory("src", Message{Role: "assistant", Content: "ctx-1", State: StateFinal})
	p2 := store.seedProtocol("src", Message{Role: "assistant", Content: "a1", State: StateFinal, ReplyTo: p1})
	store.seedMemory("src", Message{Role: "assistant", Content: "ctx-2", State: StateFinal})
	p3 := store.seedProtocol("src", Message{Role: "user", Content: "u2", State: StateFinal})
	store.seedMemory("src", Message{Role: "assistant", Content: "ctx-3", State: StateFinal})
	p4 := store.seedProtocol("src", Message{Role: "assistant", Content: "a2", State: StateFinal})

	t.Run("assistant anchor includes the anchor turn and stops before the next protocol row", func(t *testing.T) {
		res, err := Fork(context.Background(), store, Request{
			OwnerID: "u1", SessionID: "src", AnchorMessageID: p2,
		})
		mustNoError(t, err)
		mustEqual(t, 2, res.ProtocolCopied)
		mustEqual(t, 3, res.MemoryCopied)
		mustFalse(t, res.UserContextAppended)
		mustEqual(t, int64(2), res.LastSeq)

		rows := store.protocolRows(res.Session.ID)
		mustLen(t, rows, 2)
		mustEqual(t, "u1", rows[0].Content)
		mustEqual(t, "a1", rows[1].Content)

		memory := store.memoryRows(res.Session.ID)
		mustLen(t, memory, 3)
		mustEqual(t, []string{"ctx-0", "ctx-1", "ctx-2"}, memoryContents(memory))
	})

	t.Run("user anchor copies only earlier context and appends the anchor", func(t *testing.T) {
		res, err := Fork(context.Background(), store, Request{
			OwnerID: "u1", SessionID: "src", AnchorMessageID: p3,
		})
		mustNoError(t, err)
		mustEqual(t, 3, res.ProtocolCopied)
		mustEqual(t, 3, res.MemoryCopied)
		mustTrue(t, res.UserContextAppended)

		rows := store.protocolRows(res.Session.ID)
		mustLen(t, rows, 3)
		mustEqual(t, "u2", rows[2].Content)

		memory := store.memoryRows(res.Session.ID)
		mustLen(t, memory, 4) // ctx-0, ctx-1, ctx-2 + synthetic user context
		mustEqual(t, []string{"ctx-0", "ctx-1", "ctx-2"}, memoryContents(memory[:3]))
		mustTrue(t, strings.HasPrefix(memory[3].Content, "Input: "))
	})

	t.Run("assistant anchor on the last row copies all context", func(t *testing.T) {
		res, err := Fork(context.Background(), store, Request{
			OwnerID: "u1", SessionID: "src", AnchorMessageID: p4,
		})
		mustNoError(t, err)
		mustEqual(t, 4, res.ProtocolCopied)
		mustEqual(t, 4, res.MemoryCopied)
		mustFalse(t, res.UserContextAppended)
		mustEqual(t, []string{"ctx-0", "ctx-1", "ctx-2", "ctx-3"},
			memoryContents(store.memoryRows(res.Session.ID)))
	})
}

func TestForkAnchorUserContext(t *testing.T) {
	store := newMemStore()
	store.seedSession("src", "u1", "src", "", "")
	store.seedMemory("src", Message{Role: "user", Content: "ctx-before", State: StateFinal})
	created := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	// The thinking part must be stripped; the image must be converted to model
	// input format. Content is empty, so the text falls back to the parts.
	parts := `[{"idx":0,"type":"text","content":"\u0000thinking\u0000secret"},{"idx":1,"type":"text","content":"from parts"},{"idx":2,"type":"image","content":"data:image/png;base64,aGVsbG8="}]`
	anchorID := store.seedProtocol("src", Message{
		Role: "user", Content: "", State: StateFinal, Parts: parts, CreatedAt: created,
	})

	res, err := Fork(context.Background(), store, Request{
		OwnerID: "u1", SessionID: "src", AnchorMessageID: anchorID,
	})
	mustNoError(t, err)
	mustTrue(t, res.UserContextAppended)
	mustEqual(t, 1, res.MemoryCopied)

	memory := store.memoryRows(res.Session.ID)
	mustLen(t, memory, 2)
	synthetic := memory[1]
	mustEqual(t, "user", synthetic.Role)
	mustEqual(t, StateFinal, synthetic.State)
	mustEqual(t, created, synthetic.CreatedAt)
	mustTrue(t, strings.HasPrefix(synthetic.Content, "Input: "))

	var wrap struct {
		Input string                   `json:"input"`
		Role  string                   `json:"role"`
		Parts []map[string]interface{} `json:"parts"`
	}
	mustNoError(t, json.Unmarshal([]byte(strings.TrimPrefix(synthetic.Content, "Input: ")), &wrap))
	mustEqual(t, "from parts", wrap.Input)
	mustEqual(t, "user", wrap.Role)
	mustLen(t, wrap.Parts, 2)
	mustEqual(t, "text", wrap.Parts[0]["type"])
	mustEqual(t, "from parts", wrap.Parts[0]["text"])
	mustEqual(t, "image_data", wrap.Parts[1]["type"])
	imageData, ok := wrap.Parts[1]["image_data"].(map[string]interface{})
	mustTrue(t, ok)
	mustEqual(t, "image/png", imageData["mime_type"])
	mustEqual(t, "aGVsbG8=", imageData["data"])

	mustNotEmpty(t, synthetic.Parts)
	var storedParts []map[string]interface{}
	mustNoError(t, json.Unmarshal([]byte(synthetic.Parts), &storedParts))
	mustEqual(t, wrap.Parts, storedParts)
}

func TestForkRecalledUserAnchorSkipsContext(t *testing.T) {
	store := newMemStore()
	store.seedSession("src", "u1", "src", "", "")
	anchorID := store.seedProtocol("src", Message{
		Role: "user", Content: "withdrawn", State: StateRecalled,
	})

	res, err := Fork(context.Background(), store, Request{
		OwnerID: "u1", SessionID: "src", AnchorMessageID: anchorID,
	})
	mustNoError(t, err)
	mustFalse(t, res.UserContextAppended)
	mustEqual(t, 1, res.ProtocolCopied)
	mustZero(t, res.MemoryCopied)
	mustEmpty(t, store.memoryRows(res.Session.ID))
}

func TestForkRewritesReplyAndRegenerateLinks(t *testing.T) {
	store := newMemStore()
	store.seedSession("src", "u1", "src", "", "")
	p1 := store.seedProtocol("src", Message{Role: "user", Content: "u1", State: StateFinal})
	store.seedProtocol("src", Message{Role: "assistant", Content: "a1", State: StateFinal, ReplyTo: p1})
	store.seedProtocol("src", Message{Role: "assistant", Content: "a2", State: StateFinal, ReplyTo: "external"})
	store.seedProtocol("src", Message{Role: "assistant", Content: "a3", State: StateFinal, RegenerateOf: p1})
	store.seedProtocol("src", Message{Role: "user", Content: "u2", State: StateFinal, RegenerateOf: "external"})

	res, err := Fork(context.Background(), store, Request{OwnerID: "u1", SessionID: "src"})
	mustNoError(t, err)
	rows := store.protocolRows(res.Session.ID)
	mustLen(t, rows, 5)

	mustEqual(t, rows[0].ID, rows[1].ReplyTo)
	mustEmpty(t, rows[2].ReplyTo)
	mustEqual(t, rows[0].ID, rows[3].RegenerateOf)
	mustEmpty(t, rows[4].RegenerateOf)
}

func TestForkSkipsStreamingRows(t *testing.T) {
	store := newMemStore()
	store.seedSession("src", "u1", "src", "", "")
	store.seedProtocol("src", Message{Role: "user", Content: "done-1", State: StateFinal})
	streamingID := store.seedProtocol("src", Message{Role: "assistant", Content: "partial", State: StateStreaming})
	store.seedProtocol("src", Message{Role: "user", Content: "done-2", State: StateFinal})

	res, err := Fork(context.Background(), store, Request{OwnerID: "u1", SessionID: "src"})
	mustNoError(t, err)
	rows := store.protocolRows(res.Session.ID)
	mustLen(t, rows, 2)
	mustEqual(t, "done-1", rows[0].Content)
	mustEqual(t, "done-2", rows[1].Content)
	mustEqual(t, int64(1), rows[0].Seq)
	mustEqual(t, int64(2), rows[1].Seq)
	mustEqual(t, int64(2), res.LastSeq)
	sessionCount := len(store.sessions)

	_, err = Fork(context.Background(), store, Request{
		OwnerID: "u1", SessionID: "src", AnchorMessageID: streamingID,
	})
	mustErrorIs(t, err, ErrMessageInvalid)
	mustLen(t, store.sessions, sessionCount, "no branch session is created for an invalid anchor")

	_, err = Fork(context.Background(), store, Request{
		OwnerID: "u1", SessionID: "src", AnchorMessageID: "missing",
	})
	mustErrorIs(t, err, ErrMessageNotFound)

	memoryID := store.seedMemory("src", Message{Role: "user", Content: "internal", State: StateFinal})
	_, err = Fork(context.Background(), store, Request{
		OwnerID: "u1", SessionID: "src", AnchorMessageID: memoryID,
	})
	mustErrorIs(t, err, ErrMessageNotFound)
	mustLen(t, store.sessions, sessionCount)
}

func TestForkCleansUpPartialBranch(t *testing.T) {
	cases := []struct {
		name      string
		configure func(*memStore)
	}{
		{
			name: "protocol append fails",
			configure: func(store *memStore) {
				store.failProtocolAppendAt = 2
			},
		},
		{
			name: "memory append fails",
			configure: func(store *memStore) {
				store.failMemoryAppendAt = 1
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store := newMemStore()
			store.seedSession("src", "u1", "src", "", "")
			store.seedProtocol("src", Message{Role: "user", Content: "u1", State: StateFinal})
			store.seedProtocol("src", Message{Role: "assistant", Content: "a1", State: StateFinal})
			store.seedMemory("src", Message{Role: "user", Content: "ctx", State: StateFinal})
			tc.configure(store)

			res, err := Fork(context.Background(), store, Request{OwnerID: "u1", SessionID: "src"})
			mustErrorIs(t, err, errBoom)
			mustNil(t, res)
			mustLen(t, store.softDeleted, 1)

			branchID := store.softDeleted[0]
			_, exists := store.sessions[branchID]
			mustFalse(t, exists)
			mustEmpty(t, store.protocolRows(branchID))
			mustEmpty(t, store.memoryRows(branchID))

			// The source survives a failed fork.
			mustLen(t, store.protocolRows("src"), 2)
			mustLen(t, store.memoryRows("src"), 1)
		})
	}
}

func TestForkCleansUpWhenAnchorContextFails(t *testing.T) {
	store := newMemStore()
	store.seedSession("src", "u1", "src", "", "")
	anchorID := store.seedProtocol("src", Message{Role: "user", Content: "u1", State: StateFinal})
	store.failMemoryAppendAt = 1 // the synthetic anchor context row

	_, err := Fork(context.Background(), store, Request{
		OwnerID: "u1", SessionID: "src", AnchorMessageID: anchorID,
	})
	mustErrorIs(t, err, errBoom)
	mustLen(t, store.softDeleted, 1)
	branchID := store.softDeleted[0]
	_, exists := store.sessions[branchID]
	mustFalse(t, exists)
	mustEmpty(t, store.protocolRows(branchID))
	mustEmpty(t, store.memoryRows(branchID))
	mustLen(t, store.protocolRows("src"), 1)
}

func TestForkIgnoresSetLastReadFailure(t *testing.T) {
	store := newMemStore()
	store.seedSession("src", "u1", "src", "", "")
	store.seedProtocol("src", Message{Role: "user", Content: "u1", State: StateFinal})
	store.failSetLastRead = true

	res, err := Fork(context.Background(), store, Request{OwnerID: "u1", SessionID: "src"})
	mustNoError(t, err)
	mustEqual(t, int64(1), res.LastSeq)
	mustZero(t, res.Session.LastReadSeq)
	mustEmpty(t, store.lastRead)
	mustLen(t, store.protocolRows(res.Session.ID), 1)
}

func TestForkTitles(t *testing.T) {
	t.Run("custom title", func(t *testing.T) {
		store := newMemStore()
		store.seedSession("src", "u1", "原标题", "", "")
		res, err := Fork(context.Background(), store, Request{
			OwnerID: "u1", SessionID: "src", Title: "  custom  ",
		})
		mustNoError(t, err)
		mustEqual(t, "custom", res.Session.Title)
	})

	t.Run("empty source title", func(t *testing.T) {
		store := newMemStore()
		store.seedSession("src", "u1", "", "", "")
		res, err := Fork(context.Background(), store, Request{OwnerID: "u1", SessionID: "src"})
		mustNoError(t, err)
		mustEqual(t, DefaultTitle+BranchTitleSuffix, res.Session.Title)
	})

	t.Run("long source title is truncated before the suffix", func(t *testing.T) {
		store := newMemStore()
		store.seedSession("src", "u1", strings.Repeat("啊", MaxTitleRunes+50), "", "")
		res, err := Fork(context.Background(), store, Request{OwnerID: "u1", SessionID: "src"})
		mustNoError(t, err)
		mustEqual(t, MaxTitleRunes, utf8.RuneCountInString(res.Session.Title))
		mustTrue(t, strings.HasSuffix(res.Session.Title, BranchTitleSuffix))
	})

	t.Run("too long custom title", func(t *testing.T) {
		store := newMemStore()
		store.seedSession("src", "u1", "src", "", "")
		_, err := Fork(context.Background(), store, Request{
			OwnerID: "u1", SessionID: "src", Title: strings.Repeat("x", MaxTitleRunes+1),
		})
		mustErrorIs(t, err, ErrTitleTooLong)
		mustLen(t, store.sessions, 1)
		mustEmpty(t, store.softDeleted)
	})
}

func TestForkConversationNotFound(t *testing.T) {
	store := newMemStore()
	store.seedSession("src", "u1", "src", "", "")

	_, err := Fork(context.Background(), store, Request{OwnerID: "someone-else", SessionID: "src"})
	mustErrorIs(t, err, ErrConversationNotFound)

	_, err = Fork(context.Background(), store, Request{OwnerID: "u1", SessionID: "missing"})
	mustErrorIs(t, err, ErrConversationNotFound)
}

func TestForkMemoryOnlyConversation(t *testing.T) {
	store := newMemStore()
	store.seedSession("src", "u1", "src", "", "")
	store.seedMemory("src", Message{Role: "user", Content: "ctx-1", State: StateFinal})
	store.seedMemory("src", Message{Role: "assistant", Content: "ctx-2", State: StateFinal})

	res, err := Fork(context.Background(), store, Request{OwnerID: "u1", SessionID: "src"})
	mustNoError(t, err)
	mustZero(t, res.ProtocolCopied)
	mustEqual(t, 2, res.MemoryCopied)
	mustZero(t, res.LastSeq)
	mustEmpty(t, store.lastRead, "no protocol rows means no read marker")

	memory := store.memoryRows(res.Session.ID)
	mustLen(t, memory, 2)
	mustEqual(t, memorySeqBase, memory[0].Seq)
	mustEqual(t, memorySeqBase+1, memory[1].Seq)
}

func TestForkNilStore(t *testing.T) {
	_, err := Fork(context.Background(), nil, Request{})
	mustErrorIs(t, err, ErrNilStore)
}

func memoryContents(rows []Message) []string {
	out := make([]string, len(rows))
	for i, row := range rows {
		out[i] = row.Content
	}
	return out
}

func mustNoError(t *testing.T, err error, msg ...string) {
	t.Helper()
	if err != nil {
		t.Fatalf("%sunexpected error: %v", messagePrefix(msg), err)
	}
}

func mustErrorIs(t *testing.T, err, target error, msg ...string) {
	t.Helper()
	if !errors.Is(err, target) {
		t.Fatalf("%serror = %v, want %v", messagePrefix(msg), err, target)
	}
}

func mustEqual(t *testing.T, want, got interface{}, msg ...string) {
	t.Helper()
	if !reflect.DeepEqual(want, got) {
		t.Fatalf("%swant %#v, got %#v", messagePrefix(msg), want, got)
	}
}

func mustTrue(t *testing.T, ok bool, msg ...string) {
	t.Helper()
	if !ok {
		t.Fatalf("%scondition is false", messagePrefix(msg))
	}
}

func mustFalse(t *testing.T, ok bool, msg ...string) {
	t.Helper()
	if ok {
		t.Fatalf("%scondition is true", messagePrefix(msg))
	}
}

func mustNotNil(t *testing.T, value interface{}, msg ...string) {
	t.Helper()
	if value == nil {
		t.Fatalf("%svalue is nil", messagePrefix(msg))
	}
	if v := reflect.ValueOf(value); v.Kind() == reflect.Ptr && v.IsNil() {
		t.Fatalf("%svalue is nil", messagePrefix(msg))
	}
}

func mustNil(t *testing.T, value interface{}, msg ...string) {
	t.Helper()
	if value == nil {
		return
	}
	if v := reflect.ValueOf(value); v.Kind() == reflect.Ptr && v.IsNil() {
		return
	}
	t.Fatalf("%swant nil, got %#v", messagePrefix(msg), value)
}

func mustLen(t *testing.T, value interface{}, want int, msg ...string) {
	t.Helper()
	got := reflect.ValueOf(value).Len()
	if got != want {
		t.Fatalf("%slen = %d, want %d", messagePrefix(msg), got, want)
	}
}

func mustEmpty(t *testing.T, value interface{}, msg ...string) {
	t.Helper()
	v := reflect.ValueOf(value)
	switch v.Kind() {
	case reflect.String, reflect.Slice, reflect.Map:
		if v.Len() != 0 {
			t.Fatalf("%swant empty, got %#v", messagePrefix(msg), value)
		}
		return
	}
	if !v.IsZero() {
		t.Fatalf("%swant zero, got %#v", messagePrefix(msg), value)
	}
}

func mustNotEmpty(t *testing.T, value interface{}, msg ...string) {
	t.Helper()
	if reflect.ValueOf(value).Len() == 0 {
		t.Fatalf("%swant non-empty", messagePrefix(msg))
	}
}

func mustZero(t *testing.T, value interface{}, msg ...string) {
	t.Helper()
	if !reflect.ValueOf(value).IsZero() {
		t.Fatalf("%swant zero, got %#v", messagePrefix(msg), value)
	}
}

func messagePrefix(msg []string) string {
	if len(msg) == 0 || msg[0] == "" {
		return ""
	}
	return msg[0] + ": "
}
