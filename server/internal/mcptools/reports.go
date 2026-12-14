package mcptools

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/thehaymaker/kagent-porcelain/server/internal/schedule"
)

// ToolReportSchedule puts a report on a schedule (P3.2): "Send every
// Monday".
const ToolReportSchedule = "report_schedule"

// reportAgentName is the platform Analyst, which runs scheduled reports
// when the deployment names no other agent (work.reportAgent).
const reportAgentName = "workbench-analyst"

// ReportScheduleInput is report_schedule's input.
type ReportScheduleInput struct {
	Title    string `json:"title" jsonschema:"the report's title, as on its card"`
	Question string `json:"question,omitempty" jsonschema:"what the report answers, in the person's words"`
	Query    string `json:"query" jsonschema:"the read-only query you ran for this report, exactly as it ran: one SELECT. Use dates relative to the run (CURRENT_DATE), not fixed ones, so each run covers its own period"`
	Source   string `json:"source,omitempty" jsonschema:"the dataset.table the query reads, for the caption"`
	Kind     string `json:"kind,omitempty" jsonschema:"how the answer is shown: table (default), bar or line"`
	Format   string `json:"format,omitempty" jsonschema:"number (default), cents or percent"`
	Cron     string `json:"cron,omitempty" jsonschema:"five-field cron expression; default 0 8 * * 1 (Mondays at 08:00)"`
	TimeZone string `json:"timeZone,omitempty" jsonschema:"IANA time zone the cron expression is read in, if the person said one; default UTC"`
}

// ReportScheduleOutput is report_schedule's result.
type ReportScheduleOutput struct {
	ReportID   string `json:"reportId"`
	ScheduleID string `json:"scheduleId"`
	Cron       string `json:"cron"`
	TimeZone   string `json:"timeZone"`
	// AlreadyScheduled is true when this report was already on this
	// schedule; nothing was added.
	AlreadyScheduled bool   `json:"alreadyScheduled,omitempty"`
	Message          string `json:"message"`
}

func (t *Tools) registerReports(s *mcp.Server) {
	if t.Reports == nil {
		return
	}
	mcp.AddTool(s, &mcp.Tool{Name: ToolReportSchedule, Title: "Send a report on a schedule",
		Description: "Put a report you have just answered on a schedule for the requester (\"Send every Monday\"): Workbench saves the read-only query " +
			"and how its answer is shown, and runs it again each time for them. Give the query exactly as you ran it. " +
			"The requester sees it under Schedules, where they can pause or delete it. Asking twice for the same report adds nothing.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: new(false), IdempotentHint: true, OpenWorldHint: new(false)}}, t.reportSchedule)
}

func (t *Tools) reportSchedule(ctx context.Context, _ *mcp.CallToolRequest, in ReportScheduleInput) (*mcp.CallToolResult, ReportScheduleOutput, error) {
	c, err := t.runtime(ctx)
	if err != nil {
		return nil, ReportScheduleOutput{}, err
	}
	// The report runs on the platform Analyst beside the agent that asked,
	// unless the deployment names another (schedule.Service.ReportAgent).
	var agent string
	if ws, err := t.Store.GetWatchedSession(ctx, c.RuntimeSessionID); err == nil {
		if ns, _, ok := strings.Cut(ws.Agent, "/"); ok && ns != "" {
			agent = ns + "/" + reportAgentName
		}
	}
	// The schedule is the requester's: created, and later run, as them.
	r, created, err := t.Reports.ScheduleReport(ctx, schedule.Person{ID: c.CreatorID, Surface: "agent"}, schedule.ReportSpec{Title: in.Title,
		Question: in.Question, Query: in.Query, Source: in.Source, CardKind: in.Kind, CardFormat: in.Format, Cron: in.Cron, TimeZone: in.TimeZone,
		Agent: agent, SessionID: c.RuntimeSessionID})
	if errors.Is(err, schedule.ErrInvalid) {
		return nil, ReportScheduleOutput{}, err
	}
	if err != nil {
		return nil, ReportScheduleOutput{}, errors.New("the report could not be scheduled just now")
	}
	zone := r.TimeZone
	if zone == "" {
		zone = "UTC"
	}
	out := ReportScheduleOutput{ReportID: r.ID, ScheduleID: r.ScheduledRunID, Cron: r.Cron, TimeZone: zone, AlreadyScheduled: !created}
	if created {
		out.Message = fmt.Sprintf("Scheduled %q (%s, %s). It is listed under Schedules, where the requester can pause or delete it.", r.Title, r.Cron, zone)
	} else {
		out.Message = fmt.Sprintf("%q was already scheduled (%s, %s); nothing was added.", r.Title, r.Cron, zone)
	}
	return nil, out, nil
}
