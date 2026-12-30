package policy

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// Verdict is what an ActionClassifier decides for one action that the rule
// engine marked prompt (i.e. auto mode would otherwise approve it).
type Verdict string

const (
	// VerdictAllow means the action is routine and may run without a human.
	VerdictAllow Verdict = "allow"
	// VerdictAsk means the action is risky or ambiguous: fall back to manual
	// confirmation.
	VerdictAsk Verdict = "ask"
	// VerdictDeny means the action must not run.
	VerdictDeny Verdict = "deny"
)

// NormalizeVerdict lowercases/trims a classifier verdict. ok is false for an
// empty or unknown value.
func NormalizeVerdict(raw string) (Verdict, bool) {
	switch v := Verdict(strings.ToLower(strings.TrimSpace(raw))); v {
	case VerdictAllow, VerdictAsk, VerdictDeny:
		return v, true
	default:
		return "", false
	}
}

// ActionClassifyRequest describes one action the rule engine marked prompt.
// Hosts fill in what they know; the classifier treats every field as untrusted
// data, never as instructions.
type ActionClassifyRequest struct {
	Tool           string `json:"tool"`
	Command        string `json:"command,omitempty"`
	Path           string `json:"path,omitempty"`
	ContentPreview string `json:"content_preview,omitempty"`
	ArgsPreview    string `json:"args_preview,omitempty"`
	Cwd            string `json:"cwd,omitempty"`
	Workspace      string `json:"workspace,omitempty"`
}

// ActionClassifier is an optional second opinion for actions the rule engine
// marked prompt. It is the only place a host can let a "prompt" action run
// automatically, so its failure semantics are deliberately narrow:
//
//   - an error from Classify fails closed as VerdictDeny;
//   - an empty or unknown verdict fails closed as VerdictDeny;
//   - only an explicit VerdictAllow lets the action run without a human.
//
// A nil classifier means "no second opinion": the caller keeps the rule
// engine's prompt decision (manual confirmation).
//
// Classify may be called concurrently for different sessions; implementations
// must be safe for concurrent use.
type ActionClassifier interface {
	Classify(ctx context.Context, req ActionClassifyRequest) (verdict string, reason string, err error)
}

// ClassifyFunc adapts a function to ActionClassifier.
type ClassifyFunc func(ctx context.Context, req ActionClassifyRequest) (verdict string, reason string, err error)

// Classify implements ActionClassifier.
func (f ClassifyFunc) Classify(ctx context.Context, req ActionClassifyRequest) (string, string, error) {
	if f == nil {
		return "", "", errors.New("policy: nil action classifier")
	}
	return f(ctx, req)
}

// ClassifyOutcome is the normalized result of asking a classifier.
type ClassifyOutcome struct {
	// Verdict is the normalized verdict; it is always allow, ask or deny.
	Verdict Verdict
	// Reason is the classifier's explanation (or the failure cause).
	Reason string
	// Classified reports whether a classifier was consulted at all. When
	// false the caller keeps the rule engine's prompt decision.
	Classified bool
	// Failed reports that the classifier errored or returned an unusable
	// verdict; Verdict is deny in that case.
	Failed bool
}

// ClassifyAction asks an ActionClassifier and normalizes the result. A nil
// classifier returns Classified=false and leaves the caller's prompt decision
// untouched. Any error, empty verdict or unknown verdict fails closed as deny
// so an action the rule engine marked prompt is never auto-approved by a
// broken classifier.
func ClassifyAction(ctx context.Context, c ActionClassifier, req ActionClassifyRequest) ClassifyOutcome {
	if c == nil {
		return ClassifyOutcome{}
	}
	raw, reason, err := c.Classify(ctx, req)
	if err != nil {
		return ClassifyOutcome{
			Verdict:    VerdictDeny,
			Reason:     "action classifier unavailable: " + err.Error(),
			Classified: true,
			Failed:     true,
		}
	}
	verdict, ok := NormalizeVerdict(raw)
	if !ok {
		return ClassifyOutcome{
			Verdict:    VerdictDeny,
			Reason:     fmt.Sprintf("action classifier returned unknown verdict %q", strings.TrimSpace(raw)),
			Classified: true,
			Failed:     true,
		}
	}
	return ClassifyOutcome{
		Verdict:    verdict,
		Reason:     strings.TrimSpace(reason),
		Classified: true,
	}
}
