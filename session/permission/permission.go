package permission

import (
	"fmt"
	"path/filepath"

	agentutils "github.com/xichan96/cortex/agent/utils"
)

type Action = agentutils.PermAction
type Rule = agentutils.PermRule
type Ruleset = agentutils.PermRuleset
type Evaluator = agentutils.PermEvaluator

var (
	ActionAllow = agentutils.PermActionAllow
	ActionDeny  = agentutils.PermActionDeny
	ActionAsk   = agentutils.PermActionAsk
)

var (
	NewEvaluator     = agentutils.NewPermEvaluator
	Evaluate         = agentutils.PermEvaluate
	FromConfig       = agentutils.PermFromConfig
	FromAllowDenyAsk = agentutils.PermFromAllowDenyAsk
	Merge            = agentutils.PermMerge
)

func DefaultRuleset() Ruleset {
	return Ruleset{
		{Permission: "doom_loop", Action: ActionAsk},
		{Permission: "external_directory", Action: ActionAsk, Extra: map[string]interface{}{"*": ActionAllow}},
		{Permission: "question", Action: ActionDeny},
		{Permission: "plan_enter", Action: ActionDeny},
		{Permission: "plan_exit", Action: ActionDeny},
		// Mode rules below mutate these entries. They must exist explicitly;
		// the wildcard alone cannot be specialised per tool.
		{Permission: "edit", Action: ActionAllow},
		{Permission: "todoread", Action: ActionAllow},
		{Permission: "todowrite", Action: ActionAllow},
		{Permission: "read", Extra: map[string]interface{}{
			"*":             ActionAllow,
			"*.env":         ActionAsk,
			"*.env.*":       ActionAsk,
			"*.env.example": ActionAllow,
		}},
		// Keep the wildcard last for readability; the evaluator itself gives
		// specific rules precedence over it.
		{Permission: "*", Action: ActionAllow},
	}
}

// SessionRuleset is the permissive default for interactive sessions. It keeps
// the safety rules from DefaultRuleset but allows the workflow tools that are
// only gated inside a specific agent mode (question/plan_enter/plan_exit).
func SessionRuleset() Ruleset {
	rs := DefaultRuleset()
	for i := range rs {
		switch rs[i].Permission {
		case "question", "plan_enter", "plan_exit":
			rs[i].Action = ActionAllow
		}
	}
	return rs
}

type AgentMode string

const (
	ModeBuild      AgentMode = "build"
	ModePlan       AgentMode = "plan"
	ModeExplore    AgentMode = "explore"
	ModeGeneral    AgentMode = "general"
	ModeCompaction AgentMode = "compaction"
	ModeTitle      AgentMode = "title"
	ModeSummary    AgentMode = "summary"
	ModeSubagent   AgentMode = "subagent"
)

func BuildAgentRuleset(mode AgentMode) Ruleset {
	rs := DefaultRuleset()

	switch mode {
	case ModeBuild:
		for i := range rs {
			if rs[i].Permission == "question" {
				rs[i].Action = ActionAllow
			}
			if rs[i].Permission == "plan_enter" {
				rs[i].Action = ActionAllow
			}
		}
	case ModePlan:
		for i := range rs {
			if rs[i].Permission == "question" {
				rs[i].Action = ActionAllow
			}
			if rs[i].Permission == "plan_exit" {
				rs[i].Action = ActionAllow
			}
			if rs[i].Permission == "edit" {
				rs[i].Action = ActionDeny
				rs[i].Extra = map[string]interface{}{
					"*":                                     ActionDeny,
					".opencode/plans/*.md":                  ActionAllow,
					filepath.Join("$DATA", "plans", "*.md"): ActionAllow,
				}
			}
		}
	case ModeExplore:
		for i := range rs {
			// read is appended as an allow rule below; keep its extra
			// patterns so the appended entry can match.
			if rs[i].Permission == "read" {
				continue
			}
			rs[i].Action = ActionDeny
		}
		rs = append(rs,
			Rule{Permission: "Grep", Action: ActionAllow},
			Rule{Permission: "Glob", Action: ActionAllow},
			Rule{Permission: "Bash", Action: ActionAllow},
			Rule{Permission: "WebFetch", Action: ActionAllow},
			Rule{Permission: "WebSearch", Action: ActionAllow},
			Rule{Permission: "read", Action: ActionAllow},
		)
	case ModeGeneral:
		for i := range rs {
			if rs[i].Permission == "todoread" {
				rs[i].Action = ActionDeny
			}
			if rs[i].Permission == "todowrite" {
				rs[i].Action = ActionDeny
			}
		}
	case ModeSubagent:
		for i := range rs {
			if rs[i].Permission == "todoread" {
				rs[i].Action = ActionDeny
			}
			if rs[i].Permission == "todowrite" {
				rs[i].Action = ActionDeny
			}
		}
	}

	return rs
}

type ToolMeta struct {
	Title    string                 `json:"title"`
	Snapshot string                 `json:"snapshot,omitempty"`
	Start    int64                  `json:"start"`
	End      int64                  `json:"end,omitempty"`
	Extra    map[string]interface{} `json:"extra,omitempty"`
}

type PermissionRequest struct {
	ID         string                 `json:"id"`
	SessionID  string                 `json:"session_id"`
	Permission string                 `json:"permission"`
	Metadata   map[string]interface{} `json:"metadata,omitempty"`
}

func (r *PermissionRequest) String() string {
	return fmt.Sprintf("PermissionRequest{id=%s, session=%s, permission=%s}", r.ID, r.SessionID, r.Permission)
}

type PermissionResponse struct {
	RequestID string `json:"request_id"`
	Reply     string `json:"reply"`
}
