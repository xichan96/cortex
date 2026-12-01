package providers

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	cortexsql "github.com/xichan96/cortex/pkg/middle/sql"
	cortexsqlite "github.com/xichan96/cortex/pkg/middle/sql/sqlite"
)

func openSummaryTestDB(t *testing.T) *cortexsqlite.Client {
	t.Helper()

	client, err := cortexsqlite.NewClient(&cortexsqlite.Config{
		Path:      filepath.Join(t.TempDir(), "summary.db"),
		LogConfig: &cortexsql.LogConfig{Level: cortexsql.SilentLevel},
	})
	if err != nil {
		t.Fatalf("sqlite.NewClient: %v", err)
	}
	if sqlDB, err := client.DB.DB(); err == nil {
		t.Cleanup(func() { _ = sqlDB.Close() })
	}
	if err := client.DB.Table("chat_summaries").AutoMigrate(&SQLiteSummaryDocument{}); err != nil {
		t.Fatalf("AutoMigrate: %v", err)
	}
	return client
}

func TestSaveSessionSummaryInsertsThenUpdates(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	client := openSummaryTestDB(t)
	created := time.Unix(100, 0)
	doc := &SQLiteSummaryDocument{
		SessionID:               "session",
		Content:                 "first",
		LastSummarizedMessageID: 3,
		CreatedAt:               created,
		UpdatedAt:               created,
	}

	if err := saveSessionSummary(ctx, client.DB, "session", 0, "first", 3, doc); err != nil {
		t.Fatalf("insert: %v", err)
	}

	var got SQLiteSummaryDocument
	if err := client.DB.Table("chat_summaries").Where("session_id = ?", "session").First(&got).Error; err != nil {
		t.Fatalf("First: %v", err)
	}
	if got.ID == 0 || got.Content != "first" || got.LastSummarizedMessageID != 3 {
		t.Fatalf("inserted doc = %+v", got)
	}

	// An existing summary must be updated in place; the unique index on
	// session_id rejects a second insert.
	if err := saveSessionSummary(ctx, client.DB, "session", got.ID, "second", 7, nil); err != nil {
		t.Fatalf("update: %v", err)
	}

	var count int64
	if err := client.DB.Table("chat_summaries").Where("session_id = ?", "session").Count(&count).Error; err != nil {
		t.Fatalf("Count: %v", err)
	}
	if count != 1 {
		t.Fatalf("rows = %d, want 1", count)
	}

	var updated SQLiteSummaryDocument
	if err := client.DB.Table("chat_summaries").Where("session_id = ?", "session").First(&updated).Error; err != nil {
		t.Fatalf("First: %v", err)
	}
	if updated.ID != got.ID {
		t.Fatalf("ID = %d, want %d", updated.ID, got.ID)
	}
	if updated.Content != "second" || updated.LastSummarizedMessageID != 7 {
		t.Fatalf("updated doc = %+v", updated)
	}
	if updated.CreatedAt.Unix() != created.Unix() {
		t.Fatalf("CreatedAt = %v, want it preserved as %v", updated.CreatedAt, created)
	}
	if !updated.UpdatedAt.After(created) {
		t.Fatalf("UpdatedAt = %v, want it refreshed after %v", updated.UpdatedAt, created)
	}
}
