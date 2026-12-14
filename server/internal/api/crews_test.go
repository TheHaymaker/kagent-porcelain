package api

import (
	"context"
	"testing"

	"github.com/kagent-dev/kagent/go/core/pkg/auth"
	"google.golang.org/grpc/codes"

	wb "github.com/thehaymaker/kagent-porcelain/server/gen/workbench/v1"
	"github.com/thehaymaker/kagent-porcelain/server/internal/crew"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

func TestCrewMethodPolicies(t *testing.T) {
	p := MethodPolicies()
	for m, want := range map[string]auth.AccessMode{
		"/workbench.v1.CrewService/CreateCrew": auth.AccessCreate, "/workbench.v1.CrewService/ListCrews": auth.AccessRead,
		"/workbench.v1.CrewService/ArchiveCrew": auth.AccessDelete, "/workbench.v1.CrewService/SteerCrewSession": auth.AccessUpdate,
		"/workbench.v1.CrewService/SetCrewPolicyCeiling": auth.AccessUpdate,
	} {
		if p[m] != want {
			t.Errorf("%s: %v, want %v", m, p[m], want)
		}
	}
}

// TestCrewOverAPI walks a crew's life through CrewService and proves that
// crew membership grants no approval rights: a crew maintainer who is not
// an approver cannot decide a teammate's approval, even in a session shared
// with the crew.
func TestCrewOverAPI(t *testing.T) {
	srv, s, as := newServer(t)
	ctx := context.Background()
	_ = s.UpsertPerson(ctx, store.Person{ID: "mallory", Groups: []string{"requesters"}})
	srv.Crews = &crew.Service{Store: s, Audit: srv.Audit, Org: srv.Policy, Kagent: srv.Kagent,
		Provisioner: &crew.Provisioner{Kube: &crew.FakeKube{}, Keys: &crew.FakeKeys{}}}

	*as = identity.Caller{ID: "alice", Groups: []string{"requesters"}}
	if _, err := srv.CreateCrew(ctx, &wb.CreateCrewRequest{Slug: "payments", Name: "Payments"}); code(err) != codes.PermissionDenied {
		t.Fatalf("only platform creates crews: %v", err)
	}

	*as = identity.Caller{ID: "pat", Groups: []string{"platform"}}
	created, err := srv.CreateCrew(ctx, &wb.CreateCrewRequest{Slug: "payments", Name: "Payments", Members: []*wb.CrewMember{
		{Kind: wb.CrewMemberKind_CREW_MEMBER_KIND_PERSON, Subject: "alice", Role: wb.CrewRole_CREW_ROLE_MEMBER},
		{Kind: wb.CrewMemberKind_CREW_MEMBER_KIND_PERSON, Subject: "mallory", Role: wb.CrewRole_CREW_ROLE_MAINTAINER},
	}})
	if err != nil || created.Crew.Namespace != "crew-payments" || created.Crew.ProvisionState != wb.CrewProvisionState_CREW_PROVISION_STATE_READY ||
		created.Crew.LitellmKeyRef != "crew-payments/litellm-key" {
		t.Fatalf("%v %+v", err, created)
	}
	id := created.Crew.Id
	if _, err := srv.CreateCrew(ctx, &wb.CreateCrewRequest{Slug: "payments", Name: "Again"}); code(err) != codes.AlreadyExists {
		t.Fatal(err)
	}
	if _, err := srv.SetCrewBudget(ctx, &wb.SetCrewBudgetRequest{CrewId: id, MonthlyCents: 10_000}); err != nil {
		t.Fatal(err)
	}

	*as = identity.Caller{ID: "mallory", Groups: []string{"requesters"}}
	ceiling := &wb.PolicyCeiling{Overrides: []*wb.KindOverride{{Kind: wb.ActionKind_ACTION_KIND_IAM_CHANGE, RequesterMayDecide: new(true)}}}
	if _, err := srv.SetCrewPolicyCeiling(ctx, &wb.SetCrewPolicyCeilingRequest{CrewId: id, Ceiling: ceiling}); code(err) != codes.InvalidArgument {
		t.Fatalf("a ceiling that widens is refused: %v", err)
	}
	ceiling = &wb.PolicyCeiling{DeniedTools: []string{"gitlab_merge_*"}, ExtraRules: []*wb.CeilingRule{{Kind: wb.ActionKind_ACTION_KIND_DATA_DELETION, Tools: []string{"jira_close_*"}}}}
	if got, err := srv.SetCrewPolicyCeiling(ctx, &wb.SetCrewPolicyCeilingRequest{CrewId: id, Ceiling: ceiling}); err != nil ||
		got.Ceiling.ExtraRules[0].Kind != wb.ActionKind_ACTION_KIND_DATA_DELETION || got.Ceiling.UpdatedBy.GetId() != "mallory" {
		t.Fatalf("%v %+v", err, got)
	}
	limits, _ := srv.ListLimits(ctx, &wb.ListLimitsRequest{})
	if len(limits.GetLimits()) != 1 || limits.Limits[0].Subject != wb.LimitSubject_LIMIT_SUBJECT_CREW || limits.Limits[0].SubjectName != "Payments" {
		t.Fatalf("members see their crew's budget: %+v", limits)
	}

	*as = identity.Caller{ID: "bob", Groups: []string{"requesters", "approvers"}}
	if _, err := srv.GetCrew(ctx, &wb.GetCrewRequest{Id: id}); code(err) != codes.NotFound {
		t.Fatalf("outsiders do not see the crew: %v", err)
	}

	*as = identity.Caller{ID: "alice", Groups: []string{"requesters"}}
	got, err := srv.GetCrew(ctx, &wb.GetCrewRequest{Id: id})
	if err != nil || got.Crew.CallerRole != wb.CrewRole_CREW_ROLE_MEMBER || len(got.Members) != 3 || got.Crew.MonthlyBudgetCents != 10_000 {
		t.Fatalf("%v %+v", err, got)
	}
	if _, err := srv.ShareSessionToCrew(ctx, &wb.ShareSessionToCrewRequest{CrewId: id, SessionId: "ctx"}); err != nil {
		t.Fatal(err)
	}
	// Alice's session has a pending IAM change approval (see newServer).
	approvals, err := srv.ListSessionApprovals(ctx, &wb.ListSessionApprovalsRequest{SessionId: "ctx"})
	if err != nil || len(approvals.Approvals) != 1 {
		t.Fatalf("%v %+v", err, approvals)
	}
	approvalID := approvals.Approvals[0].Id

	*as = identity.Caller{ID: "mallory", Groups: []string{"requesters"}}
	sessions, err := srv.ListCrewSessions(ctx, &wb.ListCrewSessionsRequest{CrewId: id})
	if err != nil || len(sessions.Sessions) != 1 || sessions.Sessions[0].Creator.GetId() != "alice" {
		t.Fatalf("%v %+v", err, sessions)
	}
	if _, err := srv.SteerCrewSession(ctx, &wb.SteerCrewSessionRequest{CrewId: id, SessionId: "ctx", Text: "try the other region"}); err != nil {
		t.Fatal(err)
	}
	// Separation of duties: crew maintainer, shared session, still no approval.
	if _, err := srv.Decide(ctx, &wb.DecideRequest{ApprovalId: approvalID, Approved: true}); code(err) != codes.PermissionDenied && code(err) != codes.NotFound {
		t.Fatalf("a crew maintainer must not decide a teammate's approval: %v", err)
	}
	inbox, _ := srv.ListInbox(ctx, &wb.ListInboxRequest{View: wb.InboxView_INBOX_VIEW_TO_DECIDE})
	if len(inbox.GetApprovals()) != 0 {
		t.Fatal("nothing for a non-approver to decide")
	}

	*as = identity.Caller{ID: "bob", Groups: []string{"requesters", "approvers"}}
	if d, err := srv.Decide(ctx, &wb.DecideRequest{ApprovalId: approvalID, Approved: true}); err != nil || d.Approval.DecidedBy.Id != "bob" {
		t.Fatalf("the approver still decides: %v", err)
	}

	*as = identity.Caller{ID: "pat", Groups: []string{"platform"}}
	if _, err := srv.ArchiveCrew(ctx, &wb.ArchiveCrewRequest{Id: id}); err != nil {
		t.Fatal(err)
	}
	*as = identity.Caller{ID: "mallory", Groups: []string{"requesters"}}
	if _, err := srv.SteerCrewSession(ctx, &wb.SteerCrewSessionRequest{CrewId: id, SessionId: "ctx", Text: "x"}); code(err) != codes.FailedPrecondition {
		t.Fatalf("archived crews are read-only: %v", err)
	}
}
