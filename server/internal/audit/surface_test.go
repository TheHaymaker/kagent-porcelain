package audit_test

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
	"github.com/thehaymaker/kagent-porcelain/server/internal/testdb"
)

// surfaceCases are events as Workbench's parts label them, and the surface
// each shows. The first block is what is written from now on; the rest are
// labels from before P5.12, which old rows still carry.
var surfaceCases = []struct {
	name string
	e    store.AuditEvent
	want string
}{
	// A person's act shows where they were.
	{"web app", store.AuditEvent{Type: "approval.decided", ActorID: "alice", Surface: "web"}, audit.SurfaceWeb},
	{"iOS app", store.AuditEvent{Type: "approval.decided", ActorID: "alice", Surface: "ios"}, audit.SurfaceMobile},
	{"Android app", store.AuditEvent{Type: "approval.decided", ActorID: "alice", Surface: "android"}, audit.SurfaceMobile},
	{"Teams", store.AuditEvent{Type: "messaging.turn", ActorID: "alice", Surface: "teams"}, audit.SurfaceTeams},
	{"their MCP client", store.AuditEvent{Type: "mcp.tool_called", ActorID: "alice", Surface: "mcp"}, audit.SurfaceMCP},
	{"wb over /mcp", store.AuditEvent{Type: "mcp.tool_called", ActorID: "alice", Surface: "wb"}, audit.SurfaceCLI},
	{"wb over the API", store.AuditEvent{Type: "approval.decided", ActorID: "alice", Surface: "cli"}, audit.SurfaceCLI},
	{"no label", store.AuditEvent{Type: "app.updated", ActorID: "alice"}, audit.SurfaceWeb},
	{"their agent, in chat", store.AuditEvent{Type: "work_item.directed", ActorID: "alice", Surface: "agent", SessionID: "chat-1"}, audit.SurfaceWeb},
	{"an approval card", store.AuditEvent{Type: "bot.change_applied", ActorID: "alice", Surface: "approval"}, audit.SurfaceWeb},
	{"a delegated call", store.AuditEvent{Type: "app.promoted", ActorID: "alice", Surface: "workbench"}, audit.SurfaceWeb},

	// A bot's or Workbench's own act shows what set it off.
	{"an issue arrives", store.AuditEvent{Type: "work_item.received", ActorID: "workbench-system", Surface: "gitlab"}, audit.SurfaceWebhook},
	{"a Teams message arrives", store.AuditEvent{Type: "work_item.received", ActorID: "workbench-system", Surface: "teams"}, audit.SurfaceWebhook},
	{"a bot replies at the source", store.AuditEvent{Type: "writeback.posted", ActorID: "bot:b1", Surface: "jira"}, audit.SurfaceWebhook},
	{"a run for a work item", store.AuditEvent{Type: "bot.run_started", ActorID: "bot:b1", Detail: map[string]any{"trigger": "work_item"}}, audit.SurfaceWebhook},
	{"a scheduled run", store.AuditEvent{Type: "bot.run_started", ActorID: "bot:b1", Detail: map[string]any{"trigger": "schedule"}}, audit.SurfaceSchedule},
	{"a heartbeat run", store.AuditEvent{Type: "bot.run_started", ActorID: "bot:b1", Detail: map[string]any{"trigger": "heartbeat"}}, audit.SurfaceSchedule},
	{"a schedule changes", store.AuditEvent{Type: "schedule.fired", ActorID: "workbench-system", Surface: "system"}, audit.SurfaceSchedule},
	{"a bot hands on", store.AuditEvent{Type: "work_item.handed_off", ActorID: "bot:b1", Surface: "mcp", SessionID: "s-item"}, audit.SurfaceHandoff},
	{"a person hands on", store.AuditEvent{Type: "work_item.handed_off", ActorID: "alice", Surface: "web"}, audit.SurfaceWeb},
	{"a bot in a scheduled run", store.AuditEvent{Type: "bot.milestone", ActorID: "bot:b1", Surface: "agent", SessionID: "s-sched"}, audit.SurfaceSchedule},
	{"a bot in a work item's run", store.AuditEvent{Type: "bot.change_requested", ActorID: "bot:b1", Surface: "agent", SessionID: "s-item"}, audit.SurfaceWebhook},
	{"a bot a person started", store.AuditEvent{Type: "bot.milestone", ActorID: "bot:b1", Surface: "agent", SessionID: "s-manual"}, audit.SurfaceWeb},
	{"the reviewer bot", store.AuditEvent{Type: "approval.decided", ActorID: "bot:b1", Surface: "bot", SessionID: "s-item"}, audit.SurfaceWebhook},
	{"an agent in a conversation", store.AuditEvent{Type: "app.registered", ActorID: "agent:workbench/builder", Surface: "agent", SessionID: "chat-1"}, audit.SurfaceWeb},
	{"housekeeping", store.AuditEvent{Type: "lesson.consolidated", ActorID: "system:lessons", Surface: "system"}, audit.SurfaceSystem},
	{"seeding", store.AuditEvent{Type: "crew.created", ActorID: "workbench-system", Surface: "system"}, audit.SurfaceSystem},
	{"nothing known", store.AuditEvent{Type: "audit.chain_broken"}, audit.SurfaceSystem},
}

func surfaceStore(t *testing.T) *store.Store {
	t.Helper()
	s := testdb.New(t)
	ctx := context.Background()
	crew, err := s.CreateCrew(ctx, store.Crew{Slug: "apps", Name: "Apps", Namespace: "crew-apps", CreatedBy: "pat"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.CreateBot(ctx, store.Bot{Name: "triage", CrewID: crew.ID, Goal: "sort", AgentRef: "crew-apps/triage", Status: store.BotActive, OwnerID: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	for session, trigger := range map[string]string{"s-sched": store.RunSchedule, "s-item": store.RunWorkItem, "s-manual": store.RunManual} {
		r, err := s.StartBotRun(ctx, store.BotRun{BotID: b.ID, Trigger: trigger, TriggerRef: session})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.SetBotRunSession(ctx, r.ID, session, ""); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

// insertRaw writes a row as it was written before P5.12: with the label
// its writer gave it, unmapped.
func insertRaw(t *testing.T, s *store.Store, e store.AuditEvent) string {
	t.Helper()
	if e.Detail == nil {
		e.Detail = map[string]any{}
	}
	detail, _ := json.Marshal(e.Detail)
	id := store.NewID("evt")
	if _, err := s.Pool().Exec(context.Background(), `INSERT INTO audit_event (id, type, actor_id, on_behalf_of_id, session_id, task_id, app_id, approval_id, summary, detail, surface)
		VALUES ($1, $2, $3, '', $4, '', '', '', $5, $6, $7)`, id, e.Type, e.ActorID, e.SessionID, e.Summary, detail, e.Surface); err != nil {
		t.Fatal(err)
	}
	return id
}

func listed(t *testing.T, s *store.Store, f store.AuditFilter) map[string]store.AuditEvent {
	t.Helper()
	out := map[string]store.AuditEvent{}
	f.Ascending = true
	for {
		events, err := s.ListAudit(context.Background(), f, store.Page{Size: 20})
		if err != nil {
			t.Fatal(err)
		}
		if len(events) == 0 {
			return out
		}
		for _, e := range events {
			out[e.ID] = e
			f.AfterSeq = e.Seq
		}
	}
}

// TestEverySurface: each kind of act is recorded with its surface, an old
// row shows the same surface without being rewritten, and the two mappings
// (Go for writes, SQL for reads) agree.
func TestEverySurface(t *testing.T) {
	s := surfaceStore(t)
	ctx := context.Background()
	old, fresh := map[string]string{}, map[string]string{}
	for _, c := range surfaceCases {
		c.e.Summary = c.name
		old[c.name] = insertRaw(t, s, c.e)
		e, err := s.AppendAudit(ctx, c.e)
		if err != nil {
			t.Fatal(err)
		}
		if e.Surface != c.want {
			t.Errorf("%s: recorded as %q, want %q", c.name, e.Surface, c.want)
		}
		fresh[c.name] = e.ID
	}
	all := listed(t, s, store.AuditFilter{})
	seen := map[string]bool{}
	for _, c := range surfaceCases {
		o, f := all[old[c.name]], all[fresh[c.name]]
		if o.Surface != c.e.Surface {
			t.Errorf("%s: an old row keeps its label: %q", c.name, o.Surface)
		}
		if o.Shown != c.want {
			t.Errorf("%s: an old row labelled %q shows %q, want %q", c.name, c.e.Surface, o.Shown, c.want)
		}
		if f.Surface != c.want || f.Shown != c.want {
			t.Errorf("%s: a new row is stored as %q and shows %q, want %q", c.name, f.Surface, f.Shown, c.want)
		}
		seen[c.want] = true
	}
	for _, sf := range audit.Surfaces() {
		if !seen[sf] {
			t.Errorf("no case for surface %s", sf)
		}
	}
	if ok, err := audit.VerifyChain(ctx, s); err != nil || !ok.OK {
		t.Fatalf("mapping on read leaves the chain whole: %+v %v", ok, err)
	}
}

// TestSurfaceFilter: filtering by surface finds old and new rows alike.
func TestSurfaceFilter(t *testing.T) {
	s := surfaceStore(t)
	ctx := context.Background()
	want := map[string][]string{}
	for _, c := range surfaceCases {
		c.e.Summary = c.name
		id := insertRaw(t, s, c.e)
		e, err := s.AppendAudit(ctx, c.e)
		if err != nil {
			t.Fatal(err)
		}
		want[c.want] = append(want[c.want], id, e.ID)
	}
	for _, sf := range audit.Surfaces() {
		got := listed(t, s, store.AuditFilter{Surfaces: []string{sf}})
		if len(got) != len(want[sf]) {
			t.Errorf("%s: %d events, want %d", sf, len(got), len(want[sf]))
		}
		for _, id := range want[sf] {
			if _, ok := got[id]; !ok {
				t.Errorf("%s: missing %s", sf, id)
			}
		}
	}
	both := listed(t, s, store.AuditFilter{Surfaces: []string{audit.SurfaceMCP, audit.SurfaceCLI}})
	if len(both) != len(want[audit.SurfaceMCP])+len(want[audit.SurfaceCLI]) {
		t.Fatalf("several surfaces add up: %d", len(both))
	}
	if store.UnknownSurface([]string{"web", "fax"}) != "fax" || store.UnknownSurface(audit.Surfaces()) != "" || !slices.Contains(audit.Surfaces(), "wb") {
		t.Fatal("an unknown surface is named")
	}
}
