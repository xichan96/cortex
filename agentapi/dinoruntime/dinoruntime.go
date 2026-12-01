// Package dinoruntime adapts a raw cortex dino session to agentapi's
// SessionRuntime contract.
//
// agentapi owns the conversation protocol, broker, watchdog and compaction
// policy. This package supplies the missing bridge to dino sessions so hosts
// only have to say how a session is opened and what product hooks surround it
// (live bookkeeping on close, approval policy).
package dinoruntime

import (
	"context"
	"fmt"

	cortextypes "github.com/xichan96/cortex/agent/types"
	"github.com/xichan96/cortex/agentapi"
	cortexsession "github.com/xichan96/cortex/dino/session"
	sessionproto "github.com/xichan96/cortex/dino/session/proto"
)

// Session is the subset of *cortexsession.Session the runtime needs. Keeping
// it as an interface lets hosts (and tests) supply their own session.
type Session interface {
	Input() chan<- interface{}
	CancelCurrentTurn()
	Output() <-chan *cortexsession.Event
	Close()
	Context() context.Context
	GetMemory() cortextypes.MemoryProvider
	Compact(ctx context.Context) (*cortexsession.CompactResult, error)
	CompactWithInstructions(ctx context.Context, instructions string) (*cortexsession.CompactResult, error)
	NotifyCompaction(reason string, result cortexsession.CompactResult)
	AnswerQuestionWithData(id string, answers map[string][]string) error
}

// Config wires the adapter to a host.
type Config struct {
	// Open creates the dino session for a conversation. Required.
	Open func(ctx context.Context, cfg agentapi.SessionConfig) (Session, error)
	// Closed is optional. It runs after the manager forgets the conversation
	// runtime and before the dino session is closed, so hosts can clear live
	// bookkeeping (session roles, pending approvals, factory sessions).
	Closed func(convID string)
	// Compactor enables per-turn automatic compaction when non-nil.
	Compactor *agentapi.AutoCompactor
	// Approve delegates approval responses to the host policy. Nil rejects.
	Approve func(requestID string, approved bool) bool
}

// Factory implements agentapi.RuntimeFactory.
type Factory struct {
	cfg Config
}

func NewFactory(cfg Config) Factory { return Factory{cfg: cfg} }

var _ agentapi.RuntimeFactory = Factory{}

func (f Factory) NewSession(ctx context.Context, cfg agentapi.SessionConfig) (agentapi.SessionRuntime, error) {
	if f.cfg.Open == nil {
		return nil, fmt.Errorf("dinoruntime: Open is required")
	}
	sess, err := f.cfg.Open(ctx, cfg)
	if err != nil {
		return nil, err
	}
	if sess == nil {
		return nil, fmt.Errorf("dinoruntime: Open returned a nil session")
	}
	return &runtime{
		id:        cfg.Conversation.ID,
		sess:      sess,
		compactor: f.cfg.Compactor,
		closed:    f.cfg.Closed,
		approve:   f.cfg.Approve,
	}, nil
}

type runtime struct {
	id        string
	sess      Session
	compactor *agentapi.AutoCompactor
	closed    func(convID string)
	approve   func(requestID string, approved bool) bool
}

func (r *runtime) ID() string { return r.id }

func (r *runtime) Send(ctx context.Context, parts []sessionproto.AgentMessagePart) (string, error) {
	converted := sessionproto.ProtocolPartsToCortex(parts)
	if len(converted) == 0 {
		return "", fmt.Errorf("empty input")
	}
	select {
	case r.sess.Input() <- cortextypes.NewAgentInputWithParts(converted):
		return "", nil
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

func (r *runtime) Cancel(context.Context) error {
	r.sess.CancelCurrentTurn()
	return nil
}

func (r *runtime) Events() <-chan *cortexsession.Event { return r.sess.Output() }

func (r *runtime) Close(context.Context) error {
	if r.closed != nil {
		r.closed(r.id)
	}
	r.sess.Close()
	return nil
}

// AutoCompact uses the shared threshold/cooldown state machine from agentapi.
func (r *runtime) AutoCompact(context.Context) error {
	if r.compactor == nil {
		return nil
	}
	_, err := r.compactor.CompactIfNeeded(r.id, r.sess)
	return err
}

// Compact implements agentapi.CompactRuntime for the manual /compact path.
func (r *runtime) Compact(_ context.Context, instructions string) (*cortexsession.CompactResult, error) {
	result, err := r.sess.CompactWithInstructions(r.sess.Context(), instructions)
	if err != nil {
		return nil, err
	}
	if result != nil && (result.Compacted > 0 || result.SummaryLen > 0) {
		r.sess.NotifyCompaction("manual", *result)
	}
	return result, nil
}

// ClearMemory drops the live session summary after a product-level clear.
func (r *runtime) ClearMemory(context.Context) error {
	mem := r.sess.GetMemory()
	if mem == nil {
		return nil
	}
	return mem.Clear(r.sess.Context())
}

func (r *runtime) RespondApproval(requestID string, approved bool) bool {
	if r.approve == nil || requestID == "" {
		return false
	}
	return r.approve(requestID, approved)
}

func (r *runtime) RespondQuestion(_ context.Context, req *sessionproto.QuestionRespondData) error {
	if req == nil || req.QuestionID == "" {
		return fmt.Errorf("question: invalid request")
	}
	return r.sess.AnswerQuestionWithData(req.QuestionID, req.Answers)
}

var (
	_ agentapi.SessionRuntime                         = (*runtime)(nil)
	_ interface{ AutoCompact(context.Context) error } = (*runtime)(nil)
	_ agentapi.ClearMemoryRuntime                     = (*runtime)(nil)
	_ agentapi.CompactRuntime                         = (*runtime)(nil)
	_ interface {
		RespondApproval(string, bool) bool
	} = (*runtime)(nil)
	_ interface {
		RespondQuestion(context.Context, *sessionproto.QuestionRespondData) error
	} = (*runtime)(nil)
)
