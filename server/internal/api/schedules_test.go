package api

import (
	"context"
	"testing"

	"github.com/kagent-dev/kagent/go/core/pkg/auth"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	wb "github.com/thehaymaker/kagent-porcelain/server/gen/workbench/v1"
	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/kagent"
	"github.com/thehaymaker/kagent-porcelain/server/internal/schedule"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

type fakeSchedules struct{ runs map[string]kagent.Schedule }

func (f *fakeSchedules) CreateSchedule(_ context.Context, as, agent string, c kagent.ScheduleConfig) (kagent.Schedule, error) {
	s := kagent.Schedule{ID: "sr-1", Agent: agent, Creator: as, Etag: "e1", Config: c}
	f.runs[s.ID] = s
	return s, nil
}
func (f *fakeSchedules) GetSchedule(_ context.Context, as, id string) (kagent.Schedule, error) {
	s, ok := f.runs[id]
	if !ok || s.Creator != as {
		return s, status.Error(codes.NotFound, "scheduled run not found")
	}
	return s, nil
}
func (f *fakeSchedules) UpdateSchedule(_ context.Context, _, id, _ string, c kagent.ScheduleConfig) (kagent.Schedule, error) {
	s := f.runs[id]
	s.Config = c
	f.runs[id] = s
	return s, nil
}
func (f *fakeSchedules) DeleteSchedule(_ context.Context, _, id string) error {
	delete(f.runs, id)
	return nil
}

func TestScheduleMethodPolicies(t *testing.T) {
	p := MethodPolicies()
	for m, want := range map[string]auth.AccessMode{
		"/workbench.v1.ScheduleService/CreateSchedule":      auth.AccessCreate,
		"/workbench.v1.ScheduleService/UpdateSchedule":      auth.AccessUpdate,
		"/workbench.v1.ScheduleService/DeleteSchedule":      auth.AccessDelete,
		"/workbench.v1.ScheduleService/ListReportSchedules": auth.AccessRead,
	} {
		if p[m] != want {
			t.Errorf("%s: %v, want %v", m, p[m], want)
		}
	}
}

func TestScheduleChangesShowInActivity(t *testing.T) {
	srv, s, as := newServer(t)
	ctx := context.Background()
	*as = identity.Caller{ID: "alice", Groups: []string{"requesters"}, Surface: "web"}
	if _, err := srv.CreateSchedule(ctx, &wb.CreateScheduleRequest{}); code(err) != codes.Unimplemented {
		t.Fatalf("unconfigured: %v", err)
	}
	k := &fakeSchedules{runs: map[string]kagent.Schedule{}}
	srv.Schedules = &schedule.Service{Kagent: k, Bots: s, Audit: audit.StoreRecorder{Store: s}}

	if _, err := srv.CreateSchedule(ctx, &wb.CreateScheduleRequest{Agent: "workbench/builder", Config: &wb.ScheduleConfig{Cron: "0 9 * * 1"}}); code(err) != codes.InvalidArgument {
		t.Fatalf("no prompt: %v", err)
	}
	created, err := srv.CreateSchedule(ctx, &wb.CreateScheduleRequest{Agent: "workbench/builder",
		Config: &wb.ScheduleConfig{Name: "Overdue invoices", Cron: "0 9 * * 1", TimeZone: "Europe/London", Prompt: "List overdue invoices."}})
	if err != nil || created.Schedule.Id != "sr-1" || created.Schedule.Config.Name != "Overdue invoices" {
		t.Fatalf("%v %v", created, err)
	}
	paused, err := srv.UpdateSchedule(ctx, &wb.UpdateScheduleRequest{ScheduleId: "sr-1", UpdateMask: []string{"paused"}, Config: &wb.ScheduleConfig{Paused: true}})
	if err != nil || !paused.Schedule.Config.Paused {
		t.Fatalf("%v %v", paused, err)
	}
	if _, err := srv.UpdateSchedule(ctx, &wb.UpdateScheduleRequest{ScheduleId: "sr-1", UpdateMask: []string{"paused"}, Config: &wb.ScheduleConfig{}}); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.DeleteSchedule(ctx, &wb.DeleteScheduleRequest{ScheduleId: "sr-1"}); err != nil {
		t.Fatal(err)
	}
	// Someone else's schedule is kagent's to refuse.
	*as = identity.Caller{ID: "bob", Groups: []string{"requesters"}}
	k.runs["sr-2"] = kagent.Schedule{ID: "sr-2", Creator: "alice", Config: kagent.ScheduleConfig{Name: "x", Cron: "0 9 * * *", Prompt: "x"}}
	if _, err := srv.DeleteSchedule(ctx, &wb.DeleteScheduleRequest{ScheduleId: "sr-2"}); code(err) != codes.NotFound {
		t.Fatalf("someone else's: %v", err)
	}

	// The Activity page's "Schedules" filter shows each change to the person who made it.
	*as = identity.Caller{ID: "alice", Groups: []string{"requesters"}}
	got, err := srv.ListAuditEvents(ctx, &wb.ListAuditEventsRequest{TypePrefix: "schedule."})
	if err != nil {
		t.Fatal(err)
	}
	var types []string
	for _, e := range got.Events {
		types = append(types, e.Type)
	}
	want := map[string]bool{schedule.EventCreated: true, schedule.EventPaused: true, schedule.EventResumed: true, schedule.EventDeleted: true}
	if len(types) != len(want) {
		t.Fatalf("activity %v", types)
	}
	for _, typ := range types {
		if !want[typ] {
			t.Fatalf("activity %v", types)
		}
	}

	// A bot's schedule is changed on the bot.
	crew, _ := s.CreateCrew(ctx, store.Crew{Slug: "finance", Name: "Finance", Namespace: "crew-finance", CreatedBy: "pat"}, nil)
	b, _ := s.CreateBot(ctx, store.Bot{Name: "ci-watcher", CrewID: crew.ID, Goal: "watch", AgentRef: "crew-finance/ci-watcher", Status: store.BotActive, OwnerID: "alice"})
	_ = s.SetBotSchedules(ctx, b.ID, []store.BotSchedule{{Name: "nightly", Cron: "0 2 * * *", Prompt: "check", ScheduledRunID: "sr-3"}})
	k.runs["sr-3"] = kagent.Schedule{ID: "sr-3", Creator: "alice", Config: kagent.ScheduleConfig{Name: "nightly", Cron: "0 2 * * *", Prompt: "check"}}
	if _, err := srv.UpdateSchedule(ctx, &wb.UpdateScheduleRequest{ScheduleId: "sr-3", UpdateMask: []string{"paused"}, Config: &wb.ScheduleConfig{Paused: true}}); code(err) != codes.FailedPrecondition {
		t.Fatalf("bot's schedule: %v", err)
	}
}

// A scheduled report is listed to its owner only, and goes when its run is
// deleted through ScheduleService.
func TestListReportSchedules(t *testing.T) {
	srv, s, as := newServer(t)
	ctx := context.Background()
	k := &fakeSchedules{runs: map[string]kagent.Schedule{}}
	srv.Schedules = &schedule.Service{Kagent: k, Bots: s, Audit: audit.StoreRecorder{Store: s}, Reports: s, ReportAgent: "workbench/workbench-analyst"}
	r, _, err := srv.Schedules.ScheduleReport(ctx, schedule.Person{ID: "alice", Surface: "agent"}, schedule.ReportSpec{Title: "No-shows by office",
		Query: "SELECT office, COUNT(*) FROM bookings.visits GROUP BY office", Source: "bookings.visits", CardKind: "bar", TimeZone: "Europe/London"})
	if err != nil {
		t.Fatal(err)
	}

	*as = identity.Caller{ID: "alice", Groups: []string{"requesters"}, Surface: "web"}
	got, err := srv.ListReportSchedules(ctx, &wb.ListReportSchedulesRequest{})
	if err != nil || len(got.ReportSchedules) != 1 {
		t.Fatalf("%v %v", got, err)
	}
	rs := got.ReportSchedules[0]
	if rs.Id != r.ID || rs.ScheduleId != "sr-1" || rs.CardKind != wb.ReportCardKind_REPORT_CARD_KIND_BAR || rs.Cron != schedule.DefaultReportCron ||
		rs.TimeZone != "Europe/London" || rs.Agent != "workbench/workbench-analyst" || rs.OwnerId != "alice" || rs.CreatedAt == nil {
		t.Fatalf("%v", rs)
	}
	*as = identity.Caller{ID: "bob", Groups: []string{"requesters"}}
	if got, err := srv.ListReportSchedules(ctx, &wb.ListReportSchedulesRequest{}); err != nil || len(got.ReportSchedules) != 0 {
		t.Fatalf("bob sees alice's report: %v %v", got, err)
	}
	*as = identity.Caller{ID: "alice", Groups: []string{"requesters"}, Surface: "web"}
	if _, err := srv.DeleteSchedule(ctx, &wb.DeleteScheduleRequest{ScheduleId: rs.ScheduleId}); err != nil {
		t.Fatal(err)
	}
	if got, err := srv.ListReportSchedules(ctx, &wb.ListReportSchedulesRequest{}); err != nil || len(got.ReportSchedules) != 0 {
		t.Fatalf("report kept after its schedule was deleted: %v %v", got, err)
	}
}
