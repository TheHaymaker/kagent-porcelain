package mcptools

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// Person-facing tools (P5.14, P5.8). Most of Workbench's tools are for
// agent runtimes. A few are for people: someone's own coding agent, or wb,
// calls them on /mcp as that person, signed in or holding a personal token
// or CI key. A token reaches these tools and nothing else on /mcp, and only
// those its scope allows; a CI key only within its one crew.

// ToolWhoAmI says who a /mcp caller is and what their credential allows.
const ToolWhoAmI = "workbench_whoami"

// EventToolCalled records one person-facing tool call.
const EventToolCalled = "mcp.tool_called"

// PersonTool describes a person-facing tool, for the CLI and /mcp screen.
type PersonTool struct {
	Name        string
	Title       string
	Description string
	// Scope is the least scope a token needs: store.ScopeRead or
	// store.ScopeRun.
	Scope string
}

// PersonTools lists the person-facing tools, by name. Valid after Register.
func (t *Tools) PersonTools() []PersonTool {
	out := make([]PersonTool, 0, len(t.personTools))
	for _, p := range t.personTools {
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// addPersonTool registers a person-facing tool and the scope it needs.
func addPersonTool[In, Out any](t *Tools, s *mcp.Server, scope string, tool *mcp.Tool, h mcp.ToolHandlerFor[In, Out]) {
	if t.personTools == nil {
		t.personTools = map[string]PersonTool{}
	}
	t.personTools[tool.Name] = PersonTool{Name: tool.Name, Title: tool.Title, Description: tool.Description, Scope: scope}
	mcp.AddTool(s, tool, h)
}

func (t *Tools) registerPerson(s *mcp.Server) {
	addPersonTool(t, s, store.ScopeRead, &mcp.Tool{Name: ToolWhoAmI, Title: "Who am I",
		Description: "Say who Workbench takes you for on this connection: the person, their crews, and, when you connect with a personal " +
			"token or CI key, its scope, crew and expiry. Use it to check a client is set up.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: new(false)}}, t.whoAmI)
	t.registerPersonWork(s)
	// Added last, so it runs before every other middleware on the server
	// (the SDK wraps what is already there) and before any tool.
	s.AddReceivingMiddleware(t.gate)
}

// scopeAllows reports whether a token of scope have may call a tool that
// needs scope need.
func scopeAllows(have, need string) bool {
	return have == store.ScopeRun || (have == store.ScopeRead && need == store.ScopeRead)
}

// tokenMethods are the MCP methods a caller holding an access token may
// use: connect, list tools and call them.
var tokenMethods = []string{"initialize", "ping", "notifications/initialized", "tools/list", "tools/call"}

// gate keeps a caller that holds an access token to the person-facing
// tools its scope allows, whatever else the server offers, and records each
// person-facing call.
func (t *Tools) gate(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		c, _ := t.callerFrom(ctx)
		name := ""
		if call, ok := req.(*mcp.ServerRequest[*mcp.CallToolParamsRaw]); ok && call.Params != nil {
			name = call.Params.Name
		}
		tool, personTool := t.personTools[name]
		if g := c.Token; g != nil {
			switch {
			case !slices.Contains(tokenMethods, method):
				return nil, fmt.Errorf("%s is not available to a personal token or CI key", method)
			case method == "tools/call" && !personTool:
				return refused(fmt.Sprintf("%s is not available to a personal token or CI key. Call tools/list to see what is.", name)), nil
			case method == "tools/call" && !scopeAllows(g.Scope, tool.Scope):
				res := refused(fmt.Sprintf("%s needs a token with the %s scope; %q has %s.", name, tool.Scope, g.Name, g.Scope))
				t.recordCall(ctx, c, name, res, nil)
				return res, nil
			}
		}
		res, err := next(ctx, method, req)
		if c.Token != nil && method == "tools/list" {
			if list, ok := res.(*mcp.ListToolsResult); ok && list != nil {
				list.Tools = slices.DeleteFunc(slices.Clone(list.Tools), func(x *mcp.Tool) bool {
					p, ok := t.personTools[x.Name]
					return !ok || !scopeAllows(c.Token.Scope, p.Scope)
				})
			}
		}
		if method == "tools/call" && personTool && c.ID != "" && !c.IsRuntime() {
			t.recordCall(ctx, c, name, res, err)
		}
		return res, err
	}
}

func refused(msg string) *mcp.CallToolResult {
	return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: msg}}}
}

// personSurface is where a person's /mcp call came from: wb, or any other
// MCP client.
func personSurface(c identity.Caller) string {
	if identity.IsCLISurface(c.Surface) {
		return identity.SurfaceCLI
	}
	return identity.SurfaceMCP
}

func (t *Tools) recordCall(ctx context.Context, c identity.Caller, tool string, res mcp.Result, err error) {
	if t.Audit == nil {
		return
	}
	ok := err == nil
	if r, isCall := res.(*mcp.CallToolResult); isCall && r != nil && r.IsError {
		ok = false
	}
	detail := map[string]any{"tool": tool, "ok": ok}
	with := "their sign-in"
	if g := c.Token; g != nil {
		detail["tokenId"], detail["tokenName"], detail["tokenKind"], detail["scope"] = g.TokenID, g.Name, g.Kind, g.Scope
		with = fmt.Sprintf("the %s token %q", g.Kind, g.Name)
		if g.CrewID != "" {
			detail["crew"] = g.CrewID
		}
	}
	outcome := ""
	if !ok {
		outcome = ", which was refused or failed"
	}
	name := c.Name
	if name == "" {
		name = c.Email
	}
	if name == "" {
		name = "A person"
	}
	t.Audit.Record(ctx, store.AuditEvent{Type: EventToolCalled, ActorID: c.ID, Surface: personSurface(c),
		Summary: fmt.Sprintf("%s called %s with %s%s", name, tool, with, outcome), Detail: detail})
}

// person returns the person behind a /mcp call to a person-facing tool:
// signed in, or holding a token whose scope allows need. Agent runtimes are
// refused: their tools take the requester from the conversation.
func (t *Tools) person(ctx context.Context, need string) (identity.Caller, error) {
	c, ok := t.callerFrom(ctx)
	switch {
	case !ok || c.ID == "" || c.IsRuntime():
		return c, errors.New("this tool is for a person: connect with your Workbench sign-in (wb token), a personal token or a CI key")
	case c.Token != nil && !scopeAllows(c.Token.Scope, need):
		return c, fmt.Errorf("this needs a token with the %s scope", need)
	}
	return c, nil
}

// personCrews maps the crews a person-facing call may act in onto the
// person's role there: the person's crews, narrowed to the one crew of a CI
// key. It is never nil.
func (t *Tools) personCrews(ctx context.Context, c identity.Caller) (map[string]string, error) {
	rows, err := t.Store.MembershipsFor(ctx, c.ID, c.Groups)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, m := range rows {
		if c.Token != nil && c.Token.CrewID != "" && m.CrewID != c.Token.CrewID {
			continue
		}
		if out[m.CrewID] != store.CrewRoleMaint {
			out[m.CrewID] = m.Role
		}
	}
	return out, nil
}

// WhoAmICrew is one of the caller's crews.
type WhoAmICrew struct {
	ID   string `json:"id"`
	Slug string `json:"slug"`
	Name string `json:"name"`
	Role string `json:"role"`
}

// WhoAmIToken describes the token a call was made with.
type WhoAmIToken struct {
	Kind    string `json:"kind" jsonschema:"personal or ci"`
	Name    string `json:"name"`
	Scope   string `json:"scope" jsonschema:"read, or run to also start bots and create goals"`
	Expires string `json:"expires,omitempty"`
}

// WhoAmIOutput is workbench_whoami's result.
type WhoAmIOutput struct {
	PersonID string `json:"personId"`
	Name     string `json:"name,omitempty"`
	Email    string `json:"email,omitempty"`
	// Crews are the crews this connection may act in.
	Crews []WhoAmICrew `json:"crews"`
	Token *WhoAmIToken `json:"token,omitempty" jsonschema:"set when connected with a personal token or CI key"`
}

func (t *Tools) whoAmI(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, WhoAmIOutput, error) {
	out := WhoAmIOutput{Crews: []WhoAmICrew{}}
	c, err := t.person(ctx, store.ScopeRead)
	if err != nil {
		return nil, out, err
	}
	out.PersonID, out.Name, out.Email = c.ID, c.Name, c.Email
	roles, err := t.personCrews(ctx, c)
	if err != nil {
		return nil, out, err
	}
	for id, role := range roles {
		if cr, err := t.Store.GetCrew(ctx, id); err == nil {
			out.Crews = append(out.Crews, WhoAmICrew{ID: id, Slug: cr.Slug, Name: cr.Name, Role: role})
		}
	}
	sort.Slice(out.Crews, func(i, j int) bool { return out.Crews[i].Slug < out.Crews[j].Slug })
	if g := c.Token; g != nil {
		out.Token = &WhoAmIToken{Kind: g.Kind, Name: g.Name, Scope: g.Scope}
		if tok, err := t.Store.GetAccessToken(ctx, g.TokenID); err == nil {
			out.Token.Expires = tok.ExpiresAt.UTC().Format(time.RFC3339)
		}
	}
	return nil, out, nil
}
