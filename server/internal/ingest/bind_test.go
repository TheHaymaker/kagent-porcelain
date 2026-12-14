package ingest

import (
	"context"
	"strings"
	"testing"

	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// A delivery through an integration is refused unless it is for the
// integration's own project: a GitLab project path or a Jira project key,
// and for Jira an issue in that project (review H4).
func TestDeliveriesMustBeForTheIntegrationsTarget(t *testing.T) {
	c, s, _, _, rec := newConsumer(t)
	ctx := context.Background()
	crew, err := s.CreateCrew(ctx, store.Crew{Slug: "ops", Name: "Ops", Namespace: "crew-ops", CreatedBy: "pat"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	gl, err := s.CreateIntegration(ctx, store.Integration{Kind: store.IntegrationGitLab, Name: "p", BaseURL: "https://gitlab.com",
		Target: "g/p", CrewID: crew.ID, Enabled: true, CreatedBy: "pat"})
	if err != nil {
		t.Fatal(err)
	}
	jr, err := s.CreateIntegration(ctx, store.Integration{Kind: store.IntegrationJira, Name: "ops", BaseURL: "https://acme.atlassian.net",
		Target: "OPS", CrewID: crew.ID, Enabled: true, CreatedBy: "pat"})
	if err != nil {
		t.Fatal(err)
	}
	gitlab := func(id, project string) WorkItem {
		return WorkItem{Source: SourceGitLab, Kind: KindIssue, State: "open", Project: project, ExternalID: project + "#" + id,
			DedupeKey: "gitlab:issue:9:" + id, ThreadKey: "gitlab:issue:9:" + id, Title: "Issue " + id, ReceivedAt: fixed,
			IntegrationID: gl.ID, IntegrationGeneration: gl.Generation}
	}
	jira := func(key, project string) WorkItem {
		return WorkItem{Source: SourceJira, Kind: KindIssue, State: "issue_created", Project: project, ExternalID: key,
			DedupeKey: "jira:" + key, ThreadKey: "jira:" + key, Title: key, ReplyTo: map[string]string{"issue": key},
			ReceivedAt: fixed, IntegrationID: jr.ID, IntegrationGeneration: jr.Generation}
	}
	for _, tc := range []struct {
		w      WorkItem
		refuse string
	}{
		{gitlab("1", "g/p"), ""},
		{gitlab("2", "G/P/"), ""},
		{gitlab("3", "thehaymaker-workbench/apps/x"), `the delivery is for project "thehaymaker-workbench/apps/x", but the integration is for project "g/p"`},
		{gitlab("4", ""), `the delivery is for project "", but the integration is for project "g/p"`},
		{gitlab("5", "g/p/sub"), "but the integration is for project"},
		{jira("OPS-1", "OPS"), ""},
		{jira("OPS-2", "ops"), ""},
		{jira("PLAT-1", "PLAT"), `the delivery is for Jira project "PLAT", but the integration is for project "OPS"`},
		{jira("PLAT-2", "OPS"), `the delivery names issue "PLAT-2", which is not in project "OPS"`},
	} {
		before := len(rec.Events)
		if err := c.Handle(ctx, tc.w); err != nil {
			t.Fatal(err)
		}
		var refused string
		for _, e := range rec.Events[before:] {
			if e.Type == ItemRefused {
				refused = e.Detail["reason"].(string)
			}
		}
		if (tc.refuse == "") != (refused == "") || !strings.Contains(refused, tc.refuse) {
			t.Errorf("%s in %q: refused %q, want %q", tc.w.ExternalID, tc.w.Project, refused, tc.refuse)
		}
		items, err := s.ListWorkItems(ctx, store.WorkItemFilter{}, store.Page{Size: 100})
		if err != nil {
			t.Fatal(err)
		}
		var kept bool
		for _, it := range items {
			kept = kept || it.DedupeKey == tc.w.DedupeKey
		}
		if kept != (tc.refuse == "") {
			t.Errorf("%s: kept %v", tc.w.ExternalID, kept)
		}
	}
}

func TestJiraKeyIn(t *testing.T) {
	for _, tc := range []struct {
		key, project string
		want         bool
	}{
		{"OPS-12", "OPS", true}, {"ops-12", "OPS", true}, {" OPS-1 ", "OPS", true}, {"OPS-12", "OP", false},
		{"OPSX-12", "OPS", false}, {"OPS-", "OPS", false}, {"OPS-1a", "OPS", false}, {"OPS", "OPS", false},
		{"OPS-1", "", false}, {"PLAT-1", "OPS", false},
	} {
		if got := JiraKeyIn(tc.key, tc.project); got != tc.want {
			t.Errorf("JiraKeyIn(%q, %q) = %v", tc.key, tc.project, got)
		}
	}
}
