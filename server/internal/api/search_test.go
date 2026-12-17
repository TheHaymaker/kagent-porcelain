package api

import (
	"context"
	"testing"

	wb "github.com/thehaymaker/kagent-porcelain/server/gen/workbench/v1"
	"github.com/thehaymaker/kagent-porcelain/server/internal/bot"
	"github.com/thehaymaker/kagent-porcelain/server/internal/crew"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

func TestSearchRespectsCrewAndRole(t *testing.T) {
	srv, s, as := newServer(t)
	ctx := context.Background()
	srv.Crews = &crew.Service{Store: s, Audit: srv.Audit, Org: srv.Policy}
	srv.Bots = &bot.Service{Store: s, Audit: srv.Audit, Approvals: srv.Approvals}
	pay, err := s.CreateCrew(ctx, store.Crew{Slug: "pay", Name: "Payments", Namespace: "crew-pay", CreatedBy: "pat"}, []store.CrewMember{
		{Kind: store.CrewMemberPerson, Subject: "alice", Role: store.CrewRoleMember}})
	if err != nil {
		t.Fatal(err)
	}
	hr, _ := s.CreateCrew(ctx, store.Crew{Slug: "hr", Name: "HR", Namespace: "crew-hr", CreatedBy: "pat"}, nil)
	for _, g := range []store.WorkGoal{
		{Title: "Refund flow", CrewID: pay.ID, RequesterID: "bob", CreatedBy: "bob", Status: "open"},
		{Title: "Refund policy page", CrewID: hr.ID, RequesterID: "carol", CreatedBy: "carol", Status: "open"},
		{Title: "Payroll export", CrewID: pay.ID, RequesterID: "bob", CreatedBy: "bob", Status: "open"},
	} {
		if _, err := s.CreateGoal(ctx, g, nil); err != nil {
			t.Fatal(err)
		}
	}
	titles := func(r *wb.SearchResponse) []string {
		var out []string
		for _, x := range r.GetResults() {
			out = append(out, x.GetTitle())
		}
		return out
	}

	*as = identity.Caller{ID: "alice"}
	r, err := srv.Search(ctx, &wb.SearchRequest{Query: "REFUND", CrewId: pay.ID})
	if err != nil || len(r.Results) != 1 || r.Results[0].Title != "Refund flow" || r.Results[0].Kind != wb.SearchResultKind_SEARCH_RESULT_KIND_GOAL {
		t.Fatalf("her crew's goals only: %v %v", titles(r), err)
	}
	if r.CrewId != pay.ID {
		t.Fatalf("says which crew was searched: %q", r.CrewId)
	}
	r, err = srv.Search(ctx, &wb.SearchRequest{Query: "refund", CrewId: hr.ID})
	if err != nil || len(r.Results) != 0 {
		t.Fatalf("not a crew of hers: %v %v", titles(r), err)
	}
	r, _ = srv.Search(ctx, &wb.SearchRequest{Query: "  "})
	if len(r.Results) != 0 {
		t.Fatalf("an empty query finds nothing: %v", titles(r))
	}

	*as = identity.Caller{ID: "pat", Groups: []string{"platform"}}
	r, err = srv.Search(ctx, &wb.SearchRequest{Query: "refund", LimitPerKind: 1})
	if err != nil || len(r.Results) != 1 {
		t.Fatalf("a platform engineer sees every crew, up to the limit: %v %v", titles(r), err)
	}
}
