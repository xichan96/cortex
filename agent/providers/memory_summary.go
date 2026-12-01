package providers

import (
	"context"
	"time"

	"gorm.io/gorm"
)

// saveSessionSummary persists the single chat summary row for a session.
//
// The chat_summaries table has a unique index on session_id, so every
// compression after the first must update the existing row: inserting a new
// one violates the unique constraint and fails the compression.
func saveSessionSummary(ctx context.Context, db *gorm.DB, sessionID string, existingID uint, content string, lastSummarizedID uint, newDoc any) error {
	table := db.WithContext(ctx).Table("chat_summaries")
	if existingID != 0 {
		return table.Where("session_id = ?", sessionID).Updates(map[string]interface{}{
			"content":                    content,
			"last_summarized_message_id": lastSummarizedID,
			"updated_at":                 time.Now(),
		}).Error
	}
	return table.Create(newDoc).Error
}
