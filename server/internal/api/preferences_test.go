package api

import (
	"context"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	wb "github.com/thehaymaker/kagent-porcelain/server/gen/workbench/v1"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

func TestWorkspacePreference(t *testing.T) {
	srv, s, as := newServer(t)
	ctx := context.Background()
	mine, err := s.CreateCrew(ctx, store.Crew{Slug: "pay", Name: "Payments", Namespace: "crew-pay", CreatedBy: "pat"}, []store.CrewMember{
		{Kind: store.CrewMemberPerson, Subject: "alice", Role: store.CrewRoleMaint}})
	if err != nil {
		t.Fatal(err)
	}
	viaGroup, _ := s.CreateCrew(ctx, store.Crew{Slug: "ops", Name: "Ops", Namespace: "crew-ops", CreatedBy: "pat"}, []store.CrewMember{
		{Kind: store.CrewMemberGroup, Subject: "requesters", Role: store.CrewRoleMember}})
	other, _ := s.CreateCrew(ctx, store.Crew{Slug: "hr", Name: "HR", Namespace: "crew-hr", CreatedBy: "pat"}, nil)
	*as = identity.Caller{ID: "alice", Groups: []string{"requesters"}}

	got, err := srv.GetWorkspacePreference(ctx, &wb.GetWorkspacePreferenceRequest{})
	if err != nil || got.Preference.CrewId != "" || got.Preference.Mode != wb.WorkspaceMode_WORKSPACE_MODE_UNSPECIFIED {
		t.Fatalf("nothing chosen yet: %v %v", got, err)
	}

	set := func(crew string, mode wb.WorkspaceMode) (*wb.WorkspacePreference, error) {
		r, err := srv.UpdateWorkspacePreference(ctx, &wb.UpdateWorkspacePreferenceRequest{Preference: &wb.WorkspacePreference{CrewId: crew, Mode: mode}})
		if err != nil {
			return nil, err
		}
		return r.Preference, nil
	}
	p, err := set(mine.ID, wb.WorkspaceMode_WORKSPACE_MODE_ENGINEER)
	if err != nil || p.CrewId != mine.ID || p.Mode != wb.WorkspaceMode_WORKSPACE_MODE_ENGINEER {
		t.Fatalf("set: %v %v", p, err)
	}
	if p, err := set(viaGroup.ID, wb.WorkspaceMode_WORKSPACE_MODE_MAKER); err != nil || p.CrewId != viaGroup.ID {
		t.Fatalf("a crew through a group: %v %v", p, err)
	}
	if _, err := set(other.ID, wb.WorkspaceMode_WORKSPACE_MODE_MAKER); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("a crew she is not in: %v", err)
	}
	if _, err := set("crew_missing", wb.WorkspaceMode_WORKSPACE_MODE_MAKER); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("a missing crew: %v", err)
	}
	if _, err := set("", wb.WorkspaceMode(9)); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("an unknown mode: %v", err)
	}

	// Kept for the next visit, and per person.
	got, _ = srv.GetWorkspacePreference(ctx, &wb.GetWorkspacePreferenceRequest{})
	if got.Preference.CrewId != viaGroup.ID || got.Preference.Mode != wb.WorkspaceMode_WORKSPACE_MODE_MAKER {
		t.Fatalf("kept: %v", got.Preference)
	}
	*as = identity.Caller{ID: "bob", Groups: []string{"approvers"}}
	got, _ = srv.GetWorkspacePreference(ctx, &wb.GetWorkspacePreferenceRequest{})
	if got.Preference.CrewId != "" {
		t.Fatalf("per person: %v", got.Preference)
	}

	// A crew archived since it was chosen reads back as none.
	*as = identity.Caller{ID: "alice", Groups: []string{"requesters"}}
	if _, err := s.ArchiveCrew(ctx, viaGroup.ID); err != nil {
		t.Fatal(err)
	}
	got, _ = srv.GetWorkspacePreference(ctx, &wb.GetWorkspacePreferenceRequest{})
	if got.Preference.CrewId != "" || got.Preference.Mode != wb.WorkspaceMode_WORKSPACE_MODE_MAKER {
		t.Fatalf("archived crew: %v", got.Preference)
	}
}

func TestWorkspacePreferencePlatformMayPickAnyCrew(t *testing.T) {
	srv, s, as := newServer(t)
	ctx := context.Background()
	c, _ := s.CreateCrew(ctx, store.Crew{Slug: "hr", Name: "HR", Namespace: "crew-hr", CreatedBy: "pat"}, nil)
	*as = identity.Caller{ID: "pat", Groups: []string{"platform"}}
	r, err := srv.UpdateWorkspacePreference(ctx, &wb.UpdateWorkspacePreferenceRequest{Preference: &wb.WorkspacePreference{CrewId: c.ID, Mode: wb.WorkspaceMode_WORKSPACE_MODE_ENGINEER}})
	if err != nil || r.Preference.CrewId != c.ID {
		t.Fatalf("platform: %v %v", r, err)
	}
}
