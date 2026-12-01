package policy

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDecideBashReadOnly(t *testing.T) {
	allowed := []string{
		`{"command":"ls -la ."}`,
		`{"command":"grep -iE 'vga|3d|display' /tmp/x"}`,
		`{"command":"cat /tmp/a | grep -E 'x|y' | head -5"}`,
		`{"command":"nvidia-smi --query-gpu=index,name,memory.used --format=csv,noheader"}`,
		`{"command":"timeout 8 nvidia-smi -L"}`,
		`{"command":"ps aux"}`,
		`{"command":"echo 'a;b|c&&d'"}`,
	}
	for _, args := range allowed {
		if ok, reason := DecideBash(args); !ok {
			t.Errorf("%s should be allowed, denied: %s", args, reason)
		}
	}

	denied := []string{
		`{"command":"rm -rf /"}`,
		`{"command":"echo $(id)"}`,
		`{"command":"echo hi &"}`,
		`{"command":"sort -o /tmp/out /tmp/a"}`,
		`{"command":"date -s '2026-01-01'"}`,
		`{"command":"ps e"}`,
		`{"command":"cat ~/.ssh/config"}`,
		`{"command":"cat .env"}`,
	}
	for _, args := range denied {
		if ok, _ := DecideBash(args); ok {
			t.Errorf("%s must be denied", args)
		}
	}
}

func TestDecideWriteWorkspace(t *testing.T) {
	root := t.TempDir()
	if ok, _ := DecideWrite(`{"file_path":"a.txt"}`, root); !ok {
		t.Fatal("relative workspace write should be allowed")
	}
	if ok, _ := DecideWrite(`{"file_path":"`+filepath.Join(root, "sub", "a.txt")+`"}`, root); !ok {
		t.Fatal("absolute workspace write should be allowed")
	}
	if ok, _ := DecideWrite(`{"file_path":"/tmp/x.txt"}`, root); !ok {
		t.Fatal("/tmp write should be allowed")
	}
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	if ok, _ := DecideWrite(`{"file_path":"`+filepath.Join(cwd, "outside.txt")+`"}`, root); ok {
		t.Fatal("write outside workspace must be denied")
	}
	if ok, _ := DecideWrite(`{"file_path":"/etc/passwd"}`, root); ok {
		t.Fatal("/etc/passwd must be denied")
	}
}

func TestDecideWriteRejectsSymlinkEscape(t *testing.T) {
	root := t.TempDir()
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	outside, err := os.MkdirTemp(cwd, ".policy-outside-")
	if err != nil {
		t.Fatalf("temp dir outside workspace: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(outside) })
	if err := os.Symlink(outside, filepath.Join(root, "escape")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	args := `{"file_path":"` + filepath.Join(root, "escape", "x.txt") + `"}`
	if ok, reason := DecideWrite(args, root); ok {
		t.Fatalf("symlink escape must be denied, allowed: %s", reason)
	}
}

func TestDecideModes(t *testing.T) {
	if ok, _ := Decide(Allow, "Bash", `{"command":"rm -rf /"}`, "."); !ok {
		t.Fatal("allow mode must approve")
	}
	if ok, _ := Decide(Deny, "Read", "{}", "."); ok {
		t.Fatal("deny mode must reject")
	}
	if ok, _ := Decide(Auto, "Unknown", "{}", "."); ok {
		t.Fatal("auto mode must fail closed for unknown tools")
	}
}
