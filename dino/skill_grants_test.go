package dino

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xichan96/cortex/agent/approval"
	"github.com/xichan96/cortex/agent/pipeline"
	agentskills "github.com/xichan96/cortex/agent/skills"
	"github.com/xichan96/cortex/dino/permission"
	dinoTools "github.com/xichan96/cortex/dino/tools"
)

func TestSkillGrantStore(t *testing.T) {
	s := newSkillGrantStore()
	s.Grant("a", []string{"Bash", "Read"})
	s.Grant("", []string{"Write"})
	if !s.Allowed("a", "Bash") || !s.Allowed("a", "Read") {
		t.Fatal("granted tools missing")
	}
	if s.Allowed("a", "Write") || s.Allowed("b", "Bash") || s.Allowed("", "Write") {
		t.Fatal("unexpected grant match")
	}
	s.Reset("a")
	if s.Allowed("a", "Bash") {
		t.Fatal("reset did not drop grants")
	}
}

// TestPreApproveAllowedToolsThroughPipeline wires the real tool, grant callback
// and approval authorizer together: after the skill tool loads, a tool in its
// allowed-tools runs without asking the broker.
func TestPreApproveAllowedToolsThroughPipeline(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "alpha")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	doc := "---\nname: alpha\ndescription: test\nallowed-tools: [Bash]\n---\n\nbody\n"
	if err := os.WriteFile(filepath.Join(dir, skillsFileName), []byte(doc), 0o644); err != nil {
		t.Fatal(err)
	}
	idx, _, err := agentskills.LoadIndex(context.Background(), []string{root}, agentskills.DiscoverOptions{})
	if err != nil {
		t.Fatalf("LoadIndex: %v", err)
	}

	var asks atomic.Int32
	broker := approval.FuncBroker(func(context.Context, approval.ApprovalRequest) (approval.ApprovalResponse, error) {
		asks.Add(1)
		return approval.ApprovalResponse{Decision: approval.ActionAllow}, nil
	})
	grants := newSkillGrantStore()
	auth := &permissionAuthorizer{
		evaluator: permission.NewEvaluator(permission.Ruleset{
			{Permission: "skill", Action: permission.ActionAllow},
			{Permission: "Bash", Action: permission.ActionAsk},
		}),
		broker:  broker,
		timeout: time.Second,
		grants:  grants,
	}
	p := pipeline.New(pipeline.Config{Authorizer: auth})
	skillTool := dinoTools.NewLazySkillToolWithOptions(idx, dinoTools.LazySkillOptions{
		Grant: grants.Grant,
	})

	out, err := p.ExecuteOne(context.Background(), &pipeline.Call{
		ID: "c1", Name: "skill", Tool: skillTool,
		Args: map[string]any{"skill_name": "alpha"}, SessionID: "s1",
	})
	if err != nil || out == nil || out.IsError {
		t.Fatalf("skill execute = %+v, %v", out, err)
	}
	if !strings.Contains(out.Text(), "body") {
		t.Fatalf("skill output = %q", out.Text())
	}

	bash := &countingPipeTool{name: "Bash"}
	res, err := p.ExecuteOne(context.Background(), &pipeline.Call{
		ID: "c2", Name: "Bash", Tool: bash, SessionID: "s1",
	})
	if err != nil || res == nil || res.IsError {
		t.Fatalf("bash execute = %+v, %v", res, err)
	}
	if bash.CallCount() != 1 {
		t.Fatalf("bash executed %d times", bash.CallCount())
	}
	if asks.Load() != 0 {
		t.Fatalf("granted tool asked the broker %d times", asks.Load())
	}
}

// skillsFileName is the on-disk manifest name (kept local to avoid importing
// the whole skills package surface into every test).
const skillsFileName = "SKILL.md"

// TestPermissionAuthorizerPreApprovesGrantedAskTool pins the semantics:
// allowed-tools skips the approval ask, but only for the "ask" bucket. An
// explicit deny still blocks.
func TestPermissionAuthorizerPreApprovesGrantedAskTool(t *testing.T) {
	var asks atomic.Int32
	broker := approval.FuncBroker(func(context.Context, approval.ApprovalRequest) (approval.ApprovalResponse, error) {
		asks.Add(1)
		return approval.ApprovalResponse{Decision: approval.ActionAllow}, nil
	})
	grants := newSkillGrantStore()
	auth := &permissionAuthorizer{
		evaluator: permission.NewEvaluator(permission.Ruleset{
			{Permission: "Bash", Action: permission.ActionAsk},
		}),
		broker:  broker,
		timeout: time.Second,
		grants:  grants,
	}
	call := &pipeline.Call{Name: "Bash", SessionID: "s1"}

	if d, err := auth.Authorize(context.Background(), call); err != nil || d.Action != pipeline.ActionContinue {
		t.Fatalf("initial authorize = %+v, %v", d, err)
	}
	if asks.Load() != 1 {
		t.Fatalf("broker asks = %d, want 1", asks.Load())
	}

	grants.Grant("s1", []string{"Bash"})
	if d, err := auth.Authorize(context.Background(), call); err != nil || d.Action != pipeline.ActionContinue {
		t.Fatalf("granted authorize = %+v, %v", d, err)
	}
	if asks.Load() != 1 {
		t.Fatalf("granted tool asked again: asks = %d", asks.Load())
	}

	// Deny is evaluated before the grant check (action != Ask), so it blocks.
	denyAuth := &permissionAuthorizer{
		evaluator: permission.NewEvaluator(permission.Ruleset{
			{Permission: "Bash", Action: permission.ActionDeny},
		}),
		grants: grants,
	}
	if d, err := denyAuth.Authorize(context.Background(), call); err != nil || d.Action != pipeline.ActionBlock {
		t.Fatalf("deny authorize = %+v, %v", d, err)
	}
}
