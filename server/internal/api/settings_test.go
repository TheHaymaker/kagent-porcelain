package api

import (
	"context"
	"slices"
	"testing"

	"google.golang.org/grpc/codes"

	wb "github.com/thehaymaker/kagent-porcelain/server/gen/workbench/v1"
	"github.com/thehaymaker/kagent-porcelain/server/internal/bot"
	"github.com/thehaymaker/kagent-porcelain/server/internal/crew"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/policy"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

func settingsCrew(t *testing.T) (*Server, *identity.Caller, string) {
	t.Helper()
	srv, s, as := newServer(t)
	ctx := context.Background()
	_ = s.UpsertPerson(ctx, store.Person{ID: "mallory", Groups: []string{"requesters"}})
	srv.Crews = &crew.Service{Store: s, Audit: srv.Audit, Org: srv.Policy, Kagent: srv.Kagent,
		Provisioner: &crew.Provisioner{Kube: &crew.FakeKube{}, Keys: &crew.FakeKeys{}}}
	*as = identity.Caller{ID: "pat", Groups: []string{"platform"}}
	created, err := srv.CreateCrew(ctx, &wb.CreateCrewRequest{Slug: "payments", Name: "Payments", Members: []*wb.CrewMember{
		{Kind: wb.CrewMemberKind_CREW_MEMBER_KIND_PERSON, Subject: "alice", Role: wb.CrewRole_CREW_ROLE_MEMBER},
		{Kind: wb.CrewMemberKind_CREW_MEMBER_KIND_PERSON, Subject: "mallory", Role: wb.CrewRole_CREW_ROLE_MAINTAINER},
	}})
	if err != nil {
		t.Fatal(err)
	}
	return srv, as, created.Crew.Id
}

var (
	member     = identity.Caller{ID: "alice", Groups: []string{"requesters"}}
	maintainer = identity.Caller{ID: "mallory", Groups: []string{"requesters"}}
	platformer = identity.Caller{ID: "pat", Groups: []string{"platform"}}
)

func TestCrewSettings(t *testing.T) {
	srv, as, id := settingsCrew(t)
	ctx := context.Background()

	*as = member
	got, err := srv.GetCrewSettings(ctx, &wb.GetCrewSettingsRequest{CrewId: id})
	if err != nil {
		t.Fatal(err)
	}
	st := got.Settings
	if st.CallerMayEdit || st.MaxAutonomy != store.AutonomyDraft || len(st.Autonomy) != 3 || !st.Autonomy[1].Allowed || st.Autonomy[2].Allowed ||
		st.StartPolicy.SingleItem != wb.StartRole_START_ROLE_MEMBERS || st.StartPolicy.Bulk != wb.StartRole_START_ROLE_MAINTAINERS ||
		!st.Gateway.Enforced || len(st.LockedRules) != len(crew.LockedRules) {
		t.Fatalf("defaults: %+v", st)
	}
	tighter := &wb.StartPolicy{SingleItem: wb.StartRole_START_ROLE_MAINTAINERS, Bulk: wb.StartRole_START_ROLE_PLATFORM}
	if _, err := srv.SetCrewStartPolicy(ctx, &wb.SetCrewStartPolicyRequest{CrewId: id, StartPolicy: tighter}); code(err) != codes.PermissionDenied {
		t.Fatalf("a member changed the start policy: %v", err)
	}

	*as = maintainer
	// Bulk starts never open to every member.
	loose := &wb.StartPolicy{SingleItem: wb.StartRole_START_ROLE_MEMBERS, Bulk: wb.StartRole_START_ROLE_MEMBERS}
	if _, err := srv.SetCrewStartPolicy(ctx, &wb.SetCrewStartPolicyRequest{CrewId: id, StartPolicy: loose}); code(err) != codes.InvalidArgument {
		t.Fatalf("a looser start policy: %v", err)
	}
	set, err := srv.SetCrewStartPolicy(ctx, &wb.SetCrewStartPolicyRequest{CrewId: id, StartPolicy: tighter})
	if err != nil || set.Settings.StartPolicy.SingleItem != wb.StartRole_START_ROLE_MAINTAINERS || set.Settings.StartPolicy.Bulk != wb.StartRole_START_ROLE_PLATFORM ||
		set.Settings.UpdatedBy.GetId() != "mallory" {
		t.Fatalf("%v %+v", err, set)
	}
	// The ceiling form, which knows nothing of starts, keeps the start policy.
	if _, err := srv.SetCrewPolicyCeiling(ctx, &wb.SetCrewPolicyCeilingRequest{CrewId: id, Ceiling: &wb.PolicyCeiling{DeniedTools: []string{"jira_close_*"}}}); err != nil {
		t.Fatal(err)
	}
	ready, err := srv.SetCrewAutonomyCeiling(ctx, &wb.SetCrewAutonomyCeilingRequest{CrewId: id, MaxAutonomy: store.AutonomyReady})
	if err != nil || ready.Settings.StartPolicy.Bulk != wb.StartRole_START_ROLE_PLATFORM || !ready.Settings.Autonomy[2].Allowed {
		t.Fatalf("%v %+v", err, ready)
	}
	// And the autonomy setter keeps the rest of the ceiling.
	c, _ := srv.GetCrewPolicyCeiling(ctx, &wb.GetCrewPolicyCeilingRequest{CrewId: id})
	if !slices.Equal(c.Ceiling.DeniedTools, []string{"jira_close_*"}) || c.Ceiling.MaxAutonomy != store.AutonomyReady {
		t.Fatalf("%+v", c.Ceiling)
	}
	if _, err := srv.SetCrewAutonomyCeiling(ctx, &wb.SetCrewAutonomyCeilingRequest{CrewId: id, MaxAutonomy: "merge"}); code(err) != codes.InvalidArgument {
		t.Fatalf("an unknown autonomy level: %v", err)
	}
}

// The locked rules can't be changed by any role: no call changes them,
// and every way of loosening what they stand for is refused, for a
// member, a maintainer and a platform engineer alike.
func TestLockedRulesCannotBeChanged(t *testing.T) {
	for _, m := range wb.SettingsService_ServiceDesc.Methods {
		if !slices.Contains([]string{"GetCrewSettings", "SetCrewStartPolicy", "SetCrewAutonomyCeiling"}, m.MethodName) {
			t.Errorf("SettingsService.%s: no method may change the locked rules", m.MethodName)
		}
	}
	srv, as, id := settingsCrew(t)
	ctx := context.Background()
	loosen := []*wb.PolicyCeiling{
		// A requester approving their own production deploy.
		{Overrides: []*wb.KindOverride{{Kind: wb.ActionKind_ACTION_KIND_PRODUCTION_DEPLOY, RequesterMayDecide: new(true)}}},
		// A requester approving their own IAM change or bot change.
		{Overrides: []*wb.KindOverride{{Kind: wb.ActionKind_ACTION_KIND_IAM_CHANGE, RequesterMayDecide: new(true)}}},
		{Overrides: []*wb.KindOverride{{Kind: wb.ActionKind_ACTION_KIND_BOT_CHANGE, RequesterMayDecide: new(true)}}},
		// Production deploys decided by a group the organisation did not name.
		{Overrides: []*wb.KindOverride{{Kind: wb.ActionKind_ACTION_KIND_PRODUCTION_DEPLOY, ApproverGroups: []string{"requesters"}}}},
	}
	for _, who := range []identity.Caller{member, maintainer, platformer} {
		*as = who
		for i, c := range loosen {
			if _, err := srv.SetCrewPolicyCeiling(ctx, &wb.SetCrewPolicyCeilingRequest{CrewId: id, Ceiling: c}); err == nil {
				t.Errorf("%s loosened a locked rule (%d)", who.ID, i)
			}
		}
		got, err := srv.GetCrewSettings(ctx, &wb.GetCrewSettingsRequest{CrewId: id})
		if err != nil {
			t.Fatal(err)
		}
		for i, r := range got.Settings.LockedRules {
			if r.Id != crew.LockedRules[i].ID || r.Description != crew.LockedRules[i].Description {
				t.Errorf("%s sees a changed rule: %+v", who.ID, r)
			}
		}
	}
	// What the rules say is held in code: no bot holds a merge or approve
	// tool, and no bot decides a production deploy, access change, delete
	// or bot change.
	for _, tool := range []string{"gitlab_merge_merge_request", "gitlab_approve_merge_request", "cloudrun_deploy_production", "bigquery_delete_table"} {
		if !bot.Forbidden(tool) {
			t.Errorf("a bot could hold %s", tool)
		}
	}
	for _, k := range []policy.Kind{policy.ProductionDeploy, policy.IAMChange, policy.BotChange} {
		if srv.Policy.For(k).RequesterMayDecide || !k.AlwaysAsk() {
			t.Errorf("%s does not need someone other than the requester", k)
		}
	}
	if !policy.DataDeletion.AlwaysAsk() {
		t.Error("data deletion does not always ask a person")
	}
}
