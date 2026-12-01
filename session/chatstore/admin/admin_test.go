package admin

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "github.com/glebarez/go-sqlite"

	"github.com/xichan96/cortex/session/chatstore"
)

func TestSanitizeSessionIDForFile(t *testing.T) {
	tests := []struct {
		in   string
		want string
	}{
		{in: "abc-123_def", want: "abc-123_def"},
		{in: "a/b:c d", want: "a_b_c_d"},
		{in: "", want: ""},
		{in: strings.Repeat("x", 200), want: strings.Repeat("x", maxSanitizedSessionIDLen)},
	}
	for _, tc := range tests {
		if got := SanitizeSessionIDForFile(tc.in); got != tc.want {
			t.Errorf("SanitizeSessionIDForFile(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
	if got := LegacySessionDBPath("s/1", "/tmp/x"); got != filepath.Join("/tmp/x", "session_s_1.db") {
		t.Errorf("LegacySessionDBPath = %q", got)
	}
}

func TestStripHostRuntimeUserInject(t *testing.T) {
	prefix := "[Host local date/time 2025-01-01 00:00:00]\n\n"
	if got := StripHostRuntimeUserInject(prefix + "hello"); got != "hello" {
		t.Fatalf("got %q", got)
	}
	if got := StripHostRuntimeUserInject("hello"); got != "hello" {
		t.Fatalf("got %q", got)
	}
}

func TestStripHostRuntimeFromHistoryContent(t *testing.T) {
	const prefix = "[Host local date/time 2025-01-01 00:00:00]\n"
	tests := []struct {
		name    string
		role    string
		content string
		want    string
	}{
		{name: "assistant untouched", role: "assistant", content: prefix + "x", want: prefix + "x"},
		{name: "plain user stripped", role: "user", content: prefix + "hi", want: "hi"},
		{name: "empty role treated as user", role: "", content: prefix + "hi", want: "hi"},
		{
			name:    "json input stripped",
			role:    "user",
			content: `Input: {"input":"` + strings.ReplaceAll(prefix, "\n", `\n`) + `hi"}`,
			want:    `Input: {"input":"hi"}`,
		},
		{name: "malformed json falls back", role: "user", content: "Input: {not json}\n" + prefix + "hi", want: "Input: {not json}\n" + prefix + "hi"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := StripHostRuntimeFromHistoryContent(tc.role, tc.content); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestMessageContentAsSessionListTitle(t *testing.T) {
	const prefix = "[Host local date/time 2025-01-01 00:00:00]\n"
	tests := []struct {
		in   string
		want string
	}{
		{in: "", want: ""},
		{in: "  hello  ", want: "hello"},
		{in: `Input: {"input":"hi"}`, want: "hi"},
		{in: `{"parts":[{"text":"from parts"}]}`, want: "from parts"},
		{in: `Input: {"input":"` + strings.ReplaceAll(prefix, "\n", `\n`) + `real"}`, want: "real"},
		{in: `Input: {"parts":[{"text":"part title"}]}`, want: "part title"},
		{in: "not json", want: "not json"},
	}
	for _, tc := range tests {
		if got := MessageContentAsSessionListTitle(tc.in); got != tc.want {
			t.Errorf("MessageContentAsSessionListTitle(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestTruncateSessionListTitle(t *testing.T) {
	short := "a\nb"
	if got := TruncateSessionListTitle(short); got != "a b" {
		t.Fatalf("newlines should collapse: %q", got)
	}
	long := strings.Repeat("界", 81)
	got := TruncateSessionListTitle(long)
	if !strings.HasSuffix(got, "…") {
		t.Fatalf("long title should be truncated: %q", got)
	}
	if len([]rune(strings.TrimSuffix(got, "…"))) != 80 {
		t.Fatalf("truncated rune count = %d", len([]rune(strings.TrimSuffix(got, "…"))))
	}
}

func TestParseSQLiteTime(t *testing.T) {
	if !parseSQLiteTime("").IsZero() {
		t.Fatal("empty timestamp should be zero")
	}
	want, _ := time.Parse(time.RFC3339, "2025-01-02T03:04:05Z")
	if got := parseSQLiteTime("2025-01-02T03:04:05Z"); !got.Equal(want) {
		t.Fatalf("RFC3339 = %v, want %v", got, want)
	}
	if got := parseSQLiteTime("2025-01-02 03:04:05"); got.IsZero() {
		t.Fatal("SQL timestamp should parse")
	}
	if got := parseSQLiteTime("garbage"); got.IsZero() || time.Since(got) > time.Minute {
		t.Fatalf("invalid timestamp should fall back to now, got %v", got)
	}
}

// writeLegacyDB creates a legacy per-session database with the given schema.
func writeLegacyDB(t *testing.T, dir, sessionID string, withToolCalls bool, rows [][3]string) string {
	t.Helper()
	path := filepath.Join(dir, "session_"+sessionID+".db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open legacy db: %v", err)
	}
	defer db.Close()
	if withToolCalls {
		if _, err := db.Exec(`CREATE TABLE messages (id INTEGER PRIMARY KEY AUTOINCREMENT, role TEXT, content TEXT, timestamp TEXT, tool_calls TEXT)`); err != nil {
			t.Fatalf("create messages: %v", err)
		}
		if _, err := db.Exec(`CREATE TABLE metadata (key TEXT PRIMARY KEY, value TEXT)`); err != nil {
			t.Fatalf("create metadata: %v", err)
		}
	} else {
		if _, err := db.Exec(`CREATE TABLE messages (id INTEGER PRIMARY KEY AUTOINCREMENT, role TEXT, content TEXT, timestamp TEXT)`); err != nil {
			t.Fatalf("create messages: %v", err)
		}
	}
	for i, row := range rows {
		ts := time.Date(2025, 1, 1, 0, 0, i, 0, time.UTC).Format(time.RFC3339)
		if withToolCalls {
			if _, err := db.Exec(`INSERT INTO messages (role, content, timestamp, tool_calls) VALUES (?, ?, ?, ?)`, row[0], row[1], ts, row[2]); err != nil {
				t.Fatalf("insert: %v", err)
			}
		} else {
			if _, err := db.Exec(`INSERT INTO messages (role, content, timestamp) VALUES (?, ?, ?)`, row[0], row[1], ts); err != nil {
				t.Fatalf("insert: %v", err)
			}
		}
	}
	return path
}

func TestListPersistedSessionsFromLegacyFiles(t *testing.T) {
	dir := t.TempDir()
	const prefix = "[Host local date/time 2025-01-01 00:00:00]\n"
	writeLegacyDB(t, dir, "s1", true, [][3]string{
		{"user", prefix + "hello title", ""},
		{"assistant", "hi", ""},
	})
	writeLegacyDB(t, dir, "s2", true, [][3]string{
		{"assistant", "no user yet", ""},
	})
	// Files that must be ignored.
	if err := os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "session_dir.db"), 0o755); err != nil {
		t.Fatal(err)
	}

	sessions, err := listLegacySessionFilesOnly(dir, "shared.db")
	if err != nil {
		t.Fatalf("listLegacySessionFilesOnly: %v", err)
	}
	byID := map[string]PersistedSessionInfo{}
	for _, s := range sessions {
		byID[s.ID] = s
	}
	if _, ok := byID["s1"]; !ok {
		t.Fatalf("s1 missing: %+v", sessions)
	}
	if byID["s1"].Title != "hello title" {
		t.Fatalf("title = %q", byID["s1"].Title)
	}
	if _, ok := byID["s2"]; !ok || byID["s2"].Title != "" {
		t.Fatalf("s2 = %+v", byID["s2"])
	}
	if len(sessions) != 2 {
		t.Fatalf("sessions = %+v", sessions)
	}

	missing, err := listLegacySessionFilesOnly(filepath.Join(dir, "nope"), "shared.db")
	if err != nil || missing != nil {
		t.Fatalf("missing dir = (%v, %v)", missing, err)
	}
}

func TestReadLegacySQLiteChatHistory(t *testing.T) {
	dir := t.TempDir()
	const prefix = "[Host local date/time 2025-01-01 00:00:00]\n"
	path := writeLegacyDB(t, dir, "s1", true, [][3]string{
		{"user", prefix + "hello", `[{"id":"c1"}]`},
		{"assistant", "world", ""},
	})
	entries, err := readLegacySQLiteChatHistory(context.Background(), path)
	if err != nil {
		t.Fatalf("readLegacySQLiteChatHistory: %v", err)
	}
	if len(entries) != 2 || entries[0].Content != "hello" {
		t.Fatalf("entries = %+v", entries)
	}
	if entries[0].ToolCalls != `[{"id":"c1"}]` {
		t.Fatalf("tool calls = %q", entries[0].ToolCalls)
	}

	// Old schema without tool_calls: two-column fallback.
	oldPath := writeLegacyDB(t, dir, "old", false, [][3]string{
		{"user", "legacy", ""},
	})
	entries, err = readLegacySQLiteChatHistory(context.Background(), oldPath)
	if err != nil {
		t.Fatalf("readLegacySQLiteChatHistory(2col): %v", err)
	}
	if len(entries) != 1 || entries[0].Content != "legacy" {
		t.Fatalf("entries = %+v", entries)
	}
}

func TestLegacyMessageColumns(t *testing.T) {
	for _, tc := range []struct {
		name          string
		withToolCalls bool
	}{
		{name: "three columns", withToolCalls: true},
		{name: "two columns", withToolCalls: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := writeLegacyDB(t, dir, "s1", tc.withToolCalls, nil)
			db, err := sql.Open("sqlite", path+"?_pragma=query_only(1)")
			if err != nil {
				t.Fatalf("open: %v", err)
			}
			columns, err := legacyMessageColumns(context.Background(), db)
			if err != nil {
				_ = db.Close()
				t.Fatalf("legacyMessageColumns: %v", err)
			}
			if !columns["role"] || !columns["content"] {
				_ = db.Close()
				t.Fatalf("columns = %v, want role/content", columns)
			}
			if got := columns["tool_calls"]; got != tc.withToolCalls {
				_ = db.Close()
				t.Fatalf("tool_calls = %v, want %v", got, tc.withToolCalls)
			}
			if err := db.Close(); err != nil {
				t.Fatalf("close: %v", err)
			}
			if _, err := legacyMessageColumns(context.Background(), db); err == nil {
				t.Fatal("closed database should return an error")
			}
		})
	}
}

func TestListPersistedSessionsSharedAndLegacy(t *testing.T) {
	dir := t.TempDir()
	db, err := chatstore.OpenSharedChatStore(dir, "shared.db")
	if err != nil {
		t.Fatalf("OpenSharedChatStore: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO messages (session_id, role, content, timestamp) VALUES (?, 'user', ?, ?)`,
		"shared-1", "shared title", "2025-01-02 03:04:05"); err != nil {
		t.Fatalf("insert shared: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO messages (session_id, role, content, timestamp) VALUES (?, 'assistant', ?, ?)`,
		"shared-1", "answer", "2025-01-02 03:04:06"); err != nil {
		t.Fatalf("insert shared: %v", err)
	}
	// A legacy file for the same session id must be de-duplicated.
	writeLegacyDB(t, dir, "shared-1", true, [][3]string{{"user", "legacy duplicate", ""}})
	writeLegacyDB(t, dir, "legacy-1", true, [][3]string{{"user", "legacy title", ""}})

	sessions, err := ListPersistedSessions(dir, "shared.db")
	if err != nil {
		t.Fatalf("ListPersistedSessions: %v", err)
	}
	byID := map[string]PersistedSessionInfo{}
	for _, s := range sessions {
		byID[s.ID] = s
	}
	if len(sessions) != 2 {
		t.Fatalf("sessions = %+v", sessions)
	}
	if byID["shared-1"].Title != "shared title" {
		t.Fatalf("shared title = %q", byID["shared-1"].Title)
	}
	if byID["legacy-1"].Title != "legacy title" {
		t.Fatalf("legacy title = %q", byID["legacy-1"].Title)
	}

	missing, err := ListPersistedSessions(filepath.Join(dir, "nope"), "shared.db")
	if err != nil || missing != nil {
		t.Fatalf("missing dir = (%v, %v)", missing, err)
	}
}

func TestRemovePersistedSession(t *testing.T) {
	dir := t.TempDir()
	if err := RemovePersistedSession(dir, "shared.db", ""); !errors.Is(err, ErrPersistedSessionNotFound) {
		t.Fatalf("empty id err = %v", err)
	}

	db, err := chatstore.OpenSharedChatStore(dir, "shared.db")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO messages (session_id, role, content) VALUES ('s1','user','x')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO metadata (session_id, key, value) VALUES ('s1','summary','y')`); err != nil {
		t.Fatal(err)
	}
	if err := RemovePersistedSession(dir, "shared.db", "s1"); err != nil {
		t.Fatalf("RemovePersistedSession: %v", err)
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM messages WHERE session_id = 's1'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("messages after remove = %d, %v", n, err)
	}
	if err := RemovePersistedSession(dir, "shared.db", "s1"); !errors.Is(err, ErrPersistedSessionNotFound) {
		t.Fatalf("second remove err = %v", err)
	}

	legacy := writeLegacyDB(t, dir, "s2", true, nil)
	if err := RemovePersistedSession(dir, "shared.db", "s2"); err != nil {
		t.Fatalf("remove legacy: %v", err)
	}
	if _, err := os.Stat(legacy); !os.IsNotExist(err) {
		t.Fatalf("legacy file still exists: %v", err)
	}
}

func TestReadPersistedChatHistory(t *testing.T) {
	dir := t.TempDir()
	if _, err := ReadPersistedChatHistory(context.Background(), dir, "shared.db", ""); !errors.Is(err, ErrPersistedSessionNotFound) {
		t.Fatalf("empty id err = %v", err)
	}

	db, err := chatstore.OpenSharedChatStore(dir, "shared.db")
	if err != nil {
		t.Fatal(err)
	}
	const prefix = "[Host local date/time 2025-01-01 00:00:00]\n"
	if _, err := db.Exec(`INSERT INTO messages (session_id, role, content, timestamp, tool_calls) VALUES ('s1','user',?,'2025-01-02 03:04:05','[]')`, prefix+"hello"); err != nil {
		t.Fatal(err)
	}
	entries, err := ReadPersistedChatHistory(context.Background(), dir, "shared.db", "s1")
	if err != nil {
		t.Fatalf("ReadPersistedChatHistory: %v", err)
	}
	if len(entries) != 1 || entries[0].Content != "hello" || entries[0].ToolCalls != "[]" {
		t.Fatalf("entries = %+v", entries)
	}

	// Legacy fallback when the shared DB has no rows for the session.
	writeLegacyDB(t, dir, "s3", true, [][3]string{{"user", "legacy history", ""}})
	entries, err = ReadPersistedChatHistory(context.Background(), dir, "shared.db", "s3")
	if err != nil {
		t.Fatalf("legacy ReadPersistedChatHistory: %v", err)
	}
	if len(entries) != 1 || entries[0].Content != "legacy history" {
		t.Fatalf("entries = %+v", entries)
	}

	if _, err := ReadPersistedChatHistory(context.Background(), dir, "shared.db", "missing"); !errors.Is(err, ErrPersistedSessionNotFound) {
		t.Fatalf("missing err = %v", err)
	}
}

func TestReadFirstUserMessageTitleMissing(t *testing.T) {
	if got := readFirstUserMessageTitle(context.Background(), filepath.Join(t.TempDir(), "nope.db")); got != "" {
		t.Fatalf("missing db title = %q", got)
	}
}
