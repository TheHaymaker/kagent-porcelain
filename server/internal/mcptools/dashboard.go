package mcptools

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/thehaymaker/kagent-porcelain/server/internal/ledger"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// ToolReportMakeDashboard turns a report into a dashboard app (P3.5): the
// Analyst hands its query to the App builder as a new deliverable.
const ToolReportMakeDashboard = "report_make_dashboard"

// DashboardScaffold is the golden path a report's dashboard is built from.
const DashboardScaffold = "streamlit-bigquery"

// Names of the platform's builder and Verifier agents, used in the calling
// agent's namespace when work.phaseAgents does not name them. They match
// deploy/agents and the Concierge's app recipe.
const (
	defaultBuilderAgent  = "workbench-builder"
	defaultVerifierAgent = "workbench-verifier"
)

const maxDashboardQuery = 20000

// DashboardChart says how the report drew its figures, so the dashboard
// starts from the same picture.
type DashboardChart struct {
	Kind   string   `json:"kind,omitempty" jsonschema:"bar or line"`
	Labels string   `json:"labels,omitempty" jsonschema:"the result column the labels come from"`
	Series []string `json:"series,omitempty" jsonschema:"the result columns drawn, one per series"`
}

// DashboardInput is report_make_dashboard's input.
type DashboardInput struct {
	Title    string          `json:"title" jsonschema:"the report's title, as on its card"`
	Question string          `json:"question,omitempty" jsonschema:"what the report answers, in the person's words"`
	Query    string          `json:"query" jsonschema:"the single read-only SELECT you ran for the report, unchanged"`
	Source   string          `json:"source,omitempty" jsonschema:"where the figures come from, as dataset.table"`
	Chart    *DashboardChart `json:"chart,omitempty"`
}

// DashboardOutput is report_make_dashboard's result.
type DashboardOutput struct {
	GoalID string `json:"goalId"`
	// NewGoal is true when a goal was created for the dashboard: show its
	// GoalCard, and the requester presses Start. False means the tasks
	// joined the goal this conversation is working on.
	NewGoal bool `json:"newGoal"`
	// AlreadyPlanned is true when the goal already had this dashboard and
	// nothing was added.
	AlreadyPlanned bool      `json:"alreadyPlanned,omitempty"`
	Tasks          []TaskOut `json:"tasks"`
}

func (t *Tools) registerDashboard(s *mcp.Server) {
	no := new(false)
	mcp.AddTool(s, &mcp.Tool{Name: ToolReportMakeDashboard, Title: "Make a report a dashboard",
		Description: "Hand a report to the App builder to make a dashboard app from it, built from the " + DashboardScaffold + " scaffold with the report's read-only query. " +
			"Give the report's title, the question it answers, the SELECT you ran and how you charted it. Workbench writes the builder's task and its check: " +
			"on the goal this conversation is working on, as a new app deliverable, or else as a new goal for the requester, which starts when they press Start. " +
			"You never build the app yourself. Calling again with the same title on the same goal adds nothing.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: no, IdempotentHint: true, OpenWorldHint: no}}, t.reportMakeDashboard)
}

func dashboardTitle(title string) string { return "Dashboard: " + title }

// dashboardAgents names the builder and Verifier for a dashboard task: the
// configured phase agents, or else the platform's own in the calling
// agent's namespace.
func (t *Tools) dashboardAgents(ctx context.Context, sessionID string) (builder, verifier string, err error) {
	builder, verifier = t.Work.Phases.Builder, t.Work.Phases.Verifier
	if builder != "" {
		return builder, verifier, nil
	}
	ws, werr := t.Store.GetWatchedSession(ctx, sessionID)
	ns, _, ok := strings.Cut(ws.Agent, "/")
	if werr != nil || !ok || ns == "" {
		return "", "", errors.New("no App builder is set up to take a dashboard on this deployment")
	}
	return ns + "/" + defaultBuilderAgent, ns + "/" + defaultVerifierAgent, nil
}

func dashboardInstructions(in DashboardInput) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Build a dashboard app from the report %q. The requester asked for it from the report in chat, so do not ask again whether to build it.\n", in.Title)
	if in.Question != "" {
		fmt.Fprintf(&b, "What it answers, in their words: %s\n", in.Question)
	}
	fmt.Fprintf(&b, "Use the %s scaffold. Put the query below in app/data.py and run it through QueryRunner, unchanged except for parameters "+
		"for any filter you add; never build SQL from strings. The app is read-only: it changes no data and selects no column the report does not show.\n", DashboardScaffold)
	if in.Source != "" {
		fmt.Fprintf(&b, "The figures come from %s.\n", in.Source)
	}
	if c := in.Chart; c != nil && (c.Kind != "" || c.Labels != "" || len(c.Series) > 0) {
		b.WriteString("Start from the report's chart:")
		if c.Kind != "" {
			fmt.Fprintf(&b, " a %s chart", c.Kind)
		}
		if c.Labels != "" {
			fmt.Fprintf(&b, ", labels from %s", c.Labels)
		}
		if len(c.Series) > 0 {
			fmt.Fprintf(&b, ", series %s", strings.Join(c.Series, ", "))
		}
		b.WriteString(". Show the same figures as a table under it.\n")
	}
	b.WriteString("The report's query:\n```sql\n" + in.Query + "\n```\n")
	b.WriteString("Report the GitLab project, the phase and the test version's URL.")
	return b.String()
}

func (t *Tools) reportMakeDashboard(ctx context.Context, _ *mcp.CallToolRequest, in DashboardInput) (*mcp.CallToolResult, DashboardOutput, error) {
	c, err := t.runtime(ctx)
	if err != nil {
		return nil, DashboardOutput{}, err
	}
	in.Title, in.Question, in.Query, in.Source = strings.TrimSpace(in.Title), strings.TrimSpace(in.Question), strings.TrimSpace(in.Query), strings.TrimSpace(in.Source)
	switch {
	case in.Title == "":
		return nil, DashboardOutput{}, errors.New("give the report's title")
	case len([]rune(in.Title)) > 120:
		return nil, DashboardOutput{}, errors.New("the title is too long (at most 120 characters)")
	case len(in.Query) > maxDashboardQuery:
		return nil, DashboardOutput{}, errors.New("the query is too long to hand over")
	}
	if c := in.Chart; c != nil && c.Kind != "" && c.Kind != "bar" && c.Kind != "line" {
		return nil, DashboardOutput{}, errors.New("chart.kind must be bar or line")
	}
	if err := checkReportQuery(in.Query); err != nil {
		return nil, DashboardOutput{}, err
	}
	builder, verifier, err := t.dashboardAgents(ctx, c.RuntimeSessionID)
	if err != nil {
		return nil, DashboardOutput{}, err
	}
	title := dashboardTitle(in.Title)
	build := ledger.TaskSpec{Key: "dashboard", Title: title, Instructions: dashboardInstructions(in), AssigneeKind: store.AssigneeAgent,
		Assignee: builder, VerificationKind: store.VerifyNone, Deliverable: store.DeliverableApp}
	specs := []ledger.TaskSpec{build}
	if verifier != "" {
		specs[0].VerificationKind = store.VerifyVerifier
		specs = append(specs, ledger.TaskSpec{Key: "dashboard-try", Title: "Try it: " + title, AssigneeKind: store.AssigneeAgent, Assignee: verifier,
			Verifies: "dashboard", VerificationKind: store.VerifyVerifier,
			Instructions: "Open the dashboard's test version the way the requester would: check that it shows the report's figures as a chart and a table, " +
				"and that nothing on it changes data. Pass it only if that works."})
	}
	actor := t.workActor(ctx, c)

	// On a goal's task, the dashboard is a new deliverable on that goal.
	if own, err := t.Store.TaskBySession(ctx, c.RuntimeSessionID); err == nil {
		existing, err := t.Store.ListTasks(ctx, own.GoalID)
		if err != nil {
			return nil, DashboardOutput{}, err
		}
		for _, e := range existing {
			if e.Deliverable == store.DeliverableApp && strings.EqualFold(e.Title, title) {
				out := DashboardOutput{GoalID: own.GoalID, AlreadyPlanned: true, Tasks: []TaskOut{taskOut(e)}}
				for _, ch := range existing {
					if ch.VerifiesTaskID == e.ID {
						out.Tasks = append(out.Tasks, taskOut(ch))
					}
				}
				return nil, out, nil
			}
		}
		tasks, err := t.Work.Plan(ctx, actor, own.GoalID, specs)
		if err != nil {
			return nil, DashboardOutput{}, err
		}
		return nil, DashboardOutput{GoalID: own.GoalID, Tasks: planOut(own.GoalID, tasks).Tasks}, nil
	} else if !errors.Is(err, store.ErrNotFound) {
		return nil, DashboardOutput{}, err
	}

	// In a chat with no goal, it is a new goal the requester starts.
	desc := "What you'll get: an app, a dashboard of the report \"" + in.Title + "\"."
	if in.Question != "" {
		desc = "In your words: " + in.Question + "\n" + desc
	}
	if in.Source != "" {
		desc += "\nData it touches: " + in.Source + ", read-only."
	}
	g, tasks, err := t.Work.CreateGoal(ctx, actor, ledger.GoalSpec{Title: title, Description: desc, RequesterID: c.CreatorID, Tasks: specs})
	if err != nil {
		return nil, DashboardOutput{}, err
	}
	return nil, DashboardOutput{GoalID: g.ID, NewGoal: true, Tasks: planOut(g.ID, tasks).Tasks}, nil
}

// reportWriteWords only appear in statements that change data or run
// scripts. bigquery-mcp refuses them when the query runs (its CheckReadOnly
// and the dry run's statement type); this is the same lexical check, so a
// query that could not have been a report's is never handed to the builder.
var reportWriteWords = map[string]bool{
	"INSERT": true, "UPDATE": true, "DELETE": true, "MERGE": true, "TRUNCATE": true,
	"CREATE": true, "DROP": true, "ALTER": true, "UNDROP": true, "RENAME": true,
	"GRANT": true, "REVOKE": true, "EXPORT": true, "LOAD": true, "COPY": true,
	"CALL": true, "EXECUTE": true, "IMMEDIATE": true, "DECLARE": true, "SET": true,
	"BEGIN": true, "COMMIT": true, "ROLLBACK": true, "TRANSACTION": true,
	"ASSERT": true, "RAISE": true, "LOOP": true, "WHILE": true,
}

// checkReportQuery accepts a single statement that starts with SELECT or
// WITH and has no data-changing keyword outside strings, comments and
// quoted identifiers.
func checkReportQuery(sql string) error {
	r := []rune(sql)
	n := len(r)
	var words []string
	for i := 0; i < n; {
		ch := r[i]
		switch {
		case ch == '-' && i+1 < n && r[i+1] == '-', ch == '#':
			for i < n && r[i] != '\n' {
				i++
			}
		case ch == '/' && i+1 < n && r[i+1] == '*':
			j := i + 2
			for j+1 < n && (r[j] != '*' || r[j+1] != '/') {
				j++
			}
			if j+1 >= n {
				return errors.New("the query has an unterminated comment")
			}
			i = j + 2
		case ch == '\'' || ch == '"' || ch == '`':
			triple := ch != '`' && i+2 < n && r[i+1] == ch && r[i+2] == ch
			j := i + 1
			if triple {
				j = i + 3
			}
			closed := false
			for ; j < n; j++ {
				if r[j] == '\\' {
					j++
					continue
				}
				if r[j] != ch {
					continue
				}
				if !triple {
					closed = true
					break
				}
				if j+2 < n && r[j+1] == ch && r[j+2] == ch {
					j += 2
					closed = true
					break
				}
			}
			if !closed {
				return errors.New("the query has an unterminated string or quoted name")
			}
			i = j + 1
		case ch == ';':
			words = append(words, ";")
			i++
		case unicode.IsLetter(ch) || ch == '_':
			j := i
			for j < n && (unicode.IsLetter(r[j]) || unicode.IsDigit(r[j]) || r[j] == '_') {
				j++
			}
			words = append(words, strings.ToUpper(string(r[i:j])))
			i = j
		default:
			i++
		}
	}
	if len(words) == 0 {
		return errors.New("give the query the report ran")
	}
	if words[0] != "SELECT" && words[0] != "WITH" {
		return errors.New("only a read-only query can become a dashboard: it must start with SELECT or WITH")
	}
	for i, w := range words {
		if w == ";" {
			if i != len(words)-1 {
				return errors.New("only a single query can become a dashboard, not several statements")
			}
			continue
		}
		if reportWriteWords[w] {
			return fmt.Errorf("only a read-only query can become a dashboard; %s is not allowed", w)
		}
	}
	return nil
}
