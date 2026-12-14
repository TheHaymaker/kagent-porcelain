package library

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

func compileJSON(t *testing.T, name, raw string) (CompiledWorkflow, error) {
	t.Helper()
	var m WorkflowManifest
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		t.Fatal(err)
	}
	return CompileWorkflow(name, m)
}

func taskOf(c CompiledWorkflow, node string) CompiledTask {
	for _, t := range c.Tasks {
		if t.NodeID == node {
			return t
		}
	}
	return CompiledTask{}
}

// The bug workflow compiles to a rule for its source, and a task for each
// bot step that follows the edges; the reviewer is the implementer's check.
func TestCompileBugWorkflow(t *testing.T) {
	c, err := compileJSON(t, "bug-fix", bugWorkflow)
	if err != nil {
		t.Fatal(err)
	}
	if c.Route == nil || c.Route.Name != "workflow-bug-fix" || c.Route.Bot != "triage" || !slices.Equal(c.Route.Match["source"], []string{"gitlab"}) ||
		!slices.Equal(c.Route.Match["kind"], []string{"issue"}) || !slices.Equal(c.Route.Match["label"], []string{"bug"}) || c.Schedule != "" {
		t.Fatalf("route: %+v", c.Route)
	}
	var order []string
	for _, x := range c.Tasks {
		order = append(order, x.NodeID)
	}
	if !slices.Equal(order, []string{"triage", "implement", "review"}) {
		t.Fatalf("tasks: %v", order)
	}
	triage, impl, review := taskOf(c, "triage"), taskOf(c, "implement"), taskOf(c, "review")
	if len(triage.DependsOn) != 0 || triage.Verification != store.VerifyNone || triage.Approver != "" {
		t.Fatalf("triage: %+v", triage)
	}
	if !slices.Equal(impl.DependsOn, []string{"triage"}) || impl.Verification != store.VerifyReviewer || impl.MaxAttempts != 3 ||
		impl.Deliverable != store.DeliverableChange || impl.Bot != "implementer" || !strings.Contains(impl.Instructions, "Fix it") {
		t.Fatalf("implement: %+v", impl)
	}
	if review.Verifies != "implement" || review.Verification != store.VerifyReviewer || review.Deliverable != "" ||
		!strings.Contains(review.Instructions, "Deliver the result as a draft merge request") {
		t.Fatalf("review: %+v", review)
	}
	if c.Carrier["mr"] != "review" || c.Carrier["triage"] != "triage" || len(c.Grants) != 0 {
		t.Fatalf("carriers %v, grants %v", c.Carrier, c.Grants)
	}
}

// A maker's report: a schedule, a data query the analyst carries out, a
// condition whose branches are told which answer they are for, a person
// approval, and a step that only runs on request.
func TestCompileReportWorkflow(t *testing.T) {
	raw := graphJSON(strings.Join([]string{
		`{"id":"monday","kind":"source","label":"Every Monday","trigger":{"source":"schedule","schedule":"0 8 * * 1"}}`,
		`{"id":"orders","kind":"data_query","label":"Orders","dataset":"sales.orders","query":"SELECT 1"}`,
		`{"id":"book","kind":"connector_tool","label":"Bookings","server":"booking-mcp","tool":"list_bookings"}`,
		`{"id":"analyse","kind":"bot","label":"Analyst","bot":"analyst","autonomy":"suggest"}`,
		`{"id":"big","kind":"condition","label":"Big drop?","question":"Did orders fall by more than 10%?"}`,
		`{"id":"alert","kind":"bot","label":"Tell the crew","bot":"triage"}`,
		`{"id":"ok","kind":"person_approval","label":"Requester agrees","approver":"requester"}`,
		`{"id":"card","kind":"output","label":"Report","target":"report_card"}`,
		`{"id":"deep","kind":"bot","label":"Deep dive","bot":"implementer"}`,
	}, ","), `{"from":"monday","to":"orders"},{"from":"monday","to":"book"},{"from":"orders","to":"analyse"},{"from":"book","to":"analyse"},`+
		`{"from":"analyse","to":"big"},{"from":"big","to":"alert","when":"yes"},{"from":"big","to":"ok","when":"no"},{"from":"ok","to":"card"},`+
		`{"from":"analyse","to":"deep","onRequest":true}`)
	c, err := compileJSON(t, "orders-digest", raw)
	if err != nil {
		t.Fatal(err)
	}
	if c.Route != nil || c.Schedule != "0 8 * * 1" || !slices.Equal(c.DataSources, []string{"sales.orders"}) || !slices.Equal(c.OnRequest, []string{"deep"}) {
		t.Fatalf("route %+v schedule %q sources %v on request %v", c.Route, c.Schedule, c.DataSources, c.OnRequest)
	}
	if len(c.Tasks) != 2 {
		t.Fatalf("tasks: %+v", c.Tasks)
	}
	analyse, alert := taskOf(c, "analyse"), taskOf(c, "alert")
	if analyse.Approver != ApproverRequester || analyse.ApprovalNode != "ok" || analyse.Deliverable != store.DeliverableReport ||
		!strings.Contains(analyse.Instructions, "Read sales.orders through bigquery-mcp") || !strings.Contains(analyse.Instructions, "SELECT 1") ||
		!strings.Contains(analyse.Instructions, "list_bookings of booking-mcp") || !strings.Contains(analyse.Instructions, "suggest level") {
		t.Fatalf("analyse: %+v", analyse)
	}
	if !slices.Equal(alert.DependsOn, []string{"analyse"}) || !strings.Contains(alert.Instructions, `"Did orders fall by more than 10%?" is "yes"`) {
		t.Fatalf("alert: %+v", alert)
	}
	want := []CompiledGrant{{Bot: "analyst", Server: "bigquery-mcp"}, {Bot: "analyst", Server: "booking-mcp", Tools: []string{"list_bookings"}}}
	if len(c.Grants) != 2 || c.Grants[0].Bot != want[0].Bot || c.Grants[0].Server != want[0].Server || len(c.Grants[0].Tools) != 0 ||
		c.Grants[1].Server != want[1].Server || !slices.Equal(c.Grants[1].Tools, want[1].Tools) {
		t.Fatalf("grants: %+v", c.Grants)
	}
	if c.Carrier["orders"] != "analyse" || c.Carrier["ok"] != "analyse" || c.Carrier["card"] != "analyse" || c.Carrier["deep"] != "" {
		t.Fatalf("carriers: %v", c.Carrier)
	}
}

func TestCompileRefusals(t *testing.T) {
	manual := `{"id":"start","kind":"source","trigger":{"source":"manual"}}`
	gate := `{"id":"ok","kind":"person_approval","label":"Approve first"}`
	for name, tc := range map[string]struct{ raw, want string }{
		"approval before any bot": {graphJSON(manual+","+gate+","+nTriage, `{"from":"start","to":"ok"},{"from":"ok","to":"triage"}`), "put a bot step before it"},
		"only on request":         {graphJSON(manual+","+nTriage, `{"from":"start","to":"triage","onRequest":true}`), "no bot step that runs when it starts"},
		"linear":                  {goodManifests()[KindWorkflow], "drawn as a graph"},
	} {
		if _, err := compileJSON(t, "x", tc.raw); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
