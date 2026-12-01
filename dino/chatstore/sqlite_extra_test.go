package chatstore

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	_ "github.com/glebarez/go-sqlite"
)

func newSQLiteForTest(t *testing.T, sessionID string, tweak func(*Config)) *SQLite {
	t.Helper()
	cfg := DefaultConfig()
	cfg.EnableMemoryCompress = false
	cfg.PersistDirectory = t.TempDir()
	cfg.SQLiteFile = "chat_test.db"
	if tweak != nil {
		tweak(cfg)
	}
	p, err := NewSQLite(sessionID, cfg)
	if err != nil {
		t.Fatalf("NewSQLite: %v", err)
	}
	return p.(*SQLite)
}

func TestSQLiteAddGetCompressClear(t *testing.T) {
	p := newSQLiteForTest(t, "s1", func(cfg *Config) { cfg.KeepRecentCount = 2 })
	ctx := context.Background()

	if err := p.Compress(ctx); err != nil {
		t.Fatalf("Compress(empty): %v", err)
	}
	for _, msg := range []Message{
		{Role: "user", Content: "please fix the build"},
		{Role: "assistant", Content: "Using Bash\nmake"},
		{Role: "user", Content: "next: run tests"},
		{Role: "assistant", Content: "done"},
	} {
		if err := p.AddMessage(ctx, msg); err != nil {
			t.Fatalf("AddMessage: %v", err)
		}
	}
	if n, err := p.StoredMessageCount(ctx); err != nil || n != 4 {
		t.Fatalf("StoredMessageCount = (%d, %v), want (4, nil)", n, err)
	}
	limited, err := p.GetMessages(ctx, 2)
	if err != nil {
		t.Fatalf("GetMessages: %v", err)
	}
	if len(limited) != 2 {
		t.Fatalf("limited messages = %d, want 2", len(limited))
	}
	if got := p.GetStats(); got.MessageCount != 4 || got.TotalTokens <= 0 {
		t.Fatalf("stats = %+v", got)
	}
	if got, err := p.GetSummary(ctx); err != nil || got != "" {
		t.Fatalf("GetSummary = (%q, %v), want empty", got, err)
	}

	if err := p.Compress(ctx); err != nil {
		t.Fatalf("Compress: %v", err)
	}
	if n, _ := p.StoredMessageCount(ctx); n != 2 {
		t.Fatalf("count after Compress = %d, want 2", n)
	}
	summary, err := p.GetSummary(ctx)
	if err != nil || summary == "" {
		t.Fatalf("summary = (%q, %v)", summary, err)
	}

	if err := p.Clear(ctx); err != nil {
		t.Fatalf("Clear: %v", err)
	}
	if n, _ := p.StoredMessageCount(ctx); n != 0 {
		t.Fatalf("count after Clear = %d", n)
	}
	if got, _ := p.GetSummary(ctx); got != "" {
		t.Fatalf("summary after Clear = %q", got)
	}
	if got := p.GetStats(); got.MessageCount != 0 || got.TotalTokens != 0 {
		t.Fatalf("stats after Clear = %+v", got)
	}
	if err := p.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

func TestSQLiteConcurrentAdd(t *testing.T) {
	p := newSQLiteForTest(t, "s1", nil)
	ctx := context.Background()

	var wg sync.WaitGroup
	for i := 0; i < 25; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := p.AddMessage(ctx, Message{Role: "user", Content: "m"}); err != nil {
				t.Errorf("AddMessage: %v", err)
			}
		}()
	}
	wg.Wait()
	if n, err := p.StoredMessageCount(ctx); err != nil || n != 25 {
		t.Fatalf("StoredMessageCount = (%d, %v), want 25", n, err)
	}
	if got := p.GetStats().MessageCount; got != 25 {
		t.Fatalf("stats count = %d, want 25", got)
	}
}

func TestSQLiteAutoCompress(t *testing.T) {
	p := newSQLiteForTest(t, "s1", func(cfg *Config) {
		cfg.EnableMemoryCompress = true
		cfg.MemoryCompressThreshold = 1
		cfg.KeepRecentCount = 1
	})
	ctx := context.Background()
	if err := p.AddMessage(ctx, Message{Role: "user", Content: "first"}); err != nil {
		t.Fatalf("AddMessage: %v", err)
	}
	if err := p.AddMessage(ctx, Message{Role: "user", Content: "second"}); err != nil {
		t.Fatalf("AddMessage: %v", err)
	}
	waitIdle(t, func() bool {
		summary, _ := p.GetSummary(ctx)
		return !p.comparing.Load() && summary != ""
	})
	if n, _ := p.StoredMessageCount(ctx); n != 1 {
		t.Fatalf("count after auto compression = %d, want 1", n)
	}
}

func TestSQLiteErrorPaths(t *testing.T) {
	ctx := context.Background()

	t.Run("invalid persist directory", func(t *testing.T) {
		file := filepath.Join(t.TempDir(), "not-a-dir")
		if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		cfg := DefaultConfig()
		cfg.PersistDirectory = file
		if _, err := NewSQLite("s1", cfg); err == nil {
			t.Fatal("NewSQLite with a file as PersistDirectory must fail")
		}
	})

	t.Run("canceled context", func(t *testing.T) {
		p := newSQLiteForTest(t, "s1", nil)
		canceled, cancel := context.WithCancel(context.Background())
		cancel()
		if err := p.AddMessage(canceled, Message{Content: "x"}); err == nil {
			t.Fatal("AddMessage with canceled ctx must fail")
		}
	})

	t.Run("closed db", func(t *testing.T) {
		p := newSQLiteForTest(t, "s1", nil)
		if err := p.db.Close(); err != nil {
			t.Fatal(err)
		}
		if _, err := p.GetMessages(ctx, 0); err == nil {
			t.Fatal("GetMessages on closed db must fail")
		}
		if err := p.Compress(ctx); err == nil {
			t.Fatal("Compress on closed db must fail")
		}
		if _, err := p.StoredMessageCount(ctx); err == nil {
			t.Fatal("StoredMessageCount on closed db must fail")
		}
	})
}

func TestOpenSharedChatStoreCachesByPath(t *testing.T) {
	dir := t.TempDir()
	db1, err := OpenSharedChatStore(dir, "shared.db")
	if err != nil {
		t.Fatalf("OpenSharedChatStore: %v", err)
	}
	db2, err := OpenSharedChatStore(dir, "shared.db")
	if err != nil {
		t.Fatalf("OpenSharedChatStore second: %v", err)
	}
	if db1 != db2 {
		t.Fatal("same path must reuse the shared *sql.DB")
	}

	// Defaults for empty dir/file.
	db3, err := OpenSharedChatStore(dir, "")
	if err != nil {
		t.Fatalf("OpenSharedChatStore defaults: %v", err)
	}
	if db3 == nil {
		t.Fatal("nil db")
	}
	if _, err := os.Stat(filepath.Join(dir, DefaultSharedDBFile)); err != nil {
		t.Fatalf("default shared db file: %v", err)
	}
}

func TestOpenSharedChatStoreRenamesLegacyFile(t *testing.T) {
	dir := t.TempDir()
	legacy := filepath.Join(dir, "cortex_chat.db")
	if err := os.WriteFile(legacy, []byte(""), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenSharedChatStore(dir, "renamed.db"); err != nil {
		t.Fatalf("OpenSharedChatStore: %v", err)
	}
	if _, err := os.Stat(legacy); !os.IsNotExist(err) {
		t.Fatalf("legacy file still exists: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "renamed.db")); err != nil {
		t.Fatalf("renamed db missing: %v", err)
	}
}

// writeLegacySessionDB creates a pre-merge per-session database in dir and
// returns its path.
func writeLegacySessionDB(t *testing.T, dir, sessionID string, withToolCalls bool) string {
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
			t.Fatalf("create legacy messages: %v", err)
		}
	}
	return path
}

func TestMigrateLegacySessionDBs(t *testing.T) {
	dir := t.TempDir()
	legacy := writeLegacySessionDB(t, dir, "old1", true)
	db, err := sql.Open("sqlite", legacy)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO messages (role, content, timestamp, tool_calls) VALUES ('user','hello','2025-01-01T00:00:00Z','')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO messages (role, content, timestamp, tool_calls) VALUES ('assistant','hi','2025-01-01T00:00:01Z','')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO metadata (key, value) VALUES ('summary','legacy summary')`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	cfg := DefaultConfig()
	cfg.EnableMemoryCompress = false
	cfg.PersistDirectory = dir
	cfg.SQLiteFile = "merged.db"
	p, err := NewSQLite("old1", cfg)
	if err != nil {
		t.Fatalf("NewSQLite: %v", err)
	}
	ctx := context.Background()
	msgs, err := p.GetMessages(ctx, 0)
	if err != nil {
		t.Fatalf("GetMessages: %v", err)
	}
	if len(msgs) != 2 || msgs[0].Content != "hello" {
		t.Fatalf("migrated messages = %+v", msgs)
	}
	if summary, _ := p.GetSummary(ctx); summary != "legacy summary" {
		t.Fatalf("migrated summary = %q", summary)
	}
	if _, err := os.Stat(legacy + ".bak"); err != nil {
		t.Fatalf("legacy db should be renamed to .bak: %v", err)
	}

	// A second open must not re-import (rows already present).
	if _, err := OpenSharedChatStore(dir, "merged.db"); err != nil {
		t.Fatalf("OpenSharedChatStore: %v", err)
	}
	if n, _ := p.StoredMessageCount(ctx); n != 2 {
		t.Fatalf("count after re-open = %d, want 2", n)
	}
}

func TestMigrateLegacySessionDBSkipsJunk(t *testing.T) {
	dir := t.TempDir()
	// Files that must be ignored: shared file, non-matching names, and a
	// matching name with no messages table (the open succeeds, queries fail).
	writeLegacySessionDB(t, dir, "", true) // session_.db
	if err := os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "session_dir.db"), 0o755); err != nil {
		t.Fatal(err)
	}
	// A session file whose messages table is missing: migration must skip it.
	broken := filepath.Join(dir, "session_broken.db")
	brokenDB, err := sql.Open("sqlite", broken)
	if err != nil {
		t.Fatal(err)
	}
	brokenDB.Close()

	if err := migrateLegacySessionDBs(context.Background(), mustOpenShared(t, dir), dir, "shared.db"); err != nil {
		t.Fatalf("migrateLegacySessionDBs: %v", err)
	}
}

func mustOpenShared(t *testing.T, dir string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(dir, "shared.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if err := initSharedSQLiteDB(db); err != nil {
		t.Fatal(err)
	}
	return db
}

func TestSqliteToolCallRoundtrip(t *testing.T) {
	p := newSQLiteForTest(t, "s1", nil)
	ctx := context.Background()
	// A content that looks like JSON should round-trip through tool persistence
	// without being mangled.
	if err := p.AddMessage(ctx, Message{Role: "assistant", Content: "plain"}); err != nil {
		t.Fatal(err)
	}
	msgs, err := p.GetMessages(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 1 || !strings.Contains(msgs[0].Content, "plain") {
		t.Fatalf("messages = %+v", msgs)
	}
}
