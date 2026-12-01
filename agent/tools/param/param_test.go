package param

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
		{in: "TaskID", want: "task_i_d"},
	}
	for _, tt := range tests {
		if got := toSnakeCase(tt.in); got != tt.want {
			t.Errorf("toSnakeCase(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestRaw(t *testing.T) {
	t.Parallel()

	params := map[string]interface{}{
		"exact":     "exact",
		"snake_key": "snake",
	}

	if v, ok := raw(params, "exact"); !ok || v != "exact" {
		t.Fatalf("raw(exact) = %v, %v", v, ok)
	}
	if v, ok := raw(params, "snakeKey"); !ok || v != "snake" {
		t.Fatalf("raw(snakeKey) = %v, %v; want snake-case fallback", v, ok)
	}
	if _, ok := raw(params, "missing"); ok {
		t.Fatal("raw(missing) reported present")
	}
	if _, ok := raw(nil, "x"); ok {
		t.Fatal("raw(nil, x) reported present")
	}
}

func TestReadString(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		params  map[string]interface{}
		key     string
		opts    Options
		want    string
		wantErr string // substring, empty means no error
	}{
		{name: "present", params: map[string]interface{}{"name": "bob"}, key: "name", want: "bob"},
		{name: "trims whitespace", params: map[string]interface{}{"name": "  bob \n"}, key: "name", want: "bob"},
		{name: "optional missing", params: map[string]interface{}{}, key: "name", want: ""},
		{name: "required missing", params: map[string]interface{}{}, key: "name", opts: Options{Required: true}, wantErr: "name required"},
		{name: "custom label", params: map[string]interface{}{}, key: "name", opts: Options{Required: true, Label: "Name"}, wantErr: "Name required"},
		{name: "snake fallback", params: map[string]interface{}{"user_name": "bob"}, key: "userName", want: "bob"},
		{name: "non-string optional", params: map[string]interface{}{"name": 42}, key: "name", want: ""},
		{name: "non-string required", params: map[string]interface{}{"name": 42}, key: "name", opts: Options{Required: true}, wantErr: "name must be a string"},
		{name: "whitespace optional", params: map[string]interface{}{"name": "   "}, key: "name", want: ""},
		{name: "whitespace required", params: map[string]interface{}{"name": "   "}, key: "name", opts: Options{Required: true}, wantErr: "name required"},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := ReadString(tt.params, tt.key, tt.opts)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("ReadString = %q, %v; want error containing %q", got, err, tt.wantErr)
				}
				if !stderrors.Is(err, errors.EC_TOOL_INPUT_ERROR) {
					t.Fatalf("error = %v, want EC_TOOL_INPUT_ERROR", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("ReadString = %q, %v; want nil error", got, err)
			}
			if got != tt.want {
				t.Fatalf("ReadString = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestReadNumber(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		params  map[string]interface{}
		key     string
		opts    Options
		want    float64
		wantErr string
	}{
		{name: "float64", params: map[string]interface{}{"n": 1.5}, key: "n", want: 1.5},
		{name: "int", params: map[string]interface{}{"n": 2}, key: "n", want: 2},
		{name: "int64", params: map[string]interface{}{"n": int64(3)}, key: "n", want: 3},
		{name: "numeric string", params: map[string]interface{}{"n": " 4.25 "}, key: "n", want: 4.25},
		{name: "optional missing", params: map[string]interface{}{}, key: "n", want: 0},
		{name: "required missing", params: map[string]interface{}{}, key: "n", opts: Options{Required: true}, wantErr: "n required"},
		{name: "empty string optional", params: map[string]interface{}{"n": "  "}, key: "n", want: 0},
		{name: "empty string required", params: map[string]interface{}{"n": ""}, key: "n", opts: Options{Required: true}, wantErr: "n required"},
		{name: "bad string", params: map[string]interface{}{"n": "abc"}, key: "n", wantErr: "n must be a number"},
		{name: "bad string optional still errors", params: map[string]interface{}{"n": "abc"}, key: "n", wantErr: "n must be a number"},
		{name: "bool optional", params: map[string]interface{}{"n": true}, key: "n", want: 0},
		{name: "bool required", params: map[string]interface{}{"n": true}, key: "n", opts: Options{Required: true}, wantErr: "n must be a number"},
		{name: "custom label", params: map[string]interface{}{"n": "x"}, key: "n", opts: Options{Label: "Count"}, wantErr: "Count must be a number"},
		{name: "snake fallback", params: map[string]interface{}{"max_turns": 5}, key: "maxTurns", want: 5},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := ReadNumber(tt.params, tt.key, tt.opts)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("ReadNumber = %v, %v; want error containing %q", got, err, tt.wantErr)
				}
				if !stderrors.Is(err, errors.EC_TOOL_INPUT_ERROR) {
					t.Fatalf("error = %v, want EC_TOOL_INPUT_ERROR", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("ReadNumber = %v, %v; want nil error", got, err)
			}
			if got != tt.want {
				t.Fatalf("ReadNumber = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestReadBool(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		params  map[string]interface{}
		key     string
		opts    Options
		want    bool
		wantErr string
	}{
		{name: "bool true", params: map[string]interface{}{"b": true}, key: "b", want: true},
		{name: "bool false", params: map[string]interface{}{"b": false}, key: "b", want: false},
		{name: "string true", params: map[string]interface{}{"b": "true"}, key: "b", want: true},
		{name: "string true uppercase", params: map[string]interface{}{"b": " TRUE "}, key: "b", want: true},
		{name: "string one", params: map[string]interface{}{"b": "1"}, key: "b", want: true},
		{name: "string yes", params: map[string]interface{}{"b": "yes"}, key: "b", want: true},
		{name: "string false", params: map[string]interface{}{"b": "false"}, key: "b", want: false},
		{name: "string zero", params: map[string]interface{}{"b": "0"}, key: "b", want: false},
		{name: "string no", params: map[string]interface{}{"b": "no"}, key: "b", want: false},
		{name: "empty string optional", params: map[string]interface{}{"b": " "}, key: "b", want: false},
		{name: "empty string required", params: map[string]interface{}{"b": " "}, key: "b", opts: Options{Required: true}, wantErr: "b required"},
		{name: "optional missing", params: map[string]interface{}{}, key: "b", want: false},
		{name: "required missing", params: map[string]interface{}{}, key: "b", opts: Options{Required: true}, wantErr: "b required"},
		{name: "non-string optional", params: map[string]interface{}{"b": 1}, key: "b", want: false},
		{name: "non-string required", params: map[string]interface{}{"b": 1}, key: "b", opts: Options{Required: true}, wantErr: "b must be a boolean"},
		{name: "unknown string optional", params: map[string]interface{}{"b": "maybe"}, key: "b", want: false},
		{name: "unknown string required", params: map[string]interface{}{"b": "maybe"}, key: "b", opts: Options{Required: true}, wantErr: "must be a boolean"},
		{name: "custom label", params: map[string]interface{}{"b": 1}, key: "b", opts: Options{Required: true, Label: "Flag"}, wantErr: "Flag must be a boolean"},
		{name: "snake fallback", params: map[string]interface{}{"dry_run": "yes"}, key: "dryRun", want: true},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := ReadBool(tt.params, tt.key, tt.opts)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("ReadBool = %v, %v; want error containing %q", got, err, tt.wantErr)
				}
				if !stderrors.Is(err, errors.EC_TOOL_INPUT_ERROR) {
					t.Fatalf("error = %v, want EC_TOOL_INPUT_ERROR", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("ReadBool = %v, %v; want nil error", got, err)
			}
			if got != tt.want {
				t.Fatalf("ReadBool = %v, want %v", got, tt.want)
			}
		})
	}
}
