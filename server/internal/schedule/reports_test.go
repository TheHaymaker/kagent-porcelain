package schedule

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/kagent"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
	"github.com/thehaymaker/kagent-porcelain/server/internal/testdb"
)

const noShows = "SELECT office, COUNT(*) AS no_shows FROM bookings.visits\nWHERE visit_date >= DATE_SUB(CURRENT_DATE(), INTERVAL 7 DAY) AND no_show GROUP BY office ORDER BY no_shows DESC"

func TestCheckReportQuery(t *testing.T) {
	for _, q := range []string{noShows, "  with a as (select 1) select * from a;", "-- weekly\n/* by office */ SELECT 1"} {
		if err := CheckReportQuery(q); err != nil {
			t.Errorf("%q refused: %v", q, err)
		}
	}
	for _, q := range []string{"", "DELETE FROM bookings.visits", "SELECT 1; DROP TABLE x", "-- SELECT\nUPDATE t SET a = 1", "selection", strings.Repeat("SELECT 1 ", 2000)} {
		if err := CheckReportQuery(q); !errors.Is(err, ErrInvalid) {
			t.Errorf("%.40q accepted: %v", q, err)
		}
	}
}

func TestScheduledReports(t *testing.T) {
	ctx := context.Background()
	db := testdb.New(t)
	k := &fakeKagent{runs: map[string]kagent.Schedule{}}
	rec := &audit.Memory{}
	svc := &Service{Kagent: k, Bots: bots{}, Audit: rec, Reports: db, ReportAgent: "kagent/workbench-analyst"}
	maya := Person{ID: "maya", Surface: "agent"}
	spec := ReportSpec{Title: "No-shows by office", Question: "How many no-shows per office last week?", Query: noShows, Source: "bookings.visits",
		CardKind: "bar", SessionID: "ctx1", Agent: "kagent/someone-else"}

	// "Send every Monday": a kagent run for the person on the report agent,
	// whose prompt carries the saved query.
	r, created, err := svc.ScheduleReport(ctx, maya, spec)
	if err != nil || !created {
		t.Fatalf("%+v %v %v", r, created, err)
	}
	run := k.runs[r.ScheduledRunID]
	if run.Creator != "maya" || run.Agent != "kagent/workbench-analyst" || run.Config.Cron != DefaultReportCron || run.Config.Name != "No-shows by office" {
		t.Fatalf("run %+v", run)
	}
	for _, want := range []string{noShows, `"No-shows by office"`, "bar Chart", "Read-only query of bookings.visits", r.ID, "exactly as written"} {
		if !strings.Contains(run.Config.Prompt, want) {
			t.Errorf("prompt lacks %q:\n%s", want, run.Config.Prompt)
		}
	}
	if r.CardKind != "bar" || r.CardFormat != "number" || r.Cron != "0 8 * * 1" || r.OwnerID != "maya" || r.SessionID != "ctx1" {
		t.Fatalf("report %+v", r)
	}
	if !slices.Equal(rec.Types(), []string{EventReportScheduled}) || rec.Events[0].Detail["reportId"] != r.ID || rec.Events[0].ActorID != "maya" {
		t.Fatalf("audit %+v", rec.Events)
	}

	// Asking again changes nothing: one run, one report, one audit event.
	again, created, err := svc.ScheduleReport(ctx, maya, spec)
	if err != nil || created || again.ID != r.ID || len(k.runs) != 1 || len(rec.Events) != 1 {
		t.Fatalf("second ask: %+v created=%v err=%v runs=%d", again, created, err, len(k.runs))
	}
	// A different rhythm is a different report; someone else's is theirs.
	daily := spec
	daily.Cron, daily.TimeZone = "0  7 * * *", "Europe/London"
	d, created, err := svc.ScheduleReport(ctx, maya, daily)
	if err != nil || !created || d.Cron != "0 7 * * *" || k.runs[d.ScheduledRunID].Config.TimeZone != "Europe/London" {
		t.Fatalf("daily: %+v %v %v", d, created, err)
	}
	if _, created, err := svc.ScheduleReport(ctx, Person{ID: "dana"}, spec); err != nil || !created {
		t.Fatalf("dana's: %v %v", created, err)
	}
	mine, err := svc.ListReports(ctx, maya)
	if err != nil || len(mine) != 2 || mine[0].ID != d.ID || mine[1].ID != r.ID {
		t.Fatalf("maya's reports: %+v %v", mine, err)
	}

	// Refused before anything is created.
	n := len(k.runs)
	for name, bad := range map[string]func(*ReportSpec){
		"no title":   func(s *ReportSpec) { s.Title = " " },
		"not select": func(s *ReportSpec) { s.Query = "DELETE FROM bookings.visits" },
		"bad card":   func(s *ReportSpec) { s.CardKind = "pie" },
		"bad format": func(s *ReportSpec) { s.CardFormat = "euros" },
		"bad cron":   func(s *ReportSpec) { s.Cron = "every monday" },
	} {
		s := spec
		bad(&s)
		if _, _, err := svc.ScheduleReport(ctx, maya, s); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if len(k.runs) != n {
		t.Fatal("a refused report made a run")
	}

	// The run is an ordinary schedule: pausing and retiming work, and the
	// report's copy follows; its prompt (the saved query) cannot be edited.
	if _, err := svc.Update(ctx, maya, r.ScheduledRunID, []string{"paused"}, Update{Paused: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Update(ctx, maya, r.ScheduledRunID, []string{"cron", "name"}, Update{Cron: "0 9 * * 1", Name: "No-shows, weekly"}); err != nil {
		t.Fatal(err)
	}
	if got, _ := db.ReportForSchedule(ctx, r.ScheduledRunID); got.Cron != "0 9 * * 1" || got.Title != "No-shows, weekly" {
		t.Fatalf("copy not in step: %+v", got)
	}
	if _, err := svc.Update(ctx, maya, r.ScheduledRunID, []string{"prompt"}, Update{Prompt: "Drop the table."}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("report prompt edited: %v", err)
	}
	if !strings.Contains(k.runs[r.ScheduledRunID].Config.Prompt, noShows) {
		t.Fatal("the saved query left the run's prompt")
	}

	// Deleting the run forgets the report; scheduling it again starts afresh.
	if err := svc.Delete(ctx, maya, r.ScheduledRunID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ReportForSchedule(ctx, r.ScheduledRunID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("report kept after delete: %v", err)
	}
	// A run deleted behind Workbench's back (in kagent) is replaced.
	delete(k.runs, d.ScheduledRunID)
	d2, created, err := svc.ScheduleReport(ctx, maya, daily)
	if err != nil || !created || d2.ID == d.ID {
		t.Fatalf("orphaned report not replaced: %+v %v %v", d2, created, err)
	}
	if mine, _ := svc.ListReports(ctx, maya); len(mine) != 1 || mine[0].ID != d2.ID {
		t.Fatalf("after delete: %+v", mine)
	}

	// No report agent anywhere: refused, nothing created.
	bare := &Service{Kagent: k, Reports: db}
	s := spec
	s.Agent, s.Title = "", "Another"
	s.Query = "SELECT 2"
	if _, _, err := bare.ScheduleReport(ctx, maya, s); !errors.Is(err, ErrInvalid) {
		t.Fatalf("no agent: %v", err)
	}
	// Without a report store the feature is off and lists nothing.
	off := &Service{Kagent: k}
	if _, _, err := off.ScheduleReport(ctx, maya, spec); !errors.Is(err, ErrInvalid) {
		t.Fatalf("off: %v", err)
	}
	if l, err := off.ListReports(ctx, maya); err != nil || len(l) != 0 {
		t.Fatalf("off list: %v %v", l, err)
	}
}
