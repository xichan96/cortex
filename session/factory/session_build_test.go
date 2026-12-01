package factory

import (
	"context"
	"strings"
	"testing"

	"github.com/xichan96/cortex/agent/engine"
	"github.com/xichan96/cortex/agent/types"
	"github.com/xichan96/cortex/session"
	sessionAgent "github.com/xichan96/cortex/session/agent"
)

func newTestDinoFactory(t *testing.T, cfg *Config) *dinoFactory {
	t.Helper()
	raw, err := NewDinoFactory(cfg)
	if err != nil {
		t.Fatalf("NewDinoFactory: %v", err)
	}
	t.Cleanup(raw.CloseAll)
	f, ok := raw.(*dinoFactory)
	if !ok {
		t.Fatalf("unexpected factory type %T", raw)
	}
	return f
}

func TestConfigureSessionAgentCopiesFactorySettings(t *testing.T) {
	cfg := getTestConfig()
	cfg.MaxIterations = 7
	cfg.MaxToolCallsPerRound = 9
	cfg.Memory.CompressThreshold = 11
	cfg.Memory.EnableCompress = true
	cfg.Tools.StreamBufferSize = 32
	cfg.Tools.MaxToolParallelism = 0 // falls back to MaxToolCallsPerRound
	cfg.Budget.Enabled = false
	f := newTestDinoFactory(t, cfg)

	ac := types.NewAgentConfig()
	gotThreshold := f.configureSessionAgent(ac, "system prompt", "sid")

	if ac.SystemMessage != "system prompt" {
		t.Fatalf("SystemMessage = %q", ac.SystemMessage)
	}
	if ac.MaxIterations != 7 || ac.MaxToolCallsPerRound != 9 {
		t.Fatalf("iterations = %d, tool calls = %d", ac.MaxIterations, ac.MaxToolCallsPerRound)
	}
	if ac.ToolParallelismLimit != 9 {
		t.Fatalf("ToolParallelismLimit = %d, want 9", ac.ToolParallelismLimit)
	}
	if ac.StreamBufferSize != 32 {
		t.Fatalf("StreamBufferSize = %d, want 32", ac.StreamBufferSize)
	}
	if !ac.EnableMemoryCompress {
		t.Fatal("EnableMemoryCompress not copied")
	}
	if ac.MemoryCompressThreshold != 11 || gotThreshold != 11 {
		t.Fatalf("compress threshold: config=%d return=%d", ac.MemoryCompressThreshold, gotThreshold)
	}
	if got := ac.ToolTimeouts["wait_agent"]; got != sessionAgent.WaitAgentToolShellTimeout {
		t.Fatalf("wait_agent timeout = %v, want %v", got, sessionAgent.WaitAgentToolShellTimeout)
	}
	if ac.RemainPromptTokens == nil {
		t.Fatal("RemainPromptTokens not set")
	}
	if got := ac.RemainPromptTokens(); got != -1 {
		t.Fatalf("RemainPromptTokens with budget disabled = %d, want -1", got)
	}
}

func TestBuildSessionSystemPromptComposesAndResolvesUser(t *testing.T) {
	cfg := getTestConfig()
	cfg.SystemPrompt = "base prompt"
	f := newTestDinoFactory(t, cfg)

	sessCfg := session.DefaultConfig()
	sessCfg.ExtraSystemPrompt = "extra requirement"
	prompt, userID := f.buildSessionSystemPrompt(context.Background(), sessCfg, "", false, "sid")

	if !strings.Contains(prompt, "base prompt") {
		t.Fatalf("prompt missing base: %q", prompt)
	}
	if !strings.Contains(prompt, "extra requirement") {
		t.Fatalf("prompt missing extra requirement: %q", prompt)
	}
	if userID != "" {
		t.Fatalf("userID = %q, want empty without long-term memory", userID)
	}
}

func TestBuildSessionResourcesLoadsSkills(t *testing.T) {
	root := t.TempDir()
	writeSkill(t, root, "alpha", "alpha skill")

	cfg := getTestConfig()
	cfg.Skills = SkillsConfig{Paths: []string{root}, AutoLoad: true, PreApproveAllowedTools: true}

	reg, index, skillTool, grants, err := buildSessionResources(cfg, nil)
	if err != nil {
		t.Fatalf("buildSessionResources: %v", err)
	}
	if reg == nil {
		t.Fatal("nil tool registry")
	}
	if index == nil || len(index.All()) != 1 {
		t.Fatalf("skill index = %+v, want one entry", index)
	}
	if skillTool == nil {
		t.Fatal("skill tool not created")
	}
	if grants == nil {
		t.Fatal("skill grants store not created")
	}
}

func TestSetupToolPipelineDisabledByConfig(t *testing.T) {
	cfg := getTestConfig()
	cfg.ToolPipeline.Enabled = false
	f := newTestDinoFactory(t, cfg)
	if f.toolPipeline != nil {
		t.Fatal("tool pipeline should be nil when disabled")
	}
}

func TestSetupToolPipelineApprovalAuthorizer(t *testing.T) {
	cfg := getTestConfig()
	cfg.ToolPipeline.Enabled = true
	cfg.ToolPipeline.Authorizer = ToolPipelineAuthorizerApproval
	f := newTestDinoFactory(t, cfg)
	if f.toolPipeline == nil {
		t.Fatal("tool pipeline not created")
	}
	if f.approvalAuthorizer == nil {
		t.Fatal("approval authorizer not created")
	}
}

func TestConfigureSessionMemoryDisabled(t *testing.T) {
	cfg := getTestConfig()
	cfg.Memory.MaxHistoryMessages = 0
	cfg.Memory.EnableCompress = false
	cfg.Transcript.SourceOfTruth = false
	f := newTestDinoFactory(t, cfg)

	ag := engine.NewAgentEngine(nil, types.NewAgentConfig())
	if err := f.configureSessionMemory(context.Background(), "sid", ag, 0); err != nil {
		t.Fatalf("configureSessionMemory: %v", err)
	}
	if mem := ag.GetMemory(); mem != nil {
		t.Fatalf("expected no memory provider, got %T", mem)
	}
}
