package integration

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
	"github.com/thehaymaker/kagent-porcelain/server/internal/writeback"
)

// Maintainers turn handoff comments off and set the label filter; members
// cannot, and alert sources have no labels to filter on.
func TestHandoffCommentsAndLabelFilter(t *testing.T) {
	f := newFixture(t)
	gl := newFakeGitLab(t, "glpat-secret-token-0001", "platform/api")
	v, _, err := f.svc.Create(ctx, maint, NewIntegration{Kind: KindGitLab, URL: gl.URL + "/platform/api", CrewID: f.crew})
	if err != nil {
		t.Fatal(err)
	}
	if !v.HandoffComments || len(v.LabelFilter) != 0 {
		t.Fatalf("comments on and no filter by default: %+v", v)
	}
	if _, err := f.svc.Update(ctx, member, v.ID, []string{"label_filter"}, Update{LabelFilter: []string{"x"}}); !errors.Is(err, ErrPermission) {
		t.Fatalf("a member: %v", err)
	}
	up, err := f.svc.Update(ctx, maint, v.ID, []string{"handoff_comments", "label_filter"},
		Update{HandoffComments: false, LabelFilter: []string{" workbench ", "", "Bug", "bug", "workbench"}})
	if err != nil {
		t.Fatal(err)
	}
	if up.HandoffComments || !slices.Equal(up.LabelFilter, []string{"workbench", "Bug"}) {
		t.Fatalf("%+v", up)
	}
	got, _ := f.s.GetIntegration(ctx, v.ID)
	if got.HandoffComments || !slices.Equal(got.LabelFilter, []string{"workbench", "Bug"}) {
		t.Fatalf("stored %+v", got)
	}
	ev := f.rec.Events[len(f.rec.Events)-1]
	if ev.Type != EventUpdated || ev.Detail["handoffComments"] != false {
		t.Fatalf("audited %+v", ev)
	}
	if _, err := f.svc.Update(ctx, maint, v.ID, []string{"label_filter"}, Update{LabelFilter: []string{"a", "b", "c"}}); err != nil {
		t.Fatal(err)
	}
	many := make([]string, MaxFilterLabels+1)
	for i := range many {
		many[i] = strings.Repeat("l", i+1)
	}
	if _, err := f.svc.Update(ctx, maint, v.ID, []string{"label_filter"}, Update{LabelFilter: many}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("too many labels: %v", err)
	}
	if up, err := f.svc.Update(ctx, maint, v.ID, []string{"label_filter", "handoff_comments"}, Update{HandoffComments: true}); err != nil ||
		len(up.LabelFilter) != 0 || !up.HandoffComments {
		t.Fatalf("cleared: %+v %v", up, err)
	}

	cm, _, err := f.svc.Create(ctx, maint, NewIntegration{Kind: KindCloudMonitoring, CrewID: f.crew, Name: "alerts"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Update(ctx, maint, cm.ID, []string{"label_filter"}, Update{LabelFilter: []string{"x"}}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("alerts: %v", err)
	}
}

// Write-back posts on a GitLab integration's issues with the integration's
// own credential; without one, the server-wide adapter is used, but only
// when it is for the same GitLab, and the reply goes to the integration's
// own project whatever the work item says (review H5).
func TestWriteBackUsesTheIntegrationsCredential(t *testing.T) {
	f := newFixture(t)
	gl := newFakeGitLab(t, "glpat-secret-token-0001", "platform/api")
	with, _, err := f.svc.Create(ctx, maint, NewIntegration{Kind: KindGitLab, URL: gl.URL + "/platform/api", CrewID: f.crew,
		Credential: &Credential{Token: "glpat-secret-token-0001"}})
	if err != nil {
		t.Fatal(err)
	}
	without, _, err := f.svc.Create(ctx, maint, NewIntegration{Kind: KindGitLab, URL: gl.URL + "/platform/api", CrewID: f.crew, Name: "no token"})
	if err != nil {
		t.Fatal(err)
	}
	server := &writeback.Recorder{BaseURL: gl.URL}
	rec := &audit.Memory{}
	w := &writeback.Writer{Adapters: map[string]writeback.Adapter{"gitlab": server}, Integrations: f.svc, Audit: rec}
	item := store.WorkItem{ID: "wi_1", Source: "gitlab", Kind: "issue", ExternalID: "platform/api#5", Bot: "triage", CrewID: f.crew,
		ReplyTo: map[string]string{"project": "platform/api", "issue": "5"}, IntegrationID: with.ID}
	if _, err := w.Write(ctx, writeback.ForWorkItem(item, "Handed to the implementer.", "")); err != nil {
		t.Fatal(err)
	}
	if notes := gl.postedNotes(); len(notes) != 1 || !strings.HasPrefix(notes[0], "5: Handed to the implementer.") || len(server.Posts) != 0 {
		t.Fatalf("posted with the integration's token: %v %v", notes, server.Posts)
	}
	if rec.Events[0].Detail["credential"] != writeback.ViaIntegration {
		t.Fatalf("%+v", rec.Events[0])
	}
	item.IntegrationID = without.ID
	if _, err := w.Write(ctx, writeback.ForWorkItem(item, "Handed to the implementer.", "")); err != nil {
		t.Fatal(err)
	}
	if len(server.Posts) != 1 || rec.Events[1].Detail["credential"] != writeback.ViaServer {
		t.Fatalf("no credential: the server-wide adapter %v", server.Posts)
	}
	if got := server.Posts[0].Ref["project"]; got != "platform/api" {
		t.Fatalf("server-wide post went to project %q", got)
	}
	item.ReplyTo = map[string]string{"project": "other/repo", "issue": "5"}
	if _, err := w.Write(ctx, writeback.ForWorkItem(item, "Elsewhere?", "")); err != nil {
		t.Fatal(err)
	}
	if got := server.Posts[1].Ref["project"]; got != "platform/api" {
		t.Fatalf("reply followed the body to %q", got)
	}
	other := &writeback.Writer{Adapters: map[string]writeback.Adapter{"gitlab": &writeback.Recorder{BaseURL: "https://gitlab.com"}},
		Integrations: f.svc, Audit: rec}
	if _, err := other.Write(ctx, writeback.ForWorkItem(item, "Elsewhere?", "")); !errors.Is(err, writeback.ErrNoTarget) {
		t.Fatalf("server-wide credential for another GitLab: %v", err)
	}
}
