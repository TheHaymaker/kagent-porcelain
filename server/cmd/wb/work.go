package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Work commands (P5.8): the person-facing tools on /mcp, from the command
// line. They go through /mcp rather than the gRPC API so that a personal
// token or CI key (WB_TOKEN) works for them, which it does nowhere else.

// tokenEnv holds a personal token or CI key to use instead of the sign-in.
const (
	tokenEnv  = "WB_TOKEN"
	serverEnv = "WB_SERVER"
	mcpPath   = "/mcp"
)

func (a *app) getenv(k string) string {
	if a.env != nil {
		return a.env(k)
	}
	return os.Getenv(k)
}

// mcpAuth adds the bearer token and wb's surface to every /mcp request.
type mcpAuth struct {
	base  http.RoundTripper
	token func(context.Context) (string, error)
}

func (m mcpAuth) RoundTrip(r *http.Request) (*http.Response, error) {
	tok, err := m.token(r.Context())
	if err != nil {
		return nil, err
	}
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+tok)
	r.Header.Set(surfaceHeader, surfaceCLI)
	return m.base.RoundTrip(r)
}

// mcpSession connects to the server's /mcp with WB_TOKEN when it is set,
// and the stored sign-in otherwise. The bool says which.
func (a *app) mcpSession(ctx context.Context) (*mcp.ClientSession, Settings, bool, error) {
	s, err := a.loadSettings()
	if err != nil {
		return nil, s, false, err
	}
	if a.server == "" && a.getenv(serverEnv) != "" {
		s.Server = a.getenv(serverEnv)
	}
	if s.Server == "" {
		return nil, s, false, errors.New("no server configured: run `wb login --server https://<workbench host>`, or set " + serverEnv + " beside " + tokenEnv)
	}
	u, err := url.Parse(strings.TrimRight(s.Server, "/"))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return nil, s, false, fmt.Errorf("server %q must be an http(s) URL", s.Server)
	}
	secret := strings.TrimSpace(a.getenv(tokenEnv))
	token := func(context.Context) (string, error) { return secret, nil }
	if secret == "" {
		ts := &tokenSource{a: a, c: a.oidc(s)}
		if _, err := ts.Token(ctx); err != nil {
			return nil, s, false, err
		}
		token = ts.Token
	}
	base := a.http.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	hc := &http.Client{Transport: mcpAuth{base: base, token: token}, Timeout: a.http.Timeout}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "wb"}, nil).Connect(ctx,
		&mcp.StreamableClientTransport{Endpoint: u.String() + mcpPath, HTTPClient: hc, DisableStandaloneSSE: true, MaxRetries: -1}, nil)
	if err != nil {
		if secret != "" {
			return nil, s, true, fmt.Errorf("could not connect to %s%s with %s (is the token revoked or expired?): %w", u, mcpPath, tokenEnv, err)
		}
		return nil, s, false, fmt.Errorf("could not connect to %s%s: %w", u, mcpPath, err)
	}
	return cs, s, secret != "", nil
}

// mcpCall calls one person-facing tool and decodes its structured answer.
// A tool's refusal comes back as an error with the server's own words.
func (a *app) mcpCall(ctx context.Context, cs *mcp.ClientSession, tool string, args map[string]any, out any) error {
	for k, v := range args {
		if v == "" || v == 0 || v == false {
			delete(args, k)
		}
	}
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		return err
	}
	if res.IsError {
		msg := tool + " failed"
		for _, c := range res.Content {
			if t, ok := c.(*mcp.TextContent); ok && t.Text != "" {
				msg = t.Text
			}
		}
		return errors.New(msg)
	}
	b, err := json.Marshal(res.StructuredContent)
	if err != nil {
		return err
	}
	if a.jsonOut {
		_, err = fmt.Fprintln(a.stdout, string(b))
		return err
	}
	return json.Unmarshal(b, out)
}

// crewArg is the crew a command is about: the flag, or the crew from `wb
// auth login --crew` when signed in. A token says its own crews.
func crewArg(flag string, s Settings, withToken bool) string {
	if flag != "" || withToken {
		return flag
	}
	return s.Crew
}

type workItemRow struct {
	ID, Title, Source, Kind, Status, Bot, Crew, Received string
}

func (a *app) itemsList(ctx context.Context, args []string) error {
	fs := a.flags("items list")
	crew := fs.String("crew", "", "a crew's handle (default: all your crews)")
	st := fs.String("status", "", "received, routed, started, unrouted, ignored or failed")
	limit := fs.Int("limit", 20, "most items to list, 50 at most")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	cs, _, _, err := a.mcpSession(ctx)
	if err != nil {
		return err
	}
	defer cs.Close()
	var out struct {
		Items []workItemRow `json:"items"`
		More  bool          `json:"more"`
	}
	if err := a.mcpCall(ctx, cs, "list_work_items", map[string]any{"crew": *crew, "status": *st, "limit": *limit}, &out); err != nil || a.jsonOut {
		return err
	}
	if len(out.Items) == 0 {
		fmt.Fprintln(a.stdout, "No work items.")
		return nil
	}
	rows := make([][]string, 0, len(out.Items))
	for _, it := range out.Items {
		rows = append(rows, []string{it.ID, it.Status, it.Crew, it.Source + " " + it.Kind, it.Bot, it.Received, it.Title})
	}
	if err := a.table([]string{"ID", "STATUS", "CREW", "FROM", "BOT", "RECEIVED", "TITLE"}, rows); err != nil {
		return err
	}
	if out.More {
		fmt.Fprintln(a.stdout, "There are more: raise --limit or narrow with --crew or --status.")
	}
	return nil
}

func (a *app) itemsStart(ctx context.Context, args []string) error {
	fs := a.flags("items start")
	bot := fs.String("bot", "", "a bot of the item's crew (default: the default bot of where the item came from)")
	rest, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(rest) != 1 {
		return errors.New("usage: wb items start ID [--bot NAME]")
	}
	cs, _, _, err := a.mcpSession(ctx)
	if err != nil {
		return err
	}
	defer cs.Close()
	var out struct{ WorkItemID, Status, Bot string }
	if err := a.mcpCall(ctx, cs, "start_bot", map[string]any{"workItemId": rest[0], "bot": *bot}, &out); err != nil || a.jsonOut {
		return err
	}
	fmt.Fprintf(a.stdout, "%s is %s", out.WorkItemID, out.Status)
	if out.Bot != "" {
		fmt.Fprintf(a.stdout, " with %s", out.Bot)
	}
	fmt.Fprintln(a.stdout, ".")
	return nil
}

type goalRow struct{ ID, Title, Status string }

type taskRow struct {
	ID, Title, Phase, Status, Assignee, Summary string
}

func (a *app) printBoard(goals []goalRow, tasks []taskRow) error {
	rows := make([][]string, 0, len(goals))
	for _, g := range goals {
		rows = append(rows, []string{g.ID, g.Status, g.Title})
	}
	if err := a.table([]string{"GOAL", "STATUS", "TITLE"}, rows); err != nil || len(tasks) == 0 {
		return err
	}
	fmt.Fprintln(a.stdout)
	rows = rows[:0]
	for _, t := range tasks {
		rows = append(rows, []string{t.ID, t.Status, t.Assignee, t.Phase, t.Title, t.Summary})
	}
	return a.table([]string{"TASK", "STATUS", "ASSIGNEE", "PHASE", "TITLE", "SUMMARY"}, rows)
}

func (a *app) board(ctx context.Context, args []string) error {
	fs := a.flags("board")
	crew := fs.String("crew", "", "the crew's handle (default: the crew from `wb auth login --crew`, or your only crew)")
	goal := fs.String("goal", "", "one goal's ID, to read only that goal")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	cs, s, withToken, err := a.mcpSession(ctx)
	if err != nil {
		return err
	}
	defer cs.Close()
	call := map[string]any{"goalId": *goal}
	if *goal == "" {
		call["crew"] = crewArg(*crew, s, withToken)
	}
	var out struct {
		Crew  string
		Goals []goalRow
		Tasks []taskRow
	}
	if err := a.mcpCall(ctx, cs, "read_board", call, &out); err != nil || a.jsonOut {
		return err
	}
	if len(out.Goals) == 0 {
		fmt.Fprintln(a.stdout, "No goals on this board.")
		return nil
	}
	return a.printBoard(out.Goals, out.Tasks)
}

func (a *app) goalsCreate(ctx context.Context, args []string) error {
	fs := a.flags("goals create")
	title := fs.String("title", "", "the goal, in a line")
	desc := fs.String("description", "", "what is wanted and what done looks like")
	crew := fs.String("crew", "", "the crew's handle (default: the crew from `wb auth login --crew`, or your only crew)")
	plan := fs.String("plan", "", "bot (with --bot), builder, or nothing to leave the goal for planning")
	bot := fs.String("bot", "", "for --plan bot: the crew's bot that takes the goal; implies --plan bot")
	item := fs.String("item", "", "the work item the goal is planned from")
	auto := fs.Bool("auto-start", false, "start tasks as they become ready (spends the crew's budget)")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	if strings.TrimSpace(*title) == "" {
		return errors.New("--title is required")
	}
	if *bot != "" && *plan == "" {
		*plan = "bot"
	}
	cs, s, withToken, err := a.mcpSession(ctx)
	if err != nil {
		return err
	}
	defer cs.Close()
	var out struct {
		Goal  goalRow
		Crew  string
		Tasks []taskRow
	}
	if err := a.mcpCall(ctx, cs, "create_goal", map[string]any{"title": *title, "description": *desc, "crew": crewArg(*crew, s, withToken),
		"plan": *plan, "bot": *bot, "workItemId": *item, "autoStart": *auto}, &out); err != nil || a.jsonOut {
		return err
	}
	fmt.Fprintf(a.stdout, "Created goal %s in %s.\n", out.Goal.ID, out.Crew)
	return a.printBoard([]goalRow{out.Goal}, out.Tasks)
}
