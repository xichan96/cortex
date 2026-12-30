package policy

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strings"
	"sync"

	"gopkg.in/yaml.v3"
)

// Rule is one exec policy rule.
//
// Pattern is a **prefix** of the command argv: the rule only constrains the first few tokens; later arguments are not matched.
// Match / NotMatch are load-time validation examples -- a broken rule fails when loaded instead of
// being discovered only after a dangerous command was approved in production (examples are tests).
type Rule struct {
	ID            string   `json:"id" yaml:"id"`
	Pattern       Pattern  `json:"pattern" yaml:"pattern"`
	Decision      Decision `json:"decision" yaml:"decision"`
	Justification string   `json:"justification,omitempty" yaml:"justification,omitempty"`
	Match         []string `json:"match,omitempty" yaml:"match,omitempty"`
	NotMatch      []string `json:"not_match,omitempty" yaml:"not_match,omitempty"`
	// ArgvRegex is optional: after the Pattern prefix matches, the regex must also match the whole normalized argv
	// (joined by spaces). Used for read-only rules where the prefix is allowed but the argument shape must be tight
	// (for example sed may only print by line range, never with -i / e / w).
	ArgvRegex string `json:"argv_regex,omitempty" yaml:"argv_regex,omitempty"`
	// Source is display-only: builtin (compiled in) / custom (management-side rules).
	Source string `json:"source,omitempty" yaml:"-"`
}

// Ruleset is the root node of a rule file. YAML and JSON share the same shape:
//
//	rules:
//	  - id: git-push
//	    pattern: ["git", "push"]
//	    decision: forbidden
type Ruleset struct {
	Rules []Rule `json:"rules" yaml:"rules"`
}

// Load parses a YAML or JSON rule file. Leading { or [ means JSON, anything else is YAML.
func Load(data []byte) (*Ruleset, error) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return nil, fmt.Errorf("policy: rules content is empty")
	}
	var rs Ruleset
	switch trimmed[0] {
	case '{':
		if err := json.Unmarshal(trimmed, &rs); err != nil {
			return nil, fmt.Errorf("policy: failed to parse JSON rules: %w", err)
		}
	case '[':
		// A top-level array of rules is accepted as well, for tests and one-off scripts.
		if err := json.Unmarshal(trimmed, &rs.Rules); err != nil {
			return nil, fmt.Errorf("policy: failed to parse JSON rule array: %w", err)
		}
	default:
		if err := yaml.Unmarshal(trimmed, &rs); err != nil {
			return nil, fmt.Errorf("policy: failed to parse YAML rules: %w", err)
		}
	}
	if err := rs.Validate(); err != nil {
		return nil, err
	}
	return &rs, nil
}

// LoadFile loads rules from a file.
func LoadFile(path string) (*Ruleset, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("policy: failed to read rule file: %w", err)
	}
	rs, err := Load(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return rs, nil
}

// Validate checks the rules and their match/not_match examples.
func (rs *Ruleset) Validate() error {
	seen := make(map[string]struct{}, len(rs.Rules))
	for i := range rs.Rules {
		r := &rs.Rules[i]
		if strings.TrimSpace(r.ID) == "" {
			return fmt.Errorf("policy: rule #%d is missing an id", i+1)
		}
		if _, ok := seen[r.ID]; ok {
			return fmt.Errorf("policy: duplicate rule id: %s", r.ID)
		}
		seen[r.ID] = struct{}{}

		if len(r.Pattern) == 0 {
			return fmt.Errorf("policy: rule %s has an empty pattern", r.ID)
		}
		for _, elem := range r.Pattern {
			if len(elem.Alts) == 0 {
				return fmt.Errorf("policy: rule %s has an empty pattern element", r.ID)
			}
		}
		if r.Decision < DecisionAllow || r.Decision > DecisionForbidden {
			return fmt.Errorf("policy: rule %s has an invalid decision", r.ID)
		}

		if strings.TrimSpace(r.ArgvRegex) != "" {
			if _, err := regexp.Compile(r.ArgvRegex); err != nil {
				return fmt.Errorf("policy: rule %s has an invalid argv_regex: %w", r.ID, err)
			}
		}

		for j, cmd := range r.Match {
			matched, err := ruleMatchesCommand(r, cmd)
			if err != nil {
				return fmt.Errorf("policy: rule %s match[%d] cannot be parsed: %w", r.ID, j, err)
			}
			if !matched {
				return fmt.Errorf("policy: rule %s match[%d] did not match: %q", r.ID, j, cmd)
			}
		}
		for j, cmd := range r.NotMatch {
			matched, err := ruleMatchesCommand(r, cmd)
			if err != nil {
				return fmt.Errorf("policy: rule %s not_match[%d] cannot be parsed: %w", r.ID, j, err)
			}
			if matched {
				return fmt.Errorf("policy: rule %s not_match[%d] unexpectedly matched: %q", r.ID, j, cmd)
			}
		}
	}
	return nil
}

// ruleMatchesCommand reports whether the rule matches any simple command inside the example command.
func ruleMatchesCommand(r *Rule, cmd string) (bool, error) {
	argvs, err := commandArgvs(cmd)
	if err != nil {
		return false, err
	}
	for _, argv := range argvs {
		if r.matchesArgv(argv) {
			return true, nil
		}
	}
	return false, nil
}

// matchesArgv is the core of rule matching: absolute paths are normalized to their basename (/bin/ls → ls),
// then tokens are compared one by one using prefix semantics.
func (r *Rule) matchesArgv(argv []string) bool {
	if len(argv) == 0 {
		return false
	}
	normalized := make([]string, len(argv))
	copy(normalized, argv)
	normalized[0] = commandBasename(normalized[0])
	if !r.Pattern.Match(normalized) {
		return false
	}
	if strings.TrimSpace(r.ArgvRegex) != "" {
		ok, err := regexp.MatchString(r.ArgvRegex, strings.Join(normalized, " "))
		if err != nil || !ok {
			return false
		}
	}
	return true
}

// defaultRulesYAML holds the default rules (replacing the allowlist + blocklist in approval.go).
// They are written in YAML rather than Go structs so that the rule set itself goes through Load()'s
// parsing and match/not_match validation.
//
//go:embed default_rules.yaml
var defaultRulesYAML string

var (
	defaultOnce  sync.Once
	defaultRules []Rule
	defaultErr   error
)

// DefaultRules returns the built-in rules (parsed once; a parse failure is a code bug, so it panics).
func DefaultRules() []Rule {
	defaultOnce.Do(func() {
		rs, err := Load([]byte(defaultRulesYAML))
		if err != nil {
			defaultErr = err
			return
		}
		for i := range rs.Rules {
			rs.Rules[i].Source = SourceBuiltin
		}
		defaultRules = rs.Rules
	})
	if defaultErr != nil {
		panic("policy: built-in rules are invalid: " + defaultErr.Error())
	}
	return defaultRules
}

// Source values: built-in rules come from code, custom rules come from the management table.
const (
	SourceBuiltin = "builtin"
	SourceCustom  = "custom"
)
