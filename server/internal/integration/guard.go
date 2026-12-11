package integration

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"path"
	"strings"
	"syscall"
	"time"
)

// ErrRefusedAddress is returned for a call Workbench will not make: to a
// host outside integrations.allowedHosts, over plain http, or to an address
// inside a private network.
var ErrRefusedAddress = errors.New("Workbench does not call that address")

// Guard makes the HTTP client every call to an address a person typed goes
// through, so Workbench cannot be used to reach its own network (SSRF).
type Guard struct {
	// AllowedHosts are globs (path.Match: *.atlassian.net, gitlab.com).
	// Empty means any public host.
	AllowedHosts []string
	// AllowInsecure permits plain http and private, loopback and link-local
	// addresses. For tests only (httptest servers); never in production.
	AllowInsecure bool
	// Timeout of each call; default 15 seconds.
	Timeout time.Duration
}

// blockedPrefixes are refused besides what netip classifies as loopback,
// private, link-local, multicast or unspecified.
var blockedPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),       // "this network"
	netip.MustParsePrefix("100.64.0.0/10"),   // carrier-grade NAT (also GKE's Pod ranges at times)
	netip.MustParsePrefix("192.0.0.0/24"),    // IETF protocol assignments
	netip.MustParsePrefix("192.0.2.0/24"),    // documentation
	netip.MustParsePrefix("198.18.0.0/15"),   // benchmarking
	netip.MustParsePrefix("198.51.100.0/24"), // documentation
	netip.MustParsePrefix("203.0.113.0/24"),  // documentation
	netip.MustParsePrefix("240.0.0.0/4"),     // reserved, and broadcast
	netip.MustParsePrefix("64:ff9b::/96"),    // NAT64: may embed a private IPv4 address
	netip.MustParsePrefix("64:ff9b:1::/48"),  // local-use NAT64
	netip.MustParsePrefix("2001:db8::/32"),   // documentation
	netip.MustParsePrefix("2002::/16"),       // 6to4: may embed a private IPv4 address
	netip.MustParsePrefix("100::/64"),        // discard-only
}

// PublicAddress reports whether ip is a public unicast address Workbench may
// call.
func PublicAddress(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsValid() || ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsInterfaceLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return false
	}
	for _, p := range blockedPrefixes {
		if p.Contains(ip) {
			return false
		}
	}
	return true
}

// CheckURL says whether Workbench may call raw, before any connection: the
// scheme and the allowed hosts. Addresses are checked again at dial time,
// after resolution, so a name that resolves inside cannot slip through.
func (g Guard) CheckURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return fmt.Errorf("%w: %q is not an absolute address", ErrRefusedAddress, raw)
	}
	return g.checkURL(u)
}

func (g Guard) checkURL(u *url.URL) error {
	switch {
	case u.Scheme == "https":
	case u.Scheme == "http" && g.AllowInsecure:
	default:
		return fmt.Errorf("%w: only https addresses are called", ErrRefusedAddress)
	}
	if u.User != nil {
		return fmt.Errorf("%w: the address carries a user name", ErrRefusedAddress)
	}
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return fmt.Errorf("%w: no host", ErrRefusedAddress)
	}
	if !g.AllowInsecure {
		if ip, err := netip.ParseAddr(host); err == nil && !PublicAddress(ip) {
			return fmt.Errorf("%w: %s is not a public address", ErrRefusedAddress, host)
		}
		if host == "localhost" || strings.HasSuffix(host, ".localhost") || strings.HasSuffix(host, ".internal") ||
			strings.HasSuffix(host, ".local") || !strings.Contains(host, ".") {
			return fmt.Errorf("%w: %s is not a public host", ErrRefusedAddress, host)
		}
	}
	if len(g.AllowedHosts) > 0 && !g.allowedHost(host) {
		return fmt.Errorf("%w: %s is not among the hosts this deployment allows (integrations.allowedHosts)", ErrRefusedAddress, host)
	}
	return nil
}

func (g Guard) allowedHost(host string) bool {
	for _, pat := range g.AllowedHosts {
		if ok, _ := path.Match(strings.ToLower(pat), host); ok {
			return true
		}
	}
	return false
}

// control refuses a connection to a non-public address. It runs after
// resolution, for every address the dialer tries, so DNS rebinding cannot
// get around it.
func (g Guard) control(_, address string, _ syscall.RawConn) error {
	if g.AllowInsecure {
		return nil
	}
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return fmt.Errorf("%w: %s", ErrRefusedAddress, address)
	}
	if !PublicAddress(ap.Addr()) {
		return fmt.Errorf("%w: %s is not a public address", ErrRefusedAddress, ap.Addr())
	}
	return nil
}

// Client returns the guarded client: no proxy (a proxy would dial for us),
// the address check at dial time, the URL check on every request, no
// redirect to another host, and a timeout.
func (g Guard) Client() *http.Client {
	timeout := g.Timeout
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	dialer := &net.Dialer{Timeout: 10 * time.Second, Control: g.control}
	tr := &http.Transport{
		Proxy:                 nil,
		DialContext:           dialer.DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          20,
		IdleConnTimeout:       60 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: timeout,
	}
	return &http.Client{
		Timeout:   timeout,
		Transport: guardedTransport{guard: g, next: tr},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("too many redirects")
			}
			first := via[0].URL
			if !strings.EqualFold(req.URL.Host, first.Host) || (first.Scheme == "https" && req.URL.Scheme != "https") {
				return fmt.Errorf("%w: a redirect to %s://%s, another host", ErrRefusedAddress, req.URL.Scheme, req.URL.Host)
			}
			return nil
		},
	}
}

type guardedTransport struct {
	guard Guard
	next  http.RoundTripper
}

func (t guardedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if err := t.guard.checkURL(req.URL); err != nil {
		return nil, err
	}
	return t.next.RoundTrip(req)
}
