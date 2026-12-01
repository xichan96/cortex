package redismemory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/xichan96/cortex/agent/memory/providers"
	"github.com/xichan96/cortex/agent/types"
	credis "github.com/xichan96/cortex/pkg/middle/redis"
)

// redisStore is the subset of Redis commands used by the provider. Keeping it
// narrow lets tests substitute an in-memory fake without a live Redis server.
type redisStore interface {
	LPush(ctx context.Context, key string, values ...interface{}) error
	LRange(ctx context.Context, key string, start, stop int64) ([]string, error)
	Get(ctx context.Context, key string) (string, error)
	Del(ctx context.Context, key string) error
	LLen(ctx context.Context, key string) (int64, error)
	Set(ctx context.Context, key string, value interface{}, expiration time.Duration) error
}

// redisClientAdapter adapts *credis.Client to redisStore.
type redisClientAdapter struct {
	client *credis.Client
}

func (a redisClientAdapter) LPush(ctx context.Context, key string, values ...interface{}) error {
	return a.client.LPush(ctx, key, values...).Err()
}

func (a redisClientAdapter) LRange(ctx context.Context, key string, start, stop int64) ([]string, error) {
	return a.client.LRange(ctx, key, start, stop).Result()
}

func (a redisClientAdapter) Get(ctx context.Context, key string) (string, error) {
	return a.client.Get(ctx, key).Result()
}

func (a redisClientAdapter) Del(ctx context.Context, key string) error {
	return a.client.Del(ctx, key).Err()
}

func (a redisClientAdapter) LLen(ctx context.Context, key string) (int64, error) {
	return a.client.LLen(ctx, key).Result()
}

func (a redisClientAdapter) Set(ctx context.Context, key string, value interface{}, expiration time.Duration) error {
	return a.client.Set(ctx, key, value, expiration).Err()
}

type RedisMemoryProvider struct {
	mu                 sync.RWMutex
	compressMu         sync.RWMutex
	store              redisStore
	sessionID          string
	maxHistoryMessages int
	keyPrefix          string
}

func NewRedisMemoryProvider(client *credis.Client, sessionID string) *RedisMemoryProvider {
	return &RedisMemoryProvider{
		store:              redisClientAdapter{client: client},
		sessionID:          sessionID,
		maxHistoryMessages: 100,
		keyPrefix:          "chat_messages",
	}
}

func NewRedisMemoryProviderWithLimit(client *credis.Client, sessionID string, maxHistoryMessages int) *RedisMemoryProvider {
	return &RedisMemoryProvider{
		store:              redisClientAdapter{client: client},
		sessionID:          sessionID,
		maxHistoryMessages: maxHistoryMessages,
		keyPrefix:          "chat_messages",
	}
}

func (p *RedisMemoryProvider) SetMaxHistoryMessages(limit int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.maxHistoryMessages = limit
}

func (p *RedisMemoryProvider) SetKeyPrefix(prefix string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.keyPrefix = prefix
}

func (p *RedisMemoryProvider) getKey() string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.keyPrefix + ":" + p.sessionID
}

func (p *RedisMemoryProvider) AddMessage(ctx context.Context, message types.Message) error {
	p.compressMu.RLock()
	defer p.compressMu.RUnlock()

	msgData := map[string]interface{}{
		"role":       message.Role,
		"content":    message.Content,
		"name":       message.Name,
		"created_at": time.Now().Unix(),
	}

	partsJSON, _ := types.SerializeMessageParts(message.Parts)
	if partsJSON != "" {
		msgData["parts"] = partsJSON
	}
	if x := providers.EncodeMessageToolExtras(message); x != "" {
		msgData["tool_extras"] = x
	}

	msgJSON, err := json.Marshal(msgData)
	if err != nil {
		return err
	}

	key := p.getKey()
	if err := p.store.LPush(ctx, key, msgJSON); err != nil {
		return err
	}

	return nil
}

func (p *RedisMemoryProvider) GetMessages(ctx context.Context, limit int) ([]types.Message, error) {
	p.mu.RLock()
	maxHistoryMessages := p.maxHistoryMessages
	p.mu.RUnlock()

	queryLimit := limit
	if queryLimit <= 0 {
		queryLimit = maxHistoryMessages
		if queryLimit <= 0 {
			queryLimit = 1000
		}
	}

	key := p.getKey()
	// Fetch recent messages (LRange 0 is newest)
	results, err := p.store.LRange(ctx, key, 0, int64(queryLimit-1))
	if err != nil {
		return nil, err
	}

	messages := make([]types.Message, 0, len(results)+1)

	// Fetch summary
	summaryKey := key + ":summary"
	summaryJSON, err := p.store.Get(ctx, summaryKey)
	if err == nil && summaryJSON != "" {
		var summaryData map[string]interface{}
		if err := json.Unmarshal([]byte(summaryJSON), &summaryData); err == nil {
			if content, ok := summaryData["content"].(string); ok && content != "" {
				messages = append(messages, types.Message{
					Role:    "system",
					Content: fmt.Sprintf("Previous conversation summary: %s", content),
				})
			}
		}
	} else if err != nil && err != redis.Nil { // Ignore key not found
		// Log error or ignore? For memory, maybe best to ignore if just missing
	}

	// Process recent messages (reverse order: LRange returns [newest, ..., oldest])
	// We want chronological: [oldest, ..., newest]
	for i := len(results) - 1; i >= 0; i-- {
		var msgData map[string]interface{}
		if err := json.Unmarshal([]byte(results[i]), &msgData); err != nil {
			continue
		}

		role, _ := msgData["role"].(string)
		content, _ := msgData["content"].(string)
		name, _ := msgData["name"].(string)

		msg := types.Message{
			Role:    role,
			Content: content,
			Name:    name,
		}

		if partsJSON, ok := msgData["parts"].(string); ok && partsJSON != "" {
			parts, _ := types.DeserializeMessageParts(partsJSON)
			msg.Parts = parts
		}
		if x, ok := msgData["tool_extras"].(string); ok {
			providers.ApplyStoredToolExtras(&msg, x)
		}

		messages = append(messages, msg)
	}

	return messages, nil
}

func (p *RedisMemoryProvider) LoadMemoryVariables(ctx context.Context) (map[string]interface{}, error) {
	p.mu.RLock()
	maxHistoryMessages := p.maxHistoryMessages
	p.mu.RUnlock()
	messages, err := p.GetMessages(ctx, maxHistoryMessages)
	if err != nil {
		return nil, err
	}
	return map[string]interface{}{
		"history": messages,
	}, nil
}

func (p *RedisMemoryProvider) SaveContext(ctx context.Context, input, output map[string]interface{}) error {
	if inputMsg, ok := input["input"].(string); ok {
		role, _ := input["role"].(string)
		if role == "" {
			role = "user"
		}
		msg := types.Message{
			Role:    role,
			Content: inputMsg,
		}
		if parts, ok := input["parts"].([]types.MessagePart); ok {
			msg.Parts = parts
		}
		if err := p.AddMessage(ctx, msg); err != nil {
			return err
		}
	}
	if err := providers.SaveOutputWithToolSteps(ctx, p, output); err != nil {
		return err
	}
	return nil
}

func (p *RedisMemoryProvider) Clear(ctx context.Context) error {
	p.compressMu.Lock()
	defer p.compressMu.Unlock()
	key := p.getKey()
	return p.store.Del(ctx, key)
}

func (p *RedisMemoryProvider) GetChatHistory(ctx context.Context) ([]types.Message, error) {
	return p.GetMessages(ctx, 0)
}

func (p *RedisMemoryProvider) StoredMessageCount(ctx context.Context) (int, error) {
	key := p.getKey()
	n, err := p.store.LLen(ctx, key)
	if err != nil {
		return 0, err
	}
	return int(n), nil
}

// CompressMemory compresses old messages into a summary (implements MemoryProvider interface)
func (p *RedisMemoryProvider) CompressMemory(ctx context.Context, llm types.LLMProvider, maxMessages int) error {
	if llm == nil {
		return errors.New("LLM provider is required for memory compression")
	}

	p.compressMu.Lock()
	defer p.compressMu.Unlock()

	p.mu.Lock()

	// Compose the key directly: getKey takes p.mu.RLock and would deadlock
	// while p.mu is held for writing.
	key := p.keyPrefix + ":" + p.sessionID
	summaryKey := key + ":summary"

	// 1. Get current summary state
	var lastSummarizedTimestamp int64 = 0
	currentSummary := ""

	summaryJSON, err := p.store.Get(ctx, summaryKey)
	if err == nil && summaryJSON != "" {
		var summaryData map[string]interface{}
		if err := json.Unmarshal([]byte(summaryJSON), &summaryData); err == nil {
			if ts, ok := summaryData["last_summarized_timestamp"].(float64); ok {
				lastSummarizedTimestamp = int64(ts)
			}
			if content, ok := summaryData["content"].(string); ok {
				currentSummary = content
			}
		}
	}

	// 2. Get potentially unsummarized messages (those older than maxMessages)
	// LRange returns [newest, ..., oldest]
	// We start from maxMessages index (skipping the recent ones)
	rawMessages, err := p.store.LRange(ctx, key, int64(maxMessages), -1)
	if err != nil {
		p.mu.Unlock()
		return err
	}

	if len(rawMessages) == 0 {
		p.mu.Unlock()
		return nil // Nothing to summarize
	}

	// 3. Filter messages that are newer than lastSummarizedTimestamp
	var docsToSummarize []map[string]interface{}

	// Iterate from beginning (NewestOld) to end (OldestOld)
	for _, rawMsg := range rawMessages {
		var msgData map[string]interface{}
		if err := json.Unmarshal([]byte(rawMsg), &msgData); err != nil {
			continue
		}

		createdAtVal, ok := msgData["created_at"]
		var createdAt int64
		if ok {
			if ts, ok := createdAtVal.(float64); ok {
				createdAt = int64(ts)
			} else if ts, ok := createdAtVal.(int64); ok {
				createdAt = ts
			}
		}

		if createdAt > lastSummarizedTimestamp {
			docsToSummarize = append(docsToSummarize, msgData)
		} else {
			// Found a message that is already summarized or older.
			// Since list is ordered (newest first), all subsequent messages are also older.
			break
		}
	}

	if len(docsToSummarize) == 0 {
		p.mu.Unlock()
		return nil
	}

	// docsToSummarize is currently [NewestOld, ..., OldestUnsummarized]
	// We need chronological order [OldestUnsummarized, ..., NewestOld] for summarization
	// Reverse the slice
	for i, j := 0, len(docsToSummarize)-1; i < j; i, j = i+1, j-1 {
		docsToSummarize[i], docsToSummarize[j] = docsToSummarize[j], docsToSummarize[i]
	}

	// 4. Generate summary
	newContent := ""
	for _, doc := range docsToSummarize {
		role, _ := doc["role"].(string)
		content, _ := doc["content"].(string)
		newContent += fmt.Sprintf("%s: %s\n", role, content)
	}
	p.mu.Unlock()

	prompt := fmt.Sprintf(`Current summary of conversation:
%s

New lines of conversation:
%s

Please update the summary to include the new information, keeping it concise but preserving key details.`, currentSummary, newContent)

	if currentSummary == "" {
		prompt = fmt.Sprintf(`Please provide a concise summary of the following conversation history:
%s`, newContent)
	}

	summaryMsg, err := llm.Chat(ctx, []types.Message{
		{
			Role:    "system",
			Content: "You are a helpful assistant that summarizes conversation history.",
		},
		{
			Role:    "user",
			Content: prompt,
		},
	})
	if err != nil {
		return fmt.Errorf("failed to generate memory summary: %w", err)
	}

	// 5. Update summary in Redis
	p.mu.Lock()
	defer p.mu.Unlock()
	// New timestamp is the timestamp of the newest message we just summarized (which is the last in docsToSummarize)
	newestSummarizedDoc := docsToSummarize[len(docsToSummarize)-1]
	var newTimestamp int64
	if ts, ok := newestSummarizedDoc["created_at"].(float64); ok {
		newTimestamp = int64(ts)
	} else if ts, ok := newestSummarizedDoc["created_at"].(int64); ok {
		newTimestamp = ts
	} else {
		newTimestamp = time.Now().Unix() // Fallback
	}

	newSummaryData := map[string]interface{}{
		"content":                   summaryMsg.Content,
		"last_summarized_timestamp": newTimestamp,
		"updated_at":                time.Now().Unix(),
	}

	newSummaryJSON, err := json.Marshal(newSummaryData)
	if err != nil {
		return fmt.Errorf("failed to marshal summary data: %w", err)
	}

	if err := p.store.Set(ctx, summaryKey, newSummaryJSON, 0); err != nil {
		return fmt.Errorf("failed to save summary to Redis: %w", err)
	}

	return nil
}
