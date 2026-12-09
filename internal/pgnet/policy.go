package pgnet

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"github.com/kilerstack/kilerstack/internal/config"
	"github.com/kilerstack/kilerstack/internal/names"
)

// ErrBlocked is returned when a destination is not allowed.
var ErrBlocked = errors.New("destination address is not allowed")

// blockedPrefixes are address ranges a project's SQL may not reach: loopback,
// private networks (this includes the Docker bridge ranges), link-local
// (cloud metadata at 169.254.169.254), carrier-grade NAT, multicast and
// reserved ranges.
var blockedPrefixes = mustPrefixes(
	"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16", "172.16.0.0/12",
	"192.0.0.0/24", "192.0.2.0/24", "192.88.99.0/24", "192.168.0.0/16", "198.18.0.0/15",
	"198.51.100.0/24", "203.0.113.0/24", "224.0.0.0/4", "240.0.0.0/4",
	"::/128", "::1/128", "100::/64", "2001:db8::/32", "fc00::/7", "fe80::/10", "ff00::/8",
)

func mustPrefixes(s ...string) []netip.Prefix {
	out := make([]netip.Prefix, len(s))
	for i, p := range s {
		out[i] = netip.MustParsePrefix(p)
	}
	return out
}

// IsBlockedIP reports whether ip is in a range that projects may not reach.
// IPv4-mapped, NAT64 (64:ff9b::/96) and 6to4 (2002::/16) addresses are
// judged by the IPv4 address they carry.
func IsBlockedIP(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsValid() || ip.IsUnspecified() || ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsInterfaceLocalMulticast() {
		return true
	}
	if ip.Is6() {
		b := ip.As16()
		switch {
		case b[0] == 0x00 && b[1] == 0x64 && b[2] == 0xff && b[3] == 0x9b && allZero(b[4:12]): // 64:ff9b::/96
			return IsBlockedIP(netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]}))
		case b[0] == 0x20 && b[1] == 0x02: // 2002::/16, the IPv4 address follows
			return IsBlockedIP(netip.AddrFrom4([4]byte{b[2], b[3], b[4], b[5]}))
		}
	}
	for _, p := range blockedPrefixes {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}

func allZero(b []byte) bool {
	for _, x := range b {
		if x != 0 {
			return false
		}
	}
	return true
}

// origin is a destination that bypasses the address block list.
type origin struct {
	host   string // lower case
	port   string
	prefix string // path prefix with a trailing slash; empty = any path
	// rewrite sends the request to the kilerstack gateway (Policy.Gateway)
	// and keeps the original Host header. Used for the project's own URL.
	rewrite bool
}

// Policy decides where a project's requests may go. A project reaches public
// addresses and its own kilerstack URL. Everything else in a private network
// is refused, unless an operator lists it in KILERSTACK_NET_ALLOW.
type Policy struct {
	// Gateway is the address (host:port) where kilerstack serves; requests to
	// the project's own URL are sent there directly.
	Gateway string
	origins []origin
}

// Plan is the decision for one request hop.
type Plan struct {
	// URL is the URL to request (rewritten to the gateway for own-URL hops).
	URL *url.URL
	// Host is the Host header to send; empty keeps the URL host.
	Host string
	// AllowDial is the exact host:port that may be dialled although it is
	// in a blocked range. Empty means no exception.
	AllowDial string
}

// NewPolicy builds the policy of one project. gatewayIP is the Docker bridge
// address on Linux (may be empty). extraAllow is the value of
// KILERSTACK_NET_ALLOW: comma-separated host:port entries.
func NewPolicy(cfg *config.Config, ref, gatewayIP, extraAllow string) *Policy {
	p := &Policy{Gateway: gatewayDialAddr(cfg.Listen)}
	// The project's public URL: host mode (any path) or path mode (/p/<ref>).
	if u, err := url.Parse(cfg.ProjectURL(ref)); err == nil {
		p.add(u, true)
	}
	// Path mode on the address kilerstack listens on (and on KILERSTACK_PUBLIC_URL):
	// it works next to host mode, and local development uses it.
	if u, err := url.Parse("http://" + p.Gateway + "/p/" + ref); err == nil {
		p.add(u, true)
	}
	if cfg.PublicURL != "" {
		if u, err := url.Parse(cfg.PublicURL); err == nil {
			u.Path = "/p/" + ref
			p.add(u, true)
		}
	}
	// How containers reach kilerstack (functions use it). Path mode only.
	if u, err := url.Parse(cfg.InternalBaseURL(gatewayIP)); err == nil {
		u.Path = "/p/" + ref
		p.add(u, true)
	}
	// Operator exceptions: no rewrite, any path.
	for _, e := range strings.Split(extraAllow, ",") {
		e = strings.ToLower(strings.TrimSpace(e))
		if e == "" {
			continue
		}
		h, port, err := net.SplitHostPort(e)
		if err != nil {
			continue
		}
		p.origins = append(p.origins, origin{host: h, port: port})
	}
	return p
}

// PolicyFromEnv is NewPolicy with KILERSTACK_NET_ALLOW from the environment.
func PolicyFromEnv(cfg *config.Config, ref, gatewayIP string) *Policy {
	return NewPolicy(cfg, ref, gatewayIP, names.Getenv("KILERSTACK_NET_ALLOW"))
}

func gatewayDialAddr(listen string) string {
	h, port, err := net.SplitHostPort(listen)
	if err != nil {
		return listen
	}
	switch h {
	case "", "0.0.0.0":
		h = "127.0.0.1"
	case "::":
		h = "::1"
	}
	return net.JoinHostPort(h, port)
}

func (p *Policy) add(u *url.URL, rewrite bool) {
	port := u.Port()
	if port == "" {
		port = defaultPort(u.Scheme)
	}
	pre := strings.TrimRight(u.Path, "/")
	if pre != "" {
		pre += "/"
	}
	p.origins = append(p.origins, origin{host: strings.ToLower(u.Hostname()), port: port, prefix: pre, rewrite: rewrite})
}

func defaultPort(scheme string) string {
	if scheme == "https" {
		return "443"
	}
	return "80"
}

// Resolve checks the scheme and host of u and decides how to send the
// request. It does not resolve DNS: the dialer checks the real address.
func (p *Policy) Resolve(u *url.URL) (*Plan, error) {
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, fmt.Errorf("%w: scheme %q (use http or https)", ErrBlocked, u.Scheme)
	}
	if u.Hostname() == "" {
		return nil, errors.New("URL has no host")
	}
	port := u.Port()
	if port == "" {
		port = defaultPort(u.Scheme)
	}
	host := strings.ToLower(u.Hostname())
	for _, o := range p.origins {
		if o.host != host || o.port != port {
			continue
		}
		if o.prefix != "" {
			path := u.EscapedPath()
			if path == "" {
				path = "/"
			}
			if path+"/" != o.prefix && !strings.HasPrefix(path, o.prefix) {
				continue
			}
			// "/p/<ref>/../other" must not escape the prefix.
			if hasDotSegment(path) {
				continue
			}
		}
		if o.rewrite {
			u2 := *u
			u2.Scheme = "http"
			u2.Host = p.Gateway
			return &Plan{URL: &u2, Host: u.Host, AllowDial: p.Gateway}, nil
		}
		return &Plan{URL: u, AllowDial: net.JoinHostPort(host, port)}, nil
	}
	return &Plan{URL: u}, nil
}

func hasDotSegment(path string) bool {
	for _, seg := range strings.Split(path, "/") {
		s := strings.ToLower(seg)
		if s == ".." || s == "%2e%2e" || s == ".%2e" || s == "%2e." {
			return true
		}
	}
	return false
}

// lookupFunc resolves a host name. Tests replace it.
type lookupFunc func(ctx context.Context, host string) ([]netip.Addr, error)

func systemLookup(ctx context.Context, host string) ([]netip.Addr, error) {
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return nil, err
	}
	return ips, nil
}

// dialer returns a DialContext that refuses blocked addresses. It dials the
// IP it has checked, so a changing DNS answer cannot move the request.
func dialer(lookup lookupFunc) func(ctx context.Context, network, addr string) (net.Conn, error) {
	d := &net.Dialer{Timeout: 10 * time.Second}
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		allowed := false
		if plan, ok := ctx.Value(planKey{}).(*Plan); ok && plan.AllowDial != "" {
			allowed = strings.EqualFold(plan.AllowDial, addr)
		}
		var ips []netip.Addr
		if ip, err := netip.ParseAddr(strings.Trim(host, "[]")); err == nil {
			ips = []netip.Addr{ip}
		} else if ips, err = lookup(ctx, host); err != nil {
			return nil, fmt.Errorf("could not resolve host: %s", host)
		}
		var lastErr error = ErrBlocked
		for _, ip := range ips {
			if !allowed && IsBlockedIP(ip) {
				continue
			}
			c, err := d.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
			if err == nil {
				return c, nil
			}
			lastErr = err
		}
		return nil, lastErr
	}
}

type planKey struct{}
