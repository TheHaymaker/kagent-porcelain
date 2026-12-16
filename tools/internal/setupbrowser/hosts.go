// Package setupbrowser is the guided browser for integration setup: one
// headless Chromium per setup run, streamed to the person as screencast
// frames, that only reaches the provider's host and the company's sign-in
// host. Workbench drives it with fixed page recipes; the person takes
// control to sign in and to press Create. Secrets on its pages are masked
// before a frame is encoded, and no session is recorded.
package setupbrowser

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
)

// HostPattern is one host the browser may reach over HTTPS: an exact host
// such as gitlab.com, or *.example.com for any subdomain of example.com
// (not example.com itself).
type HostPattern struct {
	exact  string
	suffix string // ".example.com" for *.example.com
}

// ParseHost reads one host pattern. IP addresses, single-label names,
// ports and bare wildcards are refused.
func ParseHost(s string) (HostPattern, error) {
	h := strings.ToLower(strings.TrimSpace(s))
	wild := strings.HasPrefix(h, "*.")
	if wild {
		h = h[2:]
	}
	switch {
	case h == "":
		return HostPattern{}, errors.New("empty host")
	case strings.ContainsAny(h, "*/:@?#[] "):
		return HostPattern{}, fmt.Errorf("host %q: only a name or *.name is allowed", s)
	case net.ParseIP(h) != nil:
		return HostPattern{}, fmt.Errorf("host %q: IP addresses are not allowed", s)
	case !strings.Contains(h, "."):
		return HostPattern{}, fmt.Errorf("host %q: a single-label name is not allowed", s)
	case h == "localhost" || strings.HasSuffix(h, ".localhost") || strings.HasSuffix(h, ".local") ||
		strings.HasSuffix(h, ".internal") || strings.HasSuffix(h, ".cluster.local"):
		return HostPattern{}, fmt.Errorf("host %q: local and cluster names are not allowed", s)
	}
	for _, label := range strings.Split(h, ".") {
		if label == "" || len(label) > 63 {
			return HostPattern{}, fmt.Errorf("host %q is not a valid name", s)
		}
	}
	if wild {
		if strings.Count(h, ".") < 1 {
			return HostPattern{}, fmt.Errorf("host %q: a wildcard needs a name with at least two labels", s)
		}
		return HostPattern{suffix: "." + h}, nil
	}
	return HostPattern{exact: h}, nil
}

// String is the pattern as written.
func (p HostPattern) String() string {
	if p.suffix != "" {
		return "*" + p.suffix
	}
	return p.exact
}

// Match reports whether host (no port) is covered.
func (p HostPattern) Match(host string) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if p.suffix != "" {
		return strings.HasSuffix(host, p.suffix) && len(host) > len(p.suffix)
	}
	return host == p.exact
}

// Hosts is the set of hosts one browser may reach.
type Hosts []HostPattern

// ParseHosts reads a list of patterns.
func ParseHosts(list []string) (Hosts, error) {
	var out Hosts
	for _, s := range list {
		p, err := ParseHost(s)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, nil
}

// Allows reports whether u may be loaded: HTTPS (or WSS) on the default
// port to a covered host.
func (hs Hosts) Allows(u *url.URL) bool {
	if u == nil || (u.Scheme != "https" && u.Scheme != "wss") || u.User != nil {
		return false
	}
	if p := u.Port(); p != "" && p != "443" {
		return false
	}
	for _, p := range hs {
		if p.Match(u.Hostname()) {
			return true
		}
	}
	return false
}

// bypass is Chromium's proxy-bypass list for the hosts. Every host not on
// it goes to a proxy that does not exist, so it cannot be reached at all,
// also by requests that request interception does not see.
func (hs Hosts) bypass() string {
	parts := make([]string, 0, len(hs))
	for _, p := range hs {
		parts = append(parts, p.String())
	}
	return strings.Join(parts, ";")
}

// inertScheme reports schemes that load nothing from the network.
func inertScheme(u *url.URL) bool {
	switch u.Scheme {
	case "data", "blob", "about":
		return true
	}
	return false
}

// shownURL is a URL with its query and fragment cut, for state and logs:
// sign-in redirects carry codes in the query.
func shownURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return ""
	}
	return u.Scheme + "://" + u.Host + u.EscapedPath()
}
