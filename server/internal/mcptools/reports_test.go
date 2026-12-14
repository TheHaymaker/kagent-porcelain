package mcptools

import (
	"context"
	"strings"
	"testing"

	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/components"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/kagent"
	"github.com/thehaymaker/kagent-porcelain/server/internal/schedule"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
	"github.com/thehaymaker/kagent-porcelain/server/internal/testdb"
)

// scheduleRuns is kagent's scheduled runs, in memory.
type scheduleRuns map[string]kagent.Schedule

func (f scheduleRuns) CreateSchedule(_ context.Context, as, agent string, c kagent.ScheduleConfig) (kagent.Schedule, error) {
	s := kagent.Schedule{ID: store.NewID("sr"), Agent: agent, Creator: as, Config: c}
	f[s.ID] = s
	return s, nil
}

func (f scheduleRuns) GetSchedule(_ context.Context, as, id string) (kagent.Schedule, error) {
	if s, ok := f[id]; ok && s.Creator == as {
		return s, nil
	}
	return kagent.Schedule{}, store.ErrNotFound
}

func (f scheduleRuns) UpdateSchedule(_ context.Context, _, id, _ string, c kagent.ScheduleConfig) (kagent.Schedule, error) {
	s := f[id]
	s.Config = c
	f[id] = s
	return s, nil
}

func (f scheduleRuns) DeleteSchedule(_ context.Context, _, id string) error {
	delete(f, id)
	return nil
}

func TestReportScheduleTool(t *testing.T) {
	s := testdb.New(t)
	ctx := context.Background()
	v, _ := components.NewValidator()
	rec := &audit.Memory{}
	runs := scheduleRuns{}
	tools := &Tools{Store: s, Components: v, Audit: rec, Reports: &schedule.Service{Kagent: runs, Audit: rec, Reports: s}}
	// The Analyst answers inside the Concierge's conversation.
	if err := s.WatchSession(ctx, store.WatchedSession{SessionID: "ctx1", RequesterID: "maya", Agent: "kagent/workbench-concierge"}); err != nil {
		t.Fatal(err)
	}
	cs := connect(t, tools, identity.Caller{ID: "agent-runtime", RuntimeSessionID: "ctx1", CreatorID: "maya"})
	args := map[string]any{"title": "No-shows by office", "question": "No-shows per office last week?", "kind": "bar", "source": "bookings.visits",
		"query": "SELECT office, COUNT(*) AS n FROM bookings.visits WHERE no_show GROUP BY office"}

	out, isErr := call(t, cs, ToolReportSchedule, args)
	if isErr || out["cron"] != "0 8 * * 1" || out["timeZone"] != "UTC" || out["alreadyScheduled"] == true {
		t.Fatalf("schedule: %v", out)
	}
	// The run is the requester's, on the platform Analyst beside the agent
	// that asked, never on the agent's own identity.
	run := runs[out["scheduleId"].(string)]
	if run.Creator != "maya" || run.Agent != "kagent/workbench-analyst" || !strings.Contains(run.Config.Prompt, "GROUP BY office") {
		t.Fatalf("run %+v", run)
	}
	list, err := s.ListReportSchedules(ctx, "maya")
	if err != nil || len(list) != 1 || list[0].ID != out["reportId"] || list[0].SessionID != "ctx1" {
		t.Fatalf("reports %+v %v", list, err)
	}
	if e := rec.Events[0]; e.Type != schedule.EventReportScheduled || e.ActorID != "maya" || e.Surface != "agent" {
		t.Fatalf("audit %+v", e)
	}

	// Pressing "Send every Monday" twice is one report.
	out, isErr = call(t, cs, ToolReportSchedule, args)
	if isErr || out["alreadyScheduled"] != true || len(runs) != 1 {
		t.Fatalf("second: %v runs=%d", out, len(runs))
	}
	// Only a SELECT can be saved.
	args["query"] = "DELETE FROM bookings.visits"
	if out, isErr := call(t, cs, ToolReportSchedule, args); !isErr || len(runs) != 1 {
		t.Fatalf("a DELETE was scheduled: %v", out)
	}
	// A person's own token cannot call it: it is for agent runtimes.
	person := connect(t, tools, identity.Caller{ID: "maya"})
	args["query"] = "SELECT 1"
	if _, isErr := call(t, person, ToolReportSchedule, args); !isErr {
		t.Fatal("a non-runtime caller scheduled a report")
	}
}
