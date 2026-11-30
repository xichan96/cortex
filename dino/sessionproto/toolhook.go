package sessionproto

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"time"
)

// ToolHookTimeout bounds one webhook delivery. Hooks are side-channel
// observability and must never hold a turn.
const ToolHookTimeout = 2 * time.Second

// ToolHookPayload is the tool-terminal webhook body. It deliberately carries a
// SHA-256 of the arguments instead of the raw arguments (which may contain
// secrets or user content).
type ToolHookPayload struct {
	SessionID string `json:"session_id"`
	MessageID string `json:"message_id"`
	Tool      string `json:"tool"`
	State     string `json:"state"`
	ArgsHash  string `json:"args_hash"`
	Ts        int64  `json:"ts"`
}

var toolHookClient = &http.Client{Timeout: ToolHookTimeout}

// PostToolHook performs one best-effort webhook POST. Errors and panics are
// swallowed; delivery never affects the turn.
func PostToolHook(url string, payload ToolHookPayload) {
	defer func() {
		if r := recover(); r != nil {
			slog.Debug("sessionproto: tool hook panic recovered", slog.Any("panic", r))
		}
	}()
	body, err := json.Marshal(payload)
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), ToolHookTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := toolHookClient.Do(req)
	if err != nil {
		slog.Debug("sessionproto: tool hook delivery failed", slog.String("error", err.Error()))
		return
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
}

// HashToolArgs returns the stable SHA-256 hex digest used in the webhook.
func HashToolArgs(args string) string {
	sum := sha256.Sum256([]byte(args))
	return hex.EncodeToString(sum[:])
}
