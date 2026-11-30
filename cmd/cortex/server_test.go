package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xichan96/cortex/agent/types"
	"github.com/xichan96/cortex/dino"
)

func newTestServer(t *testing.T, token string) *httptest.Server {
	t.Helper()
	var mu sync.Mutex
	entries := make(map[string]*sessionEntry)
	open := func(_ context.Context, id string) (*sessionEntry, error) {
		mu.Lock()
		defer mu.Unlock()
		if e := entries[id]; e != nil {
			return e, nil
		}
		rt := newFakeRuntime()
		e := &sessionEntry{
			rt:      rt,
			handler: http.NotFoundHandler(),
			close: func(context.Context) error {
				mu.Lock()
				delete(entries, id)
				mu.Unlock()
				return nil
			},
		}
		entries[id] = e
		return e, nil
	}
	closeFn := func(_ context.Context, id string) error {
		mu.Lock()
		e := entries[id]
		delete(entries, id)
		mu.Unlock()
		if e != nil {
			_ = e.close(context.Background())
		}
		return nil
	}
	srv := newServer(open, closeFn, token)
	ts := httptest.NewServer(srv)
	t.Cleanup(ts.Close)
	return ts
}

func TestServerChatSSE(t *testing.T) {
	ts := newTestServer(t, "")
	resp, err := http.Post(ts.URL+"/chat", "application/json", strings.NewReader(`{"text":"hi"}`))
	if err != nil {
		t.Fatalf("POST /chat: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	text := string(body)
	for _, want := range []string{"event: prompt", "event: agent_start", "event: message_update", "event: agent_settled", "echo:hi"} {
		if !strings.Contains(text, want) {
			t.Fatalf("SSE missing %q:\n%s", want, text)
		}
	}
}

func TestServerSessionsLifecycle(t *testing.T) {
	ts := newTestServer(t, "")
	resp, err := http.Post(ts.URL+"/sessions", "application/json", strings.NewReader(`{"id":"s1"}`))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("create = %v / %v", resp, err)
	}
	resp.Body.Close()

	resp, err = http.Get(ts.URL + "/sessions")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(body), `"s1"`) {
		t.Fatalf("sessions = %s", body)
	}

	req, _ := http.NewRequest(http.MethodDelete, ts.URL+"/sessions/s1", nil)
	resp, err = http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusNoContent {
		t.Fatalf("delete = %v / %v", resp, err)
	}
	resp.Body.Close()

	resp, _ = http.Get(ts.URL + "/sessions/s1")
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("get deleted status = %d", resp.StatusCode)
	}
	resp.Body.Close()
}

func TestServerAuthToken(t *testing.T) {
	ts := newTestServer(t, "secret")
	resp, _ := http.Get(ts.URL + "/health")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("health = %d", resp.StatusCode)
	}
	resp.Body.Close()

	resp, _ = http.Get(ts.URL + "/sessions")
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated sessions = %d", resp.StatusCode)
	}
	resp.Body.Close()

	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/sessions", nil)
	req.Header.Set("Authorization", "Bearer secret")
	resp, _ = http.DefaultClient.Do(req)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("authenticated sessions = %d", resp.StatusCode)
	}
	resp.Body.Close()
}

func TestServerRejectsBadSessionID(t *testing.T) {
	ts := newTestServer(t, "")
	resp, err := http.Post(ts.URL+"/sessions", "application/json", strings.NewReader(`{"id":"../etc"}`))
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", resp.StatusCode)
	}
	resp.Body.Close()
}

// mockProvider is a deterministic streaming LLM used by the end-to-end server
// test. It never calls tools.
type mockProvider struct{}

func (mockProvider) Chat(context.Context, []types.Message) (types.Message, error) {
	return types.Message{Role: "assistant", Content: "hello from mock"}, nil
}
func (mockProvider) ChatStream(context.Context, []types.Message) (<-chan types.StreamMessage, error) {
	return streamText("hello from mock"), nil
}
func (mockProvider) ChatWithTools(context.Context, []types.Message, []types.Tool) (types.Message, error) {
	return types.Message{Role: "assistant", Content: "hello from mock"}, nil
}
func (mockProvider) ChatWithToolsStream(context.Context, []types.Message, []types.Tool) (<-chan types.StreamMessage, error) {
	return streamText("hello from mock"), nil
}
func (mockProvider) GetModelName() string { return "mock" }
func (mockProvider) GetModelMetadata() types.ModelMetadata {
	return types.ModelMetadata{Name: "mock", MaxTokens: 4096}
}

func streamText(text string) <-chan types.StreamMessage {
	ch := make(chan types.StreamMessage, 2)
	usage := &types.Usage{TotalTokens: 3}
	ch <- types.StreamMessage{Type: "chunk", Content: text, Usage: usage}
	ch <- types.StreamMessage{Type: "end", Usage: usage}
	close(ch)
	return ch
}

// TestServerWithRealDinoFactory drives the actual dino factory/runtime through
// the HTTP server. It proves the "open the box" path: session creation, agent
// loop, event translation and SSE chat all work without a mock runtime.
func TestServerWithRealDinoFactory(t *testing.T) {
	name := "cortex-serve-test"
	dino.RegisterLLMProvider(name, func(*dino.Config) (types.LLMProvider, error) {
		return mockProvider{}, nil
	})

	cfg := dino.DefaultConfig()
	cfg.Provider.Type = name
	cfg.Provider.APIKey = "test"
	cfg.DefaultModel = "mock"
	cfg.WorkspaceRoot = t.TempDir()
	cfg.Skills.AutoLoad = false
	cfg.Memory.EnableLLMCompress = false
	cfg.Memory.PersistEnabled = false
	cfg.Timeout = 30 * time.Second

	factory, err := dino.NewDinoFactory(cfg)
	if err != nil {
		t.Fatalf("NewDinoFactory: %v", err)
	}
	defer factory.Shutdown(context.Background())
	client := dino.NewClient(factory)
	defer client.CloseAll()

	ts := httptest.NewServer(newDinoServer(client, ""))
	defer ts.Close()

	resp, err := http.Post(ts.URL+"/chat", "application/json", strings.NewReader(`{"text":"hi"}`))
	if err != nil {
		t.Fatalf("POST /chat: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	text := string(body)
	if !strings.Contains(text, "hello from mock") {
		t.Fatalf("SSE missing model output:\n%s", text)
	}
	if !strings.Contains(text, "agent_settled") {
		t.Fatalf("SSE missing settled:\n%s", text)
	}
}
