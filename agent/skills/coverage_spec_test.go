package skills

import (
	"path/filepath"
	"testing"
	"time"
)

type coverageStringer string

func (s coverageStringer) String() string { return string(s) }

func TestDiagnosticString(t *testing.T) {
	if got := (Diagnostic{Message: "boom"}).String(); got != "boom" {
		t.Errorf("Diagnostic.String() without path = %q, want boom", got)
	}
	if got := (Diagnostic{Path: "/skills/a/SKILL.md", Message: "boom"}).String(); got != "/skills/a/SKILL.md: boom" {
		t.Errorf("Diagnostic.String() = %q", got)
	}
}

func TestSkillBaseDir(t *testing.T) {
	s := &Skill{Path: filepath.Join("root", "alpha", SkillFileName)}
	if got, want := s.BaseDir(), filepath.Join("root", "alpha"); got != want {
		t.Errorf("BaseDir() = %q, want %q", got, want)
	}
}

func TestAsMap(t *testing.T) {
	tests := []struct {
		name  string
		input interface{}
		want  int
		ok    bool
	}{
		{name: "string map", input: map[string]interface{}{"a": 1, "b": 2}, want: 2, ok: true},
		{name: "interface map drops non-string keys", input: map[interface{}]interface{}{"a": 1, 2: "b"}, want: 1, ok: true},
		{name: "string is not a map", input: "x", ok: false},
		{name: "nil", input: nil, ok: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := asMap(tt.input)
			if ok != tt.ok {
				t.Fatalf("asMap ok = %v, want %v", ok, tt.ok)
			}
			if ok && len(got) != tt.want {
				t.Fatalf("asMap len = %d, want %d", len(got), tt.want)
			}
		})
	}
}

func TestAsSlice(t *testing.T) {
	got, ok := asSlice([]interface{}{1, "two"})
	if !ok || len(got) != 2 {
		t.Fatalf("asSlice([]interface{}) = %v, %v", got, ok)
	}

	got, ok = asSlice([]string{"a", "b"})
	if !ok || len(got) != 2 || got[0] != "a" || got[1] != "b" {
		t.Fatalf("asSlice([]string) = %v, %v", got, ok)
	}

	if _, ok := asSlice("not a slice"); ok {
		t.Fatal("asSlice(string) should fail")
	}
}

func TestAsString(t *testing.T) {
	if got, ok := asString(" x "); !ok || got != " x " {
		t.Errorf("asString(string) = %q, %v", got, ok)
	}
	if got, ok := asString(coverageStringer("provided")); !ok || got != "provided" {
		t.Errorf("asString(fmt.Stringer) = %q, %v", got, ok)
	}
	if _, ok := asString(42); ok {
		t.Error("asString(int) should fail")
	}
}

func TestAsInt(t *testing.T) {
	tests := []struct {
		input interface{}
		want  int
		ok    bool
	}{
		{input: 7, want: 7, ok: true},
		{input: int64(8), want: 8, ok: true},
		{input: uint64(9), want: 9, ok: true},
		{input: float64(10.9), want: 10, ok: true},
		{input: " 11 ", want: 11, ok: true},
		{input: "nope", ok: false},
		{input: true, ok: false},
		{input: nil, ok: false},
	}
	for _, tt := range tests {
		got, ok := asInt(tt.input)
		if ok != tt.ok || (ok && got != tt.want) {
			t.Errorf("asInt(%v) = %d, %v; want %d, %v", tt.input, got, ok, tt.want, tt.ok)
		}
	}
}

func TestAsBool(t *testing.T) {
	tests := []struct {
		input interface{}
		want  bool
		ok    bool
	}{
		{input: true, want: true, ok: true},
		{input: false, want: false, ok: true},
		{input: "true", want: true, ok: true},
		{input: " false ", want: false, ok: true},
		{input: "yes", ok: false},
		{input: 1, ok: false},
	}
	for _, tt := range tests {
		got, ok := asBool(tt.input)
		if ok != tt.ok || (ok && got != tt.want) {
			t.Errorf("asBool(%v) = %v, %v; want %v, %v", tt.input, got, ok, tt.want, tt.ok)
		}
	}
}

func TestAsDuration(t *testing.T) {
	tests := []struct {
		input interface{}
		want  time.Duration
		ok    bool
	}{
		{input: "1m30s", want: 90 * time.Second, ok: true},
		{input: " 2s ", want: 2 * time.Second, ok: true},
		{input: 3, want: 3 * time.Second, ok: true},
		{input: int64(4), want: 4 * time.Second, ok: true},
		{input: 1.5, want: 1500 * time.Millisecond, ok: true},
		{input: "fast", ok: false},
		{input: true, ok: false},
	}
	for _, tt := range tests {
		got, ok := asDuration(tt.input)
		if ok != tt.ok || (ok && got != tt.want) {
			t.Errorf("asDuration(%v) = %v, %v; want %v, %v", tt.input, got, ok, tt.want, tt.ok)
		}
	}
}

func TestAsStringSlice(t *testing.T) {
	tests := []struct {
		name  string
		input interface{}
		want  []string
	}{
		{name: "scalar", input: " x ", want: []string{"x"}},
		{name: "empty scalar", input: "   ", want: nil},
		{name: "mixed list", input: []interface{}{" a ", 1, "b", ""}, want: []string{"a", "b"}},
		{name: "string list", input: []string{"c"}, want: []string{"c"}},
		{name: "not coercible", input: 42, want: nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := asStringSlice(tt.input)
			if !equalStrings(got, tt.want) {
				t.Fatalf("asStringSlice(%v) = %v, want %v", tt.input, got, tt.want)
			}
		})
	}
}

func TestCloneTriggers(t *testing.T) {
	if got := cloneTriggers(nil); got != nil {
		t.Errorf("cloneTriggers(nil) = %v, want nil", got)
	}
	in := []Trigger{{Type: "keyword", Pattern: "pdf"}}
	got := cloneTriggers(in)
	if len(got) != 1 || got[0] != in[0] {
		t.Fatalf("cloneTriggers = %v, want %v", got, in)
	}
	got[0].Pattern = "mutated"
	if in[0].Pattern != "pdf" {
		t.Error("cloneTriggers must return a copy")
	}
}

func TestParseTriggersValue(t *testing.T) {
	if _, ok := parseTriggersValue("not a list"); ok {
		t.Error("parseTriggersValue(string) should fail")
	}

	triggers, ok := parseTriggersValue([]interface{}{
		"nope",
		map[interface{}]interface{}{"type": " keyword ", "pattern": " pdf "},
		map[string]interface{}{"type": "command"},
	})
	if !ok {
		t.Fatal("parseTriggersValue returned !ok")
	}
	if len(triggers) != 1 || triggers[0] != (Trigger{Type: "keyword", Pattern: "pdf"}) {
		t.Fatalf("triggers = %+v, want one keyword/pdf trigger", triggers)
	}

	triggers, ok = parseTriggersValue([]string{"a", "b"})
	if !ok || len(triggers) != 0 {
		t.Fatalf("parseTriggersValue([]string) = %+v, %v; want []/true", triggers, ok)
	}
}

func TestApplyCortexFieldErrors(t *testing.T) {
	tests := []struct {
		key   string
		value interface{}
	}{
		{key: "triggers", value: "not-a-list"},
		{key: "priority", value: "not-a-number"},
		{key: "when_to_use", value: 42},
		{key: "timeout", value: "eventually"},
		{key: "retries", value: "many"},
		{key: "fallback", value: 3.5},
	}
	for _, tt := range tests {
		t.Run(tt.key, func(t *testing.T) {
			var c CortexMetadata
			if msg := applyCortexField(&c, tt.key, tt.value); msg == "" {
				t.Fatalf("applyCortexField(%q, %v) = no error, want validation error", tt.key, tt.value)
			}
		})
	}

	var c CortexMetadata
	if msg := applyCortexField(&c, "not-a-cortex-field", 1); msg != "" {
		t.Errorf("unknown key should be a no-op, got %q", msg)
	}
}

func TestParseDocumentInvalidFields(t *testing.T) {
	data := []byte(`---
name: 123
description: [a, b]
disable-model-invocation: maybe
allowed-tools: [new-tool]
allowed_tools: [old-tool]
metadata: not-a-map
unexpected: value
---
body
`)
	doc, diags, err := ParseDocument(data, filepath.Join("root", "bad", SkillFileName))
	if err != nil {
		t.Fatalf("ParseDocument: %v", err)
	}
	if doc.Spec.Name != "bad" {
		t.Errorf("Name = %q, want the path-derived fallback", doc.Spec.Name)
	}
	if !equalStrings(doc.Spec.AllowedTools, []string{"new-tool"}) {
		t.Errorf("AllowedTools = %v, want the allowed-tools spelling to win", doc.Spec.AllowedTools)
	}
	if got := countDiagnostics(diags, DiagnosticInvalidField); got != 3 {
		t.Errorf("invalid-field diagnostics = %d, want 3 (%v)", got, diags)
	}
	for _, kind := range []string{DiagnosticInvalidMetadata, DiagnosticDeprecated, DiagnosticUnknownField, DiagnosticMissingDesc} {
		if !hasDiagnostic(diags, kind) {
			t.Errorf("missing %s diagnostic: %v", kind, diags)
		}
	}
}

func TestParseDocumentInvalidMetadataCortex(t *testing.T) {
	data := []byte(`---
name: badcortex
description: Fine description.
metadata:
  cortex: nope
---
body
`)
	_, diags, err := ParseDocument(data, filepath.Join("root", "badcortex", SkillFileName))
	if err != nil {
		t.Fatalf("ParseDocument: %v", err)
	}
	if !hasDiagnostic(diags, DiagnosticInvalidMetadata) {
		t.Errorf("expected invalid-metadata diagnostic, got %v", diags)
	}
}

func TestParseDocumentInvalidCortexFields(t *testing.T) {
	data := []byte(`---
name: badfields
description: Fine description.
metadata:
  cortex:
    triggers: not-a-list
    priority: not-a-number
    when_to_use: 42
    timeout: eventually
    retries: many
    fallback: 3.5
    mystery: true
---
body
`)
	_, diags, err := ParseDocument(data, filepath.Join("root", "badfields", SkillFileName))
	if err != nil {
		t.Fatalf("ParseDocument: %v", err)
	}
	if got := countDiagnostics(diags, DiagnosticInvalidField); got != 6 {
		t.Errorf("invalid-field diagnostics = %d, want 6 (%v)", got, diags)
	}
	if !hasDiagnostic(diags, DiagnosticUnknownField) {
		t.Errorf("expected unknown-field diagnostic for mystery, got %v", diags)
	}
}

func TestParseDocumentCoercions(t *testing.T) {
	data := []byte(`---
name: coerced
description: Fine description.
metadata:
  cortex:
    priority: "42"
    timeout: 90
    retries: 3.0
---
body
`)
	spec, _, err := ParseSpec(data, filepath.Join("root", "coerced", SkillFileName))
	if err != nil {
		t.Fatalf("ParseSpec: %v", err)
	}
	if spec.Cortex.Priority != 42 {
		t.Errorf("Priority = %d, want string coerced to 42", spec.Cortex.Priority)
	}
	if spec.Cortex.Timeout != 90*time.Second {
		t.Errorf("Timeout = %v, want numeric seconds", spec.Cortex.Timeout)
	}
	if spec.Cortex.Retries != 3 {
		t.Errorf("Retries = %d, want float coerced to 3", spec.Cortex.Retries)
	}
}
