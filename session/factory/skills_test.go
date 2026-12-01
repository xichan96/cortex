package factory

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xichan96/cortex/agent/approval"
	"github.com/xichan96/cortex/agent/pipeline"
	agentskills "github.com/xichan96/cortex/agent/skills"
	"github.com/xichan96/cortex/agent/types"
	"github.com/xichan96/cortex/session/permission"
	sessionTools "github.com/xichan96/cortex/session/tools"
)

func toolNames(tools []types.Tool) []string {
	out := make([]string, 0, len(tools))
	for _, tool := range tools {
		out = append(out, tool.Name())
	}
	return out
}

func TestApplySkillPolicy(t *testing.T) {
	read := &mockTool{name: "read"}
	write := &mockTool{name: "write"}
	Bash := &mockTool{name: "Bash"}
	tools := []types.Tool{read, write, Bash}

	// Empty allowed-tools means "no restriction" and returns the input as-is.
	unrestricted := ApplySkillPolicy(tools, agentskills.SkillPolicy{})
	if len(unrestricted) != 3 || unrestricted[0] != tools[0] {
		t.Errorf("unrestricted = %v, want the original slice", toolNames(unrestricted))
	}

	// A subset keeps input order, regardless of declaration order.
	got := ApplySkillPolicy(tools, agentskills.SkillPolicy{AllowedTools: []string{"Bash", "read"}})
	if !reflect.DeepEqual(toolNames(got), []string{"read", "Bash"}) {
		t.Errorf("subset = %v, want [read Bash]", toolNames(got))
	}

	// Unknown declared names are ignored; nil tools are skipped.
	got = ApplySkillPolicy([]types.Tool{nil, read, nil, write}, agentskills.SkillPolicy{AllowedTools: []string{"read", "does-not-exist"}})
	if !reflect.DeepEqual(toolNames(got), []string{"read"}) {
		t.Errorf("unknown allowed = %v, want [read]", toolNames(got))
	}

	// No match yields an empty (non-nil) list.
	got = ApplySkillPolicy(tools, agentskills.SkillPolicy{AllowedTools: []string{"nope"}})
	if got == nil || len(got) != 0 {
		t.Errorf("no match = %v, want empty non-nil", toolNames(got))
	}

	// Paths do not filter tools.
	got = ApplySkillPolicy(tools, agentskills.SkillPolicy{Paths: []string{"**/*.go"}})
	if len(got) != 3 {
		t.Errorf("paths-only policy = %v, want all tools", toolNames(got))
	}
}

func TestPolicyForSkill(t *testing.T) {
	root := t.TempDir()
	writeLazySkill(t, root, "pdf", "pdf", "PDF tools.",
		"allowed-tools: [read, write]\nmetadata:\n  cortex:\n    paths: [\"**/*.pdf\"]\n",
		"# PDF-BODY\n")
	writeLazySkill(t, root, "plain", "plain", "Plain skill.", "", "# PLAIN-BODY\n")

	ix, _, err := agentskills.LoadIndex(context.Background(), []string{root}, agentskills.DiscoverOptions{})
	if err != nil {
		t.Fatalf("LoadIndex: %v", err)
	}

	policy, ok := PolicyForSkill(ix, "pdf")
	if !ok {
		t.Fatal("pdf not found")
	}
	if !reflect.DeepEqual(policy.AllowedTools, []string{"read", "write"}) {
		t.Errorf("AllowedTools = %v", policy.AllowedTools)
	}
	if !reflect.DeepEqual(policy.Paths, []string{"**/*.pdf"}) {
		t.Errorf("Paths = %v", policy.Paths)
	}

	// Name lookup matches the skill tool's case-insensitive behavior.
	if _, ok := PolicyForSkill(ix, "PDF"); !ok {
		t.Error("case-insensitive lookup failed")
	}

	// A skill without constraints is found but has an empty policy.
	if policy, ok := PolicyForSkill(ix, "plain"); !ok || !policy.Empty() {
		t.Errorf("plain policy = %+v, %v; want empty, true", policy, ok)
	}

	if _, ok := PolicyForSkill(ix, "missing"); ok {
		t.Error("unknown skill should report ok=false")
	}
	if _, ok := PolicyForSkill(nil, "pdf"); ok {
		t.Error("nil index should report ok=false")
	}
	if _, ok := PolicyForSkill(ix, "  "); ok {
		t.Error("blank name should report ok=false")
	}
}

// TestLazySkillToolReturnsPolicy pins requirement 2: the skill tool output
// carries machine-readable allowed_tools/paths metadata while keeping the
// skill_name/input parameters and body format intact.
func TestLazySkillToolReturnsPolicy(t *testing.T) {
	root := t.TempDir()
	writeLazySkill(t, root, "pdf", "pdf", "PDF tools.",
		"allowed-tools: [read, write]\nmetadata:\n  cortex:\n    paths: [\"**/*.pdf\"]\n",
		"# PDF-BODY\n")
	writeLazySkill(t, root, "plain", "plain", "Plain skill.", "", "# PLAIN-BODY\n")

	factory := newSkillsFactory(t, root)
	tool := findSkillTool(t, factory, "skill")

	out, err := executeSkillTool(t, tool, map[string]interface{}{"skill_name": "pdf", "input": "extract text"})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	for _, want := range []string{
		"Policy: ",
		`"allowed_tools":["read","write"]`,
		`"paths":["**/*.pdf"]`,
		"# PDF-BODY",
		"<args>extract text</args>",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("skill output missing %q:\n%s", want, out)
		}
	}

	// A skill without constraints keeps the previous output shape (no Policy
	// line) and still loads its body.
	plain, err := executeSkillTool(t, tool, map[string]interface{}{"skill_name": "plain"})
	if err != nil {
		t.Fatalf("Execute plain: %v", err)
	}
	if strings.Contains(plain, "Policy:") {
		t.Errorf("unrestricted skill should not emit a Policy line:\n%s", plain)
	}
	if !strings.Contains(plain, "# PLAIN-BODY") {
		t.Errorf("plain body missing:\n%s", plain)
	}
}

func TestSkillGrantStore(t *testing.T) {
	s := newSkillGrantStore()
	s.Grant("a", []string{"Bash", "Read"})
	s.Grant("", []string{"Write"})
	if !s.Allowed("a", "Bash") || !s.Allowed("a", "Read") {
		t.Fatal("granted tools missing")
	}
	if s.Allowed("a", "Write") || s.Allowed("b", "Bash") || s.Allowed("", "Write") {
		t.Fatal("unexpected grant match")
	}
	s.Reset("a")
	if s.Allowed("a", "Bash") {
		t.Fatal("reset did not drop grants")
	}
}

// TestPreApproveAllowedToolsThroughPipeline wires the real tool, grant callback
// and approval authorizer together: after the skill tool loads, a tool in its
// allowed-tools runs without asking the broker.
func TestPreApproveAllowedToolsThroughPipeline(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "alpha")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	doc := "---\nname: alpha\ndescription: test\nallowed-tools: [Bash]\n---\n\nbody\n"
	if err := os.WriteFile(filepath.Join(dir, skillsFileName), []byte(doc), 0o644); err != nil {
		t.Fatal(err)
	}
	idx, _, err := agentskills.LoadIndex(context.Background(), []string{root}, agentskills.DiscoverOptions{})
	if err != nil {
		t.Fatalf("LoadIndex: %v", err)
	}

	var asks atomic.Int32
	broker := approval.FuncBroker(func(context.Context, approval.ApprovalRequest) (approval.ApprovalResponse, error) {
		asks.Add(1)
		return approval.ApprovalResponse{Decision: approval.ActionAllow}, nil
	})
	grants := newSkillGrantStore()
	auth := &permissionAuthorizer{
		evaluator: permission.NewEvaluator(permission.Ruleset{
			{Permission: "skill", Action: permission.ActionAllow},
			{Permission: "Bash", Action: permission.ActionAsk},
		}),
		broker:  broker,
		timeout: time.Second,
		grants:  grants,
	}
	p := pipeline.New(pipeline.Config{Authorizer: auth})
	skillTool := sessionTools.NewLazySkillToolWithOptions(idx, sessionTools.LazySkillOptions{
		Grant: grants.Grant,
	})

	out, err := p.ExecuteOne(context.Background(), &pipeline.Call{
		ID: "c1", Name: "skill", Tool: skillTool,
		Args: map[string]any{"skill_name": "alpha"}, SessionID: "s1",
	})
	if err != nil || out == nil || out.IsError {
		t.Fatalf("skill execute = %+v, %v", out, err)
	}
	if !strings.Contains(out.Text(), "body") {
		t.Fatalf("skill output = %q", out.Text())
	}

	bash := &countingPipeTool{name: "Bash"}
	res, err := p.ExecuteOne(context.Background(), &pipeline.Call{
		ID: "c2", Name: "Bash", Tool: bash, SessionID: "s1",
	})
	if err != nil || res == nil || res.IsError {
		t.Fatalf("bash execute = %+v, %v", res, err)
	}
	if bash.CallCount() != 1 {
		t.Fatalf("bash executed %d times", bash.CallCount())
	}
	if asks.Load() != 0 {
		t.Fatalf("granted tool asked the broker %d times", asks.Load())
	}
}

// skillsFileName is the on-disk manifest name (kept local to avoid importing
// the whole skills package surface into every test).
const skillsFileName = "SKILL.md"

// TestPermissionAuthorizerPreApprovesGrantedAskTool pins the semantics:
// allowed-tools skips the approval ask, but only for the "ask" bucket. An
// explicit deny still blocks.
func TestPermissionAuthorizerPreApprovesGrantedAskTool(t *testing.T) {
	var asks atomic.Int32
	broker := approval.FuncBroker(func(context.Context, approval.ApprovalRequest) (approval.ApprovalResponse, error) {
		asks.Add(1)
		return approval.ApprovalResponse{Decision: approval.ActionAllow}, nil
	})
	grants := newSkillGrantStore()
	auth := &permissionAuthorizer{
		evaluator: permission.NewEvaluator(permission.Ruleset{
			{Permission: "Bash", Action: permission.ActionAsk},
		}),
		broker:  broker,
		timeout: time.Second,
		grants:  grants,
	}
	call := &pipeline.Call{Name: "Bash", SessionID: "s1"}

	if d, err := auth.Authorize(context.Background(), call); err != nil || d.Action != pipeline.ActionContinue {
		t.Fatalf("initial authorize = %+v, %v", d, err)
	}
	if asks.Load() != 1 {
		t.Fatalf("broker asks = %d, want 1", asks.Load())
	}

	grants.Grant("s1", []string{"Bash"})
	if d, err := auth.Authorize(context.Background(), call); err != nil || d.Action != pipeline.ActionContinue {
		t.Fatalf("granted authorize = %+v, %v", d, err)
	}
	if asks.Load() != 1 {
		t.Fatalf("granted tool asked again: asks = %d", asks.Load())
	}

	// Deny is evaluated before the grant check (action != Ask), so it blocks.
	denyAuth := &permissionAuthorizer{
		evaluator: permission.NewEvaluator(permission.Ruleset{
			{Permission: "Bash", Action: permission.ActionDeny},
		}),
		grants: grants,
	}
	if d, err := denyAuth.Authorize(context.Background(), call); err != nil || d.Action != pipeline.ActionBlock {
		t.Fatalf("deny authorize = %+v, %v", d, err)
	}
}

// writeLazySkill writes root/<dir>/SKILL.md with optional extra frontmatter
// lines. dir and name usually match; they can differ to exercise the
// name-vs-directory rule.
func writeLazySkill(t *testing.T, root, dir, name, description, extra, body string) string {
	t.Helper()
	skillDir := filepath.Join(root, dir)
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", skillDir, err)
	}
	doc := "---\nname: " + name + "\n"
	if description != "" {
		doc += "description: " + description + "\n"
	}
	doc += extra
	doc += "---\n\n" + body
	path := filepath.Join(skillDir, "SKILL.md")
	if err := os.WriteFile(path, []byte(doc), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	return path
}

func newSkillsFactory(t *testing.T, roots ...string) DinoFactory {
	t.Helper()
	cfg := getTestConfig()
	cfg.Skills = SkillsConfig{Paths: roots, AutoLoad: true}
	factory, err := NewDinoFactory(cfg)
	if err != nil {
		t.Fatalf("NewDinoFactory: %v", err)
	}
	t.Cleanup(func() { _ = factory.Shutdown(context.Background()) })
	return factory
}

func findSkillTool(t *testing.T, factory DinoFactory, name string) types.Tool {
	t.Helper()
	for _, tool := range factory.GetTools() {
		if tool.Name() == name {
			return tool
		}
	}
	t.Fatalf("tool %q not registered", name)
	return nil
}

func executeSkillTool(t *testing.T, tool types.Tool, input map[string]interface{}) (string, error) {
	t.Helper()
	out, err := tool.Execute(context.Background(), input)
	if err != nil {
		return "", err
	}
	s, ok := out.(string)
	if !ok {
		t.Fatalf("skill tool returned %T, want string", out)
	}
	return s, nil
}

// TestSkillsLazy_StartupIndexesMetadataOnly pins the core P2-A contract:
// startup parses metadata only, bodies are not read, and the system prompt
// carries the index (with location) but not the body.
func TestSkillsLazy_StartupIndexesMetadataOnly(t *testing.T) {
	root := t.TempDir()
	path := writeLazySkill(t, root, "alpha", "alpha", "Alpha skill.", "", "# SKILL-BODY-ALPHA\n")

	factory := newSkillsFactory(t, root)

	skills := factory.GetSkills()
	if len(skills) != 1 {
		t.Fatalf("GetSkills() = %d, want 1", len(skills))
	}
	if skills[0].Name != "alpha" || skills[0].Description != "Alpha skill." {
		t.Fatalf("unexpected metadata: %+v", skills[0])
	}
	if skills[0].Prompt != "" {
		t.Errorf("GetSkills() must be metadata-only, got Prompt %q", skills[0].Prompt)
	}

	idx := factory.SkillIndex()
	if idx == nil {
		t.Fatal("SkillIndex() is nil")
	}
	entry, ok := idx.Get("alpha")
	if !ok {
		t.Fatal("alpha missing from index")
	}
	if entry.Path != path && !strings.HasSuffix(entry.Path, "SKILL.md") {
		t.Errorf("entry.Path = %q, want SKILL.md", entry.Path)
	}
	if !strings.HasSuffix(entry.BaseDir, "alpha") {
		t.Errorf("entry.BaseDir = %q, want it to end with alpha", entry.BaseDir)
	}

	prompt := factory.(*dinoFactory).skillIndexPrompt()
	if !strings.Contains(prompt, "<available_skills>") || !strings.Contains(prompt, "<name>alpha</name>") {
		t.Fatalf("system prompt index missing skill:\n%s", prompt)
	}
	if !strings.Contains(prompt, "<location>") || !strings.Contains(prompt, "SKILL.md") {
		t.Errorf("system prompt index should advertise the location:\n%s", prompt)
	}
	if !strings.Contains(prompt, "Skill usage:") {
		t.Errorf("catalog should carry routing instructions:\n%s", prompt)
	}
	if strings.Contains(prompt, "SKILL-BODY-ALPHA") {
		t.Errorf("skill body must not be in the system prompt:\n%s", prompt)
	}

	// Changing the body without reloading proves startup never read it: the
	// very first LoadBody sees the new content.
	writeLazySkill(t, root, "alpha", "alpha", "Alpha skill.", "", "# SKILL-BODY-ALPHA-EDITED\n")
	body, err := idx.LoadBody("alpha")
	if err != nil {
		t.Fatalf("LoadBody: %v", err)
	}
	if !strings.Contains(body, "SKILL-BODY-ALPHA-EDITED") {
		t.Errorf("LoadBody did not read the current body: %q", body)
	}
}

// TestLazySkillTool_ReturnsBodyAndBaseDir covers the lazy tool: body on
// demand, location/baseDir hints, appended input, case-insensitive names, and
// recoverable errors for unknown skills and unreadable files.
func TestLazySkillTool_ReturnsBodyAndBaseDir(t *testing.T) {
	root := t.TempDir()
	writeLazySkill(t, root, "alpha", "alpha", "Alpha skill.", "", "# SKILL-BODY-ALPHA\n")
	factory := newSkillsFactory(t, root)
	tool := findSkillTool(t, factory, "skill")

	if meta := tool.Metadata(); meta.ToolType != "builtin" || meta.Priority != 5 {
		t.Errorf("metadata = %+v, want builtin/5", meta)
	}

	out, err := executeSkillTool(t, tool, map[string]interface{}{"skill_name": "alpha"})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	for _, want := range []string{"Skill: alpha", "Location:", "SKILL.md", "relative paths", "SKILL-BODY-ALPHA", `<skill name="alpha"`} {
		if !strings.Contains(out, want) {
			t.Errorf("skill output missing %q:\n%s", want, out)
		}
	}

	out, err = executeSkillTool(t, tool, map[string]interface{}{"skill_name": "ALPHA", "input": "summarize it"})
	if err != nil {
		t.Fatalf("Execute (case-insensitive): %v", err)
	}
	if !strings.Contains(out, "<args>summarize it</args>") {
		t.Errorf("input should be appended as <args>:\n%s", out)
	}

	if _, err := executeSkillTool(t, tool, map[string]interface{}{"skill_name": "missing"}); err == nil {
		t.Fatal("unknown skill must return an error")
	} else if !strings.Contains(err.Error(), "missing") {
		t.Errorf("error should name the skill: %v", err)
	}

	// Deleting the file makes LoadBody fail; the tool must return a
	// recoverable error rather than panicking or returning stale content.
	if err := os.Remove(filepath.Join(root, "alpha", "SKILL.md")); err != nil {
		t.Fatal(err)
	}
	if _, err := executeSkillTool(t, tool, map[string]interface{}{"skill_name": "alpha"}); err == nil {
		t.Fatal("unreadable skill file must return an error")
	}
}

// TestReloadSkillsPicksUpChanges covers hot reload: added, deleted and edited
// skills are reflected by the index and LoadBody after factory.ReloadSkills.
func TestReloadSkillsPicksUpChanges(t *testing.T) {
	root := t.TempDir()
	writeLazySkill(t, root, "alpha", "alpha", "Alpha skill.", "", "# ALPHA-ONE\n")
	factory := newSkillsFactory(t, root)
	ctx := context.Background()

	if _, err := factory.SkillIndex().LoadBody("alpha"); err != nil {
		t.Fatalf("initial LoadBody: %v", err)
	}

	// Edited body.
	writeLazySkill(t, root, "alpha", "alpha", "Alpha skill.", "", "# ALPHA-TWO\n")
	// New skill.
	writeLazySkill(t, root, "beta", "beta", "Beta skill.", "", "# BETA-BODY\n")

	if err := factory.ReloadSkills(ctx); err != nil {
		t.Fatalf("ReloadSkills: %v", err)
	}
	if _, ok := factory.SkillIndex().Get("beta"); !ok {
		t.Error("beta missing after reload")
	}
	body, err := factory.SkillIndex().LoadBody("alpha")
	if err != nil {
		t.Fatalf("LoadBody after reload: %v", err)
	}
	if !strings.Contains(body, "ALPHA-TWO") {
		t.Errorf("edited body not picked up: %q", body)
	}

	// Deleted skill disappears from both GetSkills and the index/tool.
	if err := os.RemoveAll(filepath.Join(root, "alpha")); err != nil {
		t.Fatal(err)
	}
	if err := factory.ReloadSkills(ctx); err != nil {
		t.Fatalf("ReloadSkills after delete: %v", err)
	}
	for _, s := range factory.GetSkills() {
		if s.Name == "alpha" {
			t.Error("deleted skill still listed by GetSkills")
		}
	}
	tool := findSkillTool(t, factory, "skill")
	if _, err := executeSkillTool(t, tool, map[string]interface{}{"skill_name": "alpha"}); err == nil {
		t.Error("deleted skill should no longer load")
	}
}

// TestSkillsLazy_Diagnostics covers name collisions and missing descriptions:
// they are reported through the index diagnostics instead of aborting startup.
func TestSkillsLazy_Diagnostics(t *testing.T) {
	rootA := t.TempDir()
	rootB := t.TempDir()
	writeLazySkill(t, rootA, "dup", "dup", "from-root-a", "", "# A\n")
	writeLazySkill(t, rootB, "dup", "dup", "from-root-b", "", "# B\n")
	writeLazySkill(t, rootA, "nodesc", "nodesc", "", "", "# NODESC\n")

	factory := newSkillsFactory(t, rootA, rootB)
	idx := factory.SkillIndex()

	if !hasSkillDiagnostic(idx.Diagnostics(), agentskills.DiagnosticCollision) {
		t.Errorf("expected collision diagnostic, got %v", idx.Diagnostics())
	}
	if !hasSkillDiagnostic(idx.Diagnostics(), agentskills.DiagnosticMissingDesc) {
		t.Errorf("expected missing-description diagnostic, got %v", idx.Diagnostics())
	}
	if _, ok := idx.Get("nodesc"); ok {
		t.Error("skill without description must be skipped")
	}
	entry, ok := idx.Get("dup")
	if !ok {
		t.Fatal("dup missing from index")
	}
	if entry.Description != "from-root-a" {
		t.Errorf("first root should win the collision, got %q", entry.Description)
	}
}

func hasSkillDiagnostic(diags []agentskills.Diagnostic, kind string) bool {
	for _, d := range diags {
		if d.Kind == kind {
			return true
		}
	}
	return false
}

// TestSkillsLazy_ConstraintsVisible covers requirement 4: allowed_tools and
// paths are advertised to the model and readable by the host.
func TestSkillsLazy_ConstraintsVisible(t *testing.T) {
	root := t.TempDir()
	writeLazySkill(t, root, "pdf", "pdf", "PDF tools.",
		"allowed-tools: [read, write]\npaths: [\"**/*.pdf\"]\ndisable-model-invocation: false\n",
		"# PDF-BODY\n")
	writeLazySkill(t, root, "private", "private", "Hidden skill.",
		"disable-model-invocation: true\n", "# PRIVATE-BODY\n")

	factory := newSkillsFactory(t, root)
	idx := factory.SkillIndex()

	entry, ok := idx.Get("pdf")
	if !ok {
		t.Fatal("pdf missing from index")
	}
	if got := entry.AllowedTools(); len(got) != 2 || got[0] != "read" || got[1] != "write" {
		t.Errorf("entry.AllowedTools() = %v", got)
	}
	if got := entry.Paths(); len(got) != 1 || got[0] != "**/*.pdf" {
		t.Errorf("entry.Paths() = %v", got)
	}

	prompt := factory.(*dinoFactory).skillIndexPrompt()
	for _, want := range []string{
		"<allowed_tools>read, write</allowed_tools>",
		"<paths>**/*.pdf</paths>",
		"<name>pdf</name>",
	} {
		if !strings.Contains(prompt, want) {
			t.Errorf("prompt missing %q:\n%s", want, prompt)
		}
	}
	if strings.Contains(prompt, "<name>private</name>") {
		t.Errorf("disable-model-invocation skill must stay out of the prompt:\n%s", prompt)
	}

	// Host-visible constraints through GetSkills.
	var hostSkill *Skill
	for _, s := range factory.GetSkills() {
		if s.Name == "pdf" {
			hostSkill = s
		}
	}
	if hostSkill == nil {
		t.Fatal("pdf missing from GetSkills")
	}
	if len(hostSkill.AllowedTools) != 2 || len(hostSkill.Paths) != 1 {
		t.Errorf("GetSkills constraints = %+v", hostSkill)
	}
	if tools, ok := factory.(*dinoFactory).SkillAllowedTools("pdf"); !ok || len(tools) != 2 {
		t.Errorf("SkillAllowedTools(pdf) = %v, %v", tools, ok)
	}
	if _, ok := factory.(*dinoFactory).SkillAllowedTools("private"); ok {
		t.Error("private declares no allowed-tools, expected ok=false")
	}

	// Tool return exposes the constraints too.
	out, err := executeSkillTool(t, findSkillTool(t, factory, "skill"), map[string]interface{}{"skill_name": "pdf"})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if !strings.Contains(out, "Allowed tools: read, write") || !strings.Contains(out, "Paths: **/*.pdf") {
		t.Errorf("tool output should expose constraints:\n%s", out)
	}

	// disable-model-invocation only blocks advertising; explicit use works.
	privateOut, err := executeSkillTool(t, findSkillTool(t, factory, "skill"), map[string]interface{}{"skill_name": "private"})
	if err != nil {
		t.Fatalf("explicit private skill: %v", err)
	}
	if !strings.Contains(privateOut, "PRIVATE-BODY") {
		t.Errorf("private body missing:\n%s", privateOut)
	}
}

// TestRestrictToolNames covers the allowed_tools filtering helper. Round-level
// enforcement lives in the engine; this pins the helper it will use.
func TestRestrictToolNames(t *testing.T) {
	available := []string{"read", "write", "Bash"}
	if got := RestrictToolNames(available, []string{"Bash", "read"}); len(got) != 2 || got[0] != "read" || got[1] != "Bash" {
		t.Errorf("RestrictToolNames = %v, want [read Bash] (available order)", got)
	}
	if got := RestrictToolNames(available, nil); len(got) != 3 {
		t.Errorf("empty allowed-tools means no restriction, got %v", got)
	}
	// Unknown allowed names are ignored (they are warned about at startup).
	if got := RestrictToolNames(available, []string{"read", "does-not-exist"}); len(got) != 1 || got[0] != "read" {
		t.Errorf("RestrictToolNames with unknown entry = %v", got)
	}
	// The returned slice is a copy.
	got := RestrictToolNames(available, nil)
	got[0] = "mutated"
	if available[0] != "read" {
		t.Error("RestrictToolNames must not alias the input slice")
	}
}

func newSkillsFactoryWithConfig(t *testing.T, cfg *Config) DinoFactory {
	t.Helper()
	factory, err := NewDinoFactory(cfg)
	if err != nil {
		t.Fatalf("NewDinoFactory: %v", err)
	}
	t.Cleanup(func() { _ = factory.Shutdown(context.Background()) })
	return factory
}

// TestSkillsCatalogBudget pins the prompt-budget wiring: a large catalog is
// degraded, never silently injected at full size.
func TestSkillsCatalogBudget(t *testing.T) {
	root := t.TempDir()
	for i := 0; i < 80; i++ {
		name := fmt.Sprintf("s%03d", i)
		writeLazySkill(t, root, name, name, strings.Repeat("d", 300), "", "body")
	}
	cfg := getTestConfig()
	cfg.Skills = SkillsConfig{
		Paths:           []string{root},
		AutoLoad:        true,
		CatalogMaxBytes: 2048,
		MaxBodyBytes:    64,
	}
	factory := newSkillsFactoryWithConfig(t, cfg)
	prompt := factory.(*dinoFactory).skillIndexPrompt()
	if len(prompt) > 2048 {
		t.Fatalf("catalog = %d bytes, want <= 2048", len(prompt))
	}
	if !strings.Contains(prompt, `truncated=`) {
		t.Errorf("budgeted catalog should report degradation:\n%s", prompt)
	}
	if !strings.Contains(prompt, "<name>s000</name>") {
		t.Errorf("catalog should keep skill names:\n%s", prompt)
	}
}

// TestSkillsCatalogRefreshesActiveSession pins the dynamic provider: an
// already-created session sees a newly added skill on its next request without
// being recreated.
func TestSkillsCatalogRefreshesActiveSession(t *testing.T) {
	root := t.TempDir()
	writeLazySkill(t, root, "alpha", "alpha", "Alpha skill.", "", "body")
	factory := newSkillsFactory(t, root)

	sess, err := factory.CreateSession(context.Background(), "refresh-session")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if sess.GetAgent() == nil {
		t.Fatal("session agent is nil")
	}
	if got := sess.GetAgent().SystemMessage(); !strings.Contains(got, "<name>alpha</name>") {
		t.Fatalf("initial system prompt missing alpha:\n%s", got)
	}

	writeLazySkill(t, root, "beta", "beta", "Beta skill.", "", "body")
	if err := factory.ReloadSkills(context.Background()); err != nil {
		t.Fatalf("ReloadSkills: %v", err)
	}
	if got := sess.GetAgent().SystemMessage(); !strings.Contains(got, "<name>beta</name>") {
		t.Fatalf("active session did not pick up beta:\n%s", got)
	}
}

// TestSkillsCatalogZeroUsesDefaultBudget pins the partial-config contract:
// hosts that only set Paths/AutoLoad still get the safe default cap instead of
// an unbounded prompt.
func TestSkillsCatalogZeroUsesDefaultBudget(t *testing.T) {
	root := t.TempDir()
	for i := 0; i < 80; i++ {
		name := fmt.Sprintf("z%03d", i)
		writeLazySkill(t, root, name, name, strings.Repeat("d", 300), "", "body")
	}
	cfg := getTestConfig()
	cfg.Skills = SkillsConfig{Paths: []string{root}, AutoLoad: true}
	factory := newSkillsFactoryWithConfig(t, cfg)
	prompt := factory.(*dinoFactory).skillIndexPrompt()
	if len(prompt) > agentskills.DefaultCatalogMaxBytes {
		t.Fatalf("catalog = %d bytes, want <= default %d", len(prompt), agentskills.DefaultCatalogMaxBytes)
	}
	if !strings.Contains(prompt, `truncated=`) {
		t.Errorf("zero config should still degrade to the default budget:\n%s", prompt)
	}
}

// TestSkillsBodyLimit pins the body cap: the tool truncates and points at the
// file instead of injecting an unbounded document.
func TestSkillsBodyLimit(t *testing.T) {
	root := t.TempDir()
	writeLazySkill(t, root, "big", "big", "Big skill.", "", strings.Repeat("B", 500))
	cfg := getTestConfig()
	cfg.Skills = SkillsConfig{Paths: []string{root}, AutoLoad: true, MaxBodyBytes: 64}
	factory := newSkillsFactoryWithConfig(t, cfg)
	out, err := executeSkillTool(t, findSkillTool(t, factory, "skill"), map[string]interface{}{"skill_name": "big"})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if !strings.Contains(out, "Truncated: body capped at 64 bytes") {
		t.Errorf("missing truncation notice:\n%s", out)
	}
	if strings.Contains(out, strings.Repeat("B", 200)) {
		t.Error("body was not actually truncated")
	}
	if !strings.Contains(out, "Location:") {
		t.Error("truncation notice should keep the file location")
	}
}

// TestSkillsFilter pins the host filter wiring: a filtered skill is neither
// listed nor loadable, including after ReloadSkills.
func TestSkillsPreApproveAllowedTools(t *testing.T) {
	root := t.TempDir()
	writeLazySkill(t, root, "alpha", "alpha", "Alpha skill.", "allowed-tools: [Bash]\n", "body")
	cfg := getTestConfig()
	cfg.Skills = SkillsConfig{
		Paths:                  []string{root},
		AutoLoad:               true,
		PreApproveAllowedTools: true,
	}
	factory := newSkillsFactoryWithConfig(t, cfg)
	ctx := types.WithSessionID(context.Background(), "s1")
	if _, err := findSkillTool(t, factory, "skill").Execute(ctx, map[string]interface{}{"skill_name": "alpha"}); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if !factory.(*dinoFactory).skillGrants.Allowed("s1", "Bash") {
		t.Fatal("allowed-tools were not granted to the session")
	}
	if factory.(*dinoFactory).skillGrants.Allowed("s2", "Bash") {
		t.Fatal("grant leaked to another session")
	}

	// Hosts that expand /skill:name themselves use the explicit grant API.
	if !factory.GrantSkillAllowedTools("s3", "ALPHA") {
		t.Fatal("explicit grant for a known skill failed")
	}
	if !factory.(*dinoFactory).skillGrants.Allowed("s3", "Bash") {
		t.Fatal("explicit grant was not recorded")
	}
	if factory.GrantSkillAllowedTools("s4", "missing") {
		t.Fatal("unknown skill must not grant")
	}
}

func TestWithSkillObserver(t *testing.T) {
	root := t.TempDir()
	writeLazySkill(t, root, "alpha", "alpha", "Alpha skill.", "", "body")
	cfg := getTestConfig()
	cfg.Skills = SkillsConfig{Paths: []string{root}, AutoLoad: true}
	var got []sessionTools.SkillInvocation
	factory, err := NewDinoFactory(cfg, WithSkillObserver(func(inv sessionTools.SkillInvocation) {
		got = append(got, inv)
	}))
	if err != nil {
		t.Fatalf("NewDinoFactory: %v", err)
	}
	t.Cleanup(func() { _ = factory.Shutdown(context.Background()) })
	if _, err := executeSkillTool(t, findSkillTool(t, factory, "skill"), map[string]interface{}{"skill_name": "alpha"}); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if len(got) != 1 || got[0].Skill != "alpha" || got[0].Err != nil {
		t.Fatalf("observer invocations = %+v", got)
	}
}

func TestSkillsFilter(t *testing.T) {
	root := t.TempDir()
	writeLazySkill(t, root, "alpha", "alpha", "Alpha skill.", "", "ALPHA-BODY")
	writeLazySkill(t, root, "beta", "beta", "Beta skill.", "", "BETA-BODY")
	cfg := getTestConfig()
	cfg.Skills = SkillsConfig{
		Paths:    []string{root},
		AutoLoad: true,
		Filter:   func(entry *agentskills.Entry) bool { return entry.Name != "beta" },
	}
	factory := newSkillsFactoryWithConfig(t, cfg)

	if _, ok := factory.SkillIndex().Get("beta"); ok {
		t.Fatal("beta should be filtered out")
	}
	if _, ok := factory.SkillIndex().Get("alpha"); !ok {
		t.Fatal("alpha missing")
	}
	tool := findSkillTool(t, factory, "skill")
	if _, err := executeSkillTool(t, tool, map[string]interface{}{"skill_name": "beta"}); err == nil {
		t.Fatal("filtered skill must not load by name")
	}

	writeLazySkill(t, root, "beta2", "beta2", "Beta2 skill.", "", "BETA2-BODY")
	if err := factory.ReloadSkills(context.Background()); err != nil {
		t.Fatalf("ReloadSkills: %v", err)
	}
	if _, ok := factory.SkillIndex().Get("beta2"); !ok {
		t.Fatal("non-filtered skill missing after reload")
	}
}

// writeSkill 在 root/<name>/SKILL.md 写一个最小技能。
func writeSkill(t *testing.T, root, name, desc string) {
	t.Helper()
	dir := filepath.Join(root, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", dir, err)
	}
	content := "---\nname: " + name + "\ndescription: " + desc + "\n---\n\n# " + desc + "\n"
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(content), 0o644); err != nil {
		t.Fatalf("write skill: %v", err)
	}
}

// TestSkillsPathsPriority：两个根含同名技能，取 Paths[0] 的版本；不同名技能都保留。
func TestSkillsPathsPriority(t *testing.T) {
	rootA := t.TempDir()
	rootB := t.TempDir()
	writeSkill(t, rootA, "dup", "from-root-a")
	writeSkill(t, rootB, "dup", "from-root-b")
	writeSkill(t, rootB, "only-b", "only-in-b")

	cfg := getTestConfig()
	cfg.Skills = SkillsConfig{Paths: []string{rootA, rootB}, AutoLoad: true}

	factory, err := NewDinoFactory(cfg)
	if err != nil {
		t.Fatalf("NewDinoFactory: %v", err)
	}
	defer factory.Shutdown(context.Background())

	byName := map[string]*Skill{}
	for _, s := range factory.GetSkills() {
		byName[s.Name] = s
	}
	if len(byName) != 2 {
		t.Fatalf("应加载 2 个技能（dup 去重 + only-b），got %d: %v", len(byName), keys(byName))
	}
	dup, ok := byName["dup"]
	if !ok {
		t.Fatal("missing skill dup")
	}
	if dup.Description != "from-root-a" {
		t.Fatalf("同名技能应取 Paths[0] 的版本，got description %q", dup.Description)
	}
	if _, ok := byName["only-b"]; !ok {
		t.Fatal("rootB 独有的技能应保留")
	}
}

// TestSkillsDeprecatedPathAppended：同时设置 Paths 和 Path 时，Path 追加在
// Paths 之后（低优先级），同名技能仍取 Paths[0]。
func TestSkillsDeprecatedPathAppended(t *testing.T) {
	rootA := t.TempDir()
	rootB := t.TempDir()
	writeSkill(t, rootA, "dup", "from-paths")
	writeSkill(t, rootB, "dup", "from-legacy-path")

	cfg := getTestConfig()
	cfg.Skills = SkillsConfig{Paths: []string{rootA}, Path: rootB, AutoLoad: true}

	factory, err := NewDinoFactory(cfg)
	if err != nil {
		t.Fatalf("NewDinoFactory: %v", err)
	}
	defer factory.Shutdown(context.Background())

	skills := factory.GetSkills()
	if len(skills) != 1 {
		t.Fatalf("同名技能应只保留 1 个，got %d", len(skills))
	}
	if skills[0].Description != "from-paths" {
		t.Fatalf("Paths 应优先于 deprecated Path，got %q", skills[0].Description)
	}
}

// TestSkillsLegacyPathOnly：只设置 deprecated Path 仍正常工作。
func TestSkillsLegacyPathOnly(t *testing.T) {
	root := t.TempDir()
	writeSkill(t, root, "legacy", "legacy-only")

	cfg := getTestConfig()
	cfg.Skills = SkillsConfig{Path: root, AutoLoad: true}

	factory, err := NewDinoFactory(cfg)
	if err != nil {
		t.Fatalf("NewDinoFactory: %v", err)
	}
	defer factory.Shutdown(context.Background())

	skills := factory.GetSkills()
	if len(skills) != 1 || skills[0].Name != "legacy" {
		t.Fatalf("deprecated Path 应仍可加载技能，got %+v", skills)
	}
}

func TestSkillPaths_OrderAndDedupe(t *testing.T) {
	cfg := SkillsConfig{Paths: []string{"a", "b", "a"}, Path: "c"}
	got := cfg.SkillPaths()
	want := []string{"a", "b", "c"}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
}

func keys(m map[string]*Skill) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
