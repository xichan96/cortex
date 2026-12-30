package policy

import (
	"encoding/json"
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"
)

// Decision is the severity of a command verdict. Higher values are stricter; merging takes the maximum.
//
//	allow < prompt < forbidden
//
// prompt means "hand it to a human for confirmation": in auto mode with no approver it is treated as
// forbidden (fail-closed); in manual mode it shows an approval card.
type Decision int

const (
	DecisionAllow Decision = iota
	DecisionPrompt
	DecisionForbidden
)

func (d Decision) String() string {
	switch d {
	case DecisionAllow:
		return "allow"
	case DecisionPrompt:
		return "prompt"
	case DecisionForbidden:
		return "forbidden"
	default:
		return fmt.Sprintf("decision(%d)", int(d))
	}
}

// ParseDecision parses allow / prompt / forbidden (case-insensitive).
func ParseDecision(s string) (Decision, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "allow":
		return DecisionAllow, nil
	case "prompt":
		return DecisionPrompt, nil
	case "forbidden":
		return DecisionForbidden, nil
	default:
		return DecisionAllow, fmt.Errorf("policy: unknown decision %q (expected allow/prompt/forbidden)", s)
	}
}

// MaxDecision merges two decisions: the stricter one wins.
func MaxDecision(a, b Decision) Decision {
	if b > a {
		return b
	}
	return a
}

// MarshalJSON keeps decision as a readable string in the API and in persistence.
func (d Decision) MarshalJSON() ([]byte, error) {
	return json.Marshal(d.String())
}

// UnmarshalJSON accepts "allow" / "prompt" / "forbidden".
func (d *Decision) UnmarshalJSON(data []byte) error {
	var s string
	if err := json.Unmarshal(data, &s); err != nil {
		return fmt.Errorf("policy: decision must be a string: %w", err)
	}
	v, err := ParseDecision(s)
	if err != nil {
		return err
	}
	*d = v
	return nil
}

// UnmarshalYAML matches JSON and only accepts strings.
func (d *Decision) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind != yaml.ScalarNode {
		return fmt.Errorf("policy: decision must be a string")
	}
	v, err := ParseDecision(node.Value)
	if err != nil {
		return err
	}
	*d = v
	return nil
}

// MarshalYAML matches JSON and emits a readable string.
func (d Decision) MarshalYAML() (interface{}, error) {
	return d.String(), nil
}
