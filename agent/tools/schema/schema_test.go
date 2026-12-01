package schema

import (
	stderrors "errors"
	"strings"
	"testing"

	"github.com/xichan96/cortex/pkg/errors"
)

func TestToSnakeCase(t *testing.T) {
	t.Parallel()

	tests := []struct {
		in   string
		want string
	}{
		{in: "", want: ""},
		{in: "a", want: "a"},
		{in: "already_snake", want: "already_snake"},
		{in: "camelCase", want: "camel_case"},
		{in: "userName", want: "user_name"},
		{in: "ABC", want: "a_b_c"},
		{in: "TaskID", want: "task_i_d"},
		{in: "lowerUpper", want: "lower_upper"},
	}
	for _, tt := range tests {
		if got := toSnakeCase(tt.in); got != tt.want {
			t.Errorf("toSnakeCase(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestSnakeToLowerCamel(t *testing.T) {
	t.Parallel()

	tests := []struct {
		in   string
		want string
	}{
		{in: "", want: ""},
		{in: "user", want: "user"},
		{in: "user_name", want: "userName"},
		{in: "a_b_c", want: "aBC"},
		{in: "user__name", want: "userName"},
		{in: "USER_NAME", want: "userName"},
		{in: "_name", want: "Name"},
	}
	for _, tt := range tests {
		if got := snakeToLowerCamel(tt.in); got != tt.want {
			t.Errorf("snakeToLowerCamel(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestGetInputVal(t *testing.T) {
	t.Parallel()

	input := map[string]interface{}{
		"exact":     "exact-value",
		"snake_key": "snake-value",
		"camelKey":  "camel-value",
	}

	tests := []struct {
		name    string
		key     string
		want    interface{}
		wantHas bool
	}{
		{name: "exact match", key: "exact", want: "exact-value", wantHas: true},
		{name: "snake fallback", key: "snakeKey", want: "snake-value", wantHas: true},
		{name: "camel fallback", key: "camel_key", want: "camel-value", wantHas: true},
		{name: "exact wins over fallback", key: "camelKey", want: "camel-value", wantHas: true},
		{name: "missing", key: "absent", wantHas: false},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, has := getInputVal(input, tt.key)
			if has != tt.wantHas || got != tt.want {
				t.Fatalf("getInputVal(%q) = %v, %v; want %v, %v", tt.key, got, has, tt.want, tt.wantHas)
			}
		})
	}
}

func TestParseRequired(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		schema map[string]interface{}
		want   []string
	}{
		{name: "absent", schema: map[string]interface{}{}, want: nil},
		{name: "interface slice filters non strings", schema: map[string]interface{}{"required": []interface{}{"a", 1, "b"}}, want: []string{"a", "b"}},
		{name: "string slice", schema: map[string]interface{}{"required": []string{"a", "b"}}, want: []string{"a", "b"}},
		{name: "wrong type", schema: map[string]interface{}{"required": "a"}, want: nil},
		{name: "empty slice", schema: map[string]interface{}{"required": []interface{}{}}, want: []string{}},
	}
	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := parseRequired(tt.schema)
			if len(got) != len(tt.want) {
				t.Fatalf("parseRequired = %v, want %v", got, tt.want)
			}
			for i := range tt.want {
				if got[i] != tt.want[i] {
					t.Fatalf("parseRequired = %v, want %v", got, tt.want)
				}
			}
		})
	}
}

func TestParseProperties(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		schema map[string]interface{}
		want   map[string]string
	}{
		{name: "absent", schema: map[string]interface{}{}, want: nil},
		{
			name: "valid properties",
			schema: map[string]interface{}{
				"properties": map[string]interface{}{
					"name":  map[string]interface{}{"type": "  STRING  "},
					"count": map[string]interface{}{"type": "integer"},
				},
			},
			want: map[string]string{"name": "string", "count": "integer"},
		},
		{
			name: "invalid entries are skipped",
			schema: map[string]interface{}{
				"properties": map[string]interface{}{
					"notAMap": "string",
					"noType":  map[string]interface{}{},
					"numType": map[string]interface{}{"type": 3},
					"ok":      map[string]interface{}{"type": "boolean"},
				},
			},
			want: map[string]string{"ok": "boolean"},
		},
		{name: "properties is not a map", schema: map[string]interface{}{"properties": "x"}, want: nil},
	}
	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := parseProperties(tt.schema)
			if len(got) != len(tt.want) {
				t.Fatalf("parseProperties = %v, want %v", got, tt.want)
			}
			for k, v := range tt.want {
				if got[k] != v {
					t.Fatalf("parseProperties[%q] = %q, want %q", k, got[k], v)
				}
			}
		})
	}
}

func TestCheckType(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		typ  string
		val  interface{}
		want bool
	}{
		{name: "string ok", typ: "string", val: "x", want: true},
		{name: "string rejects int", typ: "string", val: 1, want: false},
		{name: "number float", typ: "number", val: 1.5, want: true},
		{name: "number int", typ: "number", val: 1, want: true},
		{name: "number int64", typ: "number", val: int64(1), want: true},
		{name: "number rejects string", typ: "number", val: "1", want: false},
		{name: "number rejects bool", typ: "number", val: true, want: false},
		{name: "integer int", typ: "integer", val: 1, want: true},
		{name: "integer int64", typ: "integer", val: int64(2), want: true},
		{name: "integer whole float", typ: "integer", val: 3.0, want: true},
		{name: "integer fractional float", typ: "integer", val: 3.5, want: false},
		{name: "integer rejects string", typ: "integer", val: "3", want: false},
		{name: "boolean ok", typ: "boolean", val: true, want: true},
		{name: "boolean rejects string", typ: "boolean", val: "true", want: false},
		{name: "array is lenient", typ: "array", val: "not-an-array", want: true},
		{name: "object is lenient", typ: "object", val: 42, want: true},
		{name: "unknown type is lenient", typ: "custom", val: struct{}{}, want: true},
	}
	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := checkType(tt.typ, tt.val); got != tt.want {
				t.Fatalf("checkType(%q, %v) = %v, want %v", tt.typ, tt.val, got, tt.want)
			}
		})
	}
}

func TestValidateInput(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		schema  map[string]interface{}
		input   map[string]interface{}
		wantErr bool
		contain string
	}{
		{
			name:   "nil schema",
			schema: nil,
			input:  map[string]interface{}{"x": 1},
		},
		{
			name:   "nil input",
			schema: map[string]interface{}{"required": []string{"x"}},
			input:  nil,
		},
		{
			name:   "empty schema and input",
			schema: map[string]interface{}{},
			input:  map[string]interface{}{},
		},
		{
			name:   "required string present",
			schema: map[string]interface{}{"required": []string{"name"}, "properties": map[string]interface{}{"name": map[string]interface{}{"type": "string"}}},
			input:  map[string]interface{}{"name": "bob"},
		},
		{
			name:    "required missing",
			schema:  map[string]interface{}{"required": []string{"name"}},
			input:   map[string]interface{}{},
			wantErr: true,
			contain: `required field "name" is missing`,
		},
		{
			name:    "required whitespace string",
			schema:  map[string]interface{}{"required": []string{"name"}, "properties": map[string]interface{}{"name": map[string]interface{}{"type": "string"}}},
			input:   map[string]interface{}{"name": "   "},
			wantErr: true,
			contain: `required field "name" must be a non-empty string`,
		},
		{
			name:   "required found via snake case",
			schema: map[string]interface{}{"required": []string{"userName"}, "properties": map[string]interface{}{"userName": map[string]interface{}{"type": "string"}}},
			input:  map[string]interface{}{"user_name": "bob"},
		},
		{
			name:    "required found via camel case",
			schema:  map[string]interface{}{"required": []string{"user_name"}},
			input:   map[string]interface{}{"userName": "bob"},
			wantErr: false,
		},
		{
			name:    "required non-string value for string property",
			schema:  map[string]interface{}{"required": []string{"name"}, "properties": map[string]interface{}{"name": map[string]interface{}{"type": "string"}}},
			input:   map[string]interface{}{"name": 42},
			wantErr: true,
			contain: `field "name" must be of type string`,
		},
		{
			name:    "optional type mismatch",
			schema:  map[string]interface{}{"properties": map[string]interface{}{"count": map[string]interface{}{"type": "number"}}},
			input:   map[string]interface{}{"count": "many"},
			wantErr: true,
			contain: `field "count" must be of type number`,
		},
		{
			name:   "optional missing is fine",
			schema: map[string]interface{}{"properties": map[string]interface{}{"count": map[string]interface{}{"type": "number"}}},
			input:  map[string]interface{}{},
		},
		{
			name:   "nil optional value is skipped",
			schema: map[string]interface{}{"properties": map[string]interface{}{"count": map[string]interface{}{"type": "number"}}},
			input:  map[string]interface{}{"count": nil},
		},
		{
			name:   "integer accepts whole float",
			schema: map[string]interface{}{"properties": map[string]interface{}{"n": map[string]interface{}{"type": "integer"}}},
			input:  map[string]interface{}{"n": 2.0},
		},
		{
			name:    "integer rejects fractional float",
			schema:  map[string]interface{}{"properties": map[string]interface{}{"n": map[string]interface{}{"type": "integer"}}},
			input:   map[string]interface{}{"n": 2.5},
			wantErr: true,
			contain: `field "n" must be of type integer`,
		},
		{
			name:    "error includes tool name",
			schema:  map[string]interface{}{"required": []string{"name"}},
			input:   map[string]interface{}{},
			wantErr: true,
			contain: "my_tool:",
		},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := ValidateInput(tt.schema, tt.input, "my_tool")
			if !tt.wantErr {
				if err != nil {
					t.Fatalf("ValidateInput = %v, want nil", err)
				}
				return
			}
			if err == nil {
				t.Fatal("ValidateInput = nil, want an error")
			}
			if !stderrors.Is(err, errors.EC_TOOL_INPUT_ERROR) {
				t.Fatalf("ValidateInput error = %v, want EC_TOOL_INPUT_ERROR", err)
			}
			if !strings.Contains(err.Error(), tt.contain) {
				t.Fatalf("error = %q, want it to contain %q", err, tt.contain)
			}
		})
	}
}
