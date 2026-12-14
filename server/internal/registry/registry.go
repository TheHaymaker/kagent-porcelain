// Package registry is the catalogue of every app Workbench has built, its
// environments, and the one way into production: an approved promotion.
package registry

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/notify"
	"github.com/thehaymaker/kagent-porcelain/server/internal/policy"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// Deployer puts an image into production. It runs inside the Workbench
// server with production credentials that agents and sandboxes never hold.
type Deployer interface {
	DeployProduction(ctx context.Context, app store.App, image, revision, approvalID string) (url string, err error)
}

// Notifier is the part of notify.Notifier the registry uses.
type Notifier interface {
	Notify(ctx context.Context, personIDs []string, n notify.Notice)
}

// Registry implements the app catalogue.
type Registry struct {
	Store    *store.Store
	Deployer Deployer
	Audit    audit.Recorder
	Notify   Notifier
	// PreviewAddress, if set, refuses a preview address that is not the
	// app's own test version. It is set when the preview proxy is on: the
	// proxy opens these addresses with the server's own identity, and the
	// builder (or whatever steers it) chooses what to record.
	PreviewAddress func(appName, address string) error
}

// ErrInvalid marks bad input.
var ErrInvalid = errors.New("invalid")

// ErrNotAllowed marks a promotion that its approval does not permit.
var ErrNotAllowed = errors.New("not allowed")

var nameRE = regexp.MustCompile(`^[a-z][a-z0-9-]{1,38}[a-z0-9]$`)

// Registration is what a builder supplies about a new app.
type Registration struct {
	Name          string
	Description   string
	Scaffold      string
	RepositoryURL string
	OwnerID       string
	SessionID     string
	Agent         string
	ActorID       string
}

// Register adds an app. Its owner is the person the conversation belongs to.
func (r *Registry) Register(ctx context.Context, reg Registration) (store.App, error) {
	name := strings.ToLower(strings.TrimSpace(reg.Name))
	if !nameRE.MatchString(name) {
		return store.App{}, fmt.Errorf("%w: app name %q must be 3-40 lowercase letters, digits and dashes, starting with a letter", ErrInvalid, reg.Name)
	}
	if reg.OwnerID == "" {
		return store.App{}, fmt.Errorf("%w: an app needs an owner", ErrInvalid)
	}
	if reg.RepositoryURL != "" && !strings.HasPrefix(reg.RepositoryURL, "https://") {
		return store.App{}, fmt.Errorf("%w: repository URL must be https", ErrInvalid)
	}
	app, err := r.Store.CreateApp(ctx, store.App{Name: name, Description: reg.Description, OwnerID: reg.OwnerID,
		Scaffold: reg.Scaffold, RepositoryURL: reg.RepositoryURL, SessionID: reg.SessionID, Agent: reg.Agent})
	if err != nil {
		return app, err
	}
	r.Audit.Record(ctx, store.AuditEvent{Type: audit.AppRegistered, ActorID: reg.ActorID, OnBehalfOfID: reg.OwnerID,
		SessionID: reg.SessionID, AppID: app.ID, Summary: fmt.Sprintf("Registered app %s", app.Name),
		Detail: map[string]any{"scaffold": reg.Scaffold, "repository": reg.RepositoryURL}})
	return app, nil
}

// LinkSpec names an existing project to make an app.
type LinkSpec struct {
	// IntegrationID is the GitLab integration of the project.
	IntegrationID string
	// Name is the app's name; empty takes it from the project's path.
	Name        string
	Description string
	// ContactID is the crew's one named contact for the app.
	ContactID string
	ActorID   string
	Surface   string
}

var notNameRE = regexp.MustCompile(`[^a-z0-9]+`)

// NameFromProject turns a project path (group/sub/my_project) into an app
// name, or "" when nothing usable is left.
func NameFromProject(target string) string {
	last := target[strings.LastIndex(target, "/")+1:]
	name := strings.Trim(notNameRE.ReplaceAllString(strings.ToLower(last), "-"), "-")
	name = strings.TrimLeft(name, "0123456789-")
	if len(name) > 40 {
		name = strings.TrimRight(name[:40], "-")
	}
	if !nameRE.MatchString(name) {
		return ""
	}
	return name
}

// Link makes the project behind an integration an app (ADR 0020 section 5).
// The app belongs to the integration's crew, with one named contact (ADR
// 0021 decision 9); it has no scaffold or builder session and Workbench
// never deploys it (decision 10). The integration then feeds the app: the
// items it already brought in, and every later one, are the app's.
//
// Link does not decide who may link; the caller checks that (the API
// allows the crew's maintainers and platform engineers).
func (r *Registry) Link(ctx context.Context, spec LinkSpec) (store.App, error) {
	i, err := r.Store.GetIntegration(ctx, spec.IntegrationID)
	if err != nil {
		return store.App{}, err
	}
	if i.Kind != store.IntegrationGitLab {
		return store.App{}, fmt.Errorf("%w: only a GitLab project can be linked as an app", ErrInvalid)
	}
	if i.CrewID == "" {
		return store.App{}, fmt.Errorf("%w: a linked app belongs to a crew; give the integration %s a crew first", ErrInvalid, i.Name)
	}
	if i.AppID != "" {
		return store.App{}, fmt.Errorf("%w: the integration %s is already linked to an app", store.ErrConflict, i.Name)
	}
	crew, err := r.Store.GetCrew(ctx, i.CrewID)
	if err != nil {
		return store.App{}, err
	}
	if crew.Archived {
		return store.App{}, fmt.Errorf("%w: the crew %s is archived", ErrInvalid, crew.Slug)
	}
	if spec.ContactID == "" {
		return store.App{}, fmt.Errorf("%w: a linked app needs a named contact", ErrInvalid)
	}
	name := strings.ToLower(strings.TrimSpace(spec.Name))
	if name == "" {
		name = NameFromProject(i.Target)
	}
	if !nameRE.MatchString(name) {
		return store.App{}, fmt.Errorf("%w: app name %q must be 3-40 lowercase letters, digits and dashes, starting with a letter", ErrInvalid, spec.Name)
	}
	repo := strings.TrimRight(i.BaseURL, "/") + "/" + strings.Trim(i.Target, "/")
	app, err := r.Store.LinkApp(ctx, store.App{Name: name, Description: strings.TrimSpace(spec.Description), OwnerID: spec.ContactID,
		RepositoryURL: repo, CrewID: i.CrewID}, i.ID)
	if errors.Is(err, store.ErrConflict) {
		return app, fmt.Errorf("%w: an app called %q exists, or %s is already linked", store.ErrConflict, name, repo)
	}
	if err != nil {
		return app, err
	}
	r.Audit.Record(ctx, store.AuditEvent{Type: audit.AppLinked, ActorID: spec.ActorID, OnBehalfOfID: spec.ContactID, Surface: spec.Surface,
		AppID: app.ID, Summary: fmt.Sprintf("Linked %s as app %s for crew %s", repo, app.Name, crew.Slug),
		Detail: map[string]any{"repository": repo, "integrationId": i.ID, "crewId": i.CrewID, "contact": spec.ContactID}})
	return app, nil
}

// builtApp returns an app Workbench may deploy. A linked app is refused:
// its own pipeline deploys it (ADR 0021 decision 10).
func (r *Registry) builtApp(ctx context.Context, appID string) (store.App, error) {
	app, err := r.Store.GetApp(ctx, appID)
	if err != nil {
		return app, err
	}
	if app.Linked() {
		return app, fmt.Errorf("%w: %s is a linked project; Workbench does not deploy linked apps", ErrNotAllowed, app.Name)
	}
	return app, nil
}

// RecordPreview records a preview deployment the builder made.
func (r *Registry) RecordPreview(ctx context.Context, appID, url, revision, image, actorID, sessionID string) (store.Deployment, error) {
	app, err := r.builtApp(ctx, appID)
	if err != nil {
		return store.Deployment{}, err
	}
	if revision == "" {
		return store.Deployment{}, fmt.Errorf("%w: revision is required", ErrInvalid)
	}
	if url != "" && !strings.HasPrefix(url, "https://") {
		return store.Deployment{}, fmt.Errorf("%w: preview URL must be https", ErrInvalid)
	}
	if url != "" && r.PreviewAddress != nil {
		if err := r.PreviewAddress(app.Name, url); err != nil {
			return store.Deployment{}, fmt.Errorf("%w: %v", ErrInvalid, err)
		}
	}
	d, err := r.Store.RecordDeployment(ctx, store.Deployment{AppID: appID, Environment: store.EnvPreview, Revision: revision,
		Image: image, URL: url, DeployedBy: actorID})
	if err != nil {
		return d, err
	}
	r.Audit.Record(ctx, store.AuditEvent{Type: audit.AppDeployed, ActorID: actorID, SessionID: sessionID, AppID: appID,
		Summary: fmt.Sprintf("Deployed revision %s to preview", revision), Detail: map[string]any{"url": url, "image": image}})
	return d, nil
}

// PromotionTarget reads which app and revision an approval promotes.
func PromotionTarget(a store.Approval) (appID, revision string) {
	appID = a.AppID
	for _, c := range a.Calls {
		if c.Kind != policy.ProductionDeploy {
			continue
		}
		if v, ok := c.Args["appId"].(string); ok && appID == "" {
			appID = v
		}
		if v, ok := c.Args["revision"].(string); ok && v != "" {
			revision = v
		}
	}
	return appID, revision
}

// Promote puts the approved revision into production. It is idempotent: an
// approval allows exactly one production deployment, and promoting again
// returns that deployment.
func (r *Registry) Promote(ctx context.Context, a store.Approval) (store.Deployment, error) {
	if a.State != store.ApprovalApproved || a.Kind != policy.ProductionDeploy {
		return store.Deployment{}, fmt.Errorf("%w: approval %s is %s %s, not an approved production deploy", ErrNotAllowed, a.ID, a.State, a.Kind)
	}
	if a.DecidedByID == "" || (a.DecidedByID == a.RequesterID && !a.RequesterMayDecide) {
		return store.Deployment{}, fmt.Errorf("%w: approval %s was not decided by an eligible approver", ErrNotAllowed, a.ID)
	}
	appID, revision := PromotionTarget(a)
	if appID == "" {
		return store.Deployment{}, fmt.Errorf("%w: approval %s names no app", ErrInvalid, a.ID)
	}
	if existing, ok, err := r.deploymentFor(ctx, appID, a.ID); err != nil || ok {
		return existing, err
	}
	app, err := r.builtApp(ctx, appID)
	if err != nil {
		return store.Deployment{}, err
	}
	if app.Status == store.AppArchived {
		return store.Deployment{}, fmt.Errorf("%w: app %s is archived", ErrNotAllowed, app.Name)
	}
	// The third place the "who may decide" rule is held (ADR 0002), after
	// policy.Routing.MayDecide and the database's checks: the request is the
	// app owner's own, and nobody who caused it decided it (review M4, M5,
	// M18).
	if app.OwnerID != a.RequesterID {
		return store.Deployment{}, fmt.Errorf("%w: approval %s was asked for by someone other than %s's owner", ErrNotAllowed, a.ID, app.Name)
	}
	if a.DecidedByID == app.OwnerID || slices.Contains(a.Excluded(), a.DecidedByID) {
		return store.Deployment{}, fmt.Errorf("%w: approval %s was decided by someone who asked for it", ErrNotAllowed, a.ID)
	}
	if revision == "" {
		env, ok := app.Env(store.EnvPreview)
		if !ok {
			return store.Deployment{}, fmt.Errorf("%w: app %s has no preview to promote", ErrInvalid, app.Name)
		}
		revision = env.Revision
	}
	preview, err := r.Store.FindPreviewDeployment(ctx, app.ID, revision)
	if err != nil {
		return store.Deployment{}, fmt.Errorf("%w: revision %s of %s was never deployed to preview", ErrInvalid, revision, app.Name)
	}
	url, err := r.Deployer.DeployProduction(ctx, app, preview.Image, revision, a.ID)
	if err != nil {
		r.Audit.Record(ctx, store.AuditEvent{Type: audit.AppPromotionFailed, ActorID: a.DecidedByID, OnBehalfOfID: a.RequesterID,
			SessionID: a.SessionID, AppID: app.ID, ApprovalID: a.ID, Summary: fmt.Sprintf("Promotion of %s failed", app.Name),
			Detail: map[string]any{"error": err.Error(), "revision": revision}})
		return store.Deployment{}, fmt.Errorf("deploy %s to production: %w", app.Name, err)
	}
	d, err := r.Store.RecordDeployment(ctx, store.Deployment{AppID: app.ID, Environment: store.EnvProduction, Revision: revision,
		Image: preview.Image, URL: url, DeployedBy: a.DecidedByID, ApprovalID: a.ID})
	if errors.Is(err, store.ErrConflict) {
		if existing, ok, err := r.deploymentFor(ctx, appID, a.ID); err == nil && ok {
			return existing, nil
		}
	}
	if err != nil {
		return d, err
	}
	r.Audit.Record(ctx, store.AuditEvent{Type: audit.AppPromoted, ActorID: a.DecidedByID, OnBehalfOfID: a.RequesterID,
		SessionID: a.SessionID, AppID: app.ID, ApprovalID: a.ID,
		Summary: fmt.Sprintf("Promoted %s revision %s to production", app.Name, revision), Detail: map[string]any{"url": url, "image": preview.Image}})
	if r.Notify != nil {
		r.Notify.Notify(ctx, []string{app.OwnerID}, notify.Notice{Kind: notify.AppPromoted,
			Title: fmt.Sprintf("%s is live", app.Name), Body: "Your app is now in production at " + url,
			Link: "/apps/" + app.ID, AppID: app.ID, DedupeKey: "promoted:" + a.ID})
	}
	return d, nil
}

func (r *Registry) deploymentFor(ctx context.Context, appID, approvalID string) (store.Deployment, bool, error) {
	deps, err := r.Store.ListDeployments(ctx, appID)
	if err != nil {
		return store.Deployment{}, false, err
	}
	for _, d := range deps {
		if d.ApprovalID == approvalID && d.Environment == store.EnvProduction {
			return d, true, nil
		}
	}
	return store.Deployment{}, false, nil
}
