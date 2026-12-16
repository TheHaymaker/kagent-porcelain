package teams

import (
	"bufio"
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thehaymaker/kagent-porcelain/server/internal/components"
	"github.com/thehaymaker/kagent-porcelain/server/internal/messaging"
)

var update = flag.Bool("update", false, "rewrite the golden Adaptive Cards in testdata/")

const examples = "../../../../catalogue/examples"

func loadExample(t *testing.T, path string) *messaging.Surface {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var s *messaging.Surface
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		if strings.TrimSpace(sc.Text()) == "" {
			continue
		}
		var msg map[string]any
		if err := json.Unmarshal(sc.Bytes(), &msg); err != nil {
			t.Fatal(err)
		}
		if s == nil {
			s = messaging.NewSurface(messaging.SurfaceIDOf(msg))
		}
		s.Apply(msg)
	}
	return s
}

func golden(t *testing.T, name string, got json.RawMessage) {
	t.Helper()
	var pretty bytes.Buffer
	if err := json.Indent(&pretty, got, "", "  "); err != nil {
		t.Fatal(err)
	}
	pretty.WriteByte('\n')
	path := filepath.Join("testdata", name+".golden.json")
	if *update {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, pretty.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run go test -update to create it)", err)
	}
	if !bytes.Equal(want, pretty.Bytes()) {
		t.Fatalf("%s differs from its golden file; run go test ./internal/messaging/teams -update and review the diff\n%s", name, pretty.String())
	}
}

// Every catalogue example renders to a reviewed Adaptive Card.
func TestCatalogueExamplesGolden(t *testing.T) {
	files, err := filepath.Glob(filepath.Join(examples, "*.jsonl"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no examples: %v", err)
	}
	r := Renderer{BaseURL: "https://wb.example.com"}
	for _, f := range files {
		name := strings.TrimSuffix(filepath.Base(f), ".jsonl")
		t.Run(name, func(t *testing.T) {
			s := loadExample(t, f)
			out, err := r.Render(messaging.OutboundUpdate{Kind: messaging.UpdateSurface, Surface: s})
			if err != nil {
				t.Fatal(err)
			}
			golden(t, name, out)
		})
	}
	// The approval example, as an approver who may decide sees it: the
	// buttons come from the server's view, not from the agent's card.
	s := loadExample(t, filepath.Join(examples, "approval.jsonl"))
	out, err := r.Render(messaging.OutboundUpdate{Kind: messaging.UpdateSurface, Surface: s, Approvals: map[string]messaging.ApprovalView{
		"apr_01": {ID: "apr_01", Title: "Approval needed: production deploy", Summary: "Put expense-tracker live", Kind: "production_deploy",
			State: "pending", Requester: "Alice", Calls: []string{"workbench_request_promotion"}, MayDecide: true, ReasonRequired: true,
			Link: "https://wb.example.com/approvals/apr_01"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "approval-approver", out)
}

// Each of the catalogue's components has its own mapping: none of them
// reaches the text fallback.
func TestEveryCatalogueComponentIsMapped(t *testing.T) {
	v, err := components.NewValidator()
	if err != nil {
		t.Fatal(err)
	}
	if n := len(v.Components()); n != 20 {
		t.Fatalf("the catalogue has %d components; update the Teams mapping and this test", n)
	}
	s := messaging.NewSurface("s")
	s.Apply(map[string]any{"updateComponents": map[string]any{"surfaceId": "s", "components": []any{
		map[string]any{"id": "root", "component": "Column", "children": []any{"text", "row", "card", "div", "link", "btn", "apr", "prog", "dep", "app", "preview", "tryit", "goal", "board", "setup", "cost", "table", "chart", "report"}},
		map[string]any{"id": "text", "component": "Text", "text": "hi"},
		map[string]any{"id": "row", "component": "Row", "children": []any{"text"}},
		map[string]any{"id": "card", "component": "Card", "child": "text"},
		map[string]any{"id": "div", "component": "Divider"},
		map[string]any{"id": "link", "component": "Link", "label": "Docs", "url": "https://example.com"},
		map[string]any{"id": "btn", "component": "Button", "label": "Go", "action": map[string]any{"event": map[string]any{"name": "go"}}},
		map[string]any{"id": "apr", "component": "ApprovalCard", "approvalId": "apr_1"},
		map[string]any{"id": "prog", "component": "Progress", "steps": []any{map[string]any{"label": "a", "state": "done"}}},
		map[string]any{"id": "dep", "component": "DeployPreview", "appName": "x", "environment": "preview", "status": "ready"},
		map[string]any{"id": "app", "component": "AppCard", "appId": "app_1"},
		map[string]any{"id": "preview", "component": "PreviewCard", "appId": "app_1"},
		map[string]any{"id": "tryit", "component": "TryItCard", "appId": "app_1", "steps": []any{"Add one"}},
		map[string]any{"id": "goal", "component": "GoalCard", "goalId": "g_1"},
		map[string]any{"id": "board", "component": "BoardCard", "goalId": "g_1"},
		map[string]any{"id": "setup", "component": "SetupCard", "setupId": "set_1"},
		map[string]any{"id": "cost", "component": "CostSummary", "totalCents": 5.0},
		map[string]any{"id": "table", "component": "Table", "columns": []any{map[string]any{"key": "k", "label": "K"}}, "rows": []any{map[string]any{"k": "v"}}},
		map[string]any{"id": "chart", "component": "Chart", "kind": "bar", "labels": []any{"a"}, "series": []any{map[string]any{"name": "n", "values": []any{1.0}}}},
		map[string]any{"id": "report", "component": "ReportCard", "title": "r", "source": "d.t", "kind": "bar", "labels": []any{"a"}, "series": []any{map[string]any{"name": "n", "values": []any{1.0}}}},
	}}})
	out, _ := Renderer{}.Render(messaging.OutboundUpdate{Kind: messaging.UpdateSurface, Surface: s})
	if strings.Contains(string(out), "is shown in Workbench") {
		t.Fatalf("a catalogue component fell back to text: %s", out)
	}
	for _, want := range []string{`"ColumnSet"`, `"Action.OpenUrl"`, `"Action.Submit"`, `"FactSet"`, `"separator":true`, `"TableRow"`} {
		if !strings.Contains(string(out), want) {
			t.Fatalf("missing %s in %s", want, out)
		}
	}
}

func TestUnknownComponentFallsBackToText(t *testing.T) {
	s := messaging.NewSurface("s")
	s.Apply(map[string]any{"updateComponents": map[string]any{"surfaceId": "s", "components": []any{
		map[string]any{"id": "root", "component": "Map", "title": "Latency", "series": map[string]any{"path": "/x"}},
	}}})
	out, _ := Renderer{}.Render(messaging.OutboundUpdate{Kind: messaging.UpdateSurface, Surface: s})
	if !strings.Contains(string(out), "Latency") || !strings.Contains(string(out), "(Map is shown in Workbench)") {
		t.Fatalf("%s", out)
	}
}

func TestApprovalCardCarriesOnlyIDAndVerdict(t *testing.T) {
	c := ApprovalCard(messaging.ApprovalView{ID: "apr_9", Title: "t", State: "pending", MayDecide: true})
	actions := c["actions"].([]any)
	for _, a := range actions[:2] {
		data := a.(map[string]any)["data"].(map[string]any)
		if len(data) != 3 || data["approvalId"] != "apr_9" || data["wb"] != messaging.ActionDecide {
			t.Fatalf("card data must carry the id and verdict only: %v", data)
		}
	}
	noButtons := ApprovalCard(messaging.ApprovalView{ID: "apr_9", Title: "t", State: "pending", WaitingOn: []string{"approvers"}})
	if b, _ := json.Marshal(noButtons); strings.Contains(string(b), "Action.Submit") || !strings.Contains(string(b), "someone in approvers") {
		t.Fatalf("a viewer who may not decide gets no buttons: %s", b)
	}
}

func TestLongTextIsClipped(t *testing.T) {
	out, _ := Renderer{}.Render(messaging.OutboundUpdate{Kind: messaging.UpdateText, Text: strings.Repeat("a", maxText+10)})
	if len(out) > maxText+200 {
		t.Fatalf("not clipped: %d", len(out))
	}
}

// A long table is cut to maxTableRows with a note; an empty one says so.
func TestTableAndChartCards(t *testing.T) {
	rows := []any{}
	labels := []any{}
	values := []any{}
	for i := range 30 {
		rows = append(rows, map[string]any{"n": float64(i), "c": 1234.0})
		labels = append(labels, fmt.Sprint("d", i))
		values = append(values, float64(i)*100)
	}
	s := messaging.NewSurface("s")
	s.Apply(map[string]any{"updateComponents": map[string]any{"surfaceId": "s", "components": []any{
		map[string]any{"id": "root", "component": "Column", "children": []any{"long", "empty", "chart"}},
		map[string]any{"id": "long", "component": "Table", "columns": []any{map[string]any{"key": "n", "label": "N"}, map[string]any{"key": "c", "label": "Cost", "format": "cents"}}, "rows": map[string]any{"path": "/rows"}},
		map[string]any{"id": "empty", "component": "Table", "columns": []any{map[string]any{"key": "n", "label": "N"}}, "rows": []any{}, "emptyText": "No tickets."},
		map[string]any{"id": "chart", "component": "Chart", "kind": "line", "labels": labels, "series": []any{map[string]any{"name": "Spend", "values": values}}, "format": "cents"},
	}}})
	s.Apply(map[string]any{"updateDataModel": map[string]any{"surfaceId": "s", "path": "/rows", "value": rows}})
	out, _ := Renderer{}.Render(messaging.OutboundUpdate{Kind: messaging.UpdateSurface, Surface: s})
	got := string(out)
	for _, want := range []string{"$12.34", "… and 10 more rows in Workbench", "No tickets.", "Spend", "$19.00"} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in %s", want, got)
		}
	}
	if strings.Contains(got, "$20.00") {
		t.Fatalf("rows past the limit were drawn: %s", got)
	}
}

func TestReportCard(t *testing.T) {
	s := messaging.NewSurface("s")
	s.Apply(map[string]any{"updateComponents": map[string]any{"surfaceId": "s", "components": []any{
		map[string]any{"id": "root", "component": "ReportCard", "title": "Overdue invoices", "source": "finance.invoices", "kind": "bar", "format": "cents",
			"labels": []any{"Acme"}, "series": []any{map[string]any{"name": "Overdue", "values": []any{1200.0}}}},
	}}})
	out, _ := Renderer{}.Render(messaging.OutboundUpdate{Kind: messaging.UpdateSurface, Surface: s})
	for _, want := range []string{"Overdue invoices", "Acme", "$12.00", "Read-only query of finance.invoices"} {
		if !strings.Contains(string(out), want) {
			t.Fatalf("missing %q in %s", want, out)
		}
	}
}

func TestSetupCardLinksToWorkbench(t *testing.T) {
	s := messaging.NewSurface("s")
	s.Apply(map[string]any{"updateComponents": map[string]any{"surfaceId": "s", "components": []any{
		map[string]any{"id": "root", "component": "SetupCard", "setupId": "set_1", "title": "Connect platform/api"},
	}}})
	out, _ := Renderer{BaseURL: "https://wb.example.com"}.Render(messaging.OutboundUpdate{Kind: messaging.UpdateSurface, Surface: s})
	if !strings.Contains(string(out), "Connect platform/api") || !strings.Contains(string(out), "https://wb.example.com/integrations/setup/set_1") ||
		strings.Contains(string(out), "Action.Submit") {
		t.Fatalf("%s", out)
	}
}
