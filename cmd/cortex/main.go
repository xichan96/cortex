// Command cortex is a small transport shell over a dino session.
//
// It exposes the same SessionRuntime as the HTTP gateway:
//
//	cortex -mode json -prompt "..."   one turn, events as JSONL
//	cortex -mode rpc                  JSONL RPC on stdin/stdout
//	cortex -mode serve                multi-session HTTP/SSE/WS backend
//
// Configuration starts from dino.DefaultConfig(), optionally overlays a YAML
// file, then applies CLI overrides. Serve mode picks up provider/model/base URL
// from the usual environment variables and persists sessions by default.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/xichan96/cortex/agent/policy"
	"github.com/xichan96/cortex/agent/runtime"
	"github.com/xichan96/cortex/dino"
)

type cliOptions struct {
	configPath string
	sessionID  string
	mode       string
	prompt     string
	workspace  string
	provider   string
	model      string
	baseURL    string
	apiKey     string

	// serve mode
	addr       string
	sessionDir string
	approval   string
	httpToken  string
	persist    bool
}

func main() {
	opts := parseFlags()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := run(ctx, opts, os.Stdin, os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "cortex:", err)
		os.Exit(1)
	}
}

func parseFlags() cliOptions {
	var opts cliOptions
	flag.StringVar(&opts.configPath, "config", "", "YAML config overlaid on dino.DefaultConfig")
	flag.StringVar(&opts.sessionID, "session", "cli", "session id")
	flag.StringVar(&opts.mode, "mode", "json", "json | rpc | serve")
	flag.StringVar(&opts.prompt, "prompt", "", "prompt for json mode (reads stdin when empty)")
	flag.StringVar(&opts.workspace, "workspace", envOr("CORTEX_WORKSPACE", ""), "workspace root override")
	flag.StringVar(&opts.provider, "provider", envOr("CORTEX_PROVIDER", ""), "provider type override (openai|anthropic)")
	flag.StringVar(&opts.model, "model", envOr("CORTEX_MODEL", ""), "default model override")
	flag.StringVar(&opts.baseURL, "base-url", envOr("CORTEX_BASE_URL", ""), "provider base URL override")
	flag.StringVar(&opts.apiKey, "api-key", "", "provider API key override (prefer CORTEX_API_KEY)")
	flag.StringVar(&opts.addr, "addr", envOr("CORTEX_ADDR", "127.0.0.1:8080"), "serve listen address")
	flag.StringVar(&opts.sessionDir, "session-dir", envOr("CORTEX_SESSION_DIR", "./.cortex/sessions"), "serve session persistence directory")
	flag.StringVar(&opts.approval, "approval", envOr("CORTEX_APPROVAL", "auto"), "serve approval mode: auto | allow | deny")
	flag.StringVar(&opts.httpToken, "http-token", envOr("CORTEX_HTTP_TOKEN", ""), "optional bearer token for the HTTP server")
	flag.BoolVar(&opts.persist, "persist", envBool("CORTEX_PERSIST", true), "persist serve sessions to disk")
	flag.Parse()
	return opts
}

func envOr(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

func envBool(key string, def bool) bool {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return def
	}
	v, err := strconv.ParseBool(raw)
	if err != nil {
		return def
	}
	return v
}

func run(ctx context.Context, opts cliOptions, in io.Reader, out, errOut io.Writer) error {
	cfg, err := buildConfig(opts)
	if err != nil {
		return err
	}
	if opts.mode == "serve" {
		return runServe(ctx, cfg, opts)
	}
	factory, err := dino.NewDinoFactory(cfg)
	if err != nil {
		return fmt.Errorf("create factory: %w", err)
	}
	defer factory.Shutdown(context.Background())

	client := dino.NewClient(factory)
	defer client.CloseAll()
	cs, err := client.CreateSession(ctx, opts.sessionID)
	if err != nil {
		return fmt.Errorf("create session: %w", err)
	}
	rt := dino.NewSessionRuntime(cs)
	defer rt.Close(context.Background())

	switch opts.mode {
	case "rpc":
		return runtime.Server(rt, in, out)
	case "json":
		prompt := strings.TrimSpace(opts.prompt)
		if prompt == "" {
			data, err := io.ReadAll(io.LimitReader(in, 1<<20))
			if err != nil {
				return fmt.Errorf("read prompt: %w", err)
			}
			prompt = strings.TrimSpace(string(data))
		}
		if prompt == "" {
			return fmt.Errorf("empty prompt")
		}
		return runJSON(ctx, rt, prompt, out)
	default:
		return fmt.Errorf("unknown mode %q (want json or rpc)", opts.mode)
	}
}

// runServe starts the standalone HTTP/SSE/WS backend. It is the "open the box
// and run it" path: one factory, one dino.Client, per-session runtimes, local
// approval policy, optional disk persistence.
func runServe(ctx context.Context, cfg *dino.Config, opts cliOptions) error {
	if strings.TrimSpace(cfg.WorkspaceRoot) == "" {
		cfg.WorkspaceRoot = "."
	}
	if err := os.MkdirAll(cfg.WorkspaceRoot, 0o755); err != nil {
		return fmt.Errorf("create workspace: %w", err)
	}
	if opts.persist {
		if strings.TrimSpace(opts.sessionDir) == "" {
			opts.sessionDir = "./.cortex/sessions"
		}
		if err := os.MkdirAll(opts.sessionDir, 0o755); err != nil {
			return fmt.Errorf("create session dir: %w", err)
		}
		cfg.Memory.PersistEnabled = true
		cfg.Memory.PersistDirectory = opts.sessionDir
	} else {
		cfg.Memory.PersistEnabled = false
	}
	// A single agent turn with tools routinely exceeds the library default
	// 30s; 10m matches Dojo's interactive default. An explicitly longer YAML
	// timeout still wins.
	if cfg.Timeout < 2*time.Minute {
		cfg.Timeout = 10 * time.Minute
	}
	absWorkspace, err := filepath.Abs(cfg.WorkspaceRoot)
	if err != nil {
		return fmt.Errorf("resolve workspace: %w", err)
	}
	mode := policy.NormalizeMode(opts.approval)
	approver := &localApprover{mode: mode, workspace: absWorkspace}
	factory, err := dino.NewDinoFactory(cfg, dino.WithApprovalSender(approver))
	if err != nil {
		return fmt.Errorf("create factory: %w", err)
	}
	approver.factory = factory
	defer factory.Shutdown(context.Background())

	client := dino.NewClient(factory)
	defer client.CloseAll()

	srv := newDinoServer(client, opts.httpToken)
	srv.info = serverInfo{
		Name:         "cortex",
		Approval:     string(mode),
		Workspace:    absWorkspace,
		SessionDir:   opts.sessionDir,
		Persist:      opts.persist,
		DefaultModel: cfg.DefaultModel,
		Endpoints: []string{
			"GET /health",
			"GET /sessions",
			"POST /sessions",
			"GET|DELETE /sessions/{id}",
			"POST /sessions/{id}/chat",
			"POST /chat",
			"POST /sessions/{id}/rpc",
			"GET /sessions/{id}/events",
			"GET /sessions/{id}/ws",
			"POST /rpc",
			"GET /events",
			"GET /ws",
		},
	}
	logStartup(srv.info, opts.addr)

	httpSrv := &http.Server{
		Addr:              opts.addr,
		Handler:           srv,
		ReadHeaderTimeout: 10 * time.Second,
	}
	errc := make(chan error, 1)
	go func() { errc <- httpSrv.ListenAndServe() }()

	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(shutdownCtx)
		srv.closeAll(shutdownCtx)
		return nil
	case err := <-errc:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}
}

func buildConfig(opts cliOptions) (*dino.Config, error) {
	cfg := dino.DefaultConfig()
	if opts.configPath != "" {
		data, err := os.ReadFile(opts.configPath)
		if err != nil {
			return nil, fmt.Errorf("read config: %w", err)
		}
		if err := yaml.Unmarshal(data, cfg); err != nil {
			return nil, fmt.Errorf("parse config: %w", err)
		}
	}
	if opts.workspace != "" {
		cfg.WorkspaceRoot = opts.workspace
	}
	if opts.provider != "" {
		cfg.Provider.Type = opts.provider
	} else if opts.configPath == "" {
		// Box-ready behavior: infer the provider from whichever API key the
		// environment actually provides.
		if detected := detectProvider(); detected != "" {
			cfg.Provider.Type = detected
		}
	}
	if opts.model == "" && strings.EqualFold(cfg.Provider.Type, "anthropic") {
		opts.model = envOr("ANTHROPIC_MODEL", "")
	}
	if opts.model == "" && opts.configPath == "" && strings.EqualFold(cfg.Provider.Type, "anthropic") &&
		cfg.DefaultModel == "gpt-4o-mini" {
		// The library default is OpenAI; pick a current Claude model when the
		// environment points at Anthropic and no config overrides it.
		opts.model = "claude-sonnet-5-5"
	}
	if opts.model != "" {
		cfg.DefaultModel = opts.model
		if cfg.Provider.Models == nil {
			cfg.Provider.Models = make(map[string]string)
		}
		cfg.Provider.Models["default"] = opts.model
	}
	if opts.baseURL != "" {
		cfg.Provider.BaseURL = opts.baseURL
	} else if opts.configPath == "" {
		if v := providerBaseURLFromEnv(cfg.Provider.Type); v != "" {
			cfg.Provider.BaseURL = v
		}
	}
	if opts.apiKey != "" {
		cfg.Provider.APIKey = opts.apiKey
	}
	if cfg.Provider.APIKey == "" {
		cfg.Provider.APIKey = providerKeyFromEnv(cfg.Provider.Type)
	}
	if strings.TrimSpace(cfg.DefaultModel) == "" {
		return nil, fmt.Errorf("no model configured (set -model or default_model)")
	}
	return cfg, nil
}

func detectProvider() string {
	if v := envOr("CORTEX_PROVIDER", ""); v != "" {
		return v
	}
	anthropic := envOr("ANTHROPIC_API_KEY", "") != "" || envOr("ANTHROPIC_AUTH_TOKEN", "") != ""
	openai := envOr("OPENAI_API_KEY", "") != ""
	if anthropic && !openai {
		return "anthropic"
	}
	return ""
}

func providerBaseURLFromEnv(provider string) string {
	if strings.EqualFold(provider, "anthropic") {
		return envOr("ANTHROPIC_BASE_URL", "")
	}
	return envOr("OPENAI_BASE_URL", "")
}

func providerKeyFromEnv(provider string) string {
	names := []string{"CORTEX_API_KEY"}
	switch strings.ToLower(provider) {
	case "anthropic":
		names = append(names, "ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN")
	default:
		names = append(names, "OPENAI_API_KEY")
	}
	for _, name := range names {
		if v := strings.TrimSpace(os.Getenv(name)); v != "" {
			return v
		}
	}
	return ""
}

// runJSON subscribes before prompting so the stream includes agent_start, then
// prints every runtime event as one JSON line and waits for settled.
func runJSON(ctx context.Context, rt runtime.Runtime, prompt string, out io.Writer) error {
	var mu sync.Mutex
	write := func(ev runtime.Event) {
		data, err := json.Marshal(ev)
		if err != nil {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		_, _ = fmt.Fprintln(out, string(data))
	}
	unsub := rt.Subscribe(write)
	defer unsub()

	disp, err := rt.Prompt(ctx, runtime.PromptInput{Text: prompt})
	if err != nil {
		return fmt.Errorf("prompt: %w", err)
	}
	mu.Lock()
	_, _ = fmt.Fprintf(out, "{\"type\":\"prompt\",\"disposition\":%q}\n", disp)
	mu.Unlock()

	select {
	case <-rt.Settled():
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(10 * time.Minute):
		return fmt.Errorf("timed out waiting for settled")
	}
}
