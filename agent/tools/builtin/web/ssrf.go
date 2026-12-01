// Package web provides WebFetch and WebSearch with SSRF and size protections.
package web

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"syscall"
	"time"
)

// errForbiddenAddress marks a URL whose host — either as an IP literal or as
// any of its DNS resolution results — is not a permitted public destination.
var errForbiddenAddress = errors.New("web fetch: destination address is not allowed")

// cloudMetadataIPv4 is the IPv4 endpoint of the most widely used instance
// metadata service (AWS, GCP, Azure, OpenStack). It lies inside
// 169.254.0.0/16 (link-local), which is rejected anyway; listing it explicitly
// documents the intent.
var cloudMetadataIPv4 = net.ParseIP("169.254.169.254")

// blockFunc reports whether connecting to ip must be refused.
type blockFunc func(ip net.IP) bool

// isForbiddenIP reports whether ip is loopback, unspecified, private,
// link-local, multicast, or a cloud metadata endpoint. IPv4-mapped IPv6
// addresses are normalised to IPv4 before classification so that, for
// example, ::ffff:127.0.0.1 is rejected too.
func isForbiddenIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	if v4 := ip.To4(); v4 != nil {
		ip = v4
	}
	switch {
	case ip.IsLoopback(),
		ip.IsUnspecified(),
		ip.IsPrivate(),
		ip.IsLinkLocalUnicast(),
		ip.IsLinkLocalMulticast(),
		ip.IsMulticast(),
		ip.Equal(cloudMetadataIPv4):
		return true
	}
	return false
}

// ssrfPolicy validates fetch destinations before dialing. The dialer applies
// the same block function again at connect time (see newSSRFDialer), so a DNS
// record that changes between validation and dialing cannot reach an internal
// address.
type ssrfPolicy struct {
	block  blockFunc
	lookup func(ctx context.Context, host string) ([]net.IPAddr, error)
}

func newSSRFPolicy(block blockFunc) *ssrfPolicy {
	return &ssrfPolicy{
		block:  block,
		lookup: net.DefaultResolver.LookupIPAddr,
	}
}

// validateURL rejects rawURL when its host is forbidden or resolves to a
// forbidden address.
func (p *ssrfPolicy) validateURL(ctx context.Context, rawURL string) error {
	u, err := url.Parse(rawURL)
	if err != nil {
		return fmt.Errorf("web fetch: parse url: %w", err)
	}
	return p.validateHost(ctx, u.Hostname())
}

// validateHost applies the policy to a bare host name or IP literal. Every
// resolved address is checked, not just the first, so a name that mixes public
// and private records is rejected.
func (p *ssrfPolicy) validateHost(ctx context.Context, host string) error {
	host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	if host == "" {
		return fmt.Errorf("%w: empty host", errForbiddenAddress)
	}
	if ip := net.ParseIP(host); ip != nil {
		if p.block(ip) {
			return fmt.Errorf("%w: %s", errForbiddenAddress, ip)
		}
		return nil
	}
	addrs, err := p.lookup(ctx, host)
	if err != nil {
		return fmt.Errorf("web fetch: resolve %q: %w", host, err)
	}
	if len(addrs) == 0 {
		return fmt.Errorf("%w: %q resolved to no addresses", errForbiddenAddress, host)
	}
	for _, addr := range addrs {
		if p.block(addr.IP) {
			return fmt.Errorf("%w: %q resolves to %s", errForbiddenAddress, host, addr.IP)
		}
	}
	return nil
}

// newSSRFDialer returns a dialer whose Control hook re-checks the actual IP
// being connected to. Control runs after name resolution on every TCP
// connection, including redirect hops, so validating a host once up front is
// not enough to be safe against DNS rebinding.
func newSSRFDialer(block blockFunc) *net.Dialer {
	d := &net.Dialer{
		Timeout:   30 * time.Second,
		KeepAlive: 30 * time.Second,
	}
	d.Control = func(_, address string, _ syscall.RawConn) error {
		host, _, err := net.SplitHostPort(address)
		if err != nil {
			return fmt.Errorf("%w: malformed dial address %q", errForbiddenAddress, address)
		}
		if i := strings.IndexByte(host, '%'); i >= 0 { // strip IPv6 zone
			host = host[:i]
		}
		ip := net.ParseIP(host)
		if ip == nil {
			return fmt.Errorf("%w: non-IP dial address %q", errForbiddenAddress, host)
		}
		if block(ip) {
			return fmt.Errorf("%w: %s", errForbiddenAddress, ip)
		}
		return nil
	}
	return d
}
