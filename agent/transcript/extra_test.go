package transcript

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xichan96/cortex/agent/types"
)

func TestLogAccessorsAndReadOnly(t *testing.T) {
	l, path := newTestLog(t)
	if l.Path() != path {
		t.Fatalf("Path = %q, want %q", l.Path(), path)
	}
	if l.ReadOnly() {
		t.Fatal("writer log reports read-only")
	}
	if err := l.Sync(); err != nil {
		t.Fatalf("Sync: %v", err)
	}
	appendMsg(t, l, types.Message{Role: "user", Content: "hello"})

	reader, err := Open(path, OpenOptions{ReadOnly: true})
	if err != nil {
		t.Fatalf("read-only open: %v", err)
	}
	defer func() { _ = reader.Close() }()
	if !reader.ReadOnly() || reader.Path() != path {
		t.Fatalf("reader Path=%q ReadOnly=%v", reader.Path(), reader.ReadOnly())
	}
	if err := reader.Sync(); err != nil {
		t.Fatalf("read-only Sync: %v", err)
	}
	if _, err := reader.AppendMessage(types.Message{Role: "user", Content: "nope"}); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("append to read-only = %v, want ErrReadOnly", err)
	}
	if reader.Len() != 1 {
		t.Fatalf("reader len = %d, want 1", reader.Len())
	}
}

func TestLogSyncAfterClose(t *testing.T) {
	dir := t.TempDir()
	l, err := Open(filepath.Join(dir, "s.jsonl"), OpenOptions{Create: true})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if err := l.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	if err := l.Sync(); err != nil {
		t.Fatalf("Sync after close: %v", err)
	}
}

func TestResetLeafStartsNewRoot(t *testing.T) {
	l, _ := newTestLog(t)
	appendMsg(t, l, types.Message{Role: "user", Content: "first"})
	l.ResetLeaf()
	if l.Leaf() != "" {
		t.Fatalf("leaf = %q after reset", l.Leaf())
	}
	second := appendMsg(t, l, types.Message{Role: "user", Content: "second"})

	path := mustPath(t, l, "")
	if len(path) != 1 || path[0].Base().ID != second {
		t.Fatalf("path = %v, want only the new root", pathIDs(path))
	}
	if path[0].Base().ParentID != nil {
		t.Fatalf("new root has parent %v", *path[0].Base().ParentID)
	}
}

func TestLogFindCutPointMethods(t *testing.T) {
	l, _ := newTestLog(t)
	appendMsg(t, l, types.Message{Role: "user", Content: "a"})
	middle := appendMsg(t, l, types.Message{Role: "assistant", Content: "b"})
	appendMsg(t, l, types.Message{Role: "user", Content: "c"})

	path := mustPath(t, l, "")
	want := FindCutPoint(path, 2)
	got, err := l.FindCutPoint(2)
	if err != nil || got != want {
		t.Fatalf("FindCutPoint = %+v/%v, want %+v", got, err, want)
	}

	got, err = l.FindCutPointFor(middle, 2)
	if err != nil {
		t.Fatalf("FindCutPointFor: %v", err)
	}
	if got != FindCutPoint(mustPath(t, l, middle), 2) {
		t.Fatalf("FindCutPointFor = %+v", got)
	}
	if _, err := l.FindCutPointFor("missing", 2); !errors.Is(err, ErrEntryNotFound) {
		t.Fatalf("missing branch = %v", err)
	}
}

func TestCutPointString(t *testing.T) {
	got := CutPoint{Index: 3, EntryID: "e", TokensKept: 7, IsSplitTurn: true}.String()
	for _, want := range []string{"index=3", `id="e"`, "tokens=7", "splitTurn=true"} {
		if !strings.Contains(got, want) {
			t.Fatalf("String() = %q, missing %q", got, want)
		}
	}
}

func TestAppendWriteFailureRollsBack(t *testing.T) {
	l, _ := newTestLog(t)
	first := appendMsg(t, l, types.Message{Role: "user", Content: "ok"})

	// Force the data write to fail; Append must truncate/seek back and leave
	// the in-memory index untouched.
	if err := l.f.Close(); err != nil {
		t.Fatalf("close data file: %v", err)
	}
	if _, err := l.AppendMessage(types.Message{Role: "user", Content: "fails"}); err == nil {
		t.Fatal("expected the append to fail")
	}
	if l.Len() != 1 || l.Leaf() != first {
		t.Fatalf("len=%d leaf=%q", l.Len(), l.Leaf())
	}
}

func TestForkErrorPaths(t *testing.T) {
	l, _ := newTestLog(t)
	appendMsg(t, l, types.Message{Role: "user", Content: "x"})

	if _, err := l.ForkWithOptions(ForkOptions{}); err == nil {
		t.Fatal("empty destination must fail")
	}
	if _, err := l.ForkWithOptions(ForkOptions{Path: filepath.Join(t.TempDir(), "bad.jsonl"), Header: Header{Type: "bogus"}}); !errors.Is(err, ErrMalformedHeader) {
		t.Fatalf("bad header type = %v", err)
	}
	var verr *VersionError
	if _, err := l.ForkWithOptions(ForkOptions{Path: filepath.Join(t.TempDir(), "v.jsonl"), Header: Header{Version: 2}}); !errors.As(err, &verr) {
		t.Fatalf("bad version = %v", err)
	}

	empty, _ := newTestLog(t) // header only: the branch is empty
	if _, err := empty.Fork("", filepath.Join(t.TempDir(), "empty.jsonl")); !errors.Is(err, ErrEntryNotFound) {
		t.Fatalf("empty branch = %v", err)
	}
}

func TestForkAndExportOnClosedLog(t *testing.T) {
	dir := t.TempDir()
	l, err := Open(filepath.Join(dir, "s.jsonl"), OpenOptions{Create: true})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if _, err := l.AppendMessage(types.Message{Role: "user", Content: "x"}); err != nil {
		t.Fatalf("append: %v", err)
	}
	if err := l.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	if _, err := l.Fork("", filepath.Join(dir, "fork.jsonl")); err == nil {
		t.Fatal("fork on a closed log must fail")
	}
	if err := l.ExportBranch(&bytes.Buffer{}); err == nil {
		t.Fatal("export on a closed log must fail")
	}
}

func TestExportRejectsNilWriter(t *testing.T) {
	l, _ := newTestLog(t)
	if err := l.ExportBranch(nil); err == nil {
		t.Fatal("nil writer must fail")
	}
}

func TestImportRejectsUnreadableStream(t *testing.T) {
	if _, err := Import(strings.NewReader(""), filepath.Join(t.TempDir(), "empty.jsonl")); err == nil {
		t.Fatal("empty stream must fail")
	} else if !strings.Contains(err.Error(), "empty session") {
		t.Fatalf("err = %v", err)
	}
	if _, err := Import(strings.NewReader("{not json\n"), filepath.Join(t.TempDir(), "bad.jsonl")); err == nil {
		t.Fatal("malformed header must fail")
	}
}

func TestVersionErrorMessages(t *testing.T) {
	if got := (&VersionError{Path: "p"}).Error(); !strings.Contains(got, "no version") {
		t.Fatalf("version 0 message = %q", got)
	}
	if got := (&VersionError{Path: "p", Version: 2, Want: 1}).Error(); !strings.Contains(got, "unsupported session version 2") {
		t.Fatalf("version 2 message = %q", got)
	}
}

func TestValidateHeaderRejections(t *testing.T) {
	if err := validateHeader(Header{}); !errors.Is(err, ErrMalformedHeader) {
		t.Fatalf("missing type = %v", err)
	}
	if err := validateHeader(Header{Type: "other"}); !errors.Is(err, ErrMalformedHeader) {
		t.Fatalf("wrong type = %v", err)
	}
	var verr *VersionError
	if err := validateHeader(Header{Type: HeaderType}); !errors.As(err, &verr) {
		t.Fatalf("version = %v", err)
	}
	if err := validateHeader(Header{Type: HeaderType, Version: FormatVersion}); !errors.Is(err, ErrMalformedHeader) {
		t.Fatalf("missing id = %v", err)
	}
}

func TestOpenEdgeCases(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "missing.jsonl")
	if _, err := Open(missing, OpenOptions{}); err == nil {
		t.Fatal("opening a missing file without Create must fail")
	}

	empty := filepath.Join(dir, "empty.jsonl")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(empty, OpenOptions{}); !errors.Is(err, ErrMalformedHeader) {
		t.Fatalf("empty file without Create = %v", err)
	}
	if _, err := Open(empty, OpenOptions{ReadOnly: true, Create: true}); !errors.Is(err, ErrMalformedHeader) {
		t.Fatalf("empty read-only file = %v", err)
	}

	badHeader := filepath.Join(dir, "bad-header.jsonl")
	if err := os.WriteFile(badHeader, []byte("{not json\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(badHeader, OpenOptions{}); !errors.Is(err, ErrMalformedHeader) {
		t.Fatalf("malformed header = %v", err)
	}
}

func TestNormalizeNewHeaderOverrides(t *testing.T) {
	_, err := normalizeNewHeader(Header{Type: "bogus"}, testNow)
	if !errors.Is(err, ErrMalformedHeader) {
		t.Fatalf("bad type = %v", err)
	}
	var verr *VersionError
	if _, err := normalizeNewHeader(Header{Version: 2}, testNow); !errors.As(err, &verr) {
		t.Fatalf("bad version = %v", err)
	}
	h, err := normalizeNewHeader(Header{ID: "id"}, testNow)
	if err != nil || h.Type != HeaderType || h.Version != FormatVersion || h.Timestamp.IsZero() {
		t.Fatalf("normalized = %+v err=%v", h, err)
	}
}

type nilBaseEntry struct{}

func (nilBaseEntry) Base() *EntryBase { return nil }
func (nilBaseEntry) EntryType() EntryType {
	return EntryCustom
}

func TestMarshalEntryRejections(t *testing.T) {
	if _, err := MarshalEntry(nil); err == nil {
		t.Fatal("nil entry must fail")
	}
	if _, err := MarshalEntry(nilBaseEntry{}); err == nil {
		t.Fatal("entry without a base must fail")
	}

	badMessage := &MessageEntry{Message: types.Message{Role: "user", Parts: []types.MessagePart{nil}}}
	if _, err := badMessage.MarshalJSON(); err == nil {
		t.Fatal("unsupported message part must fail")
	}
	badCustom := &CustomMessageEntry{Content: []ContentBlock{nil}}
	if _, err := badCustom.MarshalJSON(); err == nil {
		t.Fatal("unsupported custom block must fail")
	}
}

func TestUnmarshalContentBlocksVariants(t *testing.T) {
	for _, raw := range []json.RawMessage{nil, json.RawMessage("null"), json.RawMessage(`""`)} {
		if parts, err := unmarshalContentBlocks(raw); err != nil || parts != nil {
			t.Fatalf("raw %s = %#v/%v, want nil/nil", raw, parts, err)
		}
	}

	parts, err := unmarshalContentBlocks(json.RawMessage(`"hand written"`))
	if err != nil || len(parts) != 1 || parts[0].(types.TextPart).Text != "hand written" {
		t.Fatalf("string = %#v/%v", parts, err)
	}

	raw := `[
		{"type":"text","text":"hi"},
		{"type":"image_url","image_url":{"url":"http://img","detail":"low"}},
		{"type":"image_data","image_data":{"data":"aGk=","mime_type":"image/png"}}
	]`
	parts, err = unmarshalContentBlocks(json.RawMessage(raw))
	if err != nil || len(parts) != 3 {
		t.Fatalf("blocks = %#v/%v", parts, err)
	}
	if _, ok := parts[1].(types.ImageURLPart); !ok {
		t.Fatalf("image url part = %T", parts[1])
	}
	if p, ok := parts[2].(types.ImageDataPart); !ok || string(p.Data) != "hi" {
		t.Fatalf("image data part = %#v", parts[2])
	}

	if _, err := unmarshalContentBlocks(json.RawMessage(`[{"type":"image_url"}]`)); err == nil {
		t.Fatal("missing image_url payload must fail")
	}
	if _, err := unmarshalContentBlocks(json.RawMessage(`[{"type":"image_data"}]`)); err == nil {
		t.Fatal("missing image_data payload must fail")
	}
	if _, err := unmarshalContentBlocks(json.RawMessage(`[{"type":"video"}]`)); err == nil {
		t.Fatal("unknown block type must fail")
	}
	if _, err := unmarshalContentBlocks(json.RawMessage(`{not json`)); err == nil {
		t.Fatal("malformed blocks must fail")
	}
}

func TestUnmarshalMessageRejections(t *testing.T) {
	for _, raw := range []json.RawMessage{nil, json.RawMessage("null")} {
		if _, err := unmarshalMessage(raw); err == nil {
			t.Fatalf("raw %s must fail", raw)
		}
	}
	if _, err := unmarshalMessage(json.RawMessage(`{"content":"x"}`)); err == nil {
		t.Fatal("missing role must fail")
	}
	if _, err := unmarshalMessage(json.RawMessage(`{"role":"user","content":123}`)); err == nil {
		t.Fatal("undecodable content must fail")
	}
	if _, err := unmarshalMessage(json.RawMessage(`{"role":"user","parts":[{"type":"video"}]}`)); err == nil {
		t.Fatal("undecodable parts must fail")
	}
}

func TestMessageTextAndTruncateRunes(t *testing.T) {
	if got := messageText(types.Message{Content: "content"}); got != "content" {
		t.Fatalf("content = %q", got)
	}
	if got := messageText(types.Message{Parts: []types.MessagePart{
		types.TextPart{Text: "a"},
		types.ImageURLPart{URL: "u"},
		types.TextPart{Text: "b"},
	}}); got != "a\nb" {
		t.Fatalf("parts = %q", got)
	}
	if got := messageText(types.Message{}); got != "" {
		t.Fatalf("empty = %q", got)
	}

	if got := truncateRunes("abc", 0); got != "" {
		t.Fatalf("max 0 = %q", got)
	}
	if got := truncateRunes("abc", 5); got != "abc" {
		t.Fatalf("short = %q", got)
	}
	if got := truncateRunes("abcdef", 3); !strings.HasPrefix(got, "abc") || !strings.Contains(got, "truncated") {
		t.Fatalf("long = %q", got)
	}
}

func TestCustomMessageToMessage(t *testing.T) {
	if m := customMessageToMessage(nil); m.Role != "user" || m.Content != "" || len(m.Parts) != 0 {
		t.Fatalf("empty = %+v", m)
	}
	if m := customMessageToMessage([]ContentBlock{types.TextPart{Text: "hi"}}); m.Content != "hi" || len(m.Parts) != 0 {
		t.Fatalf("text = %+v", m)
	}
	image := types.ImageURLPart{URL: "u"}
	if m := customMessageToMessage([]ContentBlock{image}); len(m.Parts) != 1 || m.Content != "" {
		t.Fatalf("single image = %+v", m)
	}
	if m := customMessageToMessage([]ContentBlock{types.TextPart{Text: "a"}, types.TextPart{Text: "b"}}); len(m.Parts) != 2 {
		t.Fatalf("multiple = %+v", m)
	}
}

func TestDiagnosticString(t *testing.T) {
	if got := (Diagnostic{Line: 3, Message: "bad"}).String(); got != "line 3: bad" {
		t.Fatalf("with line = %q", got)
	}
	if got := (Diagnostic{Message: "bad"}).String(); got != "bad" {
		t.Fatalf("without line = %q", got)
	}
}

func TestNewLineDiagnosticTruncatesRaw(t *testing.T) {
	raw := strings.Repeat("x", maxDiagnosticRaw+50)
	d := newLineDiagnostic(1, errors.New("boom"), raw)
	if len(d.Raw) != maxDiagnosticRaw+len("…") {
		t.Fatalf("raw length = %d", len(d.Raw))
	}
}
