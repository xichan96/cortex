// Command trace-replay reads session trace JSONL files and renders them as a
// readable conversation/tool sequence (text) or as structured JSON.
//
// It is a diagnostic tool, not a runtime CLI: the library itself remains
// embedding-first.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/xichan96/cortex/session/trace"
)

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "trace-replay:", err)
		os.Exit(1)
	}
}

func run(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("trace-replay", flag.ContinueOnError)
	fs.SetOutput(io.Discard)

	dir := fs.String("dir", "", "trace directory (required)")
	session := fs.String("session", "", "filter by session id")
	traceID := fs.String("trace", "", "filter by trace id")
	thread := fs.String("thread", "", "filter by thread id")
	format := fs.String("format", "text", "output format: text or json")
	jsonl := fs.Bool("jsonl", false, "write the raw filtered events as JSONL")

	if err := fs.Parse(args); err != nil {
		return err
	}
	if *dir == "" {
		return errors.New("--dir is required")
	}
	if *format != "text" && *format != "json" {
		return fmt.Errorf("unsupported --format %q (want text or json)", *format)
	}

	events, err := trace.LoadTraces(*dir, *session, *traceID, *thread)
	if err != nil {
		return err
	}
	if len(events) == 0 {
		return fmt.Errorf("no trace events found in %s", *dir)
	}

	if *jsonl {
		return trace.WriteJSONL(out, events)
	}
	if *format == "json" {
		encoded, err := json.MarshalIndent(trace.Reduce(events), "", "  ")
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(out, string(encoded))
		return err
	}
	_, err = io.WriteString(out, trace.RenderText(events))
	return err
}
