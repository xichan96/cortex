package manager

import (
	agentutils "github.com/xichan96/cortex/agent/utils"
)

// DefaultReadonlyTools 只读子代理默认可见的工具白名单。
//
// 刻意不含 skill / 宿主业务工具：子代理的职责是独立的只读探索，技能正文与
// 产品 API 调用由父会话自己完成。宿主可以通过 Config.ReadonlyTools 覆盖。
var DefaultReadonlyTools = []string{
	"Read", "Glob", "Grep", "WebFetch", "WebSearch",
}

// NormalizeReadonlyTools 返回白名单副本；空输入回退默认值。
//
// 总是返回新切片，调用方可以安全修改，不会污染 DefaultReadonlyTools。
func NormalizeReadonlyTools(tools []string) []string {
	if len(tools) == 0 {
		return append([]string(nil), DefaultReadonlyTools...)
	}
	out := make([]string, 0, len(tools))
	for _, name := range tools {
		if name == "" {
			continue
		}
		out = append(out, name)
	}
	if len(out) == 0 {
		return append([]string(nil), DefaultReadonlyTools...)
	}
	return out
}

// NarrowRuleset 把父规则集收窄成「只读白名单 ∩ 父 allow」。
//
// 保留父规则集对只读工具的 allow 判断，避免子代理反过来比父会话更特权
// （例如管理员在 deny 里禁了 Read，子代理也不能读）。末尾显式 `* → deny`，
// 防止父规则集为空时落回默认的 `* → allow`。
func NarrowRuleset(parent agentutils.PermRuleset, readonlyTools []string) agentutils.PermRuleset {
	allowed := NormalizeReadonlyTools(readonlyTools)
	evaluator := agentutils.NewPermEvaluator(parent)
	rules := make(agentutils.PermRuleset, 0, len(allowed)+1)
	for _, name := range allowed {
		if evaluator.Evaluate(name, nil) == agentutils.PermActionAllow {
			rules = append(rules, agentutils.PermRule{
				Permission: name,
				Action:     agentutils.PermActionAllow,
			})
		}
	}
	rules = append(rules, agentutils.PermRule{
		Permission: "*",
		Action:     agentutils.PermActionDeny,
	})
	return rules
}
