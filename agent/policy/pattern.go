package policy

import (
	"encoding/json"
	"fmt"
	"path"
	"strings"

	"gopkg.in/yaml.v3"
)

// PatternElem is one position in the command prefix: either a single token or a set of acceptable
// tokens (such as ["-rf", "-r"] in rule examples).
//
// Two wildcard forms are supported to express "any argument":
//   - "*"          matches any single token;
//   - "mkfs*"      does prefix/wildcard matching via path.Match (python* / of=/dev/*).
type PatternElem struct {
	Alts []string
}

// NewElem builds a single-token position.
func NewElem(tokens ...string) PatternElem {
	return PatternElem{Alts: append([]string(nil), tokens...)}
}

func (e PatternElem) match(token string) bool {
	for _, alt := range e.Alts {
		if alt == token {
			return true
		}
		if alt == "*" {
			// The documented "any single token", including paths that contain /
			return true
		}
		if strings.ContainsAny(alt, "*?[") {
			if ok, err := path.Match(alt, token); err == nil && ok {
				return true
			}
		}
	}
	return false
}

// render returns the form used in logs and the API: a single value as-is, multiple values joined with |.
func (e PatternElem) render() string {
	if len(e.Alts) == 1 {
		return e.Alts[0]
	}
	return "[" + strings.Join(e.Alts, "|") + "]"
}

// MarshalJSON emits a string for a single value and an array for multiple values, matching the input shape.
func (e PatternElem) MarshalJSON() ([]byte, error) {
	if len(e.Alts) == 1 {
		return json.Marshal(e.Alts[0])
	}
	return json.Marshal(e.Alts)
}

// UnmarshalJSON accepts "git" or ["-rf", "-r"].
func (e *PatternElem) UnmarshalJSON(data []byte) error {
	var single string
	if err := json.Unmarshal(data, &single); err == nil {
		if single == "" {
			return fmt.Errorf("policy: pattern must not contain an empty token")
		}
		e.Alts = []string{single}
		return nil
	}
	var multi []string
	if err := json.Unmarshal(data, &multi); err != nil {
		return fmt.Errorf("policy: pattern element must be a string or an array of strings: %w", err)
	}
	return e.setAlts(multi)
}

// UnmarshalYAML accepts "git" or ["-rf", "-r"].
func (e *PatternElem) UnmarshalYAML(node *yaml.Node) error {
	switch node.Kind {
	case yaml.ScalarNode:
		if node.Value == "" {
			return fmt.Errorf("policy: pattern must not contain an empty token")
		}
		e.Alts = []string{node.Value}
		return nil
	case yaml.SequenceNode:
		alts := make([]string, 0, len(node.Content))
		for _, child := range node.Content {
			if child.Kind != yaml.ScalarNode {
				return fmt.Errorf("policy: pattern array may only contain strings")
			}
			alts = append(alts, child.Value)
		}
		return e.setAlts(alts)
	default:
		return fmt.Errorf("policy: pattern element must be a string or an array of strings")
	}
}

// MarshalYAML keeps the same readable shape as JSON.
func (e PatternElem) MarshalYAML() (interface{}, error) {
	if len(e.Alts) == 1 {
		return e.Alts[0], nil
	}
	return e.Alts, nil
}

func (e *PatternElem) setAlts(alts []string) error {
	if len(alts) == 0 {
		return fmt.Errorf("policy: pattern array must not be empty")
	}
	for _, alt := range alts {
		if alt == "" {
			return fmt.Errorf("policy: pattern must not contain an empty token")
		}
	}
	e.Alts = append([]string(nil), alts...)
	return nil
}

// Pattern is a command prefix: matched token by token, allowing extra arguments after the prefix.
type Pattern []PatternElem

// Match reports whether tokens start with this pattern.
func (p Pattern) Match(tokens []string) bool {
	if len(p) == 0 || len(tokens) < len(p) {
		return false
	}
	for i, elem := range p {
		if !elem.match(tokens[i]) {
			return false
		}
	}
	return true
}

// Render returns a readable token list for logs.
func (p Pattern) Render() []string {
	out := make([]string, 0, len(p))
	for _, elem := range p {
		out = append(out, elem.render())
	}
	return out
}

// UnmarshalJSON accepts ["git", "push"] / ["rm", ["-rf", "-r"]].
func (p *Pattern) UnmarshalJSON(data []byte) error {
	var elems []PatternElem
	if err := json.Unmarshal(data, &elems); err != nil {
		return fmt.Errorf("policy: pattern must be an array: %w", err)
	}
	*p = elems
	return nil
}

// UnmarshalYAML shares the same shape as JSON.
func (p *Pattern) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind != yaml.SequenceNode {
		return fmt.Errorf("policy: pattern must be an array")
	}
	elems := make([]PatternElem, 0, len(node.Content))
	for _, child := range node.Content {
		var elem PatternElem
		if err := elem.UnmarshalYAML(child); err != nil {
			return err
		}
		elems = append(elems, elem)
	}
	*p = elems
	return nil
}
