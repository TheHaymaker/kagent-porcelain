package api

import (
	"context"
	"errors"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	wb "github.com/thehaymaker/kagent-porcelain/server/gen/workbench/v1"
	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/authz"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/ingest"
	"github.com/thehaymaker/kagent-porcelain/server/internal/preview"
	"github.com/thehaymaker/kagent-porcelain/server/internal/registry"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
	"github.com/thehaymaker/kagent-porcelain/server/internal/usage"
)

var appStatusNames = map[wb.AppStatus]string{
	wb.AppStatus_APP_STATUS_BUILDING: store.AppBuilding, wb.AppStatus_APP_STATUS_PREVIEW: store.AppPreview,
	wb.AppStatus_APP_STATUS_LIVE: store.AppLive, wb.AppStatus_APP_STATUS_FAILED: store.AppFailed, wb.AppStatus_APP_STATUS_ARCHIVED: store.AppArchived,
}

var appOriginToProto = map[string]wb.AppOrigin{
	store.AppBuilt: wb.AppOrigin_APP_ORIGIN_BUILT, store.AppLinked: wb.AppOrigin_APP_ORIGIN_LINKED,
}

// crewRoles maps the crews the caller belongs to onto their highest role
// there, from their own membership and their groups'.
func (s *Server) crewRoles(ctx context.Context, c identity.Caller) map[string]string {
	out := map[string]string{}
	rows, err := s.Store.MembershipsFor(ctx, c.ID, c.Groups)
	if err != nil {
		return out
	}
	for _, m := range rows {
		if out[m.CrewID] != store.CrewRoleMaint {
			out[m.CrewID] = m.Role
		}
	}
	return out
}

// appAccess is what a person may do with an app. A built app is its
// owner's. A linked app is its crew's (ADR 0021 decision 9): every member
// may use it (see its board, set it goals), and the crew's maintainers and
// its named contact may change it. Platform engineers may do both to any.
type appAccess struct{ use, manage bool }

func (s *Server) accessTo(c identity.Caller, roles map[string]string, a store.App) appAccess {
	if s.has(c, authz.PlatformEngineer) {
		return appAccess{use: true, manage: true}
	}
	if !a.Linked() {
		own := a.OwnerID == c.ID
		return appAccess{use: own, manage: own}
	}
	role := roles[a.CrewID]
	return appAccess{use: role != "", manage: role == store.CrewRoleMaint || (role != "" && a.OwnerID == c.ID)}
}

// usesApp reports whether the caller may use the app as its own: its
// owner, or a member of a linked app's crew.
func (s *Server) usesApp(ctx context.Context, c identity.Caller, a store.App) bool {
	return s.accessTo(c, s.crewRoles(ctx, c), a).use
}

func (s *Server) appsOut(ctx context.Context, c identity.Caller, apps []store.App) []*wb.App {
	ids := make([]string, 0, len(apps))
	owners := make([]string, 0, len(apps))
	crews := map[string]string{}
	for _, a := range apps {
		ids = append(ids, a.ID)
		owners = append(owners, a.OwnerID)
		if a.CrewID != "" {
			crews[a.CrewID] = ""
		}
	}
	cost, _ := s.Store.AppSpentMicros(ctx, ids, usage.MonthStart(timeNow()))
	items, _ := s.Store.AppWorkItemCounts(ctx, ids)
	handoffs, _ := s.Store.LatestAppHandoffs(ctx, ids)
	for _, h := range handoffs {
		owners = append(owners, h.AskedBy)
		if _, ok := crews[h.CrewID]; !ok {
			crews[h.CrewID] = ""
		}
	}
	for id := range crews {
		if cr, err := s.Store.GetCrew(ctx, id); err == nil {
			crews[id] = cr.Name
		}
	}
	roles := s.crewRoles(ctx, c)
	p := s.people(ctx, owners...)
	out := make([]*wb.App, 0, len(apps))
	for _, a := range apps {
		pending := ""
		if latest, err := s.Store.LatestApprovalForApp(ctx, a.ID); err == nil && latest.State == store.ApprovalPending {
			pending = latest.ID
		}
		o := p.app(a, cost[a.ID], pending)
		o.CrewName, o.WorkItemCount, o.CanManage = crews[a.CrewID], int32(items[a.ID]), s.accessTo(c, roles, a).manage
		if h, ok := handoffs[a.ID]; ok {
			o.LatestHandoff = p.handoff(h, crews[h.CrewID])
		}
		out = append(out, o)
	}
	return out
}

func (p people) handoff(h store.AppHandoff, crewName string) *wb.AppHandoff {
	return &wb.AppHandoff{Id: h.ID, AppId: h.AppID, CrewId: h.CrewID, CrewName: crewName, AskedBy: p.person(h.AskedBy), Note: h.Note,
		WorkItemId: h.WorkItemID, WorkItemStatus: h.WorkItemStatus, Waiting: h.Waiting(), AskedAt: tsp(h.CreatedAt)}
}

// ListApps implements AppService. The catalogue is visible to everyone who
// may use Workbench: knowing an app exists, who owns it and where it runs is
// the point of the catalogue.
func (s *Server) ListApps(ctx context.Context, req *wb.ListAppsRequest) (*wb.ListAppsResponse, error) {
	c, err := s.caller(ctx)
	if err != nil {
		return nil, err
	}
	f := store.AppFilter{Status: appStatusNames[req.GetStatus()], Query: req.GetQuery()}
	if req.GetMine() {
		// A crew's linked apps are its members' too.
		f.OwnerID = c.ID
		for id := range s.crewRoles(ctx, c) {
			f.OwnerCrewIDs = append(f.OwnerCrewIDs, id)
		}
	}
	pg := page(req.GetPage())
	apps, err := s.Store.ListApps(ctx, f, pg)
	if err != nil {
		return nil, toStatus(err)
	}
	return &wb.ListAppsResponse{Apps: s.appsOut(ctx, c, apps), Page: nextPage(pg, len(apps))}, nil
}

// GetApp implements AppService.
func (s *Server) GetApp(ctx context.Context, req *wb.GetAppRequest) (*wb.GetAppResponse, error) {
	c, err := s.caller(ctx)
	if err != nil {
		return nil, err
	}
	a, err := s.Store.GetApp(ctx, req.GetId())
	if err != nil {
		return nil, toStatus(err)
	}
	return &wb.GetAppResponse{App: s.appsOut(ctx, c, []store.App{a})[0]}, nil
}

// ownedApp returns an app the caller may change: a built app's owner, a
// linked app's crew maintainers and contact, and platform engineers.
func (s *Server) ownedApp(ctx context.Context, c identity.Caller, id string) (store.App, error) {
	a, err := s.Store.GetApp(ctx, id)
	if err != nil {
		return a, toStatus(err)
	}
	if !s.accessTo(c, s.crewRoles(ctx, c), a).manage {
		if a.Linked() {
			return a, status.Error(codes.PermissionDenied, "only the crew's maintainers and the app's contact can change a linked app")
		}
		return a, status.Error(codes.PermissionDenied, "only the app's owner can change it")
	}
	return a, nil
}

// LinkApp implements AppService: the project behind an integration becomes
// an app of the integration's crew. Only that crew's maintainers and
// platform engineers may link, and the contact must be one of the crew.
func (s *Server) LinkApp(ctx context.Context, req *wb.LinkAppRequest) (*wb.LinkAppResponse, error) {
	c, err := s.caller(ctx)
	if err != nil {
		return nil, err
	}
	if req.GetIntegrationId() == "" {
		return nil, status.Error(codes.InvalidArgument, "name the integration of the project to link")
	}
	i, err := s.Store.GetIntegration(ctx, req.GetIntegrationId())
	if err != nil {
		return nil, toStatus(err)
	}
	platform := s.has(c, authz.PlatformEngineer)
	role := s.crewRoles(ctx, c)[i.CrewID]
	if !platform && (i.CrewID == "" || role == "") {
		// Not found rather than denied: whether it exists is not theirs to know.
		return nil, status.Error(codes.NotFound, "not found")
	}
	if !platform && role != store.CrewRoleMaint {
		return nil, status.Error(codes.PermissionDenied, "only the crew's maintainers and platform engineers link its projects as apps")
	}
	contact := req.GetContactId()
	if contact == "" && role != "" {
		contact = c.ID
	}
	if contact == "" {
		return nil, status.Error(codes.InvalidArgument, "name a member of the crew as the app's contact")
	}
	if contact != c.ID || role == "" {
		if s.Crews == nil || !s.Crews.IsMember(ctx, i.CrewID, contact) {
			return nil, status.Error(codes.InvalidArgument, "the app's contact must be a member of the crew")
		}
	}
	a, err := s.Registry.Link(ctx, registry.LinkSpec{IntegrationID: i.ID, Name: req.GetName(), Description: req.GetDescription(),
		ContactID: contact, ActorID: c.ID, Surface: c.Surface})
	if err != nil {
		return nil, toStatus(err)
	}
	// Read the repository's routing rules now rather than at the next
	// periodic read; a failure is recorded there for people to see.
	if s.Integrations != nil {
		_, _ = s.Integrations.SyncRepoRouting(ctx, i.ID)
	}
	return &wb.LinkAppResponse{App: s.appsOut(ctx, c, []store.App{a})[0]}, nil
}

// UpdateApp implements AppService.
func (s *Server) UpdateApp(ctx context.Context, req *wb.UpdateAppRequest) (*wb.UpdateAppResponse, error) {
	c, err := s.caller(ctx)
	if err != nil {
		return nil, err
	}
	if _, err := s.ownedApp(ctx, c, req.GetId()); err != nil {
		return nil, err
	}
	if req.GetName() != "" {
		return nil, status.Error(codes.InvalidArgument, "an app's name is its address and cannot change; update the description instead")
	}
	a, err := s.Store.UpdateApp(ctx, req.GetId(), "", req.GetDescription())
	if err != nil {
		return nil, toStatus(err)
	}
	s.Audit.Record(ctx, store.AuditEvent{Type: audit.AppUpdated, ActorID: c.ID, AppID: a.ID, Surface: c.Surface, Summary: "Updated the description of " + a.Name})
	return &wb.UpdateAppResponse{App: s.appsOut(ctx, c, []store.App{a})[0]}, nil
}

// ArchiveApp implements AppService. Archiving removes the app from the
// catalogue; tearing down its services is a platform task.
func (s *Server) ArchiveApp(ctx context.Context, req *wb.ArchiveAppRequest) (*wb.ArchiveAppResponse, error) {
	c, err := s.caller(ctx)
	if err != nil {
		return nil, err
	}
	a, err := s.ownedApp(ctx, c, req.GetId())
	if err != nil {
		return nil, err
	}
	if err := s.Store.SetAppStatus(ctx, a.ID, store.AppArchived); err != nil {
		return nil, toStatus(err)
	}
	if a.Linked() {
		// Its integrations stop feeding it, and the project can be linked again.
		if err := s.Store.UnlinkAppIntegrations(ctx, a.ID); err != nil {
			return nil, toStatus(err)
		}
	}
	s.Audit.Record(ctx, store.AuditEvent{Type: audit.AppArchived, ActorID: c.ID, AppID: a.ID, Surface: c.Surface, Summary: "Archived " + a.Name})
	a, _ = s.Store.GetApp(ctx, a.ID)
	return &wb.ArchiveAppResponse{App: s.appsOut(ctx, c, []store.App{a})[0]}, nil
}

// ListDeployments implements AppService.
func (s *Server) ListDeployments(ctx context.Context, req *wb.ListDeploymentsRequest) (*wb.ListDeploymentsResponse, error) {
	if _, err := s.caller(ctx); err != nil {
		return nil, err
	}
	deps, err := s.Store.ListDeployments(ctx, req.GetAppId())
	if err != nil {
		return nil, toStatus(err)
	}
	ids := make([]string, 0, len(deps))
	for _, d := range deps {
		ids = append(ids, d.DeployedBy)
	}
	p := s.people(ctx, ids...)
	out := &wb.ListDeploymentsResponse{}
	for _, d := range deps {
		out.Deployments = append(out.Deployments, &wb.Deployment{Id: d.ID, AppId: d.AppID, Environment: envToProto[d.Environment],
			Revision: d.Revision, Image: d.Image, Url: d.URL, DeployedBy: p.person(d.DeployedBy), ApprovalId: d.ApprovalID, CreatedAt: tsp(d.CreatedAt)})
	}
	return out, nil
}

// RequestPromotion implements AppService.
func (s *Server) RequestPromotion(ctx context.Context, req *wb.RequestPromotionRequest) (*wb.RequestPromotionResponse, error) {
	c, err := s.caller(ctx)
	if err != nil {
		return nil, err
	}
	a, err := s.ownedApp(ctx, c, req.GetAppId())
	if err != nil {
		return nil, err
	}
	if a.Linked() {
		return nil, status.Errorf(codes.FailedPrecondition, "%s is a linked project; Workbench does not deploy linked apps", a.Name)
	}
	ap, err := s.Approvals.RequestPromotion(ctx, c, a, req.GetRevision(), req.GetNote(), a.SessionID)
	if err != nil {
		return nil, toStatus(err)
	}
	return &wb.RequestPromotionResponse{ApprovalId: ap.ID}, nil
}

// linkedAppFor returns a linked app whose routing the caller may read (its
// crew, auditors and platform engineers) or, with change, re-read from the
// repository (its crew and platform engineers).
func (s *Server) linkedAppFor(ctx context.Context, c identity.Caller, id string, change bool) (store.App, error) {
	a, err := s.Store.GetApp(ctx, id)
	if err != nil {
		return a, toStatus(err)
	}
	if !a.Linked() {
		return a, status.Error(codes.FailedPrecondition, "only a linked project has routing rules in its repository")
	}
	if !s.usesApp(ctx, c, a) && (change || !s.has(c, authz.Auditor)) {
		return a, status.Error(codes.PermissionDenied, "only the app's crew can do this")
	}
	return a, nil
}

func (s *Server) routingOut(ctx context.Context, a store.App, rr store.RepoRouting, checked bool) *wb.AppRouting {
	out := &wb.AppRouting{AppId: a.ID, File: ingest.RepoRulesFile, Problem: rr.Problem, ProblemCommit: rr.ProblemCommit, Checked: checked}
	if checked {
		out.CheckedAt = tsp(rr.CheckedAt)
	}
	if rr.Rules == "" {
		return out
	}
	out.InForce, out.RulesYaml, out.Version, out.Commit = true, rr.Rules, rr.Version, rr.Commit
	if rr.Commit != "" && strings.HasPrefix(a.RepositoryURL, "https://") {
		out.CommitUrl = strings.TrimRight(a.RepositoryURL, "/") + "/-/commit/" + rr.Commit
	}
	cr, err := s.Store.GetCrew(ctx, a.CrewID)
	if err != nil {
		return out
	}
	rules, err := ingest.ParseRepoRules([]byte(rr.Rules), cr.Slug)
	if err != nil {
		return out
	}
	for _, r := range rules.Rules {
		action := r.Action
		if action == "" {
			action = ingest.ActionRoute
		}
		out.Rules = append(out.Rules, &wb.AppRoutingRule{Name: r.Name, Match: r.Match.Describe(), Action: action, Bot: r.Bot})
	}
	out.Default = ingest.ActionUnrouted
	if d := rules.Default; d != nil {
		switch d.Action {
		case ingest.ActionRoute:
			out.Default = "route to " + d.Bot
		case ingest.ActionIgnore:
			out.Default = ingest.ActionIgnore
		}
	}
	return out
}

// GetAppRouting implements AppService.
func (s *Server) GetAppRouting(ctx context.Context, req *wb.GetAppRoutingRequest) (*wb.GetAppRoutingResponse, error) {
	c, err := s.caller(ctx)
	if err != nil {
		return nil, err
	}
	a, err := s.linkedAppFor(ctx, c, req.GetAppId(), false)
	if err != nil {
		return nil, err
	}
	rr, err := s.Store.GetRepoRouting(ctx, a.ID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return nil, toStatus(err)
	}
	return &wb.GetAppRoutingResponse{Routing: s.routingOut(ctx, a, rr, err == nil)}, nil
}

// SyncAppRouting implements AppService.
func (s *Server) SyncAppRouting(ctx context.Context, req *wb.SyncAppRoutingRequest) (*wb.SyncAppRoutingResponse, error) {
	c, err := s.caller(ctx)
	if err != nil {
		return nil, err
	}
	a, err := s.linkedAppFor(ctx, c, req.GetAppId(), true)
	if err != nil {
		return nil, err
	}
	if s.Integrations == nil {
		return nil, status.Error(codes.FailedPrecondition, "integrations are not running on this server")
	}
	ig, err := s.Store.LinkedIntegrations(ctx)
	if err != nil {
		return nil, toStatus(err)
	}
	for _, i := range ig {
		if i.AppID != a.ID {
			continue
		}
		rr, err := s.Integrations.SyncRepoRouting(ctx, i.ID)
		if err != nil {
			return nil, integrationStatus(err)
		}
		return &wb.SyncAppRoutingResponse{Routing: s.routingOut(ctx, a, rr, true)}, nil
	}
	return nil, status.Error(codes.FailedPrecondition, "the app's GitLab integration is turned off or gone")
}

// ListAppWorkItems implements AppService: an app's Inbox (P5.2). Like
// ListWorkItems it shows a person only the items of crews they belong to,
// so someone outside a linked app's crew gets an empty Inbox.
func (s *Server) ListAppWorkItems(ctx context.Context, req *wb.ListAppWorkItemsRequest) (*wb.ListAppWorkItemsResponse, error) {
	c, err := s.caller(ctx)
	if err != nil {
		return nil, err
	}
	a, err := s.Store.GetApp(ctx, req.GetAppId())
	if err != nil {
		return nil, toStatus(err)
	}
	scope, err := s.workScope(ctx, c)
	if err != nil {
		return nil, err
	}
	pg := page(req.GetPage())
	items, err := s.Store.ListWorkItems(ctx, store.WorkItemFilter{AppID: a.ID, Status: req.GetStatus(), CrewIDs: scope}, pg)
	if err != nil {
		return nil, toStatus(err)
	}
	var ids []string
	for _, it := range items {
		ids = append(ids, it.DirectedBy)
	}
	p := s.people(ctx, ids...)
	mrs, err := s.Store.MergeRequestsFor(ctx, items, scope)
	if err != nil {
		return nil, toStatus(err)
	}
	out := &wb.ListAppWorkItemsResponse{Page: nextPage(pg, len(items))}
	for _, it := range items {
		w := p.workItem(it)
		w.MergeRequest = mergeRequest(mrs, it.ID)
		out.Items = append(out.Items, w)
	}
	return out, nil
}

// ListEngineerCrews implements AppService: the crews a maker can ask.
func (s *Server) ListEngineerCrews(ctx context.Context, _ *wb.ListEngineerCrewsRequest) (*wb.ListEngineerCrewsResponse, error) {
	if _, err := s.caller(ctx); err != nil {
		return nil, err
	}
	out := &wb.ListEngineerCrewsResponse{}
	if s.Crews == nil {
		return out, nil
	}
	crews, err := s.Crews.HandoffCrews(ctx)
	if err != nil {
		return nil, toStatus(err)
	}
	for _, c := range crews {
		out.Crews = append(out.Crews, &wb.EngineerCrew{Id: c.ID, Name: c.Name, Description: c.Description})
	}
	return out, nil
}

// RequestEngineerHelp implements AppService: Ask an engineer (P5.4).
func (s *Server) RequestEngineerHelp(ctx context.Context, req *wb.RequestEngineerHelpRequest) (*wb.RequestEngineerHelpResponse, error) {
	a, err := s.crewActor(ctx)
	if err != nil {
		return nil, err
	}
	h, err := s.Crews.AskEngineer(ctx, a, req.GetAppId(), req.GetCrewId(), req.GetNote())
	if errors.Is(err, store.ErrConflict) {
		return nil, toStatus(err)
	}
	if err != nil {
		return nil, crewStatus(err)
	}
	return &wb.RequestEngineerHelpResponse{Handoff: s.people(ctx, h.AskedBy).handoff(h.AppHandoff, h.Crew.Name)}, nil
}

// GetPreviewLink implements AppService: the address that shows an app's
// test version inside Workbench, through the preview proxy.
func (s *Server) GetPreviewLink(ctx context.Context, req *wb.GetPreviewLinkRequest) (*wb.GetPreviewLinkResponse, error) {
	c, err := s.caller(ctx)
	if err != nil {
		return nil, err
	}
	a, err := s.Store.GetApp(ctx, req.GetAppId())
	if err != nil {
		return nil, toStatus(err)
	}
	if !s.usesApp(ctx, c, a) {
		return nil, status.Error(codes.PermissionDenied, "only the app's owner, its crew and platform engineers can preview it here")
	}
	if s.Previews == nil {
		return nil, status.Error(codes.FailedPrecondition, "live preview isn't set up on this Workbench")
	}
	var address string
	for _, e := range a.Environments {
		if e.Name == store.EnvPreview {
			address = e.URL
		}
	}
	if address == "" || a.Status == store.AppArchived {
		return nil, status.Error(codes.FailedPrecondition, "this app has no test version yet")
	}
	link, exp, err := s.Previews.Link(ctx, a.ID, a.Name, address, c.ID)
	if err != nil {
		return nil, status.Error(codes.FailedPrecondition, err.Error())
	}
	return &wb.GetPreviewLinkResponse{Url: link, ExpiresAt: tsp(exp)}, nil
}

// PreviewApps reads apps for the preview proxy.
type PreviewApps struct{ Store *store.Store }

// PreviewApp implements preview.Apps.
func (p PreviewApps) PreviewApp(ctx context.Context, id string) (preview.App, error) {
	a, err := p.Store.GetApp(ctx, id)
	if err != nil {
		return preview.App{}, err
	}
	out := preview.App{Name: a.Name, Archived: a.Status == store.AppArchived}
	for _, e := range a.Environments {
		if e.Name == store.EnvPreview {
			out.PreviewURL = e.URL
		}
	}
	return out, nil
}
