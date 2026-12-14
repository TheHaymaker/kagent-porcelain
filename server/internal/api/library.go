package api

import (
	"context"
	"encoding/json"
	"errors"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	wb "github.com/thehaymaker/kagent-porcelain/server/gen/workbench/v1"
	"github.com/thehaymaker/kagent-porcelain/server/internal/approval"
	"github.com/thehaymaker/kagent-porcelain/server/internal/authz"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/library"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

var libraryKinds = map[wb.LibraryEntryKind]library.Kind{
	wb.LibraryEntryKind_LIBRARY_ENTRY_KIND_AGENT: library.KindAgent, wb.LibraryEntryKind_LIBRARY_ENTRY_KIND_SKILL: library.KindSkill,
	wb.LibraryEntryKind_LIBRARY_ENTRY_KIND_MCP_SERVER: library.KindMCPServer, wb.LibraryEntryKind_LIBRARY_ENTRY_KIND_WORKFLOW: library.KindWorkflow,
	wb.LibraryEntryKind_LIBRARY_ENTRY_KIND_APP_VIEW: library.KindAppView, wb.LibraryEntryKind_LIBRARY_ENTRY_KIND_BOT: library.KindBot,
}

var libraryScopes = map[wb.LibraryScope]library.Scope{
	wb.LibraryScope_LIBRARY_SCOPE_PERSONAL: library.ScopePersonal, wb.LibraryScope_LIBRARY_SCOPE_CREW: library.ScopeCrew,
	wb.LibraryScope_LIBRARY_SCOPE_ORGANISATION: library.ScopeOrganisation,
}

var libraryStatuses = map[string]wb.LibraryVersionStatus{
	store.LibraryDraft: wb.LibraryVersionStatus_LIBRARY_VERSION_STATUS_DRAFT, store.LibraryInReview: wb.LibraryVersionStatus_LIBRARY_VERSION_STATUS_IN_REVIEW,
	store.LibraryPublished: wb.LibraryVersionStatus_LIBRARY_VERSION_STATUS_PUBLISHED, store.LibraryDeprecated: wb.LibraryVersionStatus_LIBRARY_VERSION_STATUS_DEPRECATED,
	store.LibraryRetired: wb.LibraryVersionStatus_LIBRARY_VERSION_STATUS_RETIRED,
}

var installStatuses = map[string]wb.LibraryInstallStatus{
	store.InstallOpened: wb.LibraryInstallStatus_LIBRARY_INSTALL_STATUS_OPENED, store.InstallMerged: wb.LibraryInstallStatus_LIBRARY_INSTALL_STATUS_MERGED,
	store.InstallClosed: wb.LibraryInstallStatus_LIBRARY_INSTALL_STATUS_CLOSED, store.InstallFailed: wb.LibraryInstallStatus_LIBRARY_INSTALL_STATUS_FAILED,
}

var (
	kindsToProto  = reverse(libraryKinds)
	scopesToProto = reverse(libraryScopes)
)

// libStatus maps the Library's errors, then the shared ones.
func libStatus(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, library.ErrInvalid):
		return status.Error(codes.InvalidArgument, err.Error())
	case errors.Is(err, library.ErrPermission):
		return status.Error(codes.PermissionDenied, err.Error())
	case errors.Is(err, library.ErrNotAllowed):
		return status.Error(codes.FailedPrecondition, err.Error())
	}
	return toStatus(err)
}

func (s *Server) library() (*library.Service, error) {
	if s.Library == nil {
		return nil, status.Error(codes.Unimplemented, "the Library is not configured on this server")
	}
	return s.Library, nil
}

func (p people) libraryVersion(v store.LibraryVersion, withFiles bool) *wb.LibraryVersion {
	out := &wb.LibraryVersion{
		Id: v.ID, EntryId: v.EntryID, Semver: v.Semver, OciRef: v.OCIRef, Digest: v.Digest, Status: libraryStatuses[v.Status],
		ApprovalId: v.ApprovalID, Author: p.person(v.AuthorID), SubmittedBy: p.person(v.SubmittedByID), PublishedBy: p.person(v.PublishedByID),
		ReviewNote: v.ReviewNote, CreatedAt: tsp(v.CreatedAt),
	}
	var m map[string]any
	if json.Unmarshal(v.Manifest, &m) == nil {
		out.Manifest = toStruct(m)
	}
	if withFiles {
		out.Files = v.Files
	}
	if v.SubmittedAt != nil {
		out.SubmittedAt = tsp(*v.SubmittedAt)
	}
	if v.PublishedAt != nil {
		out.PublishedAt = tsp(*v.PublishedAt)
	}
	if v.DeprecatedAt != nil {
		out.DeprecatedAt = tsp(*v.DeprecatedAt)
	}
	if v.RetiredAt != nil {
		out.RetiredAt = tsp(*v.RetiredAt)
	}
	return out
}

var toolCheckOutcomes = map[wb.LibraryToolCheckOutcome]string{
	wb.LibraryToolCheckOutcome_LIBRARY_TOOL_CHECK_OUTCOME_PASSED:          store.ToolCheckPassed,
	wb.LibraryToolCheckOutcome_LIBRARY_TOOL_CHECK_OUTCOME_FAILED:          store.ToolCheckFailed,
	wb.LibraryToolCheckOutcome_LIBRARY_TOOL_CHECK_OUTCOME_SECRET_REJECTED: store.ToolCheckSecretRejected,
}

var toolCheckOutcomesToProto = reverse(toolCheckOutcomes)

func (p people) toolChecks(checks []store.LibraryToolCheck) []*wb.LibraryToolCheck {
	out := make([]*wb.LibraryToolCheck, 0, len(checks))
	for _, c := range checks {
		out = append(out, &wb.LibraryToolCheck{Tool: c.Tool, Outcome: toolCheckOutcomesToProto[c.Outcome], Summary: c.Summary,
			LatencyMs: int32(c.LatencyMS), CheckedBy: p.person(c.CheckedBy), CheckedAt: tsp(c.CheckedAt)})
	}
	return out
}

func (p people) connectorSecrets(secrets []library.ConnectorSecret) []*wb.LibraryConnectorSecret {
	out := make([]*wb.LibraryConnectorSecret, 0, len(secrets))
	for _, cs := range secrets {
		m := &wb.LibraryConnectorSecret{Name: cs.Name, Origin: cs.Origin, CrewId: cs.CrewID, Stored: cs.Stored, NeedsReconnect: cs.NeedsReconnect}
		if cs.Stored {
			m.SetAt, m.SetBy = tsp(cs.SetAt), p.person(cs.SetBy)
		}
		out = append(out, m)
	}
	return out
}

func libraryPeople(entries []library.Entry) []string {
	var ids []string
	add := func(v store.LibraryVersion) { ids = append(ids, v.AuthorID, v.SubmittedByID, v.PublishedByID) }
	for _, e := range entries {
		ids = append(ids, e.OwnerID, e.AuthorID)
		for _, v := range e.Versions {
			add(v)
		}
		if e.Latest != nil {
			add(*e.Latest)
		}
		for _, checks := range e.Checks {
			for _, c := range checks {
				ids = append(ids, c.CheckedBy)
			}
		}
		for _, secrets := range e.Secrets {
			for _, cs := range secrets {
				ids = append(ids, cs.SetBy)
			}
		}
	}
	return ids
}

func (p people) libraryEntry(e library.Entry, full bool) *wb.LibraryEntry {
	out := &wb.LibraryEntry{
		Id: e.ID, Kind: kindsToProto[library.Kind(e.Kind)], Name: e.Name, Description: e.Description, Scope: scopesToProto[library.Scope(e.Scope)],
		ScopeId: e.ScopeID, Owner: p.person(e.OwnerID), Author: p.person(e.AuthorID), PromotedFromLessonId: e.PromotedFromLessonID,
		CreatedAt: tsp(e.CreatedAt), UpdatedAt: tsp(e.UpdatedAt),
	}
	if e.Latest != nil {
		out.LatestPublished = p.libraryVersion(*e.Latest, false)
	}
	for _, v := range e.Versions {
		pv := p.libraryVersion(v, full)
		if full {
			pv.ToolChecks, pv.Secrets = p.toolChecks(e.Checks[v.ID]), p.connectorSecrets(e.Secrets[v.ID])
		}
		out.Versions = append(out.Versions, pv)
	}
	return out
}

// entryFor adds what depends on the caller: whether they may edit the
// entry, and whether its scope can still change.
func (s *Server) entryFor(c identity.Caller, e library.Entry, out *wb.LibraryEntry, full bool) *wb.LibraryEntry {
	out.CallerMayEdit = c.ID == e.OwnerID || s.has(c, authz.PlatformEngineer)
	out.ScopeMayChange = full && library.ScopeMayChange(e.Versions)
	return out
}

func (p people) libraryInstall(i store.LibraryInstall) *wb.LibraryInstall {
	return &wb.LibraryInstall{Id: i.ID, VersionId: i.VersionID, EntryId: i.EntryID, CrewId: i.CrewID, Namespace: i.Namespace,
		Target: i.Target, RequestedBy: p.person(i.RequestedByID), Branch: i.Branch, MergeRequestUrl: i.MergeRequestURL,
		Status: installStatuses[i.Status], Error: i.Error, CreatedAt: tsp(i.CreatedAt)}
}

// CreateLibraryEntry implements LibraryService.
func (s *Server) CreateLibraryEntry(ctx context.Context, req *wb.CreateLibraryEntryRequest) (*wb.CreateLibraryEntryResponse, error) {
	c, err := s.caller(ctx)
	if err != nil {
		return nil, err
	}
	lib, err := s.library()
	if err != nil {
		return nil, err
	}
	e, err := lib.CreateEntry(ctx, c, library.EntryInput{Kind: libraryKinds[req.GetKind()], Name: req.GetName(),
		Description: req.GetDescription(), Scope: libraryScopes[req.GetScope()], ScopeID: req.GetScopeId()})
	if err != nil {
		return nil, libStatus(err)
	}
	created := library.Entry{LibraryEntry: e}
	return &wb.CreateLibraryEntryResponse{Entry: s.entryFor(c, created, s.people(ctx, e.OwnerID).libraryEntry(created, false), true)}, nil
}

// GetLibraryEntry implements LibraryService.
func (s *Server) GetLibraryEntry(ctx context.Context, req *wb.GetLibraryEntryRequest) (*wb.GetLibraryEntryResponse, error) {
	c, err := s.caller(ctx)
	if err != nil {
		return nil, err
	}
	lib, err := s.library()
	if err != nil {
		return nil, err
	}
	e, err := lib.GetEntry(ctx, c, req.GetId())
	if err != nil {
		return nil, libStatus(err)
	}
	return &wb.GetLibraryEntryResponse{Entry: s.entryFor(c, e, s.people(ctx, libraryPeople([]library.Entry{e})...).libraryEntry(e, true), true)}, nil
}

// ListLibraryEntries implements LibraryService.
func (s *Server) ListLibraryEntries(ctx context.Context, req *wb.ListLibraryEntriesRequest) (*wb.ListLibraryEntriesResponse, error) {
	c, err := s.caller(ctx)
	if err != nil {
		return nil, err
	}
	lib, err := s.library()
	if err != nil {
		return nil, err
	}
	pg := page(req.GetPage())
	list, err := lib.ListEntries(ctx, c, library.ListFilter{Kind: libraryKinds[req.GetKind()], Scope: libraryScopes[req.GetScope()],
		ScopeID: req.GetScopeId(), Query: req.GetQuery(), PublishedOnly: req.GetPublishedOnly()}, pg)
	if err != nil {
		return nil, libStatus(err)
	}
	p := s.people(ctx, libraryPeople(list)...)
	out := &wb.ListLibraryEntriesResponse{Page: nextPage(pg, len(list))}
	for _, e := range list {
		out.Entries = append(out.Entries, s.entryFor(c, e, p.libraryEntry(e, false), false))
	}
	return out, nil
}

// CreateLibraryVersion implements LibraryService.
func (s *Server) CreateLibraryVersion(ctx context.Context, req *wb.CreateLibraryVersionRequest) (*wb.CreateLibraryVersionResponse, error) {
	c, err := s.caller(ctx)
	if err != nil {
		return nil, err
	}
	lib, err := s.library()
	if err != nil {
		return nil, err
	}
	var manifest []byte
	if m := req.GetManifest(); m != nil {
		if manifest, err = m.MarshalJSON(); err != nil {
			return nil, status.Error(codes.InvalidArgument, "manifest is not valid JSON")
		}
	}
	v, err := lib.CreateVersion(ctx, c, req.GetEntryId(), library.VersionInput{Semver: req.GetSemver(), Manifest: manifest, Files: req.GetFiles()})
	if err != nil {
		return nil, libStatus(err)
	}
	return &wb.CreateLibraryVersionResponse{Version: s.people(ctx, v.AuthorID).libraryVersion(v, true)}, nil
}

// SubmitLibraryVersion implements LibraryService.
func (s *Server) SubmitLibraryVersion(ctx context.Context, req *wb.SubmitLibraryVersionRequest) (*wb.SubmitLibraryVersionResponse, error) {
	c, err := s.caller(ctx)
	if err != nil {
		return nil, err
	}
	lib, err := s.library()
	if err != nil {
		return nil, err
	}
	v, a, err := lib.SubmitForReview(ctx, c, req.GetVersionId(), req.GetNote())
	if err != nil {
		return nil, libStatus(err)
	}
	p := s.people(ctx, v.AuthorID, v.SubmittedByID, a.RequesterID)
	return &wb.SubmitLibraryVersionResponse{Version: p.libraryVersion(v, false), Approval: p.approval(approval.ViewFor(c, a))}, nil
}

// DeprecateLibraryVersion implements LibraryService.
func (s *Server) DeprecateLibraryVersion(ctx context.Context, req *wb.DeprecateLibraryVersionRequest) (*wb.DeprecateLibraryVersionResponse, error) {
	c, err := s.caller(ctx)
	if err != nil {
		return nil, err
	}
	lib, err := s.library()
	if err != nil {
		return nil, err
	}
	v, err := lib.Deprecate(ctx, c, req.GetVersionId(), req.GetNote())
	if err != nil {
		return nil, libStatus(err)
	}
	return &wb.DeprecateLibraryVersionResponse{Version: s.people(ctx, v.AuthorID, v.SubmittedByID, v.PublishedByID).libraryVersion(v, false)}, nil
}

// RetireLibraryVersion implements LibraryService.
func (s *Server) RetireLibraryVersion(ctx context.Context, req *wb.RetireLibraryVersionRequest) (*wb.RetireLibraryVersionResponse, error) {
	c, err := s.caller(ctx)
	if err != nil {
		return nil, err
	}
	lib, err := s.library()
	if err != nil {
		return nil, err
	}
	v, err := lib.Retire(ctx, c, req.GetVersionId(), req.GetNote())
	if err != nil {
		return nil, libStatus(err)
	}
	return &wb.RetireLibraryVersionResponse{Version: s.people(ctx, v.AuthorID, v.SubmittedByID, v.PublishedByID).libraryVersion(v, false)}, nil
}

// InstallLibraryVersion implements LibraryService.
func (s *Server) InstallLibraryVersion(ctx context.Context, req *wb.InstallLibraryVersionRequest) (*wb.InstallLibraryVersionResponse, error) {
	c, err := s.caller(ctx)
	if err != nil {
		return nil, err
	}
	lib, err := s.library()
	if err != nil {
		return nil, err
	}
	i, err := lib.Install(ctx, c, library.InstallInput{VersionID: req.GetVersionId(), CrewID: req.GetCrewId(), Target: req.GetTarget()})
	if err != nil {
		if i.Status == store.InstallFailed {
			return nil, status.Error(codes.Unavailable, err.Error())
		}
		return nil, libStatus(err)
	}
	return &wb.InstallLibraryVersionResponse{Install: s.people(ctx, i.RequestedByID).libraryInstall(i)}, nil
}

// ListLibraryInstalls implements LibraryService.
func (s *Server) ListLibraryInstalls(ctx context.Context, req *wb.ListLibraryInstallsRequest) (*wb.ListLibraryInstallsResponse, error) {
	c, err := s.caller(ctx)
	if err != nil {
		return nil, err
	}
	lib, err := s.library()
	if err != nil {
		return nil, err
	}
	pg := page(req.GetPage())
	list, err := lib.ListInstalls(ctx, c, store.InstallFilter{CrewID: req.GetCrewId(), EntryID: req.GetEntryId()}, pg)
	if err != nil {
		return nil, libStatus(err)
	}
	var ids []string
	for _, i := range list {
		ids = append(ids, i.RequestedByID)
	}
	p := s.people(ctx, ids...)
	out := &wb.ListLibraryInstallsResponse{Page: nextPage(pg, len(list))}
	for _, i := range list {
		out.Installs = append(out.Installs, p.libraryInstall(i))
	}
	return out, nil
}

// ChangeLibraryEntryScope implements LibraryService.
func (s *Server) ChangeLibraryEntryScope(ctx context.Context, req *wb.ChangeLibraryEntryScopeRequest) (*wb.ChangeLibraryEntryScopeResponse, error) {
	c, err := s.caller(ctx)
	if err != nil {
		return nil, err
	}
	lib, err := s.library()
	if err != nil {
		return nil, err
	}
	e, err := lib.ChangeScope(ctx, c, req.GetId(), libraryScopes[req.GetScope()], req.GetScopeId())
	if err != nil {
		return nil, libStatus(err)
	}
	return &wb.ChangeLibraryEntryScopeResponse{Entry: s.entryFor(c, e, s.people(ctx, libraryPeople([]library.Entry{e})...).libraryEntry(e, true), true)}, nil
}

// RecordLibraryToolChecks implements LibraryService.
func (s *Server) RecordLibraryToolChecks(ctx context.Context, req *wb.RecordLibraryToolChecksRequest) (*wb.RecordLibraryToolChecksResponse, error) {
	c, err := s.caller(ctx)
	if err != nil {
		return nil, err
	}
	lib, err := s.library()
	if err != nil {
		return nil, err
	}
	in := make([]library.ToolCheckInput, 0, len(req.GetChecks()))
	for _, ch := range req.GetChecks() {
		in = append(in, library.ToolCheckInput{Tool: ch.GetTool(), Outcome: toolCheckOutcomes[ch.GetOutcome()], Summary: ch.GetSummary(),
			LatencyMS: int(ch.GetLatencyMs())})
	}
	checks, err := lib.RecordToolChecks(ctx, c, req.GetVersionId(), in)
	if err != nil {
		return nil, libStatus(err)
	}
	ids := make([]string, 0, len(checks))
	for _, ch := range checks {
		ids = append(ids, ch.CheckedBy)
	}
	return &wb.RecordLibraryToolChecksResponse{Checks: s.people(ctx, ids...).toolChecks(checks)}, nil
}

var issueSeverities = map[string]wb.WorkflowIssueSeverity{
	library.SeverityError:   wb.WorkflowIssueSeverity_WORKFLOW_ISSUE_SEVERITY_ERROR,
	library.SeverityWarning: wb.WorkflowIssueSeverity_WORKFLOW_ISSUE_SEVERITY_WARNING,
}

// CheckLibraryWorkflow implements LibraryService.
func (s *Server) CheckLibraryWorkflow(ctx context.Context, req *wb.CheckLibraryWorkflowRequest) (*wb.CheckLibraryWorkflowResponse, error) {
	c, err := s.caller(ctx)
	if err != nil {
		return nil, err
	}
	lib, err := s.library()
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(req.GetManifest().AsMap())
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, "manifest: "+err.Error())
	}
	check, err := lib.CheckWorkflow(ctx, c, req.GetCrewId(), raw)
	if err != nil {
		return nil, libStatus(err)
	}
	return workflowCheck(check), nil
}

func workflowCheck(check library.WorkflowCheck) *wb.CheckLibraryWorkflowResponse {
	out := &wb.CheckLibraryWorkflowResponse{Valid: check.Valid(), Linear: check.Graph.Linear,
		Estimate: &wb.WorkflowEstimate{TypicalMicros: check.Estimate.TypicalMicros, MaxMicros: check.Estimate.MaxMicros, Complete: check.Estimate.Complete}}
	for _, i := range check.Issues {
		out.Issues = append(out.Issues, &wb.WorkflowIssue{Severity: issueSeverities[i.Severity], Code: i.Code, NodeId: i.NodeID,
			EdgeFrom: i.From, EdgeTo: i.To, Message: i.Message})
	}
	for _, st := range check.Estimate.Steps {
		out.Estimate.Steps = append(out.Estimate.Steps, &wb.WorkflowStepEstimate{NodeId: st.NodeID, Bot: st.Bot, AverageMicros: st.AverageMicros,
			Runs: int32(st.Runs), Attempts: int32(st.Attempts)})
	}
	var graph map[string]any
	if b, err := json.Marshal(map[string]any{"nodes": check.Graph.Nodes, "edges": check.Graph.Edges}); err == nil && json.Unmarshal(b, &graph) == nil {
		out.Graph = toStruct(graph)
	}
	return out
}
