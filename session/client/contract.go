package client

import (
	"context"

	"github.com/xichan96/cortex/agent/pipeline"
	agentskills "github.com/xichan96/cortex/agent/skills"
	"github.com/xichan96/cortex/agent/types"
	agentutils "github.com/xichan96/cortex/agent/utils"
	"github.com/xichan96/cortex/session"
	"github.com/xichan96/cortex/session/config"
	sessionMem "github.com/xichan96/cortex/session/mem"
)

// Budget is the resource-budget type the factory exposes to hosts.
type Budget = agentutils.Budget

// StreamEventSender receives factory stream events for a session.
type StreamEventSender interface {
	SendStreamEvent(sessionID string, event interface{})
}

// Skill is the host-facing, metadata-only view of a skill. Prompt is empty
// unless the host loaded the body itself: bodies are lazy in Skill v2.
type Skill struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	// Prompt is retained for backwards compatibility; it is empty for skills
	// loaded by DinoFactory (bodies are read on demand).
	Prompt string `json:"prompt"`
	// AllowedTools and Paths expose the skill's constraint metadata so hosts
	// can display (and enforce) it without loading the body.
	AllowedTools []string `json:"allowed_tools,omitempty"`
	Paths        []string `json:"paths,omitempty"`
}

// DinoFactory is the host-facing session factory contract.
type DinoFactory interface {
	CreateSession(ctx context.Context, sessionID string, opts ...session.Option) (*session.Session, error)
	GetSession(sessionID string) *session.Session
	CloseSession(sessionID string)
	CloseAll()
	GetTools() []types.Tool
	// GetSkills returns metadata only (Name/Description/AllowedTools/Paths).
	// Skill bodies are lazy: use the "skill" tool or SkillIndex().LoadBody to
	// read instructions. Like SkillIndex it is the factory-wide view and is not
	// narrowed by WithSessionSkillFilter.
	GetSkills() []*Skill
	// SkillIndex exposes the metadata-only skill index (nil when skills are
	// not loaded). Bodies are read on demand. It is not narrowed by
	// WithSessionSkillFilter; see the method documentation.
	SkillIndex() *agentskills.Index
	// ReloadSkills re-scans the configured skill roots; no-op when skills are
	// not loaded.
	ReloadSkills(ctx context.Context) error
	// SkillAllowedTools returns the allowed-tools declared by one skill.
	SkillAllowedTools(name string) ([]string, bool)
	// GrantSkillAllowedTools records a skill's allowed-tools as pre-approved
	// for a session. Hosts call it when they expand /skill:name themselves;
	// the model "skill" tool does this automatically. It reports whether a
	// grant was recorded (false when pre-approval is disabled, the skill is
	// unknown, or it declares no allowed-tools).
	GrantSkillAllowedTools(sessionID, name string) bool
	GetToolPipeline() *pipeline.Pipeline
	// SetApprovalScope hot-updates the scope offered for approval decisions
	// (once/session/workspace/always). It is a no-op when the pipeline is not
	// in approval mode; an empty scope means once.
	SetApprovalScope(scope string) error
	Shutdown(ctx context.Context) error
	GetLLMProvider() types.LLMProvider
	// LongTermMemory returns the long-term memory subsystem, or nil when LTM is
	// disabled. Hosts use it for memory management (list/search/delete) without
	// going through the model tool.
	LongTermMemory() *sessionMem.LongTermMem
	GetPlannerConfig() *config.PlannerModeConfig
	Budget() Budget
	RespondToolApproval(requestID string, approved bool)
	// RespondToolApprovalWithReason is RespondToolApproval plus a denial reason.
	// The pipeline authorizer surfaces a non-empty reason to the model as the
	// blocked tool result. Empty reason keeps the generic "approval denied".
	RespondToolApprovalWithReason(requestID string, approved bool, reason string)
	SaveSessionSnapshot(ctx context.Context, sessionID string, dir string) (string, error)
	RestoreSessionSnapshot(ctx context.Context, sessionID string, snapPath string) error
	// ExportSessionTranscript writes the session's current chat history as a
	// JSONL transcript (agent/transcript) and returns the file path.
	ExportSessionTranscript(ctx context.Context, sessionID string) (string, error)
	// ImportSessionTranscript rebuilds model-visible messages from a JSONL
	// transcript file.
	ImportSessionTranscript(ctx context.Context, path string) ([]types.Message, error)
}
