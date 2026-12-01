package shell

import (
	"context"
	"runtime"
	"strings"
	"testing"
)

// TestBoundedBuffer_CapsOutput verifies boundedBuffer stops accumulating at the
// cap and appends a truncation marker.
func TestBoundedBuffer_CapsOutput(t *testing.T) {
	var b boundedBuffer
	b.max = 8
	payload := "hello world this is long"
	n, _ := b.Write([]byte(payload))
	if n != len(payload) {
		t.Fatalf("Write returned %d, want %d (all consumed)", n, len(payload))
	}
	if b.buf.Len() != 8 {
		t.Fatalf("buffer len = %d, want 8", b.buf.Len())
	}
	if !b.truncated {
		t.Fatal("truncated should be set")
	}
	s := b.String()
	if !strings.Contains(s, "... (output truncated)") {
		t.Errorf("marker missing: %q", s)
	}
	if !strings.HasPrefix(s, "hello wo") {
		t.Errorf("expected head kept, got %q", s)
	}
}

// TestBoundedBuffer_Unbounded verifies max=0 keeps legacy behavior.
func TestBoundedBuffer_Unbounded(t *testing.T) {
	var b boundedBuffer
	b.max = 0
	n, _ := b.Write([]byte("hello"))
	if n != 5 {
		t.Fatalf("Write returned %d", n)
	}
	if b.String() != "hello" {
		t.Errorf("got %q", b.String())
	}
	if b.truncated {
		t.Error("truncated should be false when unbounded")
	}
}

// TestShellMaxOutput verifies a shell with MaxOutputBytes caps Exec output
// without erroring the command: the head is kept, the tail is cut.
func TestShellMaxOutput(t *testing.T) {
	sh := NewShell(&Options{MaxOutputBytes: 16})
	stdout, _, err := sh.Exec(context.Background(), "echo 0123456789ABCDEF")
	if err != nil {
		t.Fatalf("exec: %v", err)
	}
	if !strings.HasPrefix(stdout, "0123456789ABCDEF") {
		t.Errorf("stdout head lost: %q", stdout)
	}
	if strings.Contains(stdout, "0123456789ABCDEF\n012") {
		t.Errorf("stdout not truncated at cap: %q", stdout)
	}
}

func TestIsSubset(t *testing.T) {
	tests := []struct {
		name string
		a    []string
		b    []string
		want bool
	}{
		{name: "both empty", a: nil, b: nil, want: true},
		{name: "empty subset", a: []string{}, b: []string{"x"}, want: true},
		{name: "non-empty against empty", a: []string{"x"}, b: nil, want: false},
		{name: "proper subset", a: []string{"x"}, b: []string{"x", "y"}, want: true},
		{name: "equal sets", a: []string{"x", "y"}, b: []string{"y", "x"}, want: true},
		{name: "missing element", a: []string{"x", "z"}, b: []string{"x", "y"}, want: false},
		{name: "duplicate in superset", a: []string{"x"}, b: []string{"x", "x"}, want: true},
		{name: "duplicate in subset longer than superset", a: []string{"x", "x"}, b: []string{"x"}, want: false},
		{name: "duplicate in subset with room", a: []string{"x", "x"}, b: []string{"x", "y"}, want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := isSubset(tt.a, tt.b); got != tt.want {
				t.Fatalf("isSubset(%q, %q) = %v, want %v", tt.a, tt.b, got, tt.want)
			}
		})
	}
}

func TestArgumentsBlocker(t *testing.T) {
	tests := []struct {
		name  string
		cmd   string
		args  []string
		flags []string
		parts []string
		want  bool
	}{
		{name: "no parts", cmd: "git", args: nil, flags: nil, parts: nil, want: false},
		{name: "wrong command", cmd: "git", args: nil, flags: nil, parts: []string{"rm", "-rf"}, want: false},
		{name: "no required args or flags", cmd: "git", args: nil, flags: nil, parts: []string{"git", "status"}, want: true},
		{name: "required arg present", cmd: "git", args: []string{"remote"}, flags: nil, parts: []string{"git", "remote", "add"}, want: true},
		{name: "required arg missing", cmd: "git", args: []string{"remote"}, flags: nil, parts: []string{"git", "push"}, want: false},
		{name: "required flag present", cmd: "rm", args: nil, flags: []string{"-rf"}, parts: []string{"rm", "-rf", "dir"}, want: true},
		{name: "required flag missing", cmd: "rm", args: nil, flags: []string{"-rf"}, parts: []string{"rm", "-r", "dir"}, want: false},
		{name: "flag with equals value", cmd: "rm", args: nil, flags: []string{"-rf"}, parts: []string{"rm", "-rf=1", "dir"}, want: true},
		{name: "args and flags together", cmd: "git", args: []string{"remote"}, flags: []string{"-v"}, parts: []string{"git", "-v", "remote"}, want: true},
		{name: "insufficient args", cmd: "git", args: []string{"remote", "add"}, flags: nil, parts: []string{"git", "remote"}, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			block := ArgumentsBlocker(tt.cmd, tt.args, tt.flags)
			if got := block(tt.parts); got != tt.want {
				t.Fatalf("ArgumentsBlocker(%q, %q, %q)(%q) = %v, want %v", tt.cmd, tt.args, tt.flags, tt.parts, got, tt.want)
			}
		})
	}
}

// TestShellUnboundedDefault verifies the default shell has no output cap.
func TestShellUnboundedDefault(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("seq is not available on Windows")
	}
	sh := NewShell(nil)
	stdout, _, err := sh.Exec(context.Background(), "seq 1 50")
	if err != nil {
		t.Fatalf("exec: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(stdout), "\n")
	if len(lines) != 50 {
		t.Errorf("got %d lines, want 50", len(lines))
	}
}
