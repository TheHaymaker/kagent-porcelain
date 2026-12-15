// Package connector takes a crew's connector (an MCP server the Connector
// builder made from the python-mcp-server scaffold) from a test copy to a
// real deploy (P4.5, P4.6; ADR 0018).
//
// A test copy runs in one namespace kept for test copies, apart from every
// crew's real tools. Workbench calls each of its tools itself and records
// what came back, so the person sees real results in chat before anything
// is deployed. Nothing routes real work to a test copy.
package connector

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"sigs.k8s.io/yaml"

	"github.com/thehaymaker/kagent-porcelain/server/internal/policy"
)

// ErrInvalid wraps a request that can never succeed as it is.
var ErrInvalid = errors.New("invalid")

func invalid(format string, a ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{ErrInvalid}, a...)...)
}

// Limits on a connector.yaml.
const (
	MaxSpecBytes = 32 << 10
	MaxTools     = 40
	MaxEgress    = 5
)

var (
	// nameRE is a Kubernetes-safe name that leaves room for prefixes.
	nameRE   = regexp.MustCompile(`^[a-z][a-z0-9-]{1,38}[a-z0-9]$`)
	toolRE   = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)
	headerRE = regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`)
	pathRE   = regexp.MustCompile(`^/[a-z0-9/_-]{0,63}$`)
)

// Spec is a connector's connector.yaml: what it is, the hosts it calls, the
// name of its credential in the crew's secret store, whether it may write,
// and its tools. It never holds a credential.
type Spec struct {
	Name        string      `json:"name"`
	Description string      `json:"description"`
	Protocol    string      `json:"protocol,omitempty"`
	Path        string      `json:"path,omitempty"`
	Egress      []Egress    `json:"egress,omitempty"`
	Credential  *Credential `json:"credential,omitempty"`
	Writes      bool        `json:"writes,omitempty"`
	Tools       []Tool      `json:"tools"`
}

// Egress is one origin the connector calls.
type Egress struct {
	Origin string `json:"origin"`
}

// Credential names the crew secret the connector reads, and the header it
// sends it in. Empty for a public source.
type Credential struct {
	Secret string `json:"secret,omitempty"`
	Header string `json:"header,omitempty"`
	Prefix string `json:"prefix,omitempty"`
}

// Tool is one tool the connector serves.
type Tool struct {
	Name        string      `json:"name"`
	Description string      `json:"description"`
	ReadOnly    bool        `json:"readOnly"`
	PolicyClass policy.Kind `json:"policyClass,omitempty"`
}

// ParseSpec reads and checks a connector.yaml.
func ParseSpec(raw string) (Spec, error) {
	if len(raw) > MaxSpecBytes {
		return Spec{}, invalid("connector.yaml is over %d KB", MaxSpecBytes>>10)
	}
	var s Spec
	if err := yaml.UnmarshalStrict([]byte(raw), &s); err != nil {
		return Spec{}, invalid("connector.yaml: %v", err)
	}
	return s, s.Check()
}

// Check checks a spec and fills its defaults.
func (s *Spec) Check() error {
	if !nameRE.MatchString(s.Name) {
		return invalid("name %q must be 3 to 40 lower-case letters, digits and hyphens, starting with a letter", s.Name)
	}
	if strings.TrimSpace(s.Description) == "" {
		return invalid("description is required")
	}
	switch s.Protocol {
	case "":
		s.Protocol = "STREAMABLE_HTTP"
	case "STREAMABLE_HTTP":
	default:
		return invalid("protocol must be STREAMABLE_HTTP")
	}
	if s.Path == "" {
		s.Path = "/mcp"
	}
	if !pathRE.MatchString(s.Path) {
		return invalid("path %q must be a plain path such as /mcp", s.Path)
	}
	if len(s.Egress) == 0 {
		return invalid("egress must name the one origin the connector calls")
	}
	if len(s.Egress) > MaxEgress {
		return invalid("egress: at most %d origins", MaxEgress)
	}
	for i, e := range s.Egress {
		o, err := origin(e.Origin)
		if err != nil {
			return invalid("egress %d: %v", i+1, err)
		}
		s.Egress[i].Origin = o
	}
	if c := s.Credential; c != nil {
		if c.Secret == "" {
			// credential: {} is a public source.
			if c.Header != "" || c.Prefix != "" {
				return invalid("credential: a header without a secret name")
			}
			s.Credential = nil
		} else {
			if !nameRE.MatchString(c.Secret) {
				return invalid("credential.secret %q must be the crew secret's name", c.Secret)
			}
			if c.Header == "" {
				c.Header = "Authorization"
			}
			if !headerRE.MatchString(c.Header) {
				return invalid("credential.header %q is not a header name", c.Header)
			}
			if len(c.Prefix) > 32 || strings.ContainsAny(c.Prefix, "\r\n") {
				return invalid("credential.prefix is too long or has a line break")
			}
		}
	}
	if len(s.Tools) == 0 || len(s.Tools) > MaxTools {
		return invalid("tools: 1 to %d", MaxTools)
	}
	seen := map[string]bool{}
	for i, t := range s.Tools {
		if !toolRE.MatchString(t.Name) {
			return invalid("tool %q: names are lower-case letters, digits and underscores", t.Name)
		}
		if seen[t.Name] {
			return invalid("tool %s is listed twice", t.Name)
		}
		seen[t.Name] = true
		if strings.TrimSpace(t.Description) == "" {
			return invalid("tool %s needs a description", t.Name)
		}
		if t.PolicyClass == "" {
			s.Tools[i].PolicyClass = policy.Ordinary
		} else if !t.PolicyClass.Valid() || t.PolicyClass.Direct() {
			return invalid("tool %s: policy class %q is not a tool-call kind", t.Name, t.PolicyClass)
		}
	}
	return nil
}

// Served lists the tools the connector serves as deployed: every tool, or
// only the read-only ones while writes are off.
func (s Spec) Served(writes bool) []Tool {
	var out []Tool
	for _, t := range s.Tools {
		if t.ReadOnly || writes {
			out = append(out, t)
		}
	}
	return out
}

// Tool returns a tool by name.
func (s Spec) Tool(name string) (Tool, bool) {
	i := slices.IndexFunc(s.Tools, func(t Tool) bool { return t.Name == name })
	if i < 0 {
		return Tool{}, false
	}
	return s.Tools[i], true
}

// Origins lists the hosts the connector calls.
func (s Spec) Origins() []string {
	out := make([]string, 0, len(s.Egress))
	for _, e := range s.Egress {
		out = append(out, e.Origin)
	}
	return out
}

// JSON is the spec as stored.
func (s Spec) JSON() json.RawMessage {
	b, _ := json.Marshal(s)
	return b
}

// SpecFromJSON reads a stored spec.
func SpecFromJSON(raw json.RawMessage) (Spec, error) {
	var s Spec
	if err := json.Unmarshal(raw, &s); err != nil {
		return Spec{}, err
	}
	return s, nil
}

// origin checks an https origin with no path, query or credentials, and
// returns it in its plain form.
func origin(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" ||
		(u.Path != "" && u.Path != "/") {
		return "", fmt.Errorf("%q must be an https origin such as https://api.example.com, with no path", raw)
	}
	h := strings.ToLower(u.Hostname())
	if h == "localhost" || strings.HasSuffix(h, ".local") || strings.HasSuffix(h, ".internal") || !strings.Contains(h, ".") ||
		ipLiteral.MatchString(h) {
		return "", fmt.Errorf("%q must be a public host name", raw)
	}
	return "https://" + strings.ToLower(u.Host), nil
}

// ipLiteral matches an IP address, which a public source never needs.
var ipLiteral = regexp.MustCompile(`^[0-9.]+$|:`)
