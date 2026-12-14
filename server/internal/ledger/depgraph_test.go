package ledger

import (
	"slices"
	"testing"

	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

func TestDeliverableGraph(t *testing.T) {
	ids := func(ts []store.WorkTask) []string {
		var out []string
		for _, x := range ts {
			out = append(out, x.ID)
		}
		return out
	}
	tasks := []store.WorkTask{
		{ID: "plan", Position: 0, Status: store.TaskDone},
		{ID: "connector", Position: 1, Deliverable: store.DeliverableConnector, DependsOn: []string{"plan"}, Status: store.TaskFailed},
		{ID: "connector-check", Position: 2, VerifiesTaskID: "connector", DependsOn: []string{"connector"}, Status: store.TaskPending},
		{ID: "prep", Position: 3, DependsOn: []string{"connector-check", "plan"}, Status: store.TaskPending},
		{ID: "app", Position: 4, Deliverable: store.DeliverableApp, DependsOn: []string{"prep"}, Status: store.TaskPending},
		{ID: "app-step", Position: 5, ParentID: "app", Status: store.TaskPending},
		{ID: "report", Position: 6, Deliverable: store.DeliverableReport, DependsOn: []string{"app", "connector"}, Status: store.TaskPending},
		{ID: "notes", Position: 7, Deliverable: store.DeliverableChange, Status: store.TaskReady},
		{ID: "stray", Position: 8, Status: store.TaskReady},
	}
	g := Deliverables(tasks)
	if got := ids(g.Deliverables); !slices.Equal(got, []string{"connector", "app", "report", "notes"}) {
		t.Fatalf("deliverables in plan order: %v", got)
	}
	for id, want := range map[string][]string{"connector": nil, "app": {"connector"}, "report": {"app", "connector"}, "notes": nil} {
		if !slices.Equal(g.Needs[id], want) {
			t.Errorf("%s needs %v, want %v", id, g.Needs[id], want)
		}
	}
	for id, want := range map[string][]string{
		"connector": {"plan", "connector", "connector-check"},
		// The plan is before both; the connector's check stays the connector's.
		"app":    {"plan", "prep", "app", "app-step"},
		"report": {"report"},
		"notes":  {"notes"},
	} {
		if got := ids(g.Members[id]); !slices.Equal(got, want) {
			t.Errorf("%s members %v, want %v", id, got, want)
		}
	}
	// The connector failed, so everything waiting on it is blocked; a
	// deliverable that waits for nothing is not.
	for id, want := range map[string]bool{"connector": true, "app": true, "report": true, "notes": false} {
		if g.Blocked[id] != want {
			t.Errorf("%s blocked = %v, want %v", id, g.Blocked[id], want)
		}
	}

	if g := Deliverables([]store.WorkTask{{ID: "a"}, {ID: "b", DependsOn: []string{"a"}}}); len(g.Deliverables) != 0 {
		t.Fatalf("no deliverables: %+v", g)
	}
	// Links that loop must not hang it.
	loop := Deliverables([]store.WorkTask{
		{ID: "a", Deliverable: store.DeliverableApp, DependsOn: []string{"b"}, Status: store.TaskPending},
		{ID: "b", Deliverable: store.DeliverableReport, DependsOn: []string{"a"}, Status: store.TaskPending},
		{ID: "c", VerifiesTaskID: "c"},
	})
	if len(loop.Deliverables) != 2 || loop.Blocked["a"] || loop.Blocked["b"] {
		t.Fatalf("loop: %+v", loop)
	}
}
