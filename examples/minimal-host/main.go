// Package main is a minimal production-shaped host for the cortex session
// framework.
//
// Unlike examples/agentapi (which uses an echo runtime so it needs no model),
// this example wires the real session stack:
//
//	memory ConversationStore
//	+ sessionruntime (agentapi.RuntimeFactory over a dino session)
//	+ Extensions / TurnExtension / ApprovalSettingsExtension
//
// It registers a scripted LLM provider, so it runs offline and deterministically:
//
//	go run ./examples/minimal-host
//
// The point is the injection surface: a new product supplies persistence, a
// provider, a prompt and a few hooks, and cortex owns the protocol, broker,
// watchdog, compaction and turn lifecycle.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/xichan96/cortex/agent/types"
	"github.com/xichan96/cortex/agentapi"
	"github.com/xichan96/cortex/agentapi/sessionruntime"
	"github.com/xichan96/cortex/pkg/logger"
	"github.com/xichan96/cortex/session"
	"github.com/xichan96/cortex/session/factory"
	proto "github.com/xichan96/cortex/session/proto"
)

const (
	demoUser = "demo-user"
	provider = "minimal-host-scripted"
)

func main() {
	// Keep the demo output readable; production hosts keep the default logger.
	logger.SetGlobalLogger(logger.NewLoggerWithConfig(&logger.LoggerConfig{Silent: true}))

	// Keep the example's on-disk state out of the repository.
	workdir, err := os.MkdirTemp("", "cortex-minimal-host-*")
	if err != nil {
		log.Fatal(err)
	}
	defer os.RemoveAll(workdir)
	if err := os.Chdir(workdir); err != nil {
		log.Fatal(err)
	}

	factory.RegisterLLMProvider(provider, func(*factory.Config) (types.LLMProvider, error) {
		return &scriptedProvider{response: "Hello from the minimal cortex host."}, nil
	})

	cfg := factory.DefaultConfig()
	cfg.Provider = factory.ProviderConfig{
		Type:   provider,
		Models: map[string]string{"default": "scripted-1"},
	}
	cfg.DefaultModel = "scripted-1"
	cfg.WorkspaceRoot = filepath.Join(workdir, "workspace")
	cfg.SystemPrompt = "You are the minimal cortex host demo. Answer in one short sentence."
	cfg.MaxIterations = 2

	sessions, err := factory.New(cfg)
	if err != nil {
		log.Fatalf("session factory: %v", err)
	}
	defer sessions.Shutdown(context.Background())

	ext := &demoExtensions{}
	store := newMemoryStore()
	mgr, err := agentapi.NewManager(agentapi.Options{
		Store: store,
		Runtime: sessionruntime.NewFactory(sessionruntime.Config{
			Open: func(ctx context.Context, sc agentapi.SessionConfig) (sessionruntime.Session, error) {
				return sessions.CreateSession(ctx, sc.Conversation.ID)
			},
			Closed:    sessions.CloseSession,
			Approve:   func(string, bool) bool { return true },
			Compactor: nil, // opt in with an AutoCompactor for long conversations
		}),
		Extensions: ext,
	})
	if err != nil {
		log.Fatalf("agentapi manager: %v", err)
	}
	defer mgr.Close(context.Background())

	conv, err := store.CreateConversation(context.Background(), demoUser, agentapi.CreateConversation{
		Title: "minimal host",
	})
	if err != nil {
		log.Fatalf("create conversation: %v", err)
	}

	events, unsubscribe, err := mgr.Subscribe(context.Background(), demoUser, conv.ID)
	if err != nil {
		log.Fatalf("subscribe: %v", err)
	}
	defer unsubscribe()

	if _, err := mgr.SendMessage(context.Background(), demoUser, conv.ID, &proto.MessageSendData{
		ClientMsgID: "demo-turn-1",
		ConvID:      conv.ID,
		Parts: []proto.AgentMessagePart{{
			Idx: 0, Type: proto.AgentPartTypeText, Content: "Say hello.",
		}},
	}); err != nil {
		log.Fatalf("send: %v", err)
	}

	answer, err := awaitAnswer(events)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("assistant: %s\n", answer)
	fmt.Printf("hooks: prepared=%d started=%d ended=%d usageEvents=%d tokens=%d\n",
		ext.prepared, ext.started, ext.ended, ext.usageEvents, ext.tokens)
}

// awaitAnswer consumes protocol envelopes until the assistant message is
// finalized. The demo has no tools, so the final delta is the whole answer.
func awaitAnswer(events <-chan proto.AgentEnvelope) (string, error) {
	timeout := time.NewTimer(20 * time.Second)
	defer timeout.Stop()

	var answer strings.Builder
	for {
		select {
		case <-timeout.C:
			return "", fmt.Errorf("timed out waiting for message.finalize")
		case env, ok := <-events:
			if !ok {
				return "", fmt.Errorf("event stream closed before message.finalize")
			}
			switch env.Type {
			case proto.AgentEventMessageNew:
				var data proto.MessageNewData
				if json.Unmarshal(env.Data, &data) == nil {
					for _, part := range data.Message.Parts {
						if part.Type == proto.AgentPartTypeText {
							answer.Reset()
							answer.WriteString(part.Content)
						}
					}
				}
			case proto.AgentEventMessageDelta:
				var data proto.MessageDeltaData
				if json.Unmarshal(env.Data, &data) == nil && !truthy(data.Thinking) {
					answer.WriteString(data.Delta)
				}
			case proto.AgentEventMessageFinalize:
				return answer.String(), nil
			}
		}
	}
}

func truthy(v *bool) bool { return v != nil && *v }

// demoExtensions implements all three optional host extension points:
// Extensions (Tools/OnUsage), TurnExtension (PrepareTurn + turn boundaries)
// and ApprovalSettingsExtension.
type demoExtensions struct {
	prepared    int
	started     int
	ended       int
	usageEvents int
	tokens      int64
}

var (
	_ agentapi.Extensions                = (*demoExtensions)(nil)
	_ agentapi.TurnExtension             = (*demoExtensions)(nil)
	_ agentapi.ApprovalSettingsExtension = (*demoExtensions)(nil)
)

func (e *demoExtensions) Tools(context.Context, *agentapi.Conversation) []types.Tool { return nil }

func (e *demoExtensions) OnUsage(_ context.Context, _ *agentapi.Conversation, usage agentapi.Usage) {
	e.usageEvents++
	e.tokens += usage.Tokens
}

func (e *demoExtensions) PrepareTurn(_ context.Context, _ *agentapi.Conversation, _ string, parts []proto.AgentMessagePart) ([]proto.AgentMessagePart, func(), error) {
	e.prepared++
	// A real host acquires a quota slot here and releases it in the callback.
	return parts, func() {}, nil
}

func (e *demoExtensions) OnTurnStart(context.Context, *agentapi.Conversation, string, string) {
	e.started++
}

func (e *demoExtensions) OnTurnEnd(context.Context, *agentapi.Conversation, string, string, string, string) {
	e.ended++
}

// ApprovalSettings disables approval cards: this host is read-only and makes
// policy decisions itself.
func (e *demoExtensions) ApprovalSettings() (bool, string) { return true, "once" }

// scriptedProvider is an offline LLMProvider. It never calls tools, which keeps
// the demo deterministic while still exercising the real engine loop.
type scriptedProvider struct{ response string }

func (p *scriptedProvider) Chat(context.Context, []types.Message) (types.Message, error) {
	return p.reply(), nil
}

func (p *scriptedProvider) ChatStream(context.Context, []types.Message) (<-chan types.StreamMessage, error) {
	ch := make(chan types.StreamMessage, 2)
	ch <- types.StreamMessage{Type: "chunk", Content: p.response}
	ch <- types.StreamMessage{Type: "end", Usage: &types.Usage{TotalTokens: 12}}
	close(ch)
	return ch, nil
}

func (p *scriptedProvider) ChatWithTools(context.Context, []types.Message, []types.Tool) (types.Message, error) {
	return p.reply(), nil
}

func (p *scriptedProvider) ChatWithToolsStream(context.Context, []types.Message, []types.Tool) (<-chan types.StreamMessage, error) {
	return p.ChatStream(context.Background(), nil)
}

func (p *scriptedProvider) GetModelName() string { return "scripted-1" }

func (p *scriptedProvider) GetModelMetadata() types.ModelMetadata {
	return types.ModelMetadata{Name: "scripted-1", MaxTokens: 4096}
}

func (p *scriptedProvider) reply() types.Message {
	return types.Message{
		Role:    "assistant",
		Content: p.response,
		Usage:   types.Usage{PromptTokens: 8, CompletionTokens: 4, TotalTokens: 12},
	}
}

// session is referenced so the doc comment above stays honest: the runtime
// hands us a *session.Session, not a mock.
var _ sessionruntime.Session = (*session.Session)(nil)
