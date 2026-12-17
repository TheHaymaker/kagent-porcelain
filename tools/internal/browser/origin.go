package browser

import (
	"fmt"
	"net/url"
	"strings"
)

// OriginPattern is one allowed origin: a scheme, a host pattern and an
// optional port. A "*" inside a host label matches any characters except a
// dot, so "https://wb-preview-*.europe-west1.run.app" admits every preview
// service in one region and nothing under another domain.
type OriginPattern struct {
	Scheme string
	Labels []string // host labels, lower case; may contain "*"
	Port   string   // "" means the scheme's default port
	raw    string
}

func (p OriginPattern) String() string { return p.raw }

// ParseOrigin parses "scheme://host[:port]". Paths, users, queries and a bare
// "*" host are refused: a pattern must name a domain.
func ParseOrigin(s string) (OriginPattern, error) {
	u, err := url.Parse(strings.TrimSpace(s))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil ||
		(u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return OriginPattern{}, fmt.Errorf("browser: %q is not an origin like https://app.example.com", s)
	}
	host := strings.ToLower(u.Hostname())
	labels := strings.Split(host, ".")
	fixed := 0
	for _, l := range labels {
		if l == "" {
			return OriginPattern{}, fmt.Errorf("browser: %q has an empty host label", s)
		}
		if !strings.Contains(l, "*") {
			fixed++
		}
	}
	if fixed < 2 {
		return OriginPattern{}, fmt.Errorf("browser: %q is too broad; name at least a registrable domain", s)
	}
	return OriginPattern{Scheme: u.Scheme, Labels: labels, Port: u.Port(), raw: u.Scheme + "://" + u.Host}, nil
}

// Match reports whether u's origin is admitted by the pattern.
func (p OriginPattern) Match(u *url.URL) bool {
	if u == nil || u.Scheme != p.Scheme || effectivePort(u.Scheme, u.Port()) != effectivePort(p.Scheme, p.Port) {
		return false
	}
	labels := strings.Split(strings.ToLower(u.Hostname()), ".")
	if len(labels) != len(p.Labels) {
		return false
	}
	for i, l := range labels {
		if !globLabel(p.Labels[i], l) {
			return false
		}
	}
	return true
}

func effectivePort(scheme, port string) string {
	if port != "" {
		return port
	}
	if scheme == "https" {
		return "443"
	}
	return "80"
}

// globLabel matches one host label against a pattern where "*" matches any
// run of characters (never a dot: labels are split already).
func globLabel(pat, s string) bool {
	if !strings.Contains(pat, "*") {
		return pat == s
	}
	parts := strings.Split(pat, "*")
	if !strings.HasPrefix(s, parts[0]) {
		return false
	}
	s = s[len(parts[0]):]
	for i := 1; i < len(parts)-1; i++ {
		j := strings.Index(s, parts[i])
		if j < 0 {
			return false
		}
		s = s[j+len(parts[i]):]
	}
	return strings.HasSuffix(s, parts[len(parts)-1])
}

// OriginOf returns "scheme://host[:port]" of u, with the default port left out.
func OriginOf(u *url.URL) string {
	host := strings.ToLower(u.Hostname())
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if p := u.Port(); p != "" && p != effectivePort(u.Scheme, "") {
		host += ":" + p
	}
	return u.Scheme + "://" + host
}

// inertScheme reports URLs that never leave the browser.
func inertScheme(u *url.URL) bool {
	switch u.Scheme {
	case "data", "blob", "about":
		return true
	}
	return false
}
