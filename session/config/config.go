package config

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/xichan96/cortex/agent/approval"
	"github.com/xichan96/cortex/agent/home"
	"github.com/xichan96/cortex/agent/pipeline"
	agentskills "github.com/xichan96/cortex/agent/skills"
	"github.com/xichan96/cortex/agent/types"
	"github.com/xichan96/cortex/session/agent"
	"github.com/xichan96/cortex/session/mem"
	"github.com/xichan96/cortex/session/policy"
	"github.com/xichan96/cortex/session/statedir"
)

type Config struct {
	DefaultModel    string  `yaml:"default_model"`
	DefaultProvider string  `yaml:"default_provider"`
	Temperature     float32 `yaml:"temperature"`
	MaxTokens       int     `yaml:"max_tokens"`
	// ThinkingLevel enables provider-side reasoning effort (off/minimal/low/
	// medium/high/xhigh/max). Empty (default) keeps the request unchanged;
	// a non-off level opts custom/gateway models into reasoning parameters.
	ThinkingLevel string        `yaml:"thinking_level"`
	TopP          float32       `yaml:"top_p"`
	Timeout       time.Duration `yaml:"timeout"`
	SystemPrompt  string        `yaml:"system_prompt"`
	// MaxIterations is the maximum number of model calls in one turn.
	// <= 0 means unlimited; the default (10) comes from DefaultConfig.
	MaxIterations int `yaml:"max_iterations"`
	// MaxToolCallsPerRound 单轮并发工具上限（0=不限）。见 types.AgentConfig 的说明。
	MaxToolCallsPerRound int `yaml:"max_tool_calls_per_round"`
	// ApprovalTimeout 人工审批的等待上限。0 = 永不超时（手动审批模式的正确
	// 取值：用户可能几分钟后才回来看，静默拒绝等于让任务白跑且用户不知情）。
	// 负值 = 默认 5 分钟（历史行为）。
	ApprovalTimeout time.Duration `yaml:"approval_timeout"`

	// AllowedReadRoots 工作区之外、但**不需要审批**的额外可读根。
	// 典型用途：宿主机的技能目录——agent 读技能正文是正常行为，不配这个
	// 的话每读一次技能文件都要用户点一次批准，几十次下来完全没法用。
	// 只影响「算不算外部路径」，不影响写权限（写仍受各工具自身约束）。
	AllowedReadRoots      []string                                                          `yaml:"allowed_read_roots"`
	MaxSessions           int                                                               `yaml:"max_sessions"`
	ToolExecutionTimeout  time.Duration                                                     `yaml:"tool_execution_timeout"`
	ToolTimeouts          map[string]time.Duration                                          `yaml:"tool_timeouts"`
	ToolTimeoutCalculator func(toolName string, input map[string]interface{}) time.Duration `json:"-" yaml:"-"`
	LoopDetection         LoopDetectionConfig                                               `yaml:"loop_detection"`
	Budget                BudgetConfig                                                      `yaml:"budget"`
	Tools                 ToolConfig                                                        `yaml:"tools"`
	Permission            map[string]interface{}                                            `yaml:"permission"`
	WorkspaceRoot         string                                                            `yaml:"workspace_root"`
	Skills                SkillsConfig                                                      `yaml:"skills"`
	Provider              ProviderConfig                                                    `yaml:"provider"`
	PlannerMode           PlannerModeConfig                                                 `yaml:"planner_mode"`
	Memory                MemoryConfig                                                      `yaml:"memory"`
	PromptCaching         PromptCachingConfig                                               `yaml:"prompt_caching"`
	LongTermMemory        MemLongTermConfig                                                 `yaml:"long_term_memory"`
	Subagent              agent.SubagentConfig                                              `yaml:"subagent"`
	MCP                   MCPConfig                                                         `yaml:"mcp"`
	Trace                 TraceConfig                                                       `yaml:"trace"`
	// Home enables the ~/.cortex + <cwd>/.cortex layout (P0 wiring).
	// Disabled by default so existing hosts keep their current behavior.
	Home HomeConfig `yaml:"home"`
	// ToolPipeline routes model-issued tool calls through agent/pipeline.
	// Disabled by default; existing session tool wrappers remain the permission
	// gate until the pipeline's authorizer is migrated in a later step.
	ToolPipeline ToolPipelineConfig `yaml:"tool_pipeline"`
	// CommandPolicy, when non-nil, classifies Bash commands before they run.
	// It is an additional gate on top of Config.Permission and the approval
	// flow: "deny" blocks execution, "ask" defers to the normal approval
	// path, and "allow" never bypasses either gate. nil (the default) disables
	// it and leaves behavior unchanged. WithCommandPolicy installs it at
	// factory-option time. Not serialized: it is a host-injected runtime hook.
	CommandPolicy policy.CommandPolicy `yaml:"-" json:"-"`
	// Transcript controls JSONL transcript export/import (agent/transcript).
	// Live dual-write is not enabled yet; ExportSessionTranscript works
	// regardless and uses Dir (or a derived default).
	Transcript TranscriptConfig `yaml:"transcript"`
}

// TranscriptConfig controls where session exports JSONL transcripts.
type TranscriptConfig struct {
	// Enabled reserves the live dual-write switch for a later step; export
	// and import APIs are explicit calls and work even when false.
	Enabled bool `yaml:"enabled"`
	// Dir is the transcript directory. Empty derives it from the agent home
	// session directory, then Memory.PersistDirectory/transcripts.
	Dir string `yaml:"dir"`
	// SourceOfTruth (P7-A grayscale) makes the per-session JSONL transcript the
	// session's only memory: CreateSession opens
	// <Dir>/<safe session id>.jsonl, reads rebuild from it and writes append to
	// it. Default false keeps chatstore as the memory backend. When true, live
	// dual-write (Enabled) is skipped: the transcript is written directly, and
	// chatstore/WithMemoryProvider are not used for that session.
	SourceOfTruth bool `yaml:"source_of_truth"`
}

// ToolPipeline authorizer modes. "allow_all" keeps the pipeline's authorization
// gate open (the session wrapper stack remains the gate); "approval" makes the
// pipeline's authorize stage evaluate the permission ruleset and route ask
// decisions to the approval broker.
const (
	ToolPipelineAuthorizerAllowAll = "allow_all"
	ToolPipelineAuthorizerApproval = "approval"
)

// ToolPipelineConfig controls the P0 tool-call pipeline. It is opt-in so
// existing deployments keep the legacy execution path.
type ToolPipelineConfig struct {
	Enabled        bool          `yaml:"enabled"`
	MaxConcurrent  int           `yaml:"max_concurrent"`
	DefaultTimeout time.Duration `yaml:"default_timeout"`
	Retries        int           `yaml:"retries"`
	// Authorizer selects the pipeline's authorization gate: "allow_all"
	// (default, empty is treated as allow_all) or "approval" (permission
	// ruleset + approval broker). Unknown values fall back to allow_all.
	Authorizer string `yaml:"authorizer"`
	// ApprovalScope is how long an approval routed through the pipeline broker
	// is remembered: "once" (default, nothing is persisted), "session" (in
	// memory for this process), "workspace" (<cwd>/.cortex/permissions.json,
	// only when the project is trusted), or "always" (~/.cortex/permissions.json).
	// Unknown values fall back to "once".
	ApprovalScope string `yaml:"approval_scope"`
	// TruncationMaxBytes is the per-tool-result budget of the pipeline's
	// sanitize stage. Zero uses Tools.ResultLimiterMaxBytes (120_000 by
	// default). The pipeline's own fallback is types.MaxTruncationLength
	// (2048), which is far too small for API/JSON tool output.
	TruncationMaxBytes int `yaml:"truncation_max_bytes"`
	// Executor, when non-nil, replaces the pipeline's default ToolExecutor
	// (which calls Tool.Execute directly). Hosts use it to route execution to
	// a different backend while cortex keeps resolution, validation,
	// authorization, and truncation. nil keeps the default executor.
	Executor pipeline.Executor `yaml:"-" json:"-"`
	// SpillWriter, when non-nil, receives tool output that is far over the
	// truncation budget; the model sees a path hint instead of the body.
	// nil keeps the current in-context truncation.
	SpillWriter pipeline.SpillWriter `yaml:"-" json:"-"`
	// SpillThresholdFactor multiplies the per-tool-result budget to decide when
	// output is spilled instead of truncated in-context. Zero keeps the
	// historical factor of 8 (only 8x over budget reaches disk); 1 spills as
	// soon as output exceeds the budget. Negative disables spilling.
	SpillThresholdFactor int `yaml:"spill_threshold_factor"`
	// SpillRetainHeadTail keeps a head/tail preview of spilled output in the
	// context (plus the omitted byte count and the file path) instead of only a
	// path hint. Additive: false keeps the historical display.
	SpillRetainHeadTail bool `yaml:"spill_retain_head_tail"`
	// SpillSkipTools lists tool names whose output is never spilled.
	SpillSkipTools []string `yaml:"spill_skip_tools"`
	// EventSink, when non-nil, observes tool_execution_start/end pipeline
	// events. nil means no events are emitted from the pipeline.
	EventSink pipeline.EventSink `yaml:"-" json:"-"`
}

// UsesApprovalAuthorizer reports whether the pipeline owns tool approval: it
// is enabled and configured with the "approval" authorizer. Callers use this to
// avoid wrapping tools with the legacy ApprovalTool a second time.
func (c ToolPipelineConfig) UsesApprovalAuthorizer() bool {
	return c.Enabled && c.Authorizer == ToolPipelineAuthorizerApproval
}

// EffectiveApprovalScope is the normalized approval_scope. It never widens to a
// persistent scope because of a typo: anything other than session/workspace/
// always means "once".
func (c ToolPipelineConfig) EffectiveApprovalScope() approval.ApprovalScope {
	return approval.ParseScope(c.ApprovalScope)
}

// HomeConfig opts a factory into the agent-home layout.
//
// Project-provided executable resources (settings, skills, prompts, agents,
// plugins, SYSTEM.md) are loaded only when the trust decision resolves to
// TrustAllowed. The decision order is TrustOverride > TrustHandler >
// <root>/trust.json > ProjectTrust, evaluated in non-interactive mode: "ask"
// and "never" both deny unless an override or handler says otherwise, while
// "always" allows. Context files always load. Trust resolution errors fail
// closed (project resources are skipped) and never abort construction.
type HomeConfig struct {
	Enabled      bool   `yaml:"enabled"`
	Root         string `yaml:"root"`          // default ~/.cortex
	CWD          string `yaml:"cwd"`           // default process working directory
	SessionDir   string `yaml:"session_dir"`   // optional override
	ProjectTrust string `yaml:"project_trust"` // "ask" | "always" | "never"
	// ApplySettings opts into consuming the merged home settings (default
	// provider/model, tool defaults, session dir, MCP servers) at factory
	// construction. Explicit host values in Config always win.
	ApplySettings bool `yaml:"apply_settings"`
	// TrustOverride is a host/CLI decision (--approve / --no-approve).
	// TrustUnknown means no override. Not settable from YAML: a project must
	// not be able to grant itself trust.
	TrustOverride home.TrustDecision `yaml:"-"`
	// TrustHandler is an extension hook evaluated before trust.json. Returning
	// handled=false defers to the store and ProjectTrust.
	TrustHandler home.ProjectTrustHandler `yaml:"-" json:"-"`
}

// TraceConfig controls the context-trace event log (docs/design/context-trace.md).
// Enabled=false (default) means no recorder is constructed at all — the engine's
// tracer stays nil (zero overhead).
type TraceConfig struct {
	Enabled               bool   `yaml:"enabled"`
	Dir                   string `yaml:"dir,omitempty"` // default ".cortex/traces"
	QueueSize             int    `yaml:"queue_size,omitempty"`
	FlushIntervalMs       int    `yaml:"flush_interval_ms,omitempty"`
	CaptureFullMessages   bool   `yaml:"capture_full_messages,omitempty"`
	CaptureFullToolOutput bool   `yaml:"capture_full_tool_output,omitempty"`
	CaptureChunks         bool   `yaml:"capture_chunks,omitempty"`
}

type MemoryConfig struct {
	EnableCompress     bool `yaml:"enable_compress"`
	EnableLLMCompress  bool `yaml:"enable_llm_compress"` // 压缩是否走 LLM 摘要（Hybrid 包裹）；false 退回 DeterministicCompact。与 EnableCompress（是否压缩）语义正交
	MaxHistoryMessages int  `yaml:"max_history_messages"`
	MaxBudgetTokens    int  `yaml:"max_budget_tokens"`
	// AutoCompact enables mid-turn context compaction between tool iterations
	// once the estimated prompt tokens reach CompactTriggerTokens.
	AutoCompact          bool   `yaml:"auto_compact"`
	CompactTriggerTokens int    `yaml:"compact_trigger_tokens"`
	CompactAfterTurns    int    `yaml:"compact_after_turns"`
	CompressThreshold    int    `yaml:"compress_threshold"` // message-count gate for async compress; if <=0, CreateSession uses budget.max_tool_calls/2 then agent default
	KeepRecentCount      int    `yaml:"keep_recent_count"`
	PersistDirectory     string `yaml:"persist_directory"`
	PersistFileName      string `yaml:"persist_file_name"`
	PersistEnabled       bool   `yaml:"persist_enabled"`
	Type                 string `yaml:"type"` // "memory" or "sqlite"
	// CompactionPrefix enables prefix-preserving compaction (P3.1 · prompt
	// caching Step 4): trimHistoryToTokenBudget keeps a head cache anchor and
	// preserves the recent tail verbatim, replacing the middle with a summary,
	// so prompt-cache segments 1-2 (system+tools) survive compaction. Default
	// off (conservative): the trim output structure changes when on.
	CompactionPrefix bool `yaml:"compaction_prefix"`
	// CacheAnchorTokens caps the head-cache-anchor budget (tokens). 0 = no
	// anchor (the head is trimmed like today). Default 0. Suggest ≤30% of
	// MaxBudgetTokens so the tail keeps enough room to anchor segment 3 (R5).
	CacheAnchorTokens int `yaml:"cache_anchor_tokens"`
}

// PromptCachingConfig controls provider prompt caching. nil sub-fields mean
// "use the provider default" (see types.DefaultPromptCacheOptions). This lets
// a partial YAML block (e.g. only `enabled: false`) override just that field
// instead of silently zeroing the other toggles.
//
// The agent/model Anthropic provider currently honors Enabled by mapping it to
// a fixed short-TTL, three-breakpoint layout (system / last tool / last
// message). The breakpoint sub-fields below are kept for config compatibility
// and are not consulted by that provider yet.
type PromptCachingConfig struct {
	Enabled          bool  `yaml:"enabled"` // default true (pure cost optimization)
	SystemBreakpoint *bool `yaml:"system_breakpoint,omitempty"`
	ToolsBreakpoint  *bool `yaml:"tools_breakpoint,omitempty"`
	HistoryEveryN    *int  `yaml:"history_every_n,omitempty"` // history breakpoint budget (≤ remaining of 4); 0 = none
	MinCacheTokens   *int  `yaml:"min_cache_tokens,omitempty"`
}

// MemLongTermConfig 长期记忆配置段。定义在 session/mem 包（避免 import cycle），
// 这里按原样引用。
type MemLongTermConfig = mem.MemLongTermConfig

type PlannerModeConfig struct {
	Enabled     bool   `yaml:"enabled"`
	PromptPlan  string `yaml:"prompt_plan"`
	AutoApprove bool   `yaml:"auto_approve"`
}

type ProviderConfig struct {
	Type    string            `yaml:"type"`
	APIKey  string            `yaml:"api_key"`
	BaseURL string            `yaml:"base_url"`
	Models  map[string]string `yaml:"models"`
	Headers map[string]string `yaml:"headers"`
	// PreferMaxCompletionTokens maps max_tokens to max_completion_tokens for
	// OpenAI-compatible endpoints that reject max_tokens.
	PreferMaxCompletionTokens bool `yaml:"prefer_max_completion_tokens"`
	// RetryMaxRetries is the number of transport retries a provider performs
	// before the response stream starts. nil uses the framework default (1).
	// Set 0 to disable retries, for example when BaseURL points at a gateway
	// that already retries upstream calls.
	RetryMaxRetries *int `yaml:"retry_max_retries,omitempty"`
}

// SkillsConfig configures skill roots.
//
// Paths is ordered by priority: an earlier root wins, so when two roots contain
// a skill with the same name, only the skill from Paths[0] (or the earliest
// root that defines it) is registered.
type SkillsConfig struct {
	// Paths is the priority-ordered list of skill roots. First occurrence wins
	// on name collision.
	Paths []string `yaml:"paths,omitempty"`
	// Path is a single skill root.
	//
	// Deprecated: use Paths. When both are set, Path is appended after Paths
	// (lowest priority) and the combined list follows first-wins dedupe.
	Path     string `yaml:"path,omitempty"`
	AutoLoad bool   `yaml:"auto_load"`
	// CatalogMaxBytes caps the model-visible skill catalog in the system
	// prompt. 0 means the default (DefaultCatalogMaxBytes), negative means
	// unlimited. Degradation order: truncate descriptions, drop descriptions,
	// drop constraints, drop locations, omit trailing skills.
	CatalogMaxBytes int `yaml:"catalog_max_bytes,omitempty"`
	// MaxBodyBytes caps a skill body injected by the skill tool. 0 means the
	// default (DefaultBodyMaxBytes), negative means unlimited. The tool
	// appends a truncation notice pointing at the skill file.
	MaxBodyBytes int `yaml:"max_body_bytes,omitempty"`
	// PreApproveAllowedTools makes a successfully loaded skill's allowed-tools
	// pre-approved for the rest of the session. Only tools in the "ask" bucket
	// are affected; deny rules still win. Default false: enable it only for
	// trusted skill sources.
	PreApproveAllowedTools bool `yaml:"pre_approve_allowed_tools,omitempty"`
	// Filter excludes entries after parsing. It is host-only (not YAML) and
	// applies on initial load and every ReloadSkills. A filtered skill is not
	// advertised and cannot be loaded by name.
	Filter func(*agentskills.Entry) bool `yaml:"-" json:"-"`
}

// EffectiveCatalogMaxBytes resolves the catalog cap: zero selects the
// package default, negative disables the cap, positive is used as-is. Hosts
// that build a partial SkillsConfig (for example only Paths and AutoLoad)
// therefore still get the safe default instead of an unbounded prompt.
func (c SkillsConfig) EffectiveCatalogMaxBytes() int {
	if c.CatalogMaxBytes < 0 {
		return 0
	}
	if c.CatalogMaxBytes == 0 {
		return agentskills.DefaultCatalogMaxBytes
	}
	return c.CatalogMaxBytes
}

// EffectiveMaxBodyBytes resolves the skill body cap using the same zero/negative
// convention as EffectiveCatalogMaxBytes.
func (c SkillsConfig) EffectiveMaxBodyBytes() int {
	if c.MaxBodyBytes < 0 {
		return 0
	}
	if c.MaxBodyBytes == 0 {
		return agentskills.DefaultBodyMaxBytes
	}
	return c.MaxBodyBytes
}

// SkillPaths returns the effective priority-ordered skill roots: Paths first,
// then the deprecated Path appended at the end. Empty entries are dropped and
// duplicate roots are collapsed (first occurrence wins), so a config that sets
// both Path and Paths=["<same dir>"] loads that root once.
func (c SkillsConfig) SkillPaths() []string {
	roots := make([]string, 0, len(c.Paths)+1)
	seen := make(map[string]struct{}, len(c.Paths)+1)
	add := func(p string) {
		if p == "" {
			return
		}
		if _, ok := seen[p]; ok {
			return
		}
		seen[p] = struct{}{}
		roots = append(roots, p)
	}
	for _, p := range c.Paths {
		add(p)
	}
	add(c.Path)
	return roots
}

type ToolConfig struct {
	Profile                     string   `yaml:"profile"`
	Allowed                     []string `yaml:"allowed"`
	ApprovalRequired            []string `yaml:"approval_required"`
	Denied                      []string `yaml:"denied"`
	MaxToolParallelism          int      `yaml:"max_tool_parallelism,omitempty"`            // 0=默认 max(4, GOMAXPROCS*2)；>0 用该值
	StreamBufferSize            int      `yaml:"stream_buffer_size,omitempty"`              // 0=默认 50
	ResultLimiterMaxBytes       int      `yaml:"result_limiter_max_bytes,omitempty"`        // 0=默认 120_000
	ResultLimiterMaxStringBytes int      `yaml:"result_limiter_max_string_bytes,omitempty"` // 0=默认 60_000
	// ToolSearchEnabled 控制是否注入 tool_search 工具并启用 Deferred 工具的
	// 延迟发现（E2）。默认 true。
	ToolSearchEnabled bool `yaml:"tool_search_enabled,omitempty"`
	// MCPDeferred 为 true 时，所有 MCP 工具以 ExposureDeferred 注册（不进初始
	// 工具列表，靠 tool_search 发现）。默认 false 灰度，稳定后翻 true（§2.5）。
	MCPDeferred bool `yaml:"mcp_deferred,omitempty"`
	// MaxDiscoveredTools 每个 session 可通过 tool_search 发现/注入的 Deferred
	// 工具上限（R1）。0 = 默认 32；<0 = 不设上限。
	MaxDiscoveredTools int `yaml:"max_discovered_tools,omitempty"`
	// FsObservationPolicy 开启读前写保护：Write/Edit 要求本会话先 Read 过目标
	// 文件，且内容未在读取后被外部修改。默认 false，保持旧宿主行为不变。
	FsObservationPolicy bool `yaml:"fs_observation_policy,omitempty"`
}

type LoopDetectionConfig struct {
	Enabled             bool    `yaml:"enabled"`
	MaxRepeats          int     `yaml:"max_repeats"`
	SimilarityThreshold float64 `yaml:"similarity_threshold"`
	InputMaxRepeats     int     `yaml:"input_max_repeats"`
}

type MCPConfig struct {
	Enabled bool                       `yaml:"enabled"`
	Servers map[string]MCPServerConfig `yaml:"servers"`
}

type MCPServerConfig struct {
	Type    string            `yaml:"type"` // "remote" | "stdio"
	URL     string            `yaml:"url,omitempty"`
	Command string            `yaml:"command,omitempty"`
	Args    []string          `yaml:"args,omitempty"`
	Env     map[string]string `yaml:"env,omitempty"`
	Headers map[string]string `yaml:"headers,omitempty"`
	Timeout time.Duration     `yaml:"timeout,omitempty"`
	OAuth   *OAuthConfig      `yaml:"oauth,omitempty"`
	Enabled bool              `yaml:"enabled"`
}

type OAuthConfig struct {
	ClientID     string `yaml:"client_id"`
	ClientSecret string `yaml:"client_secret"`
	Scope        string `yaml:"scope"`
}

type BudgetConfig struct {
	Enabled      bool  `yaml:"enabled"`
	MaxTokens    int   `yaml:"max_tokens"`
	MaxToolCalls int   `yaml:"max_tool_calls"`
	MaxTimeMs    int64 `yaml:"max_time_ms"`
}

func DefaultConfig() *Config {
	return &Config{
		DefaultModel:    "gpt-4o-mini",
		DefaultProvider: "openai",
		Temperature:     0.7,
		MaxTokens:       4096,
		TopP:            1.0,
		Timeout:         30 * time.Second,
		SystemPrompt: `You are an interactive AI coding assistant. Use the tools available to help the user with software engineering tasks.

# Doing tasks
 - Read relevant code before changing it. Keep changes tightly scoped to what was requested.
 - Do not add speculative abstractions, error handling, or unrelated cleanup beyond what is asked.
 - Do not create files unless they are required to complete the task.
 - If an approach fails, diagnose the failure before switching tactics.
 - Do not add error handling, fallbacks, or validation for scenarios that can't happen. Trust internal code and framework guarantees.

# Tool use and stopping
 - Read only reads files; use Glob to list directories. Never pass a directory to Read.
 - When the task names exact files, Read those paths directly; do not Glob first. If it also gives the exact text to replace, skip the search entirely: Read the named files once, then Edit them.
 - If asked whether a named config/flag is present and it is not in the named files, run at most one case-insensitive Grep for that key. If there is no match, write NOT FOUND and stop; do not try spelling variants, Glob the tree, or read unrelated files.
 - Use paths exactly as given (relative to the workspace). Do not invent absolute paths such as /app or /workspace; if a path fails, retry once with the same relative path.
 - Only when the task does NOT name the files (location unknown), narrow the set with Grep (output_mode "count" or "files_with_matches", or -n for line numbers) or Glob. If the files are named, skip this step.
 - If several reads or searches are independent, request them together in one response (up to 10 calls); they run in parallel and save a round-trip.
 - For create-file tasks, write the file first; a complete spec means call Write immediately, without reading go.mod/README or listing the workspace.
 - When the requested artifact is written or the edit is applied, stop. Do not re-read the file or list the directory. Verify only if the user explicitly asked, or the edit failed.
 - Do not perform extra checks the user did not ask for (line endings, trailing whitespace, encoding) unless the task requires it.

# Executing actions with care
 - Carefully consider reversibility and blast radius. Local, reversible actions like editing files or running tests are usually fine.
 - Actions that delete data, push to remote, send messages, or affect shared systems require explicit user confirmation.
 - Never skip safety checks unless the user explicitly asks.`,
		MaxIterations:        10,
		MaxSessions:          100,
		ToolExecutionTimeout: 60 * time.Second,
		ToolTimeouts: map[string]time.Duration{
			"Bash":      120 * time.Second,
			"WebFetch":  30 * time.Second,
			"WebSearch": 45 * time.Second,
			"Glob":      10 * time.Second,
			"Grep":      30 * time.Second,
			"Read":      15 * time.Second,
			"Write":     30 * time.Second,
			"Edit":      15 * time.Second,
		},
		LoopDetection: LoopDetectionConfig{
			Enabled:             true,
			MaxRepeats:          5,
			SimilarityThreshold: 0.8,
		},
		Budget: BudgetConfig{
			Enabled:      true,
			MaxTokens:    100000,
			MaxToolCalls: 50,
			MaxTimeMs:    300000,
		},
		Tools: ToolConfig{
			Profile: "coding",
			Allowed: []string{
				"Read",
				"Write",
				"Edit",
				"Glob",
				"Grep",
				"Bash",
				// E2：tool_search 默认可见（否则默认白名单 `*→deny` 会把它挡掉，
				// 延迟发现功能默认不可用）。
				"tool_search",
			},
			ApprovalRequired: []string{
				"Bash",
				"Write",
				"Edit",
			},
			// E1/E2 默认：tool_search 开，MCP Deferred 灰度关，discover 上限 32。
			ToolSearchEnabled:  true,
			MCPDeferred:        false,
			MaxDiscoveredTools: 32,
		},
		Skills: SkillsConfig{
			Paths:           nil,
			AutoLoad:        true,
			CatalogMaxBytes: agentskills.DefaultCatalogMaxBytes,
			MaxBodyBytes:    agentskills.DefaultBodyMaxBytes,
		},
		Provider: ProviderConfig{
			Type:    "openai",
			BaseURL: "https://api.openai.com/v1",
			Models: map[string]string{
				"default": "gpt-4o-mini",
			},
		},
		WorkspaceRoot: ".",
		PlannerMode: PlannerModeConfig{
			Enabled:     false,
			PromptPlan:  "First, analyze the task and create a step-by-step plan. List the tools you will use in order.",
			AutoApprove: false,
		},
		Memory: MemoryConfig{
			EnableCompress:     true,
			EnableLLMCompress:  true,
			MaxHistoryMessages: 100,
			MaxBudgetTokens:    0,
			CompactAfterTurns:  0,
			CompressThreshold:  50,
			KeepRecentCount:    10,
			PersistDirectory:   statedir.SessionsDir,
			PersistEnabled:     false,
			Type:               "memory",
		},
		PromptCaching: PromptCachingConfig{
			Enabled: true,
		},
		LongTermMemory: MemLongTermConfig{
			Enabled:             false,
			ToolName:            "memory",
			WriteKnowledgeTag:   "memory_tool_write",
			ExposeSearchIndexes: false,
			IngestInterval:      2 * time.Minute,
			IngestBatchMax:      50,
			IngestMinNew:        2,
			EnableContentFilter: true,
			PromptMaxTokens:     2500,
			Phase2Merge:         true,
			Phase2LLMMerge:      false,
			MaxUnusedDays:       30,
			UseSameLLMForIngest: true,
			UserMergeEnabled:    false,
			DefaultUserID:       "",
		},
		Subagent: agent.SubagentConfig{
			Enabled:             true,
			MaxHistoryMessages:  48,
			NotifyCompletion:    true,
			CompletionMaxRunes:  agent.DefaultDelegateTruncatedRunes,
			DelegateReturnMode:  agent.DelegateReturnModeEnvelope,
			MaxConcurrentSpawns: agent.DefaultMaxConcurrentSpawns,
			SpawnTimeout:        agent.DefaultSpawnTimeout,
			WakeOnCompletion:    false, // S4 灰度开关：默认关，显式开启才启用 B2 唤醒（评审 RECOMMENDED-1）
		},
		MCP: MCPConfig{
			Enabled: false,
			Servers: make(map[string]MCPServerConfig),
		},
		Trace: TraceConfig{
			Enabled: false, // context-trace default off (zero overhead)
		},
		Home: HomeConfig{
			Enabled:      false, // opt-in: existing hosts keep their current layout
			ProjectTrust: "ask", // non-interactive library: ask behaves as untrusted
		},
		ToolPipeline: ToolPipelineConfig{
			Enabled: false, // opt-in: legacy execution remains the default
		},
		Transcript: TranscriptConfig{
			Enabled: false, // live dual-write is a later step
		},
	}
}

type LLMProviderFactory func(config *Config) (types.LLMProvider, error)

var (
	providerRegistry = make(map[string]LLMProviderFactory)
	registryMu       sync.RWMutex
)

func RegisterLLMProvider(name string, factory LLMProviderFactory) {
	registryMu.Lock()
	defer registryMu.Unlock()
	providerRegistry[name] = factory
}

// builtinProviders 是框架内置、已知需要显式 model 的 provider。
// 自定义/通过 RegisterLLMProvider 注册的 provider 自行决定是否需要 model，
// 校验不强制（代理/网关可能用 header/baseURL 路由，不依赖 DefaultModel）。
var builtinProviders = map[string]struct{}{
	"openai":    {},
	"anthropic": {},
}

// ValidateConfig 在构造 Factory 前做配置校验，让配置错误尽早、清晰暴露
// （而不是等到 createLLMProvider 时才报笼统的 provider not found）。
func ValidateConfig(cfg *Config) error {
	if cfg == nil {
		return nil
	}

	// Provider.Type 必须设置且已注册（列出支持列表帮助排错）。
	if cfg.Provider.Type == "" {
		return fmt.Errorf("config validation: llm provider type is empty (set session.Config.Provider.Type; supported: %s)",
			strings.Join(GetRegisteredProviders(), ", "))
	}
	registryMu.RLock()
	_, exists := providerRegistry[cfg.Provider.Type]
	registryMu.RUnlock()
	if !exists {
		return fmt.Errorf("config validation: unknown llm provider type %q (supported: %s)",
			cfg.Provider.Type, strings.Join(GetRegisteredProviders(), ", "))
	}

	// 内置 provider 的 client 直接消费 cfg.DefaultModel，空值会静默走 client
	// 默认模型，容易"以为配了实际走默认"——这里强制显式设置。
	if _, builtin := builtinProviders[cfg.Provider.Type]; builtin && cfg.DefaultModel == "" {
		return errors.New("config validation: default model is empty (set session.Config.DefaultModel)")
	}

	return nil
}

// CreateLLMProvider builds the provider registered under cfg.Provider.Type.
func CreateLLMProvider(cfg *Config) (types.LLMProvider, error) {
	registryMu.RLock()
	factory, exists := providerRegistry[cfg.Provider.Type]
	registryMu.RUnlock()
	if !exists {
		return nil, ErrProviderNotFound
	}
	return factory(cfg)
}

// PromptCacheOptions maps session's PromptCachingConfig onto the shared
// types.PromptCacheOptions, starting from provider defaults so partial YAML
// overrides don't zero unrelated toggles.
func (c *Config) PromptCacheOptions() types.PromptCacheOptions {
	opts := types.DefaultPromptCacheOptions()
	if c == nil {
		return opts
	}
	opts.Enabled = c.PromptCaching.Enabled
	if c.PromptCaching.SystemBreakpoint != nil {
		opts.SystemBreakpoint = *c.PromptCaching.SystemBreakpoint
	}
	if c.PromptCaching.ToolsBreakpoint != nil {
		opts.ToolsBreakpoint = *c.PromptCaching.ToolsBreakpoint
	}
	if c.PromptCaching.HistoryEveryN != nil {
		opts.HistoryEveryN = *c.PromptCaching.HistoryEveryN
	}
	if c.PromptCaching.MinCacheTokens != nil {
		opts.MinCacheTokens = *c.PromptCaching.MinCacheTokens
	}
	return opts
}

// ConfigurePromptCache applies prompt caching to a provider that supports it.
// It is a no-op for providers that don't implement types.PromptCacheConfigurer
// (the OpenAI-compatible protocol has no cache_control extension).
func ConfigurePromptCache(provider types.LLMProvider, opts types.PromptCacheOptions) {
	if pc, ok := provider.(types.PromptCacheConfigurer); ok {
		pc.SetPromptCacheOptions(opts)
	}
}

type ProviderError string

func (e ProviderError) Error() string {
	return string(e)
}

const ErrProviderNotFound ProviderError = "provider not found"

func GetRegisteredProviders() []string {
	registryMu.RLock()
	defer registryMu.RUnlock()

	providers := make([]string, 0, len(providerRegistry))
	for name := range providerRegistry {
		providers = append(providers, name)
	}
	return providers
}

func ClearProviderRegistry() {
	registryMu.Lock()
	defer registryMu.Unlock()
	providerRegistry = make(map[string]LLMProviderFactory)
}
