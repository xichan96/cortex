package pipeline

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xichan96/cortex/agent/approval"
	"github.com/xichan96/cortex/agent/types"
)

func TestLimitsNormalization(t *testing.T) {
	p := New(Config{Authorizer: AllowAllAuthorizer{}, Limits: Limits{MaxConcurrent: 100, Retries: -3}})
	got := p.Limits()
	if got.MaxConcurrent != maxConcurrentCeiling {
		t.Fatalf("MaxConcurrent = %d, want %d", got.MaxConcurrent, maxConcurrentCeiling)
	}
	if got.Retries != 0 {
		t.Fatalf("Retries = %d, want 0", got.Retries)
	}

	def := New(Config{}).Limits()
	if def.MaxConcurrent < defaultConcurrencyFloor || def.MaxConcurrent > maxConcurrentCeiling {
		t.Fatalf("default MaxConcurrent = %d, want [%d,%d]", def.MaxConcurrent, defaultConcurrencyFloor, maxConcurrentCeiling)
	}

	if got := New(Config{Limits: Limits{MaxConcurrent: 2}}).Limits().MaxConcurrent; got != 2 {
		t.Fatalf("explicit MaxConcurrent = %d, want 2", got)
	}
}

func TestNormalizeOutputVariants(t *testing.T) {
	part := types.TextPart{Text: "p"}
	cases := []struct {
		name  string
		in    any
		check func(t *testing.T, r *Result)
	}{
		{"nil", nil, func(t *testing.T, r *Result) {
			if r == nil || len(r.Content) != 0 || r.IsError {
				t.Fatalf("r = %+v", r)
			}
		}},
		{"nil result pointer", (*Result)(nil), func(t *testing.T, r *Result) {
			if r == nil || len(r.Content) != 0 {
				t.Fatalf("r = %+v", r)
			}
		}},
		{"result pointer", &Result{Content: []types.MessagePart{part}}, func(t *testing.T, r *Result) {
			if r.Text() != "p" {
				t.Fatalf("text = %q", r.Text())
			}
		}},
		{"result value", Result{Content: []types.MessagePart{part}}, func(t *testing.T, r *Result) {
			if r.Text() != "p" {
				t.Fatalf("text = %q", r.Text())
			}
		}},
		{"parts slice", []types.MessagePart{part}, func(t *testing.T, r *Result) {
			if len(r.Content) != 1 || r.Text() != "p" {
				t.Fatalf("r = %+v", r)
			}
		}},
		{"single part", part, func(t *testing.T, r *Result) {
			if len(r.Content) != 1 || r.Text() != "p" {
				t.Fatalf("r = %+v", r)
			}
		}},
		{"string", "hello", func(t *testing.T, r *Result) {
			if r.Text() != "hello" {
				t.Fatalf("text = %q", r.Text())
			}
		}},
		{"map", map[string]any{"content": "mapped"}, func(t *testing.T, r *Result) {
			if r.Text() != "mapped" {
				t.Fatalf("text = %q", r.Text())
			}
		}},
		{"bytes", []byte("bytes"), func(t *testing.T, r *Result) {
			if r.Text() != "bytes" {
				t.Fatalf("text = %q", r.Text())
			}
		}},
		{"default json", 42, func(t *testing.T, r *Result) {
			if r.Text() != "42" {
				t.Fatalf("text = %q", r.Text())
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tc.check(t, normalizeOutput(tc.in))
		})
	}
}

func TestResultFromMapFields(t *testing.T) {
	r := resultFromMap(map[string]any{
		"content":    []any{"a", map[string]any{"text": "b"}},
		"details":    map[string]any{"k": "v"},
		"isError":    true,
		"terminate":  true,
		"structured": map[string]any{"answer": 42},
	})
	if r.Text() != "ab" {
		t.Fatalf("text = %q, want ab", r.Text())
	}
	if !r.IsError || !r.Terminate {
		t.Fatalf("flags = isError:%v terminate:%v", r.IsError, r.Terminate)
	}
	if r.Details == nil {
		t.Fatal("details dropped")
	}
	var structured map[string]any
	if err := json.Unmarshal(r.Structured, &structured); err != nil || structured["answer"] != float64(42) {
		t.Fatalf("structured = %s (%v)", r.Structured, err)
	}

	// is_error is the snake_case alias; the later key wins.
	r = resultFromMap(map[string]any{"isError": true, "is_error": false})
	if r.IsError {
		t.Fatal("is_error must override isError")
	}

	// No content: the whole map is stringified into one text part.
	r = resultFromMap(map[string]any{"only": "fields"})
	if !strings.Contains(r.Text(), `"only"`) {
		t.Fatalf("fallback text = %q", r.Text())
	}

	// An unmarshalable structured value is ignored rather than failing.
	r = resultFromMap(map[string]any{"structured": func() {}})
	if r.Structured != nil {
		t.Fatalf("structured = %s, want nil", r.Structured)
	}
}

func TestContentPartsVariants(t *testing.T) {
	if got := contentParts(""); got != nil {
		t.Fatalf("empty string = %#v", got)
	}
	if got := contentParts("x"); len(got) != 1 || got[0].(types.TextPart).Text != "x" {
		t.Fatalf("string = %#v", got)
	}
	if got := contentParts(map[string]any{"text": "t"}); len(got) != 1 || got[0].(types.TextPart).Text != "t" {
		t.Fatalf("map text = %#v", got)
	}
	if got := contentParts(map[string]any{"nope": "t"}); got != nil {
		t.Fatalf("map without text = %#v", got)
	}
	got := contentParts([]any{"a", []any{"b"}, map[string]any{"text": "c"}, 7})
	if len(got) != 4 {
		t.Fatalf("nested list = %#v", got)
	}
	if got[3].(types.TextPart).Text != "7" {
		t.Fatalf("default part = %#v", got[3])
	}
}

func TestStringify(t *testing.T) {
	if got := stringify("s"); got != "s" {
		t.Fatalf("string = %q", got)
	}
	if got := stringify(map[string]any{"a": 1}); got != `{"a":1}` {
		t.Fatalf("map = %q", got)
	}
	if got := stringify(make(chan int)); got == "" {
		t.Fatal("unmarshalable value produced empty text")
	}
}

func TestDecisionResultVariants(t *testing.T) {
	p := &Pipeline{}

	c := &Call{}
	if r, revalidate := p.decisionResult(c, Continue(), false); r != nil || revalidate {
		t.Fatalf("continue = %+v/%v", r, revalidate)
	}

	if r, revalidate := p.decisionResult(c, Decision{Action: ActionContinue, Args: map[string]any{"x": 1}}, false); r != nil || !revalidate {
		t.Fatalf("continue+args = %+v/%v", r, revalidate)
	}
	if c.Args["x"] != 1 {
		t.Fatalf("args not rewritten: %#v", c.Args)
	}

	r, _ := p.decisionResult(c, Decision{Action: ActionBlock}, true)
	if !r.IsError || r.Text() != "blocked by policy: blocked" {
		t.Fatalf("block = %q", r.Text())
	}
	r, _ = p.decisionResult(c, Decision{Action: ActionBlock, Reason: "no", Terminate: true}, false)
	if r.Text() != "no" || !r.Terminate {
		t.Fatalf("block terminate = %+v", r)
	}

	r, _ = p.decisionResult(c, Decision{Action: ActionReplace}, false)
	if !r.IsError || r.Text() != "replace decision without a result" {
		t.Fatalf("replace nil = %q", r.Text())
	}
	replacement := &Result{Content: []types.MessagePart{types.TextPart{Text: "r"}}}
	r, _ = p.decisionResult(c, Decision{Action: ActionReplace, Result: replacement, Terminate: true}, false)
	if r != replacement || !r.Terminate {
		t.Fatalf("replace = %+v", r)
	}

	r, _ = p.decisionResult(c, Decision{Action: Action(99)}, false)
	if !r.IsError || !strings.Contains(r.Text(), "unknown stage action 99") {
		t.Fatalf("unknown action = %q", r.Text())
	}
}

func TestResultHelpers(t *testing.T) {
	var nilResult *Result
	if nilResult.Text() != "" {
		t.Fatal("nil result text must be empty")
	}
	nilResult.AppendText("ignored") // must not panic

	r := TextResult("a")
	r.AppendText("b")
	if r.Text() != "ab" {
		t.Fatalf("text = %q", r.Text())
	}

	if d := Continue(); d.Action != ActionContinue {
		t.Fatalf("Continue = %+v", d)
	}
	if d := Block("why"); d.Action != ActionBlock || d.Reason != "why" {
		t.Fatalf("Block = %+v", d)
	}
	if d := Replace(r); d.Action != ActionReplace || d.Result != r {
		t.Fatalf("Replace = %+v", d)
	}
}

func TestValidationWithoutTool(t *testing.T) {
	ctx := context.Background()
	if err := (SchemaValidator{}).Validate(ctx, nil); err != nil {
		t.Fatalf("nil call: %v", err)
	}
	if err := (SchemaValidator{}).Validate(ctx, &Call{}); err != nil {
		t.Fatalf("nil tool: %v", err)
	}
	var p Pipeline
	if blocked, err := p.validate(ctx, &Call{}); blocked != nil || err != nil {
		t.Fatalf("nil validator = %+v/%v", blocked, err)
	}
}

func TestExecuteWithCancelledContext(t *testing.T) {
	tool := newTool("t", func(ctx context.Context, _ map[string]interface{}) (interface{}, error) {
		t.Fatal("executor must not run with a cancelled context")
		return nil, nil
	})
	p := newTestPipeline(t, Config{})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r, err := p.ExecuteOne(ctx, testCall("c1", "t", tool, nil))
	if err != nil {
		t.Fatalf("unexpected fatal: %v", err)
	}
	if !r.IsError || !strings.Contains(r.Text(), "context canceled") {
		t.Fatalf("result = %q", r.Text())
	}
}

func TestExecuteBatchWithBlockedAndSequential(t *testing.T) {
	denied := newTool("denied", func(context.Context, map[string]interface{}) (interface{}, error) {
		t.Fatal("denied tool must not execute")
		return nil, nil
	})
	seq := &modeTool{mockTool: newTool("seq", nil), mode: types.ExecutionModeSequential}

	p := newTestPipeline(t, Config{Authorizer: AuthorizerFunc(func(_ context.Context, c *Call) (Decision, error) {
		if c.Name == "denied" {
			return Block("no"), nil
		}
		return Continue(), nil
	})})
	calls := []*Call{
		testCall("c1", "denied", denied, nil),
		testCall("c2", "seq", seq, nil),
	}
	results, err := p.ExecuteBatch(context.Background(), calls)
	if err != nil {
		t.Fatalf("unexpected fatal: %v", err)
	}
	if len(results) != 2 || !results[0].IsError || results[1].IsError {
		t.Fatalf("results = %+v", results)
	}
}

func TestExecuteBatchEmpty(t *testing.T) {
	p := newTestPipeline(t, Config{})
	results, err := p.ExecuteBatch(context.Background(), nil)
	if err != nil || len(results) != 0 {
		t.Fatalf("results=%v err=%v", results, err)
	}
}

func TestAbortedResultWithoutCause(t *testing.T) {
	r := abortedResult(nil, nil)
	if !r.IsError || r.Text() != "Operation aborted" {
		t.Fatalf("r = %+v", r)
	}
	details, _ := r.Details.(map[string]any)
	if _, has := details["callId"]; has {
		t.Fatalf("nil call produced callId: %#v", details)
	}
	if _, has := details["cause"]; has {
		t.Fatalf("nil cause produced detail: %#v", details)
	}
}

func TestBrokerAuthorizerRememberedDeny(t *testing.T) {
	store := approval.NewScopeStore(approval.NewMemoryStore(), nil, nil)
	req := approval.ApprovalRequest{SessionID: "s1", ToolName: "t"}
	if err := store.Remember(req, approval.ApprovalResponse{
		Decision: approval.ActionDeny,
		Scope:    approval.ScopeSession,
		Remember: true,
	}); err != nil {
		t.Fatalf("Remember: %v", err)
	}

	p := newTestPipeline(t, Config{Authorizer: BrokerAuthorizer{
		Broker: approval.AllowBroker{},
		Store:  store,
	}})
	r, err := p.ExecuteOne(context.Background(), testCall("c1", "t", newTool("t", nil), nil))
	if err != nil {
		t.Fatalf("unexpected fatal: %v", err)
	}
	if !r.IsError || r.Text() != "blocked by policy: remembered deny for t" {
		t.Fatalf("result = %q", r.Text())
	}
}

func TestDirSpillWriterErrors(t *testing.T) {
	if _, err := (DirSpillWriter{}).Spill(context.Background(), &Call{ID: "c"}, "body"); err == nil {
		t.Fatal("empty dir must fail")
	}

	file := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := (DirSpillWriter{Dir: file}).Spill(context.Background(), &Call{ID: "c"}, "body"); err == nil {
		t.Fatal("MkdirAll over a regular file must fail")
	}
}

func TestSpillFileNameFallbacks(t *testing.T) {
	if got := spillFileName(nil); !strings.HasPrefix(got, "call_") {
		t.Fatalf("nil call = %q", got)
	}
	if got := spillFileName(&Call{Name: "tool/name"}); got != "tool_name" {
		t.Fatalf("name fallback = %q", got)
	}
	if got := spillFileName(&Call{ID: "a/b"}); got != "a_b" {
		t.Fatalf("id = %q", got)
	}
}

func TestOutputHeaderCustomAndDefaults(t *testing.T) {
	p := &Pipeline{}
	c := &Call{ID: "call-1"}

	// Custom header without a chunk ID is filled from the call.
	p.trunc.Header = func(*Call, *Result) types.OutputHeader { return types.OutputHeader{} }
	if h := p.outputHeader(c, &Result{}, "text"); h.ChunkID != "call-1" {
		t.Fatalf("chunk id = %q", h.ChunkID)
	}

	// Custom header with a chunk ID is preserved.
	p.trunc.Header = func(*Call, *Result) types.OutputHeader {
		return types.OutputHeader{ChunkID: "custom"}
	}
	if h := p.outputHeader(c, &Result{}, "text"); h.ChunkID != "custom" {
		t.Fatalf("chunk id = %q", h.ChunkID)
	}

	// Default header: empty text has no line count, sub-millisecond durations
	// are omitted, and longer durations are reported.
	p.trunc.Header = nil
	if h := p.outputHeader(c, &Result{}, ""); h.TotalLines != 0 || h.WallTime != 0 {
		t.Fatalf("empty text header = %+v", h)
	}
	h := p.outputHeader(c, &Result{Duration: 5 * time.Millisecond}, "a\nb")
	if h.TotalLines != 2 || h.WallTime != 5*time.Millisecond || h.ChunkID != "call-1" {
		t.Fatalf("header = %+v", h)
	}
	if h := p.outputHeader(nil, &Result{}, "x"); h.ChunkID != "" {
		t.Fatalf("nil call chunk id = %q", h.ChunkID)
	}
}

func TestAuthorizationUnavailableMapping(t *testing.T) {
	r := authorizationErrorResult(approval.ErrApprovalUnavailable)
	if r.Text() != "blocked by policy: approval broker unavailable" {
		t.Fatalf("unavailable = %q", r.Text())
	}
	r = authorizationErrorResult(errors.New("weird"))
	if r.Text() != "authorization failed: weird" {
		t.Fatalf("default = %q", r.Text())
	}
}
