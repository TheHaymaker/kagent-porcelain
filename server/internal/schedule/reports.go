package schedule

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/thehaymaker/kagent-porcelain/server/internal/kagent"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// Scheduled reports (P3.2): a saved read-only query and the card that shows
// its answer, sent on a kagent scheduled run for the person who asked. The
// run is an ordinary schedule (paused, changed and deleted like any other);
// the report record keeps the query, so the agent that runs it each time is
// given the query rather than asked to write one again.

// EventReportScheduled is recorded when a report is put on a schedule.
const EventReportScheduled = "schedule.report_created"

// Limits on a saved report.
const (
	MaxReportQuery = 8000
	MaxReportTitle = 120
)

// DefaultReportCron is "Send every Monday": Mondays at 08:00.
const DefaultReportCron = "0 8 * * 1"

// ReportStore keeps scheduled reports; store.Store implements it.
type ReportStore interface {
	CreateReportSchedule(ctx context.Context, r store.ReportSchedule) (store.ReportSchedule, error)
	ReportForSchedule(ctx context.Context, scheduledRunID string) (store.ReportSchedule, error)
	FindReportSchedule(ctx context.Context, ownerID, query, cron, timeZone string) (store.ReportSchedule, error)
	ListReportSchedules(ctx context.Context, ownerID string) ([]store.ReportSchedule, error)
	SetReportScheduleTiming(ctx context.Context, scheduledRunID, title, cron, timeZone string) error
	DeleteReportForSchedule(ctx context.Context, scheduledRunID string) error
}

// ReportSpec is a report to send on a schedule.
type ReportSpec struct {
	Title    string
	Question string
	// Query is the read-only query whose answer the report shows.
	Query  string
	Source string
	// CardKind is table, bar or line (default table); CardFormat is number,
	// cents or percent (default number).
	CardKind   string
	CardFormat string
	// Cron defaults to DefaultReportCron; TimeZone to UTC.
	Cron     string
	TimeZone string
	// Agent (namespace/name) runs the report when the service has no
	// ReportAgent configured.
	Agent string
	// SessionID is the conversation the report was scheduled from.
	SessionID string
}

var (
	leadingComments = regexp.MustCompile(`(?s)^(\s+|--[^\n]*\n|/\*.*?\*/)*`)
	readOnlyStart   = regexp.MustCompile(`(?i)^(select|with)\b`)
)

// CheckReportQuery refuses anything that is not one SELECT (or WITH ...
// SELECT) statement. It is a first check for the person's benefit: the
// agent that runs the query can only read (bigquery-mcp and its service
// account's roles), whatever is saved here.
func CheckReportQuery(q string) error {
	q = strings.TrimSpace(q)
	switch {
	case q == "":
		return invalid("the report needs the query that answers it")
	case len(q) > MaxReportQuery:
		return invalid("the query is too long to save (at most %d characters)", MaxReportQuery)
	}
	body := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(leadingComments.ReplaceAllString(q, "")), ";"))
	if !readOnlyStart.MatchString(body) {
		return invalid("a report's query must be a single SELECT")
	}
	if strings.Contains(body, ";") {
		return invalid("a report's query must be one statement")
	}
	return nil
}

func oneOf(v, def string, allowed ...string) (string, bool) {
	if v == "" {
		return def, true
	}
	for _, a := range allowed {
		if v == a {
			return v, true
		}
	}
	return v, false
}

// reportPrompt is what the agent is asked each time the report runs. The
// query is given, never rewritten: the report shows the same figures the
// person saw when they asked for it.
func reportPrompt(r store.ReportSchedule) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Scheduled report %q (report %s). This is a saved report running on its schedule; nobody is waiting to answer questions.\n\n", r.Title, r.ID)
	if r.Question != "" {
		fmt.Fprintf(&b, "What it answers: %s\n\n", r.Question)
	}
	b.WriteString("Run the saved read-only query below exactly as written (dry-run it first; do not rewrite it or run any other query). Then show the answer with workbench_show as ")
	switch r.CardKind {
	case "table":
		b.WriteString("a Table")
	default:
		fmt.Fprintf(&b, "a %s Chart with format %s", r.CardKind, r.CardFormat)
	}
	fmt.Fprintf(&b, " titled %q, with a caption that starts \"Read-only query of", r.Title)
	if r.Source != "" {
		b.WriteString(" " + r.Source)
	}
	b.WriteString("\" and says the period, and say the answer in one or two sentences. " +
		"If the query fails or returns nothing, say so in one sentence and show no card.\n\nSaved query:\n")
	b.WriteString(r.Query)
	b.WriteString("\n")
	return b.String()
}

// ScheduleReport puts a report on a schedule for the person and records it.
// Asking again for the same query on the same schedule returns the report
// already there (created is false) and changes nothing.
func (s *Service) ScheduleReport(ctx context.Context, p Person, spec ReportSpec) (r store.ReportSchedule, created bool, err error) {
	if s.Reports == nil {
		return r, false, fmt.Errorf("%w: scheduled reports are not set up on this deployment", ErrInvalid)
	}
	spec.Title, spec.Question, spec.Query = strings.TrimSpace(spec.Title), strings.TrimSpace(spec.Question), strings.TrimSpace(spec.Query)
	spec.Source, spec.Cron, spec.TimeZone = strings.TrimSpace(spec.Source), strings.TrimSpace(spec.Cron), strings.TrimSpace(spec.TimeZone)
	if spec.Title == "" {
		return r, false, invalid("the report needs a title")
	}
	if len([]rune(spec.Title)) > MaxReportTitle {
		return r, false, invalid("the title is too long (at most %d characters)", MaxReportTitle)
	}
	if err := CheckReportQuery(spec.Query); err != nil {
		return r, false, err
	}
	if len(spec.Question) > 1000 || len(spec.Source) > 300 || strings.ContainsAny(spec.Source, "\n\r\"") {
		return r, false, invalid("the question or source is too long")
	}
	kind, ok := oneOf(spec.CardKind, "table", "table", "bar", "line")
	if !ok {
		return r, false, invalid("the card must be a table, a bar chart or a line chart")
	}
	format, ok := oneOf(spec.CardFormat, "number", "number", "cents", "percent")
	if !ok {
		return r, false, invalid("the format must be number, cents or percent")
	}
	if spec.Cron == "" {
		spec.Cron = DefaultReportCron
	}
	if len(strings.Fields(spec.Cron)) != 5 {
		return r, false, invalid("the schedule must be a five-field cron expression")
	}
	spec.Cron = strings.Join(strings.Fields(spec.Cron), " ")
	agent := s.ReportAgent
	if agent == "" {
		agent = spec.Agent
	}
	if ns, name, ok := strings.Cut(agent, "/"); !ok || ns == "" || name == "" {
		return r, false, fmt.Errorf("%w: no agent is set up to run scheduled reports (work.reportAgent)", ErrInvalid)
	}

	existing, err := s.Reports.FindReportSchedule(ctx, p.ID, spec.Query, spec.Cron, spec.TimeZone)
	switch {
	case err == nil:
		// Still there in kagent? Then it is the same report.
		_, gerr := s.Kagent.GetSchedule(ctx, p.ID, existing.ScheduledRunID)
		if gerr == nil {
			return existing, false, nil
		}
		if !errors.Is(gerr, store.ErrNotFound) && status.Code(gerr) != codes.NotFound {
			return r, false, gerr
		}
		// Its run is gone (deleted in kagent): forget it and start again.
		if err := s.Reports.DeleteReportForSchedule(ctx, existing.ScheduledRunID); err != nil {
			return r, false, err
		}
	case !errors.Is(err, store.ErrNotFound):
		return r, false, err
	}

	r = store.ReportSchedule{ID: store.NewID("rs"), OwnerID: p.ID, Title: spec.Title, Question: spec.Question, Query: spec.Query, Source: spec.Source,
		CardKind: kind, CardFormat: format, Agent: agent, Cron: spec.Cron, TimeZone: spec.TimeZone, SessionID: spec.SessionID}
	sch, err := s.Kagent.CreateSchedule(ctx, p.ID, agent, kagent.ScheduleConfig{Name: r.Title, Cron: r.Cron, TimeZone: r.TimeZone, Prompt: reportPrompt(r)})
	if err != nil {
		return r, false, err
	}
	r.ScheduledRunID = sch.ID
	saved, err := s.Reports.CreateReportSchedule(ctx, r)
	if err != nil {
		// Never leave a run with no report behind it.
		_ = s.Kagent.DeleteSchedule(ctx, p.ID, sch.ID)
		return r, false, err
	}
	s.record(ctx, p, EventReportScheduled, fmt.Sprintf("Scheduled report %q (%s) on %s", saved.Title, saved.Cron, agent), sch,
		map[string]any{"reportId": saved.ID, "source": saved.Source, "cardKind": saved.CardKind, "query": saved.Query, "sessionId": saved.SessionID})
	return saved, true, nil
}

// ListReports lists the person's own scheduled reports, newest first. A report
// is its owner's alone until sharing has its own check.
func (s *Service) ListReports(ctx context.Context, p Person) ([]store.ReportSchedule, error) {
	if s.Reports == nil {
		return []store.ReportSchedule{}, nil
	}
	return s.Reports.ListReportSchedules(ctx, p.ID)
}
