package web

import (
	"bytes"
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestIsForbiddenIP(t *testing.T) {
	cases := []struct {
		name string
		ip   string
		want bool
	}{
		{"public ipv4", "93.184.216.34", false},
		{"public ipv4 dns", "8.8.8.8", false},
		{"public ipv6", "2606:4700:4700::1111", false},

		{"loopback ipv4", "127.0.0.1", true},
		{"loopback ipv4 range", "127.10.20.30", true},
		{"loopback ipv6", "::1", true},
		{"ipv4-mapped loopback", "::ffff:127.0.0.1", true},

		{"unspecified ipv4", "0.0.0.0", true},
		{"unspecified ipv6", "::", true},

		{"private 10/8", "10.0.0.1", true},
		{"private 172.16/12 low", "172.16.0.1", true},
		{"private 172.16/12 high", "172.31.255.255", true},
		{"public below 172.16/12", "172.15.255.255", false},
		{"public above 172.16/12", "172.32.0.1", false},
		{"private 192.168/16", "192.168.1.1", true},
		{"public below 192.168/16", "192.167.255.255", false},
		{"ipv4-mapped private", "::ffff:10.1.2.3", true},

		{"unique-local fc00::/7", "fc00::1", true},
		{"unique-local fd00::/8", "fdff::1", true},

		{"link-local ipv4", "169.254.1.1", true},
		{"cloud metadata", "169.254.169.254", true},
		{"link-local ipv6", "fe80::1", true},

		{"multicast ipv4", "224.0.0.1", true},
		{"multicast ipv6", "ff02::1", true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ip := net.ParseIP(tc.ip)
			if ip == nil {
				t.Fatalf("invalid test IP %q", tc.ip)
			}
			if got := isForbiddenIP(ip); got != tc.want {
				t.Fatalf("isForbiddenIP(%s) = %v, want %v", tc.ip, got, tc.want)
			}
		})
	}
}

func TestSSRFPolicyValidateHost(t *testing.T) {
	cases := []struct {
		name    string
		host    string
		ips     []string
		wantErr bool
	}{
		{"public ipv4 literal", "93.184.216.34", nil, false},
		{"public ipv6 literal", "2606:4700:4700::1111", nil, false},
		{"loopback literal", "127.0.0.1", nil, true},
		{"loopback ipv6 literal", "::1", nil, true},
		{"bracketed loopback ipv6", "[::1]", nil, true},
		{"unspecified literal", "0.0.0.0", nil, true},
		{"private literal", "10.0.0.1", nil, true},
		{"metadata literal", "169.254.169.254", nil, true},
		{"link-local ipv6 literal", "fe80::1", nil, true},
		{"multicast literal", "224.0.0.1", nil, true},

		{"hostname all public", "example.com", []string{"93.184.216.34", "2606:4700:4700::1111"}, false},
		{"hostname mixed public and private", "mixed.example", []string{"93.184.216.34", "10.0.0.5"}, true},
		{"hostname loopback", "localhost", []string{"127.0.0.1", "::1"}, true},
		{"hostname metadata", "metadata.example", []string{"169.254.169.254"}, true},
		{"hostname resolves to nothing", "empty.example", nil, true},
		{"empty host", "", nil, true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := &ssrfPolicy{
				block: isForbiddenIP,
				lookup: func(context.Context, string) ([]net.IPAddr, error) {
					addrs := make([]net.IPAddr, 0, len(tc.ips))
					for _, s := range tc.ips {
						addrs = append(addrs, net.IPAddr{IP: net.ParseIP(s)})
					}
					return addrs, nil
				},
			}
			err := p.validateHost(context.Background(), tc.host)
			if tc.wantErr {
				if !errors.Is(err, errForbiddenAddress) {
					t.Fatalf("validateHost(%q) = %v, want errForbiddenAddress", tc.host, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("validateHost(%q) = %v, want nil", tc.host, err)
			}
		})
	}
}

func TestSSRFPolicyValidateHostLookupError(t *testing.T) {
	want := errors.New("resolver down")
	p := &ssrfPolicy{
		block:  isForbiddenIP,
		lookup: func(context.Context, string) ([]net.IPAddr, error) { return nil, want },
	}
	err := p.validateHost(context.Background(), "example.com")
	if !errors.Is(err, want) {
		t.Fatalf("lookup error not propagated, got %v", err)
	}
}

func TestSSRFDialerControl(t *testing.T) {
	cases := []struct {
		name    string
		addr    string
		wantErr bool
	}{
		{"public ipv4", "93.184.216.34:443", false},
		{"public ipv6", "[2606:4700:4700::1111]:443", false},
		{"loopback ipv4", "127.0.0.1:80", true},
		{"loopback ipv6", "[::1]:80", true},
		{"private ipv4", "10.0.0.1:80", true},
		{"private ipv4 192.168", "192.168.0.1:80", true},
		{"cloud metadata", "169.254.169.254:80", true},
		{"link-local ipv6", "[fe80::1]:80", true},
		{"zoned link-local ipv6", "[fe80::1%en0]:80", true},
		{"malformed address", "not-an-address", true},
	}

	d := newSSRFDialer(isForbiddenIP)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := d.Control("tcp", tc.addr, nil)
			if (err != nil) != tc.wantErr {
				t.Fatalf("Control(%q) = %v, wantErr %v", tc.addr, err, tc.wantErr)
			}
		})
	}
}

func TestSSRFDialerControlLoopbackTestOverride(t *testing.T) {
	block := func(ip net.IP) bool {
		if ip != nil && ip.IsLoopback() {
			return false
		}
		return isForbiddenIP(ip)
	}
	d := newSSRFDialer(block)

	if err := d.Control("tcp", "127.0.0.1:80", nil); err != nil {
		t.Fatalf("loopback must be allowed by test override, got %v", err)
	}
	if err := d.Control("tcp", "[::1]:80", nil); err != nil {
		t.Fatalf("ipv6 loopback must be allowed by test override, got %v", err)
	}
	if err := d.Control("tcp", "10.0.0.1:80", nil); err == nil {
		t.Fatal("private address must stay blocked even with loopback override")
	}
}

func TestWebFetchRejectsForbiddenURLs(t *testing.T) {
	tool := newWebFetchTool(false)

	urls := []string{
		"http://127.0.0.1/",
		"http://127.10.20.30:8080/",
		"http://[::1]/",
		"http://0.0.0.0/",
		"http://[::]/",
		"http://10.0.0.1/",
		"http://172.16.0.1/",
		"http://192.168.1.1/",
		"http://169.254.169.254/latest/meta-data/",
		"http://[fe80::1]/",
		"http://[fc00::1]/",
		"http://224.0.0.1/",
	}
	for _, raw := range urls {
		t.Run(raw, func(t *testing.T) {
			_, err := tool.Execute(context.Background(), map[string]interface{}{"url": raw})
			if !errors.Is(err, errForbiddenAddress) {
				t.Fatalf("Execute(%q) = %v, want errForbiddenAddress", raw, err)
			}
		})
	}
}

// TestWebFetchBoundsBodyWithoutContentLength pins the read-side size guard: a
// chunked response has no Content-Length, so checking the header alone lets an
// attacker stream an unbounded body into memory.
func TestWebFetchBoundsBodyWithoutContentLength(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		// Flush before writing so net/http cannot derive a Content-Length.
		w.(http.Flusher).Flush()
		chunk := bytes.Repeat([]byte("a"), 32*1024)
		var written int64
		for written <= maxResponseSize {
			n, err := w.Write(chunk)
			if err != nil {
				return
			}
			written += int64(n)
		}
	}))
	defer srv.Close()

	tool := newWebFetchTool(true)
	_, err := tool.Execute(context.Background(), map[string]interface{}{"url": srv.URL})
	if err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("Execute() = %v, want response-too-large error", err)
	}
}

func TestWebFetchAllowsLoopbackOnlyForTests(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write([]byte("hello from test server"))
	}))
	defer srv.Close()

	// Production behavior: loopback must be rejected.
	prod := newWebFetchTool(false)
	if _, err := prod.Execute(context.Background(), map[string]interface{}{"url": srv.URL}); !errors.Is(err, errForbiddenAddress) {
		t.Fatalf("production tool must reject loopback, got %v", err)
	}

	// Explicit in-package toggle: fetch still works end to end.
	tool := newWebFetchTool(true)
	res, err := tool.Execute(context.Background(), map[string]interface{}{"url": srv.URL})
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	out, _ := res.(map[string]interface{})["output"].(string)
	if !strings.Contains(out, "hello from test server") {
		t.Fatalf("unexpected output %q", out)
	}
}

func TestWebFetchBlocksRedirectToForbiddenAddress(t *testing.T) {
	targets := []string{
		"http://169.254.169.254/latest/meta-data/",
		"http://10.0.0.1/admin",
		"http://192.168.0.1/",
		"http://[fe80::1]/",
	}

	for _, target := range targets {
		t.Run(target, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, target, http.StatusFound)
			}))
			defer srv.Close()

			// The source server is loopback, allowed by the test toggle; the
			// redirect target must still be rejected.
			tool := newWebFetchTool(true)
			_, err := tool.Execute(context.Background(), map[string]interface{}{"url": srv.URL})
			if !errors.Is(err, errForbiddenAddress) {
				t.Fatalf("redirect to %q = %v, want errForbiddenAddress", target, err)
			}
		})
	}
}

func TestWebFetchFollowsAllowedRedirect(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write([]byte("redirected body"))
	}))
	defer target.Close()

	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusFound)
	}))
	defer source.Close()

	tool := newWebFetchTool(true)
	res, err := tool.Execute(context.Background(), map[string]interface{}{"url": source.URL})
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	out, _ := res.(map[string]interface{})["output"].(string)
	if !strings.Contains(out, "redirected body") {
		t.Fatalf("unexpected output %q", out)
	}
}
