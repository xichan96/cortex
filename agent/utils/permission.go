// permission.go: permission evaluation (allow/deny/ask) for tools and operations.
package utils

import (
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

type PermAction string

const (
	PermActionAllow PermAction = "allow"
	PermActionDeny  PermAction = "deny"
	PermActionAsk   PermAction = "ask"
)

type PermRule struct {
	Permission string                 `json:"permission"`
	Action     PermAction             `json:"action"`
	Pattern    string                 `json:"pattern,omitempty"`
	Extra      map[string]interface{} `json:"extra,omitempty"`
}

type PermRuleset []PermRule

type PermEvaluator struct {
	mu      sync.RWMutex
	Ruleset PermRuleset
}

func NewPermEvaluator(ruleset PermRuleset) *PermEvaluator {
	return &PermEvaluator{Ruleset: ruleset}
}

func (e *PermEvaluator) Evaluate(permission string, input map[string]interface{}) PermAction {
	e.mu.RLock()
	defer e.mu.RUnlock()

	// Specific rules always win over the wildcard, regardless of declaration
	// order. This keeps a configured "*": "allow" from shadowing a later
	// question/plan/edit or tool-specific rule (and keeps mode rules working
	// when they are appended after the wildcard).
	for _, wildcard := range []bool{false, true} {
		for _, rule := range e.Ruleset {
			isWildcard := rule.Permission == "*"
			if isWildcard != wildcard {
				continue
			}
			// Permission names and tool names differ in case across the
			// codebase ("read" rule vs "Read" tool).
			if !isWildcard && !strings.EqualFold(rule.Permission, permission) {
				continue
			}
			if rule.Pattern != "" && input != nil {
				continue
			}
			if action := e.evaluateRule(rule, input); action != "" {
				return action
			}
		}
	}

	if permission == "external_directory" && input != nil {
		if _, ok := input["path"].(string); ok {
			for _, rule := range e.Ruleset {
				if rule.Permission == "external_directory" && rule.Extra != nil {
					if defaultAction, ok := extraAction(rule.Extra["*"]); ok && defaultAction == PermActionAllow {
						return PermActionAsk
					}
				}
			}
		}
	}

	return PermActionDeny
}

// extraSubject returns the path/command an Extra pattern is matched against.
func extraSubject(input map[string]interface{}) string {
	for _, key := range []string{"path", "file_path", "filePath", "command", "pattern"} {
		if value, ok := input[key].(string); ok {
			return value
		}
	}
	return ""
}

// extraAction normalises the two shapes used in Extra maps: plain strings
// (from config parsing) and PermAction values (from DefaultRuleset).
func extraAction(value interface{}) (PermAction, bool) {
	switch v := value.(type) {
	case string:
		return PermAction(v), true
	case PermAction:
		return v, true
	default:
		return "", false
	}
}

// matchExtra matches the most specific glob in Extra against the input
// subject. The "*" entry is a default and is handled by the caller.
func matchExtra(extra map[string]interface{}, input map[string]interface{}) (PermAction, bool) {
	subject := extraSubject(input)
	if subject == "" {
		return "", false
	}
	keys := make([]string, 0, len(extra))
	for key := range extra {
		if key != "*" {
			keys = append(keys, key)
		}
	}
	// Longest pattern first so "*.env.example" beats "*.env.*".
	sort.Slice(keys, func(i, j int) bool {
		if len(keys[i]) != len(keys[j]) {
			return len(keys[i]) > len(keys[j])
		}
		return keys[i] < keys[j]
	})
	for _, key := range keys {
		action, ok := extraAction(extra[key])
		if !ok {
			continue
		}
		for _, candidate := range []string{subject, filepath.Base(subject)} {
			if matched, _ := filepath.Match(key, candidate); matched {
				return action, true
			}
		}
	}
	return "", false
}

func (e *PermEvaluator) evaluateRule(rule PermRule, input map[string]interface{}) PermAction {
	if rule.Extra != nil && input != nil {
		if action, ok := matchExtra(rule.Extra, input); ok {
			return action
		}
	}
	if rule.Action != "" && rule.Pattern == "" {
		return rule.Action
	}
	if rule.Extra != nil && input != nil && rule.Action == "" {
		if defaultAction, ok := extraAction(rule.Extra["*"]); ok {
			return defaultAction
		}
	}
	return ""
}

func (e *PermEvaluator) Merge(other PermRuleset) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.Ruleset = append(e.Ruleset, other...)
}

func PermEvaluate(permission string, name string, ruleset PermRuleset) PermRule {
	for _, rule := range ruleset {
		if strings.EqualFold(rule.Permission, permission) || rule.Permission == "*" {
			if rule.Pattern != "" {
				if matched, _ := filepath.Match(rule.Pattern, name); matched {
					return rule
				}
			} else {
				return rule
			}
		}
	}
	return PermRule{Permission: permission, Action: PermActionDeny}
}

func PermFromConfig(config map[string]interface{}) PermRuleset {
	var ruleset PermRuleset
	var wildcardRule *PermRule
	for perm, val := range config {
		var action PermAction
		var pattern string
		var extra map[string]interface{}

		switch v := val.(type) {
		case string:
			action = PermAction(v)
		case map[string]interface{}:
			for k, v := range v {
				if k == "*" {
					if str, ok := v.(string); ok {
						action = PermAction(str)
					}
				} else if strings.HasPrefix(k, "pattern:") {
					pattern = strings.TrimPrefix(k, "pattern:")
				} else {
					if extra == nil {
						extra = make(map[string]interface{})
					}
					extra[k] = v
				}
			}
		}

		rule := PermRule{
			Permission: perm,
			Action:     action,
			Pattern:    pattern,
			Extra:      extra,
		}
		if perm == "*" {
			wildcardRule = &rule
		} else {
			ruleset = append(ruleset, rule)
		}
	}
	if wildcardRule != nil {
		ruleset = append(ruleset, *wildcardRule)
	}
	return ruleset
}

func PermFromAllowDenyAsk(denied, ask, allowed []string) PermRuleset {
	var rs PermRuleset
	for _, name := range denied {
		rs = append(rs, PermRule{Permission: name, Action: PermActionDeny})
	}
	for _, name := range ask {
		rs = append(rs, PermRule{Permission: name, Action: PermActionAsk})
	}
	for _, name := range allowed {
		rs = append(rs, PermRule{Permission: name, Action: PermActionAllow})
	}
	if len(allowed) > 0 {
		rs = append(rs, PermRule{Permission: "*", Action: PermActionDeny})
	}
	return rs
}

func PermMerge(rulesets ...PermRuleset) PermRuleset {
	var result PermRuleset
	for _, rs := range rulesets {
		result = append(result, rs...)
	}
	return result
}
