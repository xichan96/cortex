package web

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/xichan96/cortex/agent/types"
)

// --- WebFetch constructors and metadata -----------------------------------

func TestWebFetchToolMetadata(t *testing.T) {
	tool := NewWebFetchTool()
	if tool.Name() != "WebFetch" {
		t.Errorf("Name = %q, want WebFetch", tool.Name())
	}
	if strings.TrimSpace(tool.Description()) == "" {
		t.Error("Description is empty")
	}
	schema := tool.Schema()
	props := schema["properties"].(map[string]interface{})
	for _, key := range []string{"url", "prompt", "format", "timeout"} {
		if _, ok := props[key]; !ok {
			t.Errorf("schema missing %q", key)
		}
	}
	req := schema["required"].([]string)
	if len(req) != 1 || req[0] != "url" {
		t.Errorf("required = %v, want [url]", req)
	}
	m := tool.Metadata()
	if m.SourceNodeName != "WebFetch" || m.ToolType != "web" || m.IsFromToolkit {
		t.Errorf("metadata = %+v", m)
	}
	var _ types.Tool = (*WebFetchTool)(nil)
}

func TestWebFetchArgumentValidation(t *testing.T) {
	tool := newWebFetchTool(true)
	cases := []struct {
		name  string
		input map[string]interface{}
		want  string
	}{
		{"missing url", map[string]interface{}{}, "url is required"},
		{"non-string url", map[string]interface{}{"url": 42}, "url is required"},
		{"ftp scheme", map[string]interface{}{"url": "ftp://example.com/x"}, "http://"},
		{"file scheme", map[string]interface{}{"url": "file:///etc/passwd"}, "http://"},
		{"invalid url", map[string]interface{}{"url": "http://[::1"}, "parse url"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := tool.Execute(context.Background(), tc.input)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want %q", err, tc.want)
			}
		})
	}
}

// --- WebFetch execute branches --------------------------------------------

func newHTMLServer(body, contentType string) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", contentType)
		_, _ = w.Write([]byte(body))
	}))
}

func fetchOutput(t *testing.T, tool types.Tool, input map[string]interface{}) map[string]interface{} {
	t.Helper()
	res, err := tool.Execute(context.Background(), input)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	m, ok := res.(map[string]interface{})
	if !ok {
		t.Fatalf("result type = %T, want map", res)
	}
	return m
}

func TestWebFetchMarkdownFormats(t *testing.T) {
	tool := newWebFetchTool(true)

	t.Run("html to markdown", func(t *testing.T) {
		srv := newHTMLServer("<h2>Heading</h2><p>Body text</p>", "text/html; charset=utf-8")
		defer srv.Close()
		m := fetchOutput(t, tool, map[string]interface{}{"url": srv.URL, "format": "markdown"})
		if out, _ := m["output"].(string); out == "" {
			t.Error("markdown output is empty")
		}
		if title, _ := m["title"].(string); !strings.Contains(title, "text/html") {
			t.Errorf("title = %q", title)
		}
	})

	t.Run("plain text passthrough", func(t *testing.T) {
		srv := newHTMLServer("plain body", "text/plain")
		defer srv.Close()
		m := fetchOutput(t, tool, map[string]interface{}{"url": srv.URL})
		if m["output"] != "plain body" {
			t.Errorf("output = %v", m["output"])
		}
	})

	t.Run("non-string format defaults to markdown", func(t *testing.T) {
		srv := newHTMLServer("raw body", "text/plain")
		defer srv.Close()
		m := fetchOutput(t, tool, map[string]interface{}{"url": srv.URL, "format": 5})
		if m["output"] != "raw body" {
			t.Errorf("output = %v", m["output"])
		}
	})
}

func TestWebFetchTextFormatStripsScripts(t *testing.T) {
	body := `<html><head><style>.x{color:red}</style></head><body>` +
		`<script>evil()</script><p>Hello &amp; goodbye</p><noscript>ignored</noscript></body></html>`
	srv := newHTMLServer(body, "text/html")
	defer srv.Close()

	m := fetchOutput(t, newWebFetchTool(true), map[string]interface{}{"url": srv.URL, "format": "text"})
	out, _ := m["output"].(string)
	if !strings.Contains(out, "Hello & goodbye") {
		t.Errorf("output = %q, want entity-decoded text", out)
	}
	for _, banned := range []string{"evil()", "color:red", "ignored"} {
		if strings.Contains(out, banned) {
			t.Errorf("output still contains %q: %q", banned, out)
		}
	}
}

func TestWebFetchPlainTextWithTextFormat(t *testing.T) {
	srv := newHTMLServer("just text", "text/plain")
	defer srv.Close()
	m := fetchOutput(t, newWebFetchTool(true), map[string]interface{}{"url": srv.URL, "format": "text"})
	if m["output"] != "just text" {
		t.Errorf("output = %v", m["output"])
	}
}

func TestWebFetchHTMLFormatAndUnknownFormat(t *testing.T) {
	srv := newHTMLServer("<p>keep tags</p>", "text/html")
	defer srv.Close()
	tool := newWebFetchTool(true)

	m := fetchOutput(t, tool, map[string]interface{}{"url": srv.URL, "format": "html"})
	if m["output"] != "<p>keep tags</p>" {
		t.Errorf("html output = %v", m["output"])
	}
	m = fetchOutput(t, tool, map[string]interface{}{"url": srv.URL, "format": "weird"})
	if m["output"] != "<p>keep tags</p>" {
		t.Errorf("unknown-format output = %v", m["output"])
	}
}

func TestWebFetchImageAttachment(t *testing.T) {
	payload := []byte{0x89, 0x50, 0x4e, 0x47}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(payload)
	}))
	defer srv.Close()

	m := fetchOutput(t, newWebFetchTool(true), map[string]interface{}{"url": srv.URL})
	if m["output"] != "Image fetched successfully" {
		t.Errorf("output = %v", m["output"])
	}
	atts, ok := m["attachments"].([]map[string]interface{})
	if !ok || len(atts) != 1 {
		t.Fatalf("attachments = %v", m["attachments"])
	}
	if atts[0]["mime"] != "image/png" {
		t.Errorf("mime = %v", atts[0]["mime"])
	}
	if url, _ := atts[0]["url"].(string); !strings.HasPrefix(url, "data:image/png;base64,") {
		t.Errorf("attachment url = %q", url)
	}
}

func TestWebFetchSVGIsNotAnAttachment(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/svg+xml")
		_, _ = w.Write([]byte("<svg></svg>"))
	}))
	defer srv.Close()

	m := fetchOutput(t, newWebFetchTool(true), map[string]interface{}{"url": srv.URL})
	if _, ok := m["attachments"]; ok {
		t.Errorf("svg must not be returned as an attachment: %v", m)
	}
	if m["output"] != "<svg></svg>" {
		t.Errorf("output = %v", m["output"])
	}
}

func TestWebFetchNonOKStatus(t *testing.T) {
	for _, status := range []int{http.StatusCreated, http.StatusNotFound, http.StatusInternalServerError} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(status)
			}))
			defer srv.Close()
			_, err := newWebFetchTool(true).Execute(context.Background(), map[string]interface{}{"url": srv.URL})
			if err == nil || !strings.Contains(err.Error(), strconv.Itoa(status)) {
				t.Fatalf("error = %v, want status %d", err, status)
			}
		})
	}
}

func TestWebFetchRejectsOversizedContentLength(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.Header().Set("Content-Length", strconv.FormatInt(maxResponseSize+1, 10))
	}))
	defer srv.Close()

	_, err := newWebFetchTool(true).Execute(context.Background(), map[string]interface{}{"url": srv.URL})
	if err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("error = %v, want too-large", err)
	}
}

func TestWebFetchContextCancellation(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write([]byte("late"))
	}))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := newWebFetchTool(true).Execute(ctx, map[string]interface{}{"url": srv.URL}); err == nil {
		t.Fatal("canceled context must return an error")
	}
}

func TestWebFetchTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(500 * time.Millisecond):
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := newWebFetchTool(true).Execute(ctx, map[string]interface{}{"url": srv.URL})
	if err == nil {
		t.Fatal("timed-out request must return an error")
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("timeout took %v, want prompt failure", elapsed)
	}
}

func TestWebFetchTimeoutArgumentBranches(t *testing.T) {
	srv := newHTMLServer("ok", "text/plain")
	defer srv.Close()
	tool := newWebFetchTool(true)

	for _, tc := range []struct {
		name  string
		input interface{}
	}{
		{"float seconds", float64(1)},
		{"int seconds", 2},
		{"clamped above max", float64(1000)},
		{"ignored zero", float64(0)},
		{"ignored wrong type", "5"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := tool.Execute(context.Background(), map[string]interface{}{
				"url": srv.URL, "timeout": tc.input,
			}); err != nil {
				t.Fatalf("Execute: %v", err)
			}
		})
	}
}

// --- HTML conversion helpers ---------------------------------------------

func TestExtractTextFromHTML(t *testing.T) {
	out, err := extractTextFromHTML(`<html><head><style>css</style></head><body>` +
		`<script>js()</script><h1>Title</h1><p>Hello &amp; bye</p>` +
		`<iframe src="x"></iframe><object></object><embed></embed></body></html>`)
	if err != nil {
		t.Fatalf("extractTextFromHTML: %v", err)
	}
	if !strings.Contains(out, "Title") || !strings.Contains(out, "Hello & bye") {
		t.Errorf("out = %q", out)
	}
	for _, banned := range []string{"js()", "css"} {
		if strings.Contains(out, banned) {
			t.Errorf("out still contains %q: %q", banned, out)
		}
	}
}

func TestConvertHTMLToMarkdown(t *testing.T) {
	out, err := convertHTMLToMarkdown("# Heading\n\nSome **bold** text\n")
	if err != nil {
		t.Fatalf("convertHTMLToMarkdown: %v", err)
	}
	if !strings.Contains(out, "<h1") || !strings.Contains(out, "<strong>bold</strong>") {
		t.Errorf("markdown conversion = %q", out)
	}
}

// --- SSRF gaps ------------------------------------------------------------

func TestIsForbiddenIPNil(t *testing.T) {
	if !isForbiddenIP(nil) {
		t.Error("nil IP must be forbidden")
	}
}

func TestSSRFDialerRejectsNonIPHost(t *testing.T) {
	d := newSSRFDialer(isForbiddenIP)
	if err := d.Control("tcp", "example.com:80", nil); err == nil {
		t.Fatal("non-IP dial address must be rejected")
	}
}

func TestSSRFValidateURL(t *testing.T) {
	privateLookup := &ssrfPolicy{
		block: isForbiddenIP,
		lookup: func(context.Context, string) ([]net.IPAddr, error) {
			return []net.IPAddr{{IP: net.ParseIP("10.0.0.7")}}, nil
		},
	}
	cases := []struct {
		name    string
		policy  *ssrfPolicy
		url     string
		wantErr bool
	}{
		{"public literal", newSSRFPolicy(isForbiddenIP), "https://93.184.216.34/path", false},
		{"loopback literal", newSSRFPolicy(isForbiddenIP), "http://127.0.0.1/", true},
		{"ipv6 loopback literal", newSSRFPolicy(isForbiddenIP), "http://[::1]:8080/", true},
		{"metadata literal", newSSRFPolicy(isForbiddenIP), "http://169.254.169.254/", true},
		{"empty host", newSSRFPolicy(isForbiddenIP), "http://", true},
		{"parse error", newSSRFPolicy(isForbiddenIP), "http://%zz", true},
		{"hostname resolves private", privateLookup, "http://example.com/", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.policy.validateURL(context.Background(), tc.url)
			if (err != nil) != tc.wantErr {
				t.Fatalf("validateURL(%q) = %v, wantErr %v", tc.url, err, tc.wantErr)
			}
			if tc.wantErr && !errors.Is(err, errForbiddenAddress) && !strings.Contains(err.Error(), "parse url") {
				t.Errorf("unexpected error kind: %v", err)
			}
		})
	}
}

// --- WebSearch constructors and metadata ----------------------------------

func TestWebSearchToolMetadata(t *testing.T) {
	tool := NewWebSearchTool()
	if tool.Name() != "WebSearch" {
		t.Errorf("Name = %q, want WebSearch", tool.Name())
	}
	if desc := tool.Description(); !strings.Contains(desc, strconv.Itoa(time.Now().Year())) {
		t.Errorf("Description missing current year: %q", desc)
	}
	schema := tool.Schema()
	props := schema["properties"].(map[string]interface{})
	for _, key := range []string{
		"query", "allowed_domains", "blocked_domains", "num_results",
		"livecrawl", "type", "context_max_characters",
	} {
		if _, ok := props[key]; !ok {
			t.Errorf("schema missing %q", key)
		}
	}
	req := schema["required"].([]string)
	if len(req) != 1 || req[0] != "query" {
		t.Errorf("required = %v, want [query]", req)
	}
	m := tool.Metadata()
	if m.SourceNodeName != "WebSearch" || m.ToolType != "web" || m.IsFromToolkit {
		t.Errorf("metadata = %+v", m)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, errors.New("read exploded") }

func TestWebSearchArgumentValidation(t *testing.T) {
	tool := NewWebSearchToolWithBaseURL("http://127.0.0.1:1")
	if _, err := tool.Execute(context.Background(), map[string]interface{}{}); err == nil {
		t.Fatal("missing query must error")
	}
	if _, err := tool.Execute(context.Background(), map[string]interface{}{"query": 3}); err == nil {
		t.Fatal("non-string query must error")
	}
	if _, err := tool.Execute(context.Background(), map[string]interface{}{"query": ""}); err == nil {
		t.Fatal("empty query must error")
	}
}

func TestWebSearchRequestOptionsForwarded(t *testing.T) {
	var got McpSearchRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Errorf("decode request: %v", err)
		}
		if r.Header.Get("Accept") != "application/json, text/event-stream" {
			t.Errorf("Accept = %q", r.Header.Get("Accept"))
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(sseStream(mcpContentFragment(1, "one"))))
	}))
	defer srv.Close()

	tool := NewWebSearchToolWithBaseURL(srv.URL)
	_, err := tool.Execute(context.Background(), map[string]interface{}{
		"query":                  "golang",
		"num_results":            float64(3),
		"livecrawl":              "preferred",
		"context_max_characters": float64(500),
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if got.Params.Arguments.Query != "golang" || got.Params.Arguments.NumResults != 3 ||
		got.Params.Arguments.Livecrawl != "preferred" || got.Params.Arguments.ContextMaxCharacters != 500 {
		t.Errorf("request arguments = %+v", got.Params.Arguments)
	}
	if got.Method != "tools/call" || got.Params.Name != "web_search_exa" {
		t.Errorf("request envelope = %+v", got)
	}
}

func TestWebSearchDefaultsForwarded(t *testing.T) {
	var got McpSearchRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&got)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	tool := NewWebSearchToolWithBaseURL(srv.URL)
	if _, err := tool.Execute(context.Background(), map[string]interface{}{"query": "x"}); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if got.Params.Arguments.NumResults != defaultNumResults {
		t.Errorf("numResults = %d, want %d", got.Params.Arguments.NumResults, defaultNumResults)
	}
	if got.Params.Arguments.Livecrawl != "fallback" {
		t.Errorf("livecrawl = %q, want fallback", got.Params.Arguments.Livecrawl)
	}
}

func TestWebSearchSkipsEmptyAndWhitespaceData(t *testing.T) {
	srv := newSearchServer("data: \n\ndata: {\"result\":{\"content\":[{\"type\":\"text\",\"text\":\"   \"}]}}\n\n", http.StatusOK)
	defer srv.Close()

	res, err := NewWebSearchToolWithBaseURL(srv.URL).Execute(context.Background(), map[string]interface{}{"query": "x"})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	out, _ := res.(map[string]interface{})["output"].(string)
	if !strings.Contains(out, "No search results") {
		t.Errorf("output = %q, want no-results message", out)
	}
}

func TestWebSearchRequestBuildError(t *testing.T) {
	tool := NewWebSearchToolWithBaseURL("://bad base")
	if _, err := tool.Execute(context.Background(), map[string]interface{}{"query": "x"}); err == nil {
		t.Fatal("unparseable base URL must error")
	}
}

func TestWebSearchTransportError(t *testing.T) {
	want := errors.New("dial failed")
	tool := &WebSearchTool{
		baseURL: "http://example.invalid",
		client: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, want
		})},
	}
	if _, err := tool.Execute(context.Background(), map[string]interface{}{"query": "x"}); !errors.Is(err, want) {
		t.Fatalf("error = %v, want transport error", err)
	}
}

func TestWebSearchScannerError(t *testing.T) {
	tool := &WebSearchTool{
		baseURL: "http://example.invalid",
		client: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(failingReader{}),
				Header:     make(http.Header),
			}, nil
		})},
	}
	_, err := tool.Execute(context.Background(), map[string]interface{}{"query": "x"})
	if err == nil || !strings.Contains(err.Error(), "read exploded") {
		t.Fatalf("error = %v, want scanner error", err)
	}
}
