package factory

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/xichan96/cortex/agent/approval"
	"github.com/xichan96/cortex/agent/pipeline"
	"github.com/xichan96/cortex/session/factory/internal/homecfg"
	"github.com/xichan96/cortex/session/permission"
)

// approvalStoreBroker adapts session's ApprovalStore to the transport-neutral
// approval.Broker interface used by the pipeline's authorize stage (design
// §5.2: ChannelBroker / UI bridge). Session routing goes through
// req.SessionID, which the engine stamps per call.
//
// scope is the configured approval_scope: every answer (allow and deny) is
// tagged with it, and Remember is set for the scopes that should persist. The
// zero value means "once". The broker never remembers anything itself; the
// pipeline's BrokerAuthorizer (allow) and rememberingBroker (deny) persist the
// decision.
type approvalStoreBroker struct {
	store   *ApprovalStore
	scopeMu sync.RWMutex
	scope   approval.ApprovalScope
}

// setScope hot-updates the remember scope used for subsequent answers.
func (b *approvalStoreBroker) setScope(scope approval.ApprovalScope) {
	if b == nil {
		return
	}
	b.scopeMu.Lock()
	b.scope = scope
	b.scopeMu.Unlock()
}

// effectiveScope normalizes the configured scope and clamps it to the scopes
// the request actually offers. Request.Scopes is narrowed for high-risk calls
// (§5.6: only once/session), so a persistent configuration cannot leak a
// high-risk approval to disk.
func (b *approvalStoreBroker) effectiveScope(req approval.ApprovalRequest) approval.ApprovalScope {
	b.scopeMu.RLock()
	scope := b.scope
	b.scopeMu.RUnlock()
	if scope == "" {
		scope = approval.ScopeOnce
	}
	if len(req.Scopes) == 0 {
		return scope
	}
	for _, offered := range req.Scopes {
		if offered == scope {
			return scope
		}
	}
	return approval.ScopeOnce
}

// Request implements approval.Broker. A missing store is treated as an
// unavailable broker, which the pipeline turns into a fail-closed block. Store
// errors (no sender, timeout, cancellation) are returned unchanged so the
// pipeline can classify them.
func (b *approvalStoreBroker) Request(ctx context.Context, req approval.ApprovalRequest) (approval.ApprovalResponse, error) {
	if b == nil || b.store == nil {
		return approval.ApprovalResponse{}, approval.ErrApprovalUnavailable
	}
	argsJSON := "{}"
	if len(req.Args) > 0 {
		data, err := json.Marshal(req.Args)
		if err != nil {
			return approval.ApprovalResponse{}, fmt.Errorf("marshal approval arguments for %s: %w", req.ToolName, err)
		}
		argsJSON = string(data)
	}
	approved, reason, err := b.store.RequestApprovalWithReason(ctx, req.SessionID, req.ToolName, argsJSON)
	if err != nil {
		return approval.ApprovalResponse{}, err
	}
	scope := b.effectiveScope(req)
	if approved {
		return approval.ApprovalResponse{
			Decision: approval.ActionAllow,
			Scope:    scope,
			Remember: scope.Rememberable(),
		}, nil
	}
	if reason == "" {
		reason = "approval denied"
	}
	return approval.ApprovalResponse{
		Decision: approval.ActionDeny,
		Scope:    scope,
		Remember: scope.Rememberable(),
		Reason:   reason,
	}, nil
}

// rememberingBroker persists denied decisions. BrokerAuthorizer already stores
// approved rememberable responses; a denied response must be remembered too so
// a remembered deny blocks subsequent calls without asking again. Persistence
// failures are ignored: the decision itself is already final.
type rememberingBroker struct {
	inner approval.Broker
	store *approval.ScopeStore
}

// Request implements approval.Broker.
func (b *rememberingBroker) Request(ctx context.Context, req approval.ApprovalRequest) (approval.ApprovalResponse, error) {
	if b == nil || b.inner == nil {
		return approval.ApprovalResponse{}, approval.ErrApprovalUnavailable
	}
	resp, err := b.inner.Request(ctx, req)
	if err != nil {
		return resp, err
	}
	if !resp.Allowed() && resp.Remember && b.store != nil {
		_ = b.store.Remember(req, resp)
	}
	return resp, nil
}

// approvalRule derives the remembered-permission pattern for a call. The store
// key is (tool, pattern), so the pattern covers only the argument that makes
// the decision reusable: the first two words of a shell command ("git push"),
// or the cleaned path of a file tool. Everything else is "*" (the whole tool).
func approvalRule(c *pipeline.Call) string {
	if c == nil || len(c.Args) == 0 {
		return "*"
	}
	switch c.Name {
	case "Bash", "execute_command", "command":
		if cmd := stringArg(c.Args, "command"); cmd != "" {
			return commandPattern(cmd)
		}
	case "Write", "Edit", "Read", "file":
		if p := stringArg(c.Args, "path", "file_path", "filepath"); p != "" {
			return filepath.Clean(p)
		}
	}
	return "*"
}

func stringArg(args map[string]any, keys ...string) string {
	for _, key := range keys {
		if v, ok := args[key].(string); ok && v != "" {
			return v
		}
	}
	return ""
}

// commandPattern keeps at most the first two whitespace-separated words so
// "git push origin main" and "git push --force" share one remembered decision.
func commandPattern(cmd string) string {
	fields := strings.Fields(cmd)
	switch len(fields) {
	case 0:
		return "*"
	case 1:
		return fields[0]
	default:
		return fields[0] + " " + fields[1]
	}
}

// newApprovalScopeStore builds the remembered-permission stores for pipeline
// approval mode (§5.5):
//
//	session   → in-memory, per factory process
//	workspace → <cwd>/.cortex/permissions.json, only when the project is trusted
//	always    → ~/.cortex/permissions.json
//
// os.UserHomeDir is authoritative for "always"; when it fails and a home layout
// is configured, the parent of the home root is used instead. A nil store means
// that scope cannot be remembered (Remember returns ErrStoreUnavailable, which
// callers ignore).
func newApprovalScopeStore(home *homecfg.Env) *approval.ScopeStore {
	// Session decisions are namespaced by session: one factory serves many
	// concurrent sessions, so a plain MemoryStore would leak a "session"
	// approval granted in one session into every other session.
	session := approval.NewSessionMemoryStore()

	var workspace approval.Store
	if home.Trusted() && home.CWD() != "" {
		workspace = approval.NewFileStore(approval.WorkspacePermissionsPath(home.CWD()))
	}

	var always approval.Store
	if userHome, err := os.UserHomeDir(); err == nil && userHome != "" {
		always = approval.NewFileStore(approval.UserPermissionsPath(userHome))
	} else if home.Root() != "" {
		always = approval.NewFileStore(approval.UserPermissionsPath(filepath.Dir(home.Root())))
	}

	return approval.NewScopeStore(session, workspace, always)
}

// permissionAuthorizer is the pipeline authorizer used when
// ToolPipeline.Authorizer == "approval". It evaluates the same ruleset as the
// session tool filter (sessionFactory.permissionRuleset), so the pipeline gate and
// the tool-exposure filter cannot drift apart:
//
//	allow -> continue
//	deny  -> block ("denied by permission: <tool>")
//	ask   -> ask the approval broker (BrokerAuthorizer, with timeout)
type permissionAuthorizer struct {
	evaluator *permission.Evaluator
	broker    approval.Broker
	timeout   time.Duration
	// store holds remembered decisions (session/workspace/always). Nil means
	// nothing is remembered and no lookup happens.
	store *approval.ScopeStore
	// grants holds allowed-tools pre-approvals from loaded skills. Nil means
	// pre-approval is disabled.
	grants *skillGrantStore
	// scopes are offered to the broker; nil means approval.AllScopes.
	// scopesMu guards runtime updates from the host (SetApprovalScope), which
	// can happen while a turn is in flight.
	scopesMu sync.RWMutex
	scopes   []approval.ApprovalScope
	// rule names the remembered pattern. Nil means the whole tool ("*").
	rule func(c *pipeline.Call) string
	// commandPolicy is the optional host-injected Bash classifier. It runs
	// inside this authorizer so the pipeline stays the single approval gate:
	// deny blocks, ask routes to the same broker, allow keeps the ruleset's
	// action. nil disables it.
	commandPolicy CommandPolicy
	// sessionToolPolicy resolves a per-session ruleset (WithSessionToolPolicy).
	// nil keeps evaluator, the construction-time Config snapshot, for every
	// session: the old path takes no lock and allocates nothing.
	sessionToolPolicy SessionToolPolicyProvider
	// policyMu guards policyEvaluators. It is a leaf lock: host providers run
	// outside it. A provider returning nil caches evaluator (the
	// construction-time Config snapshot), so cached nil only ever means the
	// authorizer itself has no evaluator and must fail closed.
	policyMu         sync.RWMutex
	policyEvaluators map[string]*permission.Evaluator
}

// setSessionToolPolicy installs (or clears) the per-session policy resolver and
// drops any cached evaluators. Called at factory-option time, before sessions
// can issue calls.
func (a *permissionAuthorizer) setSessionToolPolicy(provider SessionToolPolicyProvider) {
	if a == nil {
		return
	}
	a.policyMu.Lock()
	a.sessionToolPolicy = provider
	a.policyEvaluators = nil
	a.policyMu.Unlock()
}

// evaluatorFor returns the evaluator for one session. Without a provider it
// returns the construction-time evaluator directly, so the legacy path is
// unchanged. With a provider the resolved policy is cached per session; the
// host provider is invoked without holding policyMu.
func (a *permissionAuthorizer) evaluatorFor(sessionID string) *permission.Evaluator {
	if a == nil {
		return nil
	}
	if a.sessionToolPolicy == nil {
		return a.evaluator
	}

	a.policyMu.RLock()
	evaluator, ok := a.policyEvaluators[sessionID]
	a.policyMu.RUnlock()
	if ok {
		return evaluator
	}

	// Resolve outside the lock: providers are host code and may be slow or
	// re-enter the factory. Concurrent calls for the same session may both
	// resolve; the first cached result wins. A nil policy falls back to the
	// construction-time Config evaluator.
	resolved := a.evaluator
	if policy := a.sessionToolPolicy(sessionID); policy != nil {
		resolved = permission.NewEvaluator(policy.ruleset())
	}

	a.policyMu.Lock()
	if cached, ok := a.policyEvaluators[sessionID]; ok {
		a.policyMu.Unlock()
		return cached
	}
	if a.policyEvaluators == nil {
		a.policyEvaluators = make(map[string]*permission.Evaluator)
	}
	a.policyEvaluators[sessionID] = resolved
	a.policyMu.Unlock()
	return resolved
}

// forgetSessionToolPolicy drops the cached evaluator for a closed session (and
// resets the cache wholesale for CloseAll/Shutdown).
func (a *permissionAuthorizer) forgetSessionToolPolicy(sessionID string) {
	if a == nil || a.sessionToolPolicy == nil {
		return
	}
	a.policyMu.Lock()
	delete(a.policyEvaluators, sessionID)
	a.policyMu.Unlock()
}

func (a *permissionAuthorizer) forgetAllSessionToolPolicies() {
	if a == nil || a.sessionToolPolicy == nil {
		return
	}
	a.policyMu.Lock()
	a.policyEvaluators = nil
	a.policyMu.Unlock()
}

// setScopes hot-updates the scopes offered to the broker.
func (a *permissionAuthorizer) setScopes(scopes []approval.ApprovalScope) {
	if a == nil {
		return
	}
	a.scopesMu.Lock()
	a.scopes = scopes
	a.scopesMu.Unlock()
}

// offeredScopes returns a copy of the currently offered scopes. A copy keeps
// BrokerAuthorizer from reading a slice the host may replace concurrently.
func (a *permissionAuthorizer) offeredScopes() []approval.ApprovalScope {
	if a == nil {
		return nil
	}
	a.scopesMu.RLock()
	defer a.scopesMu.RUnlock()
	if a.scopes == nil {
		return nil
	}
	out := make([]approval.ApprovalScope, len(a.scopes))
	copy(out, a.scopes)
	return out
}

// SetApprovalScope hot-updates the approval scope offered for "ask"
// decisions (once/session/workspace/always) without rebuilding the factory.
// Both the scopes offered to the broker and the scope the store broker tags
// answers with are updated, so a "session" answer is remembered for the rest
// of that session. Hosts call it when the approval settings change at runtime.
//
// A factory whose pipeline is not in approval mode ignores the call. An empty
// scope means once; an unknown scope is rejected.
func (f *sessionFactory) SetApprovalScope(scope string) error {
	raw := strings.TrimSpace(scope)
	if raw == "" {
		raw = string(approval.ScopeOnce)
	}
	s := approval.ApprovalScope(raw)
	if !s.IsValid() {
		return fmt.Errorf("invalid approval scope %q", scope)
	}
	if f == nil || f.approvalAuthorizer == nil {
		return nil
	}
	f.approvalAuthorizer.setScopes([]approval.ApprovalScope{s})
	if sb, ok := f.storeBroker.(*approvalStoreBroker); ok {
		sb.setScope(s)
	}
	return nil
}

// forgetSessionApprovals drops session-scoped decisions when a session ends so
// a long-lived factory does not accumulate them.
func (f *sessionFactory) forgetSessionApprovals(sessionID string) {
	auth := f.approvalAuthorizer
	if auth == nil || auth.store == nil || sessionID == "" {
		return
	}
	if scoped, ok := auth.store.Session.(approval.SessionScopedStore); ok {
		scoped.ForgetSession(sessionID)
	}
}

// Authorize implements pipeline.Authorizer.
func (a *permissionAuthorizer) Authorize(ctx context.Context, c *pipeline.Call) (pipeline.Decision, error) {
	name, sessionID := "", ""
	if c != nil {
		name = c.Name
		sessionID = c.SessionID
	}
	if a == nil {
		return pipeline.Block("denied by permission: " + name), nil
	}
	// Resolve by SessionID when a per-session policy provider is installed.
	// Without one this is the construction-time snapshot: no lock, no
	// allocation, exactly the old path.
	evaluator := a.evaluatorFor(sessionID)
	if evaluator == nil {
		return pipeline.Block("denied by permission: " + name), nil
	}
	// Evaluate by tool name, exactly like CreateSession's expose/deny filter.
	// Argument-level checks (workspace paths, .env reads) stay with the path
	// approval wrappers so both gates agree.
	action := evaluator.Evaluate(name, nil)
	// A tool-name deny is final: the command policy cannot relax it.
	if action == permission.ActionDeny {
		return pipeline.Block("denied by permission: " + name), nil
	}
	// Command policy adds the parameter-level decision a tool-name ruleset
	// cannot express. It can deny or escalate (allow -> ask); it never relaxes
	// an existing ask, and the deny above already short-circuited.
	policyAsked := false
	if decision, reason, ok := a.checkCommand(ctx, c); ok {
		switch decision {
		case CommandDeny:
			return pipeline.Block("command denied by policy: " + commandPolicyReason(reason)), nil
		case CommandAsk:
			// A parameter-level ask must reach a human. Skill grants are
			// tool-level pre-approvals, so they are not allowed to downgrade it
			// back to allow (see the grants check below).
			policyAsked = true
			if action == permission.ActionAllow {
				action = permission.ActionAsk
			}
		case CommandAllow:
			// Keep the ruleset's action: allow stays allow, ask still prompts.
		default:
			return pipeline.Block(fmt.Sprintf("command policy returned unknown decision %q", decision)), nil
		}
	}
	// A loaded skill's allowed-tools pre-approves only the tool-name "ask"
	// bucket; an explicit deny still wins (handled above) and a parameter-level
	// ask from the command policy is never covered by a tool-level grant.
	if action == permission.ActionAsk && !policyAsked && a.grants != nil && a.grants.Allowed(sessionID, name) {
		return pipeline.Continue(), nil
	}
	switch action {
	case permission.ActionAllow:
		return pipeline.Continue(), nil
	case permission.ActionAsk:
		broker := a.broker
		if a.store != nil {
			// BrokerAuthorizer persists allow decisions; remember deny in the
			// adapter so a remembered deny is honored on later calls too.
			broker = &rememberingBroker{inner: broker, store: a.store}
		}
		return pipeline.BrokerAuthorizer{
			Broker:  broker,
			Scopes:  a.offeredScopes(),
			Timeout: a.timeout,
			Rule:    a.rule,
			Store:   a.store,
		}.Authorize(ctx, c)
	default:
		return pipeline.Block("denied by permission: " + name), nil
	}
}

// checkCommand consults the optional CommandPolicy for a command tool call.
// ok is false when no policy is installed, the call is not a command tool, or
// it carries no command; those cases leave the ruleset's action untouched.
func (a *permissionAuthorizer) checkCommand(ctx context.Context, c *pipeline.Call) (CommandDecision, string, bool) {
	if a == nil || a.commandPolicy == nil {
		return "", "", false
	}
	command, ok := commandFromCall(c)
	if !ok {
		return "", "", false
	}
	decision, reason := a.commandPolicy.Check(ctx, c.SessionID, command)
	return normalizeCommandDecision(decision), reason, true
}

// bridgeBroker adapts a host-provided approval.Bridge to the transport-neutral
// approval.Broker interface used by the pipeline's authorize stage (design
// §5.4: TUI/Web only implement the bridge, never call ApprovalStore directly).
//
// The bridge request carries the tool call identity (ID is the pipeline call /
// tool-call ID), the routing context (session and turn), the tool name as the
// UI title, and the arguments as JSON. The bridge response is rendered with the
// approval bridge's semantics:
//
//	Approved            -> allow
//	Cancelled / !Approved -> deny (a decision, not an error)
//	Error               -> returned unchanged, so the pipeline stays fail-closed
//
// Transport failures (ctx cancellation, bridge timeout, closed bridge) are
// returned unchanged for the same reason; this broker never falls back to
// another channel, because a broken UI bridge must not silently prompt through
// a different transport or auto-approve.
type bridgeBroker struct {
	bridge approval.Bridge
}

// Request implements approval.Broker.
func (b *bridgeBroker) Request(ctx context.Context, req approval.ApprovalRequest) (approval.ApprovalResponse, error) {
	if b == nil || b.bridge == nil {
		return approval.ApprovalResponse{}, approval.ErrApprovalUnavailable
	}

	payload := json.RawMessage("{}")
	if len(req.Args) > 0 {
		data, err := json.Marshal(req.Args)
		if err != nil {
			// A non-marshalable argument map means the UI cannot render the
			// request; return the error rather than asking with a lossy payload.
			return approval.ApprovalResponse{}, fmt.Errorf("marshal approval arguments for %s: %w", req.ToolName, err)
		}
		payload = data
	}

	resp, err := b.bridge.Request(ctx, approval.BridgeRequest{
		Kind:      approval.KindApproval,
		ID:        req.ID,
		SessionID: req.SessionID,
		TurnID:    req.TurnID,
		Title:     req.ToolName,
		Payload:   payload,
		Timeout:   req.Timeout,
	})
	if err != nil {
		return approval.ApprovalResponse{}, err
	}
	if resp.Error != "" {
		return approval.ApprovalResponse{}, fmt.Errorf("approval bridge error for %s: %s", req.ToolName, resp.Error)
	}
	if resp.Cancelled {
		return approval.ApprovalResponse{
			Decision: approval.ActionDeny,
			Scope:    approval.ScopeOnce,
			Reason:   "approval cancelled",
		}, nil
	}
	if !resp.Approved {
		return approval.ApprovalResponse{
			Decision: approval.ActionDeny,
			Scope:    approval.ScopeOnce,
			Reason:   "approval denied",
		}, nil
	}
	// The generic bridge response has no scope/remember fields (those live in
	// Value for kind-specific payloads), so bridge-granted approvals are never
	// persisted by this broker. Remembered decisions already stored by the
	// pipeline are still honored before the broker is consulted.
	return approval.ApprovalResponse{
		Decision: approval.ActionAllow,
		Scope:    approval.ScopeOnce,
	}, nil
}
