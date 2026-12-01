package sandbox_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/xichan96/cortex/pkg/sandbox"
)

// ExampleHostSandbox_Run runs a process without a shell and reads its captured
// stdout.
func ExampleHostSandbox_Run() {
	dir, err := os.MkdirTemp("", "sandbox-example")
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	defer func() { _ = os.RemoveAll(dir) }()

	sb, err := sandbox.NewHostSandbox(sandbox.HostOptions{Root: dir})
	if err != nil {
		fmt.Println("error:", err)
		return
	}

	result, err := sb.Run(context.Background(), sandbox.ExecSpec{
		Command: "echo",
		Args:    []string{"hello"},
	})
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	fmt.Println(strings.TrimSpace(string(result.Stdout)))
	// Output: hello
}

// ExampleHostSandbox_timeout shows ExecSpec.Timeout killing a runaway process:
// Run returns the ErrTimeout sentinel instead of waiting forever.
func ExampleHostSandbox_timeout() {
	dir, err := os.MkdirTemp("", "sandbox-example")
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	defer func() { _ = os.RemoveAll(dir) }()

	sb, err := sandbox.NewHostSandbox(sandbox.HostOptions{Root: dir})
	if err != nil {
		fmt.Println("error:", err)
		return
	}

	_, err = sb.Run(context.Background(), sandbox.ExecSpec{
		Command: "sleep",
		Args:    []string{"5"},
		Timeout: 50 * time.Millisecond,
	})
	fmt.Println(errors.Is(err, sandbox.ErrTimeout))
	// Output: true
}
