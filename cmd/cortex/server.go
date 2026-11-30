package main

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/xichan96/cortex/agent/runtime"
	"github.com/xichan96/cortex/agent/runtime/gateway"
	"github.com/xichan96/cortex/dino"
)

// sessionEntry is one live session runtime plus the gateway handler for its
// /rpc, /events and /ws endpoints.
type sessionEntry struct {
	rt      runtime.Runtime
	handler http.Handler
	close   func(context.Context) error
}

// server is the standalone cortex HTTP backend. It is intentionally small:
// dino.Client owns sessions, agent/runtime owns the event/command protocol, and
// this file only adds routing, a one-shot SSE chat convenience endpoint, and a
// local bearer token.
type server struct {
	open  func(context.Context, string) (*sessionEntry, error)
	close func(context.Context, string) error
	token string
	mux   *http.ServeMux
	info  serverInfo

	mu      sync.Mutex
	entries map[string]*sessionEntry
}

type serverInfo struct {
	Name         string   `json:"name"`
	Approval     string   `json:"approval"`
	Workspace    string   `json:"workspace"`
	SessionDir   string   `json:"session_dir,omitempty"`
	Endpoints    []string `json:"endpoints"`
	Persist      bool     `json:"persist"`
	DefaultModel string   `json:"default_model,omitempty"`
}

func newServer(open func(context.Context, string) (*sessionEntry, error), closeFn func(context.Context, string) error, token string) *server {
	s := &server{
		open:    open,
		close:   closeFn,
		token:   strings.TrimSpace(token),
		entries: make(map[string]*sessionEntry),
	}
	s.mux = http.NewServeMux()
	s.routes()
	return s
}

// newDinoServer wires a dino.Client into the standalone server.
func newDinoServer(client *dino.Client, token string) *server {
	s := newServer(func(ctx context.Context, id string) (*sessionEntry, error) {
		cs, err := client.CreateSession(ctx, id)
		if err != nil {
			return nil, err
		}
		rt := dino.NewSessionRuntime(cs)
		return &sessionEntry{
			rt:      rt,
			handler: gateway.RuntimeHandler(rt),
			close: func(ctx context.Context) error {
				_ = rt.Close(ctx)
				client.CloseSession(id)
				return nil
			},
		}, nil
	}, func(_ context.Context, id string) error {
		client.CloseSession(id)
		return nil
	}, token)
	return s
}

func (s *server) routes() {
	s.mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})
	s.mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, s.info)
	})
	s.mux.HandleFunc("GET /sessions", s.handleList)
	s.mux.HandleFunc("POST /sessions", s.handleCreate)
	s.mux.HandleFunc("GET /sessions/{id}", s.handleGet)
	s.mux.HandleFunc("DELETE /sessions/{id}", s.handleDelete)
	s.mux.HandleFunc("POST /sessions/{id}/chat", s.handleChat)
	s.mux.HandleFunc("POST /chat", s.handleChat)
	// Gateway commands (/rpc, /events, /ws) for a named session and for the
	// implicit "default" session.
	s.mux.HandleFunc("/sessions/{id}/{op}", s.handleSessionOp)
	s.mux.HandleFunc("/rpc", s.handleDefaultOp)
	s.mux.HandleFunc("/events", s.handleDefaultOp)
	s.mux.HandleFunc("/ws", s.handleDefaultOp)
}

func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if s.token != "" && r.URL.Path != "/health" {
		got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if subtle.ConstantTimeCompare([]byte(got), []byte(s.token)) != 1 {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized"})
			return
		}
	}
	s.mux.ServeHTTP(w, r)
}

func (s *server) ensure(ctx context.Context, id string) (*sessionEntry, error) {
	if !validSessionID(id) {
		return nil, fmt.Errorf("invalid session id %q", id)
	}
	s.mu.Lock()
	if e := s.entries[id]; e != nil {
		s.mu.Unlock()
		return e, nil
	}
	s.mu.Unlock()

	entry, err := s.open(ctx, id)
	if err != nil {
		return nil, err
	}

	s.mu.Lock()
	if existing := s.entries[id]; existing != nil {
		s.mu.Unlock()
		_ = entry.close(context.Background())
		return existing, nil
	}
	s.entries[id] = entry
	s.mu.Unlock()
	return entry, nil
}

func (s *server) get(id string) *sessionEntry {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.entries[id]
}

func (s *server) remove(ctx context.Context, id string) error {
	s.mu.Lock()
	entry := s.entries[id]
	delete(s.entries, id)
	s.mu.Unlock()
	if entry == nil {
		return nil
	}
	return entry.close(ctx)
}

func (s *server) closeAll(ctx context.Context) {
	s.mu.Lock()
	entries := make([]*sessionEntry, 0, len(s.entries))
	for id, e := range s.entries {
		entries = append(entries, e)
		delete(s.entries, id)
	}
	s.mu.Unlock()
	for _, e := range entries {
		_ = e.close(ctx)
	}
}

// ---------- session endpoints ----------

type sessionView struct {
	ID    string        `json:"id"`
	State runtime.State `json:"state"`
}

func (s *server) handleList(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	ids := make([]string, 0, len(s.entries))
	for id := range s.entries {
		ids = append(ids, id)
	}
	s.mu.Unlock()
	out := make([]sessionView, 0, len(ids))
	for _, id := range ids {
		if e := s.get(id); e != nil {
			out = append(out, sessionView{ID: id, State: e.rt.State()})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"sessions": out})
}

func (s *server) handleCreate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID string `json:"id"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	id := strings.TrimSpace(req.ID)
	if id == "" {
		id = newSessionID()
	}
	entry, err := s.ensure(r.Context(), id)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, sessionView{ID: id, State: entry.rt.State()})
}

func (s *server) handleGet(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	entry := s.get(id)
	if entry == nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "session not found"})
		return
	}
	writeJSON(w, http.StatusOK, sessionView{ID: id, State: entry.rt.State()})
}

func (s *server) handleDelete(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.remove(r.Context(), id); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---------- gateway proxy ----------

func (s *server) handleSessionOp(w http.ResponseWriter, r *http.Request) {
	id, op := r.PathValue("id"), r.PathValue("op")
	if !gatewayOp(op) {
		http.NotFound(w, r)
		return
	}
	entry, err := s.ensure(r.Context(), id)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	r2 := r.Clone(r.Context())
	r2.URL.Path = "/" + op
	entry.handler.ServeHTTP(w, r2)
}

func (s *server) handleDefaultOp(w http.ResponseWriter, r *http.Request) {
	op := strings.TrimPrefix(r.URL.Path, "/")
	if !gatewayOp(op) {
		http.NotFound(w, r)
		return
	}
	entry, err := s.ensure(r.Context(), "default")
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	r2 := r.Clone(r.Context())
	r2.URL.Path = "/" + op
	entry.handler.ServeHTTP(w, r2)
}

func gatewayOp(op string) bool {
	switch op {
	case "rpc", "events", "ws", "health":
		return true
	default:
		return false
	}
}

// ---------- one-shot SSE chat ----------

type chatRequest struct {
	Text   string          `json:"text"`
	Images []runtime.Image `json:"images,omitempty"`
}

func (s *server) handleChat(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if id == "" {
		id = "default"
	}
	var req chatRequest
	if err := decodeJSON(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	if strings.TrimSpace(req.Text) == "" && len(req.Images) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "text or images required"})
		return
	}
	entry, err := s.ensure(r.Context(), id)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	if entry.rt.State().IsStreaming {
		writeJSON(w, http.StatusConflict, map[string]any{"error": "session is busy"})
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "streaming unsupported"})
		return
	}

	events := make(chan runtime.Event, 512)
	unsub := entry.rt.Subscribe(func(ev runtime.Event) {
		select {
		case events <- ev:
		default:
			// A slow client loses intermediate frames; settled still ends the
			// stream and the entries API remains authoritative.
		}
	})
	defer unsub()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	disp, err := entry.rt.Prompt(r.Context(), runtime.PromptInput{Text: req.Text, Images: req.Images})
	if err != nil {
		writeSSE(w, flusher, "error", map[string]any{"error": err.Error()})
		return
	}
	writeSSE(w, flusher, "prompt", map[string]any{"session_id": id, "disposition": disp})
	if disp == runtime.DispositionHandled {
		return
	}

	settled := entry.rt.Settled()
	for {
		select {
		case ev := <-events:
			writeSSE(w, flusher, string(ev.Type), ev)
			if ev.Type == runtime.EventAgentSettled {
				return
			}
		case <-settled:
			// Drain events delivered before settle, then end the stream.
			for {
				select {
				case ev := <-events:
					writeSSE(w, flusher, string(ev.Type), ev)
				default:
					return
				}
			}
		case <-r.Context().Done():
			// Client disconnected: stop the run instead of leaving it running.
			abortCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_ = entry.rt.Abort(abortCtx)
			cancel()
			return
		}
	}
}

// ---------- helpers ----------

func writeSSE(w http.ResponseWriter, flusher http.Flusher, event string, payload any) {
	data, err := json.Marshal(payload)
	if err != nil {
		return
	}
	_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, data)
	flusher.Flush()
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func decodeJSON(r *http.Request, out any) error {
	if r.Body == nil {
		return nil
	}
	dec := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
	if err := dec.Decode(out); err != nil && err != io.EOF {
		return fmt.Errorf("invalid json: %w", err)
	}
	return nil
}

func validSessionID(id string) bool {
	if id == "" || len(id) > 64 {
		return false
	}
	for _, r := range id {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
		default:
			return false
		}
	}
	return true
}

func newSessionID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("s-%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}

// logStartup prints the listen address and policy once, without echoing
// credentials.
func logStartup(info serverInfo, addr string) {
	log.Printf("cortex serve: addr=%s workspace=%s approval=%s persist=%v session_dir=%s model=%s",
		addr, info.Workspace, info.Approval, info.Persist, info.SessionDir, info.DefaultModel)
	if !isLoopback(addr) {
		log.Printf("cortex serve: WARNING listening on a non-loopback address; set CORTEX_HTTP_TOKEN before exposing it")
	}
}

func isLoopback(addr string) bool {
	host := addr
	if i := strings.LastIndex(addr, ":"); i >= 0 {
		host = addr[:i]
	}
	host = strings.Trim(host, "[]")
	return host == "127.0.0.1" || host == "localhost" || host == "::1"
}
