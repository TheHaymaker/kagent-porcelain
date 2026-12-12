package api

import (
	"context"
	"errors"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	wb "github.com/thehaymaker/kagent-porcelain/server/gen/workbench/v1"
	"github.com/thehaymaker/kagent-porcelain/server/internal/authz"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

var modeNames = map[wb.WorkspaceMode]string{
	wb.WorkspaceMode_WORKSPACE_MODE_UNSPECIFIED: "",
	wb.WorkspaceMode_WORKSPACE_MODE_MAKER:       "maker",
	wb.WorkspaceMode_WORKSPACE_MODE_ENGINEER:    "engineer",
}

func modeValue(name string) wb.WorkspaceMode {
	for v, n := range modeNames {
		if n == name {
			return v
		}
	}
	return wb.WorkspaceMode_WORKSPACE_MODE_UNSPECIFIED
}

// mayWorkIn says whether the caller may choose the crew: a member (directly
// or through a group), or a platform engineer, and never an archived crew.
func (s *Server) mayWorkIn(ctx context.Context, c identity.Caller, crewID string) (bool, error) {
	crew, err := s.Store.GetCrew(ctx, crewID)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if crew.Archived {
		return false, nil
	}
	if s.has(c, authz.PlatformEngineer) {
		return true, nil
	}
	ms, err := s.Store.MembershipsFor(ctx, c.ID, c.Groups)
	if err != nil {
		return false, err
	}
	for _, m := range ms {
		if m.CrewID == crewID {
			return true, nil
		}
	}
	return false, nil
}

func (s *Server) workspacePreference(ctx context.Context, c identity.Caller) (*wb.WorkspacePreference, error) {
	p, err := s.Store.WorkspacePreference(ctx, c.ID)
	if err != nil {
		return nil, err
	}
	if p.CrewID != "" {
		// A crew left or archived since it was chosen reads back as none.
		ok, err := s.mayWorkIn(ctx, c, p.CrewID)
		if err != nil {
			return nil, err
		}
		if !ok {
			p.CrewID = ""
		}
	}
	return &wb.WorkspacePreference{CrewId: p.CrewID, Mode: modeValue(p.Mode)}, nil
}

// GetWorkspacePreference implements PreferenceService.
func (s *Server) GetWorkspacePreference(ctx context.Context, _ *wb.GetWorkspacePreferenceRequest) (*wb.GetWorkspacePreferenceResponse, error) {
	c, err := s.caller(ctx)
	if err != nil {
		return nil, err
	}
	p, err := s.workspacePreference(ctx, c)
	if err != nil {
		return nil, toStatus(err)
	}
	return &wb.GetWorkspacePreferenceResponse{Preference: p}, nil
}

// UpdateWorkspacePreference implements PreferenceService. Mode is a view
// choice only, so anyone may pick either; the crew must be one of theirs.
func (s *Server) UpdateWorkspacePreference(ctx context.Context, req *wb.UpdateWorkspacePreferenceRequest) (*wb.UpdateWorkspacePreferenceResponse, error) {
	c, err := s.caller(ctx)
	if err != nil {
		return nil, err
	}
	in := req.GetPreference()
	mode, ok := modeNames[in.GetMode()]
	if !ok {
		return nil, status.Error(codes.InvalidArgument, "unknown mode")
	}
	if in.GetCrewId() != "" {
		ok, err := s.mayWorkIn(ctx, c, in.GetCrewId())
		if err != nil {
			return nil, toStatus(err)
		}
		if !ok {
			return nil, status.Error(codes.PermissionDenied, "you can only work in a crew you belong to")
		}
	}
	if err := s.Store.SetWorkspacePreference(ctx, c.ID, store.WorkspacePreference{CrewID: in.GetCrewId(), Mode: mode}); err != nil {
		return nil, toStatus(err)
	}
	p, err := s.workspacePreference(ctx, c)
	if err != nil {
		return nil, toStatus(err)
	}
	return &wb.UpdateWorkspacePreferenceResponse{Preference: p}, nil
}
