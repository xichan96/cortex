package policy

import (
	"path/filepath"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// EvalOptions is the evaluation context. WorkspaceDir decides whether a redirect goes outside the workspace;
// when empty only absolute paths are checked (relative paths are treated as inside the workspace).
type EvalOptions struct {
	WorkspaceDir string
	// ScratchDirs are extra writable directories (defaults include /tmp and os.TempDir).
	ScratchDirs []string
}

// RuleHit is one matched rule (shown in logs and the "test command" API).
type RuleHit struct {
	ID            string   `json:"id"`
	Source        string   `json:"source,omitempty"`
	Decision      Decision `json:"decision"`
	Justification string   `json:"justification,omitempty"`
	Pattern       []string `json:"pattern,omitempty"`
}

// Result is the full verdict for one command.
type Result struct {
	// Decision is the final verdict: the strictest among all matched rules and escalations.
	Decision Decision `json:"decision"`
	// Matched holds the matched rules (in first-match order).
	Matched []RuleHit `json:"matched"`
	// Reasons holds escalation reasons beyond matched rules (command substitution, out-of-bounds redirect, no-rule fallback, etc.).
	Reasons []string `json:"reasons"`
	// Commands are the simple command argvs actually evaluated (for debugging).
	Commands []string `json:"commands"`
	// Escalated reports whether an AST escalation rule fired.
	Escalated bool `json:"escalated"`
}

// Summary is a one-line summary for approval logs.
func (r Result) Summary() string {
	parts := []string{"decision=" + r.Decision.String()}
	if len(r.Matched) > 0 {
		ids := make([]string, 0, len(r.Matched))
		for _, hit := range r.Matched {
			ids = append(ids, hit.ID)
		}
		parts = append(parts, "matched="+strings.Join(ids, ","))
	}
	if len(r.Reasons) > 0 {
		parts = append(parts, "reasons="+strings.Join(r.Reasons, "; "))
	}
	return strings.Join(parts, " ")
}

// Engine evaluates a set of rules. Rules are immutable and safe for concurrent use.
type Engine struct {
	rules []Rule
}

// NewEngine builds the evaluator. With empty rules only the fallback applies (unknown command -> prompt).
func NewEngine(rules []Rule) *Engine {
	return &Engine{rules: rules}
}

// Evaluate parses the command and evaluates it against the rules.
func (e *Engine) Evaluate(command string, opts EvalOptions) Result {
	res := Result{Decision: DecisionAllow}
	if strings.TrimSpace(command) == "" {
		res.Decision = DecisionPrompt
		res.Reasons = append(res.Reasons, "empty command")
		return res
	}

	file, err := syntax.NewParser().Parse(strings.NewReader(command), "command")
	if err != nil {
		// If it cannot be parsed the real semantics are unknown: fail-closed.
		res.Decision = DecisionPrompt
		res.Reasons = append(res.Reasons, "shell syntax parse failed: "+err.Error())
		return res
	}

	var sawCommand bool
	var sawRedirect bool
	syntax.Walk(file, func(node syntax.Node) bool {
		switch n := node.(type) {
		case *syntax.CallExpr:
			if e.evalCall(n, &res) {
				sawCommand = true
			}
		case *syntax.CmdSubst:
			if n.Backquotes {
				res.escalate(DecisionPrompt, "backtick command substitution")
			} else {
				res.escalate(DecisionPrompt, "command substitution $()")
			}
		case *syntax.ProcSubst:
			res.escalate(DecisionPrompt, "process substitution <()/()>")
		case *syntax.Redirect:
			sawRedirect = true
			e.evalRedirect(n, opts, &res)
		}
		return true
	})

	// Only variable assignments (FOO=bar) or an empty command: nothing to execute, so allow.
	// With a redirect but no command, the redirect escalation reason is already in Decision.
	if !sawCommand && !sawRedirect && !res.Escalated {
		res.Decision = DecisionAllow
		res.Reasons = append(res.Reasons, "no executable command")
	}
	return res
}

// evalCall evaluates one simple command; reports whether it really is an executable command.
func (e *Engine) evalCall(call *syntax.CallExpr, res *Result) bool {
	argv := make([]string, 0, len(call.Args))
	nameDynamic := false
	for i, word := range call.Args {
		value, ok := wordValue(word)
		if !ok {
			if i == 0 {
				nameDynamic = true
			}
			argv = append(argv, dynamicToken)
			continue
		}
		argv = append(argv, value)
	}
	if len(argv) == 0 {
		// Bare assignment statement (FOO=bar), not an executable command.
		return false
	}
	res.Commands = append(res.Commands, strings.Join(argv, " "))

	if nameDynamic || argv[0] == "" {
		res.escalate(DecisionPrompt, "command name cannot be resolved statically")
		return true
	}

	matched := false
	normalized := make([]string, len(argv))
	copy(normalized, argv)
	normalized[0] = commandBasename(normalized[0])
	for i := range e.rules {
		rule := &e.rules[i]
		if !rule.matchesArgv(normalized) {
			continue
		}
		matched = true
		res.addHit(RuleHit{
			ID:            rule.ID,
			Source:        rule.Source,
			Decision:      rule.Decision,
			Justification: rule.Justification,
			Pattern:       rule.Pattern.Render(),
		})
		res.Decision = MaxDecision(res.Decision, rule.Decision)
	}
	if !matched {
		// fail-closed: a command no rule claims must not be allowed by default.
		res.escalate(DecisionPrompt, "no matching rule; fail-closed approval required: "+argv[0])
	}

	// Sensitive paths: even an allow rule is vetoed (credentials, system keychains, process environment).
	for _, token := range argv {
		if p := sensitivePath(token); p != "" {
			res.escalate(DecisionForbidden, "access to sensitive path: "+p)
		}
		// Direct writes to block devices (dd if=... of=/dev/sda).
		if strings.HasPrefix(strings.ToLower(token), "of=/dev/") {
			res.escalate(DecisionForbidden, "write to block device: "+token)
		}
	}
	return true
}

// evalRedirect holds the redirect escalation rules: writing outside the workspace/temp dirs -> prompt;
// a sensitive target or an unresolvable one -> forbidden/prompt.
func (e *Engine) evalRedirect(redir *syntax.Redirect, opts EvalOptions, res *Result) {
	fdDup := false
	switch redir.Op {
	case syntax.RdrOut, syntax.AppOut, syntax.ClbOut, syntax.RdrAll, syntax.AppAll, syntax.RdrInOut:
	case syntax.DplOut:
		// >&2 / >&1 duplicate an fd and involve no path; >&file is still treated as a file write.
		fdDup = true
	default:
		// Input redirects and here-docs do not write to a path.
		return
	}
	if redir.Word == nil {
		return
	}
	target, ok := wordValue(redir.Word)
	if !ok || target == "" {
		res.escalate(DecisionPrompt, "redirect target cannot be resolved statically")
		return
	}
	if fdDup && isDigits(target) {
		return
	}
	if p := sensitivePath(target); p != "" {
		res.escalate(DecisionForbidden, "redirect to sensitive path: "+p)
		return
	}
	if isSpecialDevice(target) {
		return
	}
	if !filepath.IsAbs(target) {
		// Relative paths are inside the workspace by default (the Bash tool's cwd is the workspace).
		return
	}
	if insideAnyDir(target, opts.workspaceDirs()) {
		return
	}
	res.escalate(DecisionPrompt, "redirect outside the workspace: "+target)
}

// workspaceDirs returns the roots that may be written to.
func (o EvalOptions) workspaceDirs() []string {
	dirs := make([]string, 0, 3+len(o.ScratchDirs))
	if strings.TrimSpace(o.WorkspaceDir) != "" {
		dirs = append(dirs, o.WorkspaceDir)
	}
	dirs = append(dirs, "/tmp", "/private/tmp", "/var/tmp")
	dirs = append(dirs, o.ScratchDirs...)
	return dirs
}

func insideAnyDir(target string, dirs []string) bool {
	cleanTarget := filepath.Clean(target)
	for _, dir := range dirs {
		if strings.TrimSpace(dir) == "" {
			continue
		}
		abs, err := filepath.Abs(dir)
		if err != nil {
			abs = filepath.Clean(dir)
		}
		abs = filepath.Clean(abs)
		if cleanTarget == abs || strings.HasPrefix(cleanTarget, abs+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

func isSpecialDevice(target string) bool {
	switch target {
	case "/dev/null", "/dev/stdout", "/dev/stderr", "/dev/tty":
		return true
	}
	return false
}

// sensitivePath reports which sensitive pattern token hits, or "" when clean.
// The pattern list lives in readonly.go (sensitivePaths) so both the rule
// engine and the legacy read-only gate share one definition.
func sensitivePath(token string) string {
	candidates := []string{token}
	if cleaned := filepath.Clean(token); cleaned != token {
		candidates = append(candidates, cleaned)
	}
	for _, candidate := range candidates {
		lower := strings.ToLower(candidate)
		for _, p := range sensitivePaths {
			if strings.Contains(lower, p) {
				return p
			}
		}
	}
	return ""
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

const dynamicToken = "\x00dynamic"

// wordValue tries to reduce a word to a literal; returns false when it contains dynamic parts such as expansions.
func wordValue(word *syntax.Word) (string, bool) {
	var b strings.Builder
	for _, part := range word.Parts {
		switch p := part.(type) {
		case *syntax.Lit:
			b.WriteString(p.Value)
		case *syntax.SglQuoted:
			b.WriteString(p.Value)
		case *syntax.DblQuoted:
			for _, sub := range p.Parts {
				lit, ok := sub.(*syntax.Lit)
				if !ok {
					return "", false
				}
				b.WriteString(lit.Value)
			}
		default:
			return "", false
		}
	}
	return b.String(), true
}

// commandArgvs parses the command and returns the argv of every simple command (including inside substitutions).
// Used to validate match/not_match examples; segments whose command name cannot be resolved statically are skipped.
func commandArgvs(command string) ([][]string, error) {
	file, err := syntax.NewParser().Parse(strings.NewReader(command), "example")
	if err != nil {
		return nil, err
	}
	var out [][]string
	syntax.Walk(file, func(node syntax.Node) bool {
		call, ok := node.(*syntax.CallExpr)
		if !ok || len(call.Args) == 0 {
			return true
		}
		argv := make([]string, 0, len(call.Args))
		for i, word := range call.Args {
			value, static := wordValue(word)
			if !static {
				if i == 0 {
					return true // command name cannot be determined statically; skip this segment
				}
				value = dynamicToken
			}
			argv = append(argv, value)
		}
		out = append(out, argv)
		return true
	})
	return out, nil
}

// commandBasename normalizes absolute paths to their basename (/bin/ls → ls).
func commandBasename(name string) string {
	if strings.Contains(name, "/") {
		return filepath.Base(name)
	}
	return name
}

// addHit appends a matched rule (each rule is kept only once).
func (r *Result) addHit(hit RuleHit) {
	for _, existing := range r.Matched {
		if existing.ID == hit.ID {
			return
		}
	}
	r.Matched = append(r.Matched, hit)
}

// escalate records an escalation reason and takes the strictest decision.
func (r *Result) escalate(d Decision, reason string) {
	r.Escalated = true
	r.Decision = MaxDecision(r.Decision, d)
	for _, existing := range r.Reasons {
		if existing == reason {
			return
		}
	}
	r.Reasons = append(r.Reasons, reason)
}
