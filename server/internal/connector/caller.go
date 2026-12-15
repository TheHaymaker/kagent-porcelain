package connector

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Limits on what a tool call returns to the agent and the record.
const (
	MaxResultChars  = 4000
	MaxSummaryChars = 300
	callTimeout     = 30 * time.Second
)

// Result is what calling one tool returned.
type Result struct {
	// Text is the tool's answer, cut to MaxResultChars.
	Text string
	// IsError: the tool answered with an error.
	IsError bool
	Latency time.Duration
}

// Caller calls a connector's tools over MCP. MCPCaller implements it.
type Caller interface {
	ListTools(ctx context.Context, url, token string) ([]string, error)
	CallTool(ctx context.Context, url, token, tool string, args map[string]any) (Result, error)
}

// MCPCaller is Caller over Streamable HTTP, sending the caller token.
type MCPCaller struct {
	// HTTP is the base client; nil uses http.DefaultTransport.
	HTTP *http.Client
}

type bearer struct {
	base  http.RoundTripper
	token string
}

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return b.base.RoundTrip(r)
}

func (c MCPCaller) session(ctx context.Context, url, token string) (*mcp.ClientSession, error) {
	base := http.DefaultTransport
	if c.HTTP != nil && c.HTTP.Transport != nil {
		base = c.HTTP.Transport
	}
	hc := &http.Client{Transport: bearer{base: base, token: token}, Timeout: callTimeout,
		// A connector never redirects; following one could send the token elsewhere.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return mcp.NewClient(&mcp.Implementation{Name: "workbench-connector-tester"}, nil).Connect(ctx,
		&mcp.StreamableClientTransport{Endpoint: url, HTTPClient: hc, DisableStandaloneSSE: true, MaxRetries: -1}, nil)
}

// ListTools implements Caller.
func (c MCPCaller) ListTools(ctx context.Context, url, token string) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	cs, err := c.session(ctx, url, token)
	if err != nil {
		return nil, err
	}
	defer cs.Close()
	res, err := cs.ListTools(ctx, &mcp.ListToolsParams{})
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(res.Tools))
	for _, t := range res.Tools {
		names = append(names, t.Name)
	}
	return names, nil
}

// CallTool implements Caller.
func (c MCPCaller) CallTool(ctx context.Context, url, token, tool string, args map[string]any) (Result, error) {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	start := time.Now()
	cs, err := c.session(ctx, url, token)
	if err != nil {
		return Result{}, err
	}
	defer cs.Close()
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		return Result{}, err
	}
	out := Result{IsError: res.IsError, Latency: time.Since(start)}
	var parts []string
	for _, ct := range res.Content {
		if t, ok := ct.(*mcp.TextContent); ok && t.Text != "" {
			parts = append(parts, t.Text)
		}
	}
	if len(parts) == 0 && res.StructuredContent != nil {
		if b, err := json.Marshal(res.StructuredContent); err == nil {
			parts = append(parts, string(b))
		}
	}
	out.Text = clip(strings.Join(parts, "\n"), MaxResultChars)
	return out, nil
}

// clip cuts s to at most n characters, marking the cut.
func clip(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n-1]) + "…"
}

// summary is the first line of s, one line of at most MaxSummaryChars.
func summary(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexAny(s, "\r\n"); i >= 0 {
		s = s[:i]
	}
	return clip(s, MaxSummaryChars)
}
