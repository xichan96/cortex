// Package store provides the SQLite-backed persistence implementation for
// sessionproto protocol messages and their per-conversation sequence numbers.
package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	_ "github.com/glebarez/go-sqlite"

	sessionproto "github.com/xichan96/cortex/dino/session/proto"
)

// SQLite is a single-file protocol store. One database holds every
// conversation; protocol seq is allocated per conversation.
type SQLite struct {
	db      *sql.DB
	writeMu sync.Mutex
}

var _ sessionproto.Store = (*SQLite)(nil)

// OpenSQLite opens (and creates) the protocol database at path.
func OpenSQLite(path string) (*SQLite, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil, errors.New("store: sqlite path is required")
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("store: resolve path: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		return nil, fmt.Errorf("store: create dir: %w", err)
	}
	db, err := sql.Open("sqlite", abs+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)")
	if err != nil {
		return nil, fmt.Errorf("store: open sqlite: %w", err)
	}
	// Writes are serialized by writeMu; one connection also keeps SQLite's
	// locking predictable for a small local server.
	db.SetMaxOpenConns(1)
	s := &SQLite{db: db}
	if err := s.init(context.Background()); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

func (s *SQLite) init(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `
CREATE TABLE IF NOT EXISTS protocol_messages (
	id TEXT PRIMARY KEY,
	conversation_id TEXT NOT NULL,
	seq INTEGER NOT NULL,
	client_msg_id TEXT,
	role TEXT NOT NULL,
	content TEXT NOT NULL DEFAULT '',
	parts TEXT NOT NULL DEFAULT '[]',
	tools TEXT,
	state TEXT NOT NULL,
	reason TEXT,
	usage_json TEXT,
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL,
	deleted_at INTEGER,
	UNIQUE(conversation_id, seq)
);
CREATE INDEX IF NOT EXISTS idx_protocol_conv_seq ON protocol_messages(conversation_id, seq);
CREATE UNIQUE INDEX IF NOT EXISTS ux_protocol_client_msg
	ON protocol_messages(conversation_id, client_msg_id)
	WHERE client_msg_id IS NOT NULL AND client_msg_id <> '';
CREATE TABLE IF NOT EXISTS protocol_seq (
	conversation_id TEXT PRIMARY KEY,
	next_seq INTEGER NOT NULL
);
`)
	if err != nil {
		return fmt.Errorf("store: init schema: %w", err)
	}
	return nil
}

func (s *SQLite) Append(ctx context.Context, m *sessionproto.Message) error {
	if m == nil || strings.TrimSpace(m.ConversationID) == "" {
		return errors.New("store: conversation_id is required")
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	if m.ClientMsgID != "" {
		existing, err := s.getByClientMsgID(ctx, m.ConversationID, m.ClientMsgID)
		if err == nil {
			*m = *existing
			return nil
		}
		if !errors.Is(err, sessionproto.ErrNotFound) {
			return err
		}
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx,
		`INSERT INTO protocol_seq(conversation_id, next_seq) VALUES(?, 1)
		 ON CONFLICT(conversation_id) DO NOTHING`, m.ConversationID); err != nil {
		return fmt.Errorf("store: init seq: %w", err)
	}
	var seq int64
	if err := tx.QueryRowContext(ctx,
		`SELECT next_seq FROM protocol_seq WHERE conversation_id = ?`, m.ConversationID).Scan(&seq); err != nil {
		return fmt.Errorf("store: read seq: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE protocol_seq SET next_seq = ? WHERE conversation_id = ?`, seq+1, m.ConversationID); err != nil {
		return fmt.Errorf("store: advance seq: %w", err)
	}

	now := time.Now()
	if m.ID == "" {
		m.ID = newMessageID()
	}
	if m.Role == "" {
		m.Role = "assistant"
	}
	if m.Parts == "" {
		m.Parts = "[]"
	}
	if m.State == "" {
		m.State = "final"
	}
	if m.CreatedAt.IsZero() {
		m.CreatedAt = now
	}
	m.UpdatedAt = now
	m.Seq = seq

	var client any
	if m.ClientMsgID != "" {
		client = m.ClientMsgID
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO protocol_messages
	(id, conversation_id, seq, client_msg_id, role, content, parts, tools, state, reason, usage_json, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		m.ID, m.ConversationID, m.Seq, client, m.Role, m.Content, m.Parts,
		nullString(m.Tools), m.State, nullString(m.Reason), nullString(m.Usage),
		m.CreatedAt.UnixMilli(), m.UpdatedAt.UnixMilli()); err != nil {
		// A concurrent writer in another process may have won the unique
		// client_msg_id race; return that row instead of failing the caller.
		// Query through the same transaction: the store holds a single SQLite
		// connection, so a second query on s.db would deadlock.
		if m.ClientMsgID != "" {
			if existing, getErr := queryOneWith(ctx, tx, `SELECT `+messageColumns+` FROM protocol_messages
				WHERE conversation_id = ? AND client_msg_id = ? AND deleted_at IS NULL`,
				m.ConversationID, m.ClientMsgID); getErr == nil {
				*m = *existing
				return nil
			}
		}
		return fmt.Errorf("store: append: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: commit: %w", err)
	}
	return nil
}

func (s *SQLite) UpdateContent(ctx context.Context, id, content, parts string) error {
	if parts == "" {
		parts = "[]"
	}
	return s.update(ctx, `UPDATE protocol_messages SET content = ?, parts = ?, updated_at = ? WHERE id = ?`,
		content, parts, time.Now().UnixMilli(), id)
}

func (s *SQLite) UpdateState(ctx context.Context, id, state, reason string) error {
	if state == "" {
		state = "failed"
	}
	return s.update(ctx, `UPDATE protocol_messages SET state = ?, reason = ?, updated_at = ? WHERE id = ?`,
		state, nullString(reason), time.Now().UnixMilli(), id)
}

func (s *SQLite) UpdateUsage(ctx context.Context, id, usage string) error {
	return s.update(ctx, `UPDATE protocol_messages SET usage_json = ?, updated_at = ? WHERE id = ?`,
		nullString(usage), time.Now().UnixMilli(), id)
}

func (s *SQLite) update(ctx context.Context, query string, args ...any) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	res, err := s.db.ExecContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("store: update: %w", err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return sessionproto.ErrNotFound
	}
	return nil
}

func (s *SQLite) GetByID(ctx context.Context, id string) (*sessionproto.Message, error) {
	return s.queryOne(ctx, `SELECT `+messageColumns+` FROM protocol_messages WHERE id = ?`, id)
}

func (s *SQLite) GetByClientMsgID(ctx context.Context, conversationID, clientMsgID string) (*sessionproto.Message, error) {
	if clientMsgID == "" {
		return nil, sessionproto.ErrNotFound
	}
	return s.getByClientMsgID(ctx, conversationID, clientMsgID)
}

func (s *SQLite) getByClientMsgID(ctx context.Context, conversationID, clientMsgID string) (*sessionproto.Message, error) {
	return s.queryOne(ctx, `SELECT `+messageColumns+` FROM protocol_messages
		WHERE conversation_id = ? AND client_msg_id = ? AND deleted_at IS NULL`, conversationID, clientMsgID)
}

func (s *SQLite) Since(ctx context.Context, conversationID string, afterSeq int64, limit int) ([]*sessionproto.Message, error) {
	if limit <= 0 || limit > 1000 {
		limit = 1000
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+messageColumns+` FROM protocol_messages
		WHERE conversation_id = ? AND seq > ? AND deleted_at IS NULL
		ORDER BY seq ASC LIMIT ?`, conversationID, afterSeq, limit)
	if err != nil {
		return nil, fmt.Errorf("store: since: %w", err)
	}
	defer rows.Close()
	var out []*sessionproto.Message
	for rows.Next() {
		m, err := scanMessage(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func (s *SQLite) NextSeq(ctx context.Context, conversationID string) (int64, error) {
	var seq int64
	err := s.db.QueryRowContext(ctx, `SELECT next_seq FROM protocol_seq WHERE conversation_id = ?`, conversationID).Scan(&seq)
	if errors.Is(err, sql.ErrNoRows) {
		return 1, nil
	}
	if err != nil {
		return 0, fmt.Errorf("store: next seq: %w", err)
	}
	return seq, nil
}

func (s *SQLite) SoftDeleteAll(ctx context.Context, conversationID string) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if _, err := s.db.ExecContext(ctx,
		`UPDATE protocol_messages SET deleted_at = ?, updated_at = ? WHERE conversation_id = ? AND deleted_at IS NULL`,
		time.Now().UnixMilli(), time.Now().UnixMilli(), conversationID); err != nil {
		return fmt.Errorf("store: soft delete: %w", err)
	}
	return nil
}

func (s *SQLite) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

const messageColumns = `id, conversation_id, seq, client_msg_id, role, content, parts, tools, state, reason, usage_json, created_at, updated_at, deleted_at`

func (s *SQLite) queryOne(ctx context.Context, query string, args ...any) (*sessionproto.Message, error) {
	return queryOneWith(ctx, s.db, query, args...)
}

type queryRower interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func queryOneWith(ctx context.Context, q queryRower, query string, args ...any) (*sessionproto.Message, error) {
	m, err := scanMessage(q.QueryRowContext(ctx, query, args...))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, sessionproto.ErrNotFound
	}
	return m, err
}

type scanner interface {
	Scan(dest ...any) error
}

func scanMessage(row scanner) (*sessionproto.Message, error) {
	var (
		m                    sessionproto.Message
		client, tools        sql.NullString
		reason, usage        sql.NullString
		createdMS, updatedMS int64
		deletedMS            sql.NullInt64
	)
	if err := row.Scan(&m.ID, &m.ConversationID, &m.Seq, &client, &m.Role, &m.Content,
		&m.Parts, &tools, &m.State, &reason, &usage,
		&createdMS, &updatedMS, &deletedMS); err != nil {
		return nil, err
	}
	m.ClientMsgID = client.String
	m.Tools = tools.String
	m.Reason = reason.String
	m.Usage = usage.String
	m.CreatedAt = time.UnixMilli(createdMS)
	m.UpdatedAt = time.UnixMilli(updatedMS)
	if deletedMS.Valid {
		t := time.UnixMilli(deletedMS.Int64)
		m.DeletedAt = &t
	}
	return &m, nil
}

func nullString(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func newMessageID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("m-%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}
