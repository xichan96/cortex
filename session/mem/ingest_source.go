package mem

import (
	"context"
	"database/sql"

	memsqlite "github.com/xichan96/cortex/pkg/memkit/sqlite"
	"github.com/xichan96/cortex/session/chatstore"
)

// IngestRow 是 ingest 抽取的一条会话消息。Seq 在会话内单调递增，作为游标。
type IngestRow struct {
	Seq     int64
	Role    string
	Content string
}

// IngestSource 是后台 ingest 的数据源。宿主自己存会话历史（例如 Dojo 存
// MySQL、cortex 默认存 SQLite）时实现它，替掉默认的 chatstore 扫描。
//
// 约定：
//   - Sessions 返回需要检查的会话 ID；Batch 只返回 seq > afterSeq 的最新
//     limit 条（按 seq 升序）；
//   - Cursor/SetCursor 持久化每会话已处理到的 seq，跨重启不重复抽取；
//   - UserID 返回会话归属，用于长期记忆隔离；
//   - IncStat 记录 count_only 规则命中，没有统计实现时返回 nil。
type IngestSource interface {
	Sessions(ctx context.Context) ([]string, error)
	Cursor(ctx context.Context, sessionID string) (int64, error)
	SetCursor(ctx context.Context, sessionID string, seq int64) error
	Batch(ctx context.Context, sessionID string, afterSeq int64, limit int) ([]IngestRow, error)
	UserID(ctx context.Context, sessionID string) string
	IncStat(ctx context.Context, sessionID, name string) error
}

// ingestBackend 内部统一默认 SQLite 与宿主数据源。
type ingestBackend interface {
	sessions(ctx context.Context) ([]string, error)
	cursor(ctx context.Context, sessionID string) (int64, error)
	setCursor(ctx context.Context, sessionID string, seq int64) error
	batch(ctx context.Context, sessionID string, afterSeq int64, limit int) ([]IngestRow, error)
	userID(ctx context.Context, sessionID string) string
	incStat(ctx context.Context, sessionID, name string) error
}

type sourceBackend struct{ src IngestSource }

func (b sourceBackend) sessions(ctx context.Context) ([]string, error) {
	return b.src.Sessions(ctx)
}
func (b sourceBackend) cursor(ctx context.Context, sessionID string) (int64, error) {
	return b.src.Cursor(ctx, sessionID)
}
func (b sourceBackend) setCursor(ctx context.Context, sessionID string, seq int64) error {
	return b.src.SetCursor(ctx, sessionID, seq)
}
func (b sourceBackend) batch(ctx context.Context, sessionID string, afterSeq int64, limit int) ([]IngestRow, error) {
	return b.src.Batch(ctx, sessionID, afterSeq, limit)
}
func (b sourceBackend) userID(ctx context.Context, sessionID string) string {
	return b.src.UserID(ctx, sessionID)
}
func (b sourceBackend) incStat(ctx context.Context, sessionID, name string) error {
	return b.src.IncStat(ctx, sessionID, name)
}

// sqliteBackend 默认实现：cortex 自己的 chatstore SQLite（messages 表 +
// memsqlite 游标/统计表）。
type sqliteBackend struct{ db *sql.DB }

func (b sqliteBackend) sessions(ctx context.Context) ([]string, error) {
	rows, err := b.db.QueryContext(ctx, `SELECT DISTINCT session_id FROM messages`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var sid string
		if err := rows.Scan(&sid); err != nil {
			continue
		}
		if sid != "" {
			out = append(out, sid)
		}
	}
	return out, rows.Err()
}

func (b sqliteBackend) cursor(ctx context.Context, sessionID string) (int64, error) {
	return memsqlite.IngestGetCursor(ctx, b.db, sessionID)
}

func (b sqliteBackend) setCursor(ctx context.Context, sessionID string, seq int64) error {
	return memsqlite.IngestSetCursor(ctx, b.db, sessionID, seq)
}

func (b sqliteBackend) batch(ctx context.Context, sessionID string, afterSeq int64, limit int) ([]IngestRow, error) {
	rows, err := b.db.QueryContext(ctx,
		`SELECT id, role, content FROM messages WHERE session_id = ? AND id > ? ORDER BY id ASC LIMIT ?`,
		sessionID, afterSeq, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []IngestRow
	for rows.Next() {
		var r IngestRow
		if err := rows.Scan(&r.Seq, &r.Role, &r.Content); err != nil {
			continue
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (b sqliteBackend) userID(ctx context.Context, sessionID string) string {
	return getGlobalUserID(ctx, b.db, sessionID)
}

func (b sqliteBackend) incStat(ctx context.Context, sessionID, name string) error {
	return memsqlite.IngestIncStat(ctx, b.db, sessionID, name)
}

// newIngestBackend 选宿主数据源，否则打开默认 chatstore。调用方负责关闭
// 返回的 chatDB（宿主数据源时为 nil）。
func newIngestBackend(dir, sqliteFile string, source IngestSource) (ingestBackend, *sql.DB, error) {
	if source != nil {
		return sourceBackend{src: source}, nil, nil
	}
	chatDB, err := chatstore.OpenSharedChatStore(dir, sqliteFile)
	if err != nil {
		return nil, nil, err
	}
	store, err := memsqlite.NewSQLiteStoreFromDB(chatDB)
	if err != nil {
		_ = chatDB.Close()
		return nil, nil, err
	}
	return sqliteBackend{db: store.DB()}, chatDB, nil
}
