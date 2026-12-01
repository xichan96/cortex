package fork

import (
	"context"
	"fmt"
	"strings"
	"unicode/utf8"
)

// Fork copies a conversation into a new branch.
//
// What is copied:
//
//   - Protocol rows (the UI history): rows with Seq at or before the anchor,
//     in order, with a fresh Seq. Streaming rows are skipped; an anchor that is
//     itself streaming is rejected with ErrMessageInvalid. Role, content,
//     parts, tool calls, state, reason and name are preserved, so tool-call
//     chains and multimodal part coordinates do not shift. ReplyTo and
//     RegenerateOf are rewritten to the copied IDs when they point inside the
//     copied prefix; references outside it are cleared.
//   - Memory rows (the model's replayed context): a prefix chosen by the
//     anchor. For a user anchor, rows written before the anchor are copied.
//     For an assistant anchor, rows up to the next protocol row are copied, so
//     that turn is complete. With no anchor, all memory rows are copied.
//   - When the anchor is a user message, that message is also written as one
//     synthetic memory row in session's `Input: {...}` format, so the next turn on
//     the branch can see it.
//
// What is not copied:
//
//   - Compression summaries, canvas context attachments, pending questions,
//     running state and client idempotency keys.
//
// If any step after the branch session is created fails, Fork soft-deletes the
// half-built branch and returns the original error. The source conversation is
// never modified.
func Fork(ctx context.Context, store Store, req Request) (*Result, error) {
	if store == nil {
		return nil, ErrNilStore
	}

	source, err := store.GetSession(ctx, req.OwnerID, req.SessionID)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrConversationNotFound, err)
	}

	rows, err := store.GetProtocolRows(ctx, source.ID)
	if err != nil {
		return nil, fmt.Errorf("fork: read protocol rows: %w", err)
	}

	anchor, anchorSeq, err := resolveAnchor(rows, req.AnchorMessageID)
	if err != nil {
		return nil, err
	}

	title, err := branchTitle(req.Title, source.Title)
	if err != nil {
		return nil, err
	}

	branch := &Session{
		OwnerID:      req.OwnerID,
		Title:        title,
		Model:        source.Model,
		SystemPrompt: source.SystemPrompt,
		State:        StateActive,
	}
	branchID, err := store.CreateSession(ctx, branch)
	if err != nil {
		return nil, fmt.Errorf("fork: create branch session: %w", err)
	}
	branch.ID = branchID

	// A half-built branch is worse than an error: remove it on any failure.
	cleanup := func() {
		_ = store.SoftDelete(ctx, branchID)
	}

	result := &Result{Session: branch}
	idMap := make(map[string]string, len(rows))
	for i := range rows {
		row := &rows[i]
		if row.Seq > anchorSeq {
			break
		}
		if NormalizeState(row.State) == StateStreaming {
			continue
		}
		out := &Message{
			SessionID: branchID,
			Origin:    OriginChat,
			Role:      row.Role,
			Content:   row.Content,
			ToolCalls: row.ToolCalls,
			Parts:     row.Parts,
			State:     row.State,
			Reason:    row.Reason,
			Name:      row.Name,
			CreatedAt: row.CreatedAt,
		}
		if mapped, ok := idMap[row.ReplyTo]; ok {
			out.ReplyTo = mapped
		}
		if mapped, ok := idMap[row.RegenerateOf]; ok {
			out.RegenerateOf = mapped
		}
		seq, err := store.AppendProtocol(ctx, branchID, out)
		if err != nil {
			cleanup()
			return nil, fmt.Errorf("fork: copy protocol row: %w", err)
		}
		idMap[row.ID] = out.ID
		result.LastSeq = seq
		result.ProtocolCopied++
	}

	memRows, err := store.GetMemoryRows(ctx, source.ID)
	if err != nil {
		cleanup()
		return nil, fmt.Errorf("fork: read memory rows: %w", err)
	}
	boundary := memoryBoundary(rows, anchor)
	for i := range memRows {
		row := &memRows[i]
		if boundary != "" && row.ID >= boundary {
			continue
		}
		out := &Message{
			SessionID: branchID,
			Origin:    OriginMemory,
			Role:      row.Role,
			Content:   row.Content,
			ToolCalls: row.ToolCalls,
			Parts:     row.Parts,
			State:     row.State,
			Name:      row.Name,
			CreatedAt: row.CreatedAt,
		}
		if _, err := store.AppendMemory(ctx, branchID, out); err != nil {
			cleanup()
			return nil, fmt.Errorf("fork: copy memory row: %w", err)
		}
		result.MemoryCopied++
	}

	// The source has not written this turn's context rows yet (they are saved
	// when the assistant finishes), but the branch's next input needs to see
	// the anchor user message. A recalled message stays out of context.
	if anchor != nil && anchor.Role == "user" &&
		NormalizeState(anchor.State) != StateRecalled {
		if err := appendForkedUserContext(ctx, store, branchID, anchor); err != nil {
			cleanup()
			return nil, fmt.Errorf("fork: append anchor user context: %w", err)
		}
		result.UserContextAppended = true
	}

	// Everyone in the branch has already seen the copied history; do not show
	// an unread marker. A read-position failure must not fail the fork.
	if result.LastSeq > 0 {
		if err := store.SetLastRead(ctx, branchID, result.LastSeq); err == nil {
			branch.LastReadSeq = result.LastSeq
		}
	}
	return result, nil
}

// resolveAnchor returns the anchor (nil for a full copy) and the protocol Seq
// to copy up to. The default boundary is the newest protocol row.
func resolveAnchor(rows []Message, messageID string) (*Message, int64, error) {
	var maxSeq int64
	if len(rows) > 0 {
		maxSeq = rows[len(rows)-1].Seq
	}
	messageID = strings.TrimSpace(messageID)
	if messageID == "" {
		return nil, maxSeq, nil
	}
	for i := range rows {
		row := &rows[i]
		if row.ID != messageID {
			continue
		}
		// A store returning mixed origins must not let a model-internal row be
		// used as a UI fork point.
		if NormalizeOrigin(row.Origin) != OriginChat {
			return nil, 0, ErrMessageNotFound
		}
		if NormalizeState(row.State) == StateStreaming {
			return nil, 0, ErrMessageInvalid
		}
		return row, row.Seq, nil
	}
	return nil, 0, ErrMessageNotFound
}

// memoryBoundary returns the exclusive upper bound for memory row IDs
// ("" = no bound).
//
//   - user anchor: rows written before the anchor only; that turn's assistant
//     output is not part of the branch.
//   - assistant anchor: rows before the next protocol row, which includes the
//     anchor turn.
//   - no anchor: all rows.
func memoryBoundary(rows []Message, anchor *Message) string {
	if anchor == nil {
		return ""
	}
	if anchor.Role == "user" {
		return anchor.ID
	}
	for i := range rows {
		if rows[i].ID != anchor.ID {
			continue
		}
		if i+1 < len(rows) {
			return rows[i+1].ID
		}
		return ""
	}
	return ""
}

// appendForkedUserContext writes the anchor user message as a memory row in the
// same shape session's memory adapter uses.
func appendForkedUserContext(ctx context.Context, store Store, sessionID string, anchor *Message) error {
	parts := unrollParts(anchor.Parts)
	text := anchor.Content
	if text == "" {
		text = contentOfParts(parts)
	}
	inputParts := protocolPartsToInput(parts)
	content, err := wrapInputContent(text, "user", inputParts)
	if err != nil {
		// Plain text cannot fail to marshal; degrade to the raw body rather
		// than failing the whole fork.
		content = text
	}
	partsJSON := ""
	if len(inputParts) > 0 {
		if serialized, err := serializeInputParts(inputParts); err == nil {
			partsJSON = serialized
		}
	}
	_, err = store.AppendMemory(ctx, sessionID, &Message{
		SessionID: sessionID,
		Origin:    OriginMemory,
		Role:      "user",
		Content:   content,
		Parts:     partsJSON,
		State:     StateFinal,
		CreatedAt: anchor.CreatedAt,
	})
	return err
}

// branchTitle applies the default suffix or validates an explicit title.
func branchTitle(requested, sourceTitle string) (string, error) {
	title := strings.TrimSpace(requested)
	if title == "" {
		base := strings.TrimSpace(sourceTitle)
		if base == "" {
			base = DefaultTitle
		}
		title = truncateRunes(base, MaxTitleRunes-utf8.RuneCountInString(BranchTitleSuffix)) + BranchTitleSuffix
	}
	if utf8.RuneCountInString(title) > MaxTitleRunes {
		return "", ErrTitleTooLong
	}
	return title, nil
}

// truncateRunes cuts by characters, not bytes, so CJK titles stay valid.
func truncateRunes(s string, n int) string {
	if n <= 0 || utf8.RuneCountInString(s) <= n {
		return s
	}
	runes := []rune(s)
	return string(runes[:n])
}
