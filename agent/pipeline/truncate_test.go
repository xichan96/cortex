package pipeline

import (
	"context"
	"os"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestSanitizeTruncatesWithinBudget(t *testing.T) {
	big := strings.Repeat("a", 5000)
	tool := newTool("big", func(context.Context, map[string]interface{}) (interface{}, error) {
		return big, nil
	})
	p := newTestPipeline(t, Config{Truncation: Truncation{DefaultMaxBytes: 800}})
	r, err := p.ExecuteOne(context.Background(), testCall("c1", "big", tool, nil))
	if err != nil {
		t.Fatalf("unexpected fatal: %v", err)
	}
	text := r.Text()
	if len(text) > 800 {
		t.Fatalf("truncated length = %d, want <= 800", len(text))
	}
	if !strings.Contains(text, "truncated") {
		t.Fatalf("missing omission marker: %q", text)
	}
	if !strings.Contains(text, "Output:") {
		t.Fatalf("missing header guide: %q", text)
	}
	if !strings.Contains(text, "original_bytes: 5000") {
		t.Fatalf("missing header metadata: %q", text)
	}
}

func TestSanitizeRespectsToolBudgetOverride(t *testing.T) {
	tool := newTool("big", func(context.Context, map[string]interface{}) (interface{}, error) {
		return strings.Repeat("x", 4000), nil
	})
	tool.meta.MaxTruncationLength = 120
	p := newTestPipeline(t, Config{Truncation: Truncation{DefaultMaxBytes: 5000}})
	r, err := p.ExecuteOne(context.Background(), testCall("c1", "big", tool, nil))
	if err != nil {
		t.Fatalf("unexpected fatal: %v", err)
	}
	if len(r.Text()) > 120 {
		t.Fatalf("length = %d, want <= 120 (tool budget)", len(r.Text()))
	}
}

func TestSanitizeIsUTF8Safe(t *testing.T) {
	big := strings.Repeat("工具管线", 800)
	tool := newTool("big", func(context.Context, map[string]interface{}) (interface{}, error) {
		return big, nil
	})
	p := newTestPipeline(t, Config{Truncation: Truncation{DefaultMaxBytes: 257}})
	r, err := p.ExecuteOne(context.Background(), testCall("c1", "big", tool, nil))
	if err != nil {
		t.Fatalf("unexpected fatal: %v", err)
	}
	text := r.Text()
	if len(text) > 257 {
		t.Fatalf("length = %d, want <= 257", len(text))
	}
	if !utf8.ValidString(text) {
		t.Fatalf("truncation split a rune")
	}
}

func TestSanitizeSpillsOversizedOutput(t *testing.T) {
	big := strings.Repeat("z", 20000)
	tool := newTool("big", func(context.Context, map[string]interface{}) (interface{}, error) {
		return big, nil
	})
	var spilledCallID string
	spill := SpillWriterFunc(func(_ context.Context, c *Call, content string) (string, error) {
		spilledCallID = c.ID
		if content != big {
			t.Errorf("spill received %d bytes, want full %d", len(content), len(big))
		}
		return "/tmp/big-output.txt", nil
	})
	p := newTestPipeline(t, Config{Truncation: Truncation{DefaultMaxBytes: 500, Spill: spill}})
	r, err := p.ExecuteOne(context.Background(), testCall("c1", "big", tool, nil))
	if err != nil {
		t.Fatalf("unexpected fatal: %v", err)
	}
	if spilledCallID != "c1" {
		t.Fatalf("spill call id = %q", spilledCallID)
	}
	text := r.Text()
	if len(text) > 500 {
		t.Fatalf("length = %d, want <= 500", len(text))
	}
	if !strings.Contains(text, "Full output saved to") {
		t.Fatalf("missing spill hint: %q", text)
	}
}

func TestSanitizeDoesNotSpillWhenSpillFails(t *testing.T) {
	big := strings.Repeat("z", 20000)
	tool := newTool("big", func(context.Context, map[string]interface{}) (interface{}, error) {
		return big, nil
	})
	spill := SpillWriterFunc(func(context.Context, *Call, string) (string, error) {
		return "", os.ErrPermission
	})
	p := newTestPipeline(t, Config{Truncation: Truncation{DefaultMaxBytes: 200, Spill: spill}})
	r, err := p.ExecuteOne(context.Background(), testCall("c1", "big", tool, nil))
	if err != nil {
		t.Fatalf("unexpected fatal: %v", err)
	}
	text := r.Text()
	if len(text) > 200 {
		t.Fatalf("length = %d, want <= 200", len(text))
	}
	if !strings.Contains(text, "truncated") {
		t.Fatalf("expected in-context fallback truncation: %q", text)
	}
}

func TestSmallResultsAreNotTruncated(t *testing.T) {
	tool := newTool("small", func(context.Context, map[string]interface{}) (interface{}, error) {
		return "short", nil
	})
	p := newTestPipeline(t, Config{Truncation: Truncation{DefaultMaxBytes: 10}})
	r, err := p.ExecuteOne(context.Background(), testCall("c1", "small", tool, nil))
	if err != nil {
		t.Fatalf("unexpected fatal: %v", err)
	}
	if got := r.Text(); got != "short" {
		t.Fatalf("text = %q, want verbatim", got)
	}
}

func TestDirSpillWriterSanitizesFileName(t *testing.T) {
	dir := t.TempDir()
	w := DirSpillWriter{Dir: dir}
	path, err := w.Spill(context.Background(), &Call{ID: "../../evil/id"}, "body")
	if err != nil {
		t.Fatalf("spill: %v", err)
	}
	if !strings.HasPrefix(path, dir) {
		t.Fatalf("spill escaped dir: %s", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read spill: %v", err)
	}
	if string(data) != "body" {
		t.Fatalf("spill content = %q", data)
	}
}

func TestSpillThresholdFactorSpillsAtBudget(t *testing.T) {
	// 2x over a 500-byte budget: below the default factor of 8, so the
	// historical behavior truncates in-context and never spills.
	big := strings.Repeat("z", 1000)
	tool := newTool("big", func(context.Context, map[string]interface{}) (interface{}, error) {
		return big, nil
	})
	spilled := false
	spill := SpillWriterFunc(func(context.Context, *Call, string) (string, error) {
		spilled = true
		return "/tmp/big-output.txt", nil
	})
	p := newTestPipeline(t, Config{Truncation: Truncation{DefaultMaxBytes: 500, Spill: spill}})
	if _, err := p.ExecuteOne(context.Background(), testCall("c1", "big", tool, nil)); err != nil {
		t.Fatalf("unexpected fatal: %v", err)
	}
	if spilled {
		t.Fatal("default factor 8 must not spill output that is only 2x over budget")
	}

	// Factor 1 spills as soon as output exceeds the budget.
	spilled = false
	p = newTestPipeline(t, Config{Truncation: Truncation{
		DefaultMaxBytes:      500,
		Spill:                spill,
		SpillThresholdFactor: 1,
	}})
	r, err := p.ExecuteOne(context.Background(), testCall("c1", "big", tool, nil))
	if err != nil {
		t.Fatalf("unexpected fatal: %v", err)
	}
	if !spilled {
		t.Fatal("factor 1 must spill output that exceeds the budget")
	}
	if !strings.Contains(r.Text(), "Full output saved to") {
		t.Fatalf("missing spill hint: %q", r.Text())
	}
}

func TestSpillThresholdFactorNegativeDisablesSpill(t *testing.T) {
	big := strings.Repeat("z", 20000)
	tool := newTool("big", func(context.Context, map[string]interface{}) (interface{}, error) {
		return big, nil
	})
	spilled := false
	spill := SpillWriterFunc(func(context.Context, *Call, string) (string, error) {
		spilled = true
		return "/tmp/big-output.txt", nil
	})
	p := newTestPipeline(t, Config{Truncation: Truncation{
		DefaultMaxBytes:      200,
		Spill:                spill,
		SpillThresholdFactor: -1,
	}})
	r, err := p.ExecuteOne(context.Background(), testCall("c1", "big", tool, nil))
	if err != nil {
		t.Fatalf("unexpected fatal: %v", err)
	}
	if spilled {
		t.Fatal("a negative factor must disable spilling")
	}
	if len(r.Text()) > 200 {
		t.Fatalf("length = %d, want <= 200", len(r.Text()))
	}
}

func TestSpillRetainHeadTailKeepsPreviewAndNotice(t *testing.T) {
	big := "HEAD-" + strings.Repeat("z", 20000) + "-TAIL"
	tool := newTool("big", func(context.Context, map[string]interface{}) (interface{}, error) {
		return big, nil
	})
	spill := SpillWriterFunc(func(context.Context, *Call, string) (string, error) {
		return "/tmp/big-output.txt", nil
	})
	p := newTestPipeline(t, Config{Truncation: Truncation{
		DefaultMaxBytes:      800,
		Spill:                spill,
		SpillThresholdFactor: 1,
		RetainHeadTail:       true,
	}})
	r, err := p.ExecuteOne(context.Background(), testCall("c1", "big", tool, nil))
	if err != nil {
		t.Fatalf("unexpected fatal: %v", err)
	}
	text := r.Text()
	if len(text) > 800 {
		t.Fatalf("length = %d, want <= 800", len(text))
	}
	if !strings.Contains(text, "\nOutput:\nHEAD-") {
		t.Fatalf("head of the output must survive the spill: %q", text[:40])
	}
	if !strings.HasSuffix(text, "-TAIL") {
		t.Fatalf("tail of the output must survive the spill: %q", text[len(text)-40:])
	}
	if !strings.Contains(text, "bytes omitted") {
		t.Fatalf("missing omission notice: %q", text)
	}
	if !strings.Contains(text, "/tmp/big-output.txt") {
		t.Fatalf("missing spill path: %q", text)
	}
	if !strings.Contains(text, "original_bytes: 20010") {
		t.Fatalf("missing header metadata: %q", text)
	}
}

func TestSpillRetainHeadTailIsUTF8Safe(t *testing.T) {
	big := strings.Repeat("工具管线", 2000)
	tool := newTool("big", func(context.Context, map[string]interface{}) (interface{}, error) {
		return big, nil
	})
	spill := SpillWriterFunc(func(context.Context, *Call, string) (string, error) {
		return "/tmp/utf8.txt", nil
	})
	p := newTestPipeline(t, Config{Truncation: Truncation{
		DefaultMaxBytes:      501,
		Spill:                spill,
		SpillThresholdFactor: 1,
		RetainHeadTail:       true,
	}})
	r, err := p.ExecuteOne(context.Background(), testCall("c1", "big", tool, nil))
	if err != nil {
		t.Fatalf("unexpected fatal: %v", err)
	}
	text := r.Text()
	if len(text) > 501 {
		t.Fatalf("length = %d, want <= 501", len(text))
	}
	if !utf8.ValidString(text) {
		t.Fatal("head/tail split a rune")
	}
}

func TestSpillSkipToolsNeverSpill(t *testing.T) {
	big := strings.Repeat("z", 20000)
	tool := newTool("Read", func(context.Context, map[string]interface{}) (interface{}, error) {
		return big, nil
	})
	spilled := false
	spill := SpillWriterFunc(func(context.Context, *Call, string) (string, error) {
		spilled = true
		return "/tmp/big-output.txt", nil
	})
	p := newTestPipeline(t, Config{Truncation: Truncation{
		DefaultMaxBytes:      400,
		Spill:                spill,
		SpillThresholdFactor: 1,
		SkipTools:            []string{"read"},
	}})
	r, err := p.ExecuteOne(context.Background(), testCall("c1", "Read", tool, nil))
	if err != nil {
		t.Fatalf("unexpected fatal: %v", err)
	}
	if spilled {
		t.Fatal("a skipped tool must never be spilled")
	}
	text := r.Text()
	if len(text) > 400 {
		t.Fatalf("length = %d, want <= 400", len(text))
	}
	if !strings.Contains(text, "truncated") {
		t.Fatalf("expected in-context truncation: %q", text)
	}
}

func TestSpillNoticeFormatterOverridesNotice(t *testing.T) {
	big := strings.Repeat("z", 20000)
	tool := newTool("big", func(context.Context, map[string]interface{}) (interface{}, error) {
		return big, nil
	})
	spill := SpillWriterFunc(func(context.Context, *Call, string) (string, error) {
		return "/tmp/big-output.txt", nil
	})
	p := newTestPipeline(t, Config{Truncation: Truncation{
		DefaultMaxBytes:      600,
		Spill:                spill,
		SpillThresholdFactor: 1,
		RetainHeadTail:       true,
		NoticeFormatter: func(omitted int, path string) string {
			return "\n[custom notice " + path + "]\n"
		},
	}})
	r, err := p.ExecuteOne(context.Background(), testCall("c1", "big", tool, nil))
	if err != nil {
		t.Fatalf("unexpected fatal: %v", err)
	}
	if !strings.Contains(r.Text(), "[custom notice /tmp/big-output.txt]") {
		t.Fatalf("custom notice missing: %q", r.Text())
	}
}
