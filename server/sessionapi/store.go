package sessionapi

import (
	"context"
	"time"

	"github.com/xichan96/cortex/agent/sessionproto"
)

// ConversationStore is the persistence contract the host must implement.
//
// Ownership checks are the store's responsibility: every method that takes
// userID must reject a conversation owned by someone else.
type ConversationStore interface {
	CreateConversation(ctx context.Context, ownerID string, req CreateConversation) (*Conversation, error)
	GetConversation(ctx context.Context, userID, convID string) (*Conversation, error)
	ListConversations(ctx context.Context, userID string) ([]*Conversation, error)
	UpdateConversation(ctx context.Context, userID, convID string, patch UpdateConversation) (*Conversation, error)
	DeleteConversation(ctx context.Context, userID, convID string) error

	// Protocol messages. Append allocates the conversation's next seq and is
	// idempotent per (convID, client_msg_id) when one is set.
	Append(ctx context.Context, convID string, msg *sessionproto.Message) error
	GetByID(ctx context.Context, convID, id string) (*sessionproto.Message, error)
	GetByClientMsgID(ctx context.Context, convID, clientMsgID string) (*sessionproto.Message, error)
	GetPage(ctx context.Context, convID string, sinceSeq, beforeSeq *int64, limit int) ([]*sessionproto.Message, bool, error)
	UpdateContent(ctx context.Context, id, content, parts string) error
	UpdateState(ctx context.Context, id, state, reason string) error
	UpdateUsage(ctx context.Context, id, usage string) error
	MarkRead(ctx context.Context, userID, convID string, seq int64) error
	MaxSeq(ctx context.Context, convID string) (int64, error)
	FailStaleStreamingBefore(ctx context.Context, cutoff time.Time, keepIDs []string, reason string) (int64, error)
}

// ConversationStoreFuncs is an optional helper for tests and small hosts: any
// nil field returns ErrNotImplemented.
type ConversationStoreFuncs struct {
	CreateConversationFn func(context.Context, string, CreateConversation) (*Conversation, error)
	GetConversationFn    func(context.Context, string, string) (*Conversation, error)
	ListConversationsFn  func(context.Context, string) ([]*Conversation, error)
	UpdateConversationFn func(context.Context, string, string, UpdateConversation) (*Conversation, error)
	DeleteConversationFn func(context.Context, string, string) error
	AppendFn             func(context.Context, string, *sessionproto.Message) error
	GetByIDFn            func(context.Context, string, string) (*sessionproto.Message, error)
	GetByClientMsgIDFn   func(context.Context, string, string) (*sessionproto.Message, error)
	GetPageFn            func(context.Context, string, *int64, *int64, int) ([]*sessionproto.Message, bool, error)
	UpdateContentFn      func(context.Context, string, string, string) error
	UpdateStateFn        func(context.Context, string, string, string) error
	UpdateUsageFn        func(context.Context, string, string) error
	MarkReadFn           func(context.Context, string, string, int64) error
	MaxSeqFn             func(context.Context, string) (int64, error)
	FailStaleStreamingFn func(context.Context, time.Time, []string, string) (int64, error)
}

var _ ConversationStore = (*ConversationStoreFuncs)(nil)

func (f *ConversationStoreFuncs) CreateConversation(ctx context.Context, owner string, req CreateConversation) (*Conversation, error) {
	if f.CreateConversationFn == nil {
		return nil, ErrNotImplemented
	}
	return f.CreateConversationFn(ctx, owner, req)
}
func (f *ConversationStoreFuncs) GetConversation(ctx context.Context, user, conv string) (*Conversation, error) {
	if f.GetConversationFn == nil {
		return nil, ErrNotImplemented
	}
	return f.GetConversationFn(ctx, user, conv)
}
func (f *ConversationStoreFuncs) ListConversations(ctx context.Context, user string) ([]*Conversation, error) {
	if f.ListConversationsFn == nil {
		return nil, ErrNotImplemented
	}
	return f.ListConversationsFn(ctx, user)
}
func (f *ConversationStoreFuncs) UpdateConversation(ctx context.Context, user, conv string, p UpdateConversation) (*Conversation, error) {
	if f.UpdateConversationFn == nil {
		return nil, ErrNotImplemented
	}
	return f.UpdateConversationFn(ctx, user, conv, p)
}
func (f *ConversationStoreFuncs) DeleteConversation(ctx context.Context, user, conv string) error {
	if f.DeleteConversationFn == nil {
		return ErrNotImplemented
	}
	return f.DeleteConversationFn(ctx, user, conv)
}
func (f *ConversationStoreFuncs) Append(ctx context.Context, conv string, m *sessionproto.Message) error {
	if f.AppendFn == nil {
		return ErrNotImplemented
	}
	return f.AppendFn(ctx, conv, m)
}
func (f *ConversationStoreFuncs) GetByID(ctx context.Context, conv, id string) (*sessionproto.Message, error) {
	if f.GetByIDFn == nil {
		return nil, ErrNotImplemented
	}
	return f.GetByIDFn(ctx, conv, id)
}
func (f *ConversationStoreFuncs) GetByClientMsgID(ctx context.Context, conv, cid string) (*sessionproto.Message, error) {
	if f.GetByClientMsgIDFn == nil {
		return nil, ErrNotImplemented
	}
	return f.GetByClientMsgIDFn(ctx, conv, cid)
}
func (f *ConversationStoreFuncs) GetPage(ctx context.Context, conv string, since, before *int64, limit int) ([]*sessionproto.Message, bool, error) {
	if f.GetPageFn == nil {
		return nil, false, ErrNotImplemented
	}
	return f.GetPageFn(ctx, conv, since, before, limit)
}
func (f *ConversationStoreFuncs) UpdateContent(ctx context.Context, id, content, parts string) error {
	if f.UpdateContentFn == nil {
		return ErrNotImplemented
	}
	return f.UpdateContentFn(ctx, id, content, parts)
}
func (f *ConversationStoreFuncs) UpdateState(ctx context.Context, id, state, reason string) error {
	if f.UpdateStateFn == nil {
		return ErrNotImplemented
	}
	return f.UpdateStateFn(ctx, id, state, reason)
}
func (f *ConversationStoreFuncs) UpdateUsage(ctx context.Context, id, usage string) error {
	if f.UpdateUsageFn == nil {
		return ErrNotImplemented
	}
	return f.UpdateUsageFn(ctx, id, usage)
}
func (f *ConversationStoreFuncs) MarkRead(ctx context.Context, user, conv string, seq int64) error {
	if f.MarkReadFn == nil {
		return ErrNotImplemented
	}
	return f.MarkReadFn(ctx, user, conv, seq)
}
func (f *ConversationStoreFuncs) MaxSeq(ctx context.Context, conv string) (int64, error) {
	if f.MaxSeqFn == nil {
		return 0, ErrNotImplemented
	}
	return f.MaxSeqFn(ctx, conv)
}
func (f *ConversationStoreFuncs) FailStaleStreamingBefore(ctx context.Context, cutoff time.Time, keep []string, reason string) (int64, error) {
	if f.FailStaleStreamingFn == nil {
		return 0, ErrNotImplemented
	}
	return f.FailStaleStreamingFn(ctx, cutoff, keep, reason)
}
