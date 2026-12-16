package integration

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// Setup runs (integration setup agent, phase 1). The Concierge offers one in
// chat when someone asks to connect a project; the Setup card shows the
// plan, and a crew maintainer starts it. Phase 1 knows GitLab. A run never
// holds a token: the plan says what token Workbench may make, and the run
// records only its name, scopes, expiry and provider ID.

// Audit event types for setup runs. They carry names and IDs only.
const (
	EventSetupOffered      = "integration_setup.offered"
	EventSetupStarted      = "integration_setup.started"
	EventSetupTokenCreated = "integration_setup.token_created"
	EventSetupSecretStored = "integration_setup.secret_stored"
	EventSetupFinished     = "integration_setup.finished"
	EventSetupFailed       = "integration_setup.failed"
	EventSetupCancelled    = "integration_setup.cancelled"
)

// The default plan: a GitLab project access token with the Developer role
// and the api scope that lasts 90 days, stored as the crew secret
// gitlab-token.
const (
	DefaultTokenRole   = "developer"
	DefaultTokenDays   = 90
	DefaultSecretName  = "gitlab-token"
	defaultTokenPrefix = "workbench-"
)

// DefaultTokenScopes are the scopes of the token Workbench makes.
var DefaultTokenScopes = []string{"api"}

// Step keys of a setup run.
const (
	StepSignIn      = "sign_in"
	StepToken       = "token"
	StepIntegration = "integration"
	StepWebhook     = "webhook"
	StepSecret      = "secret"
	StepAddByHand   = "add_by_hand"
	StepCheck       = "check"
)

// SetupView is a setup run as one person may see it.
type SetupView struct {
	store.IntegrationSetup
	CrewSlug string
	// CanStart says whether this person may press Start: the run is
	// offered, its way in is Connect and they maintain the crew.
	CanStart bool
	// CanCancel says whether this person may cancel it.
	CanCancel bool
	// BrowserLive says whether the run's setup browser is up for this person
	// to watch and use: they started it and it is under way.
	BrowserLive bool
}

// NewSetup is what the Concierge asks for.
type NewSetup struct {
	Kind   string
	URL    string
	CrewID string
}

// connectReady says whether the Connect way in is set up for this host.
// Until Workbench has an OAuth application there, a run is by hand.
func (s *Service) connectReady(kind, baseURL string) bool {
	if kind == KindGitLab {
		if _, ok := s.gitlabApp(baseURL); ok {
			return true
		}
	}
	return s.ConnectReady != nil && s.ConnectReady(kind, baseURL)
}

func planSteps(wayIn, target string) []store.SetupStep {
	if wayIn == store.WayInBrowser {
		return []store.SetupStep{
			{Key: StepSignIn, Label: "Sign in to GitLab in the setup browser", State: store.StepPending},
			{Key: StepToken, Label: "Make a project token for " + target + " (you press Create)", State: store.StepPending},
			{Key: StepIntegration, Label: "Connect " + target + " to Workbench", State: store.StepPending},
			{Key: StepWebhook, Label: "Add the webhook (you press Add webhook)", State: store.StepPending},
			{Key: StepSecret, Label: "Store the token for the crew's bots", State: store.StepPending},
		}
	}
	if wayIn == store.WayInConnect {
		return []store.SetupStep{
			{Key: StepSignIn, Label: "Sign in to GitLab", State: store.StepPending},
			{Key: StepToken, Label: "Make a project token for " + target, State: store.StepPending},
			{Key: StepIntegration, Label: "Connect " + target + " to Workbench", State: store.StepPending},
			{Key: StepWebhook, Label: "Add the webhook and send a test", State: store.StepPending},
			{Key: StepSecret, Label: "Store the token for the crew's bots", State: store.StepPending},
		}
	}
	return []store.SetupStep{
		{Key: StepAddByHand, Label: "Add " + target + " on the Integrations page", State: store.StepPending},
		{Key: StepCheck, Label: "Workbench checks the connection", State: store.StepPending},
	}
}

// OfferSetup records a setup run for a project and returns its plan. Any
// member of the crew may ask for one; only its maintainers start it.
func (s *Service) OfferSetup(ctx context.Context, a Actor, n NewSetup) (SetupView, error) {
	if n.Kind != KindGitLab {
		return SetupView{}, invalid("setup can connect GitLab projects for now; add others on the Integrations page")
	}
	p := ParseURL(n.URL, n.Kind)
	if p.Problem != "" {
		return SetupView{}, invalid("%s", p.Problem)
	}
	if err := s.Guard.CheckURL(p.BaseURL); err != nil {
		return SetupView{}, invalid("Workbench can't reach %s: %v", p.BaseURL, err)
	}
	roles, err := s.roles(ctx, a)
	if err != nil {
		return SetupView{}, err
	}
	if n.CrewID == "" {
		return SetupView{}, invalid("choose the crew the project is for")
	}
	crew, err := s.Store.GetCrew(ctx, n.CrewID)
	if errors.Is(err, store.ErrNotFound) || (err == nil && !sees(a, roles, n.CrewID)) {
		return SetupView{}, invalid("there is no crew %s", n.CrewID)
	}
	if err != nil {
		return SetupView{}, err
	}
	if crew.Archived {
		return SetupView{}, invalid("the crew %s is archived", crew.Slug)
	}
	existing, err := s.Store.ListIntegrations(ctx, store.IntegrationFilter{CrewID: crew.ID, Kind: KindGitLab}, store.Page{Size: 500})
	if err != nil {
		return SetupView{}, err
	}
	for _, i := range existing {
		if i.BaseURL == p.BaseURL && i.Target == p.Target {
			return SetupView{}, invalid("%s is already connected to crew %s as %q", p.Target, crew.Slug, i.Name)
		}
	}
	// Asking twice shows the same card.
	if open, err := s.Store.FindOpenIntegrationSetup(ctx, crew.ID, p.BaseURL, p.Target); err == nil {
		return s.setupView(open, a, roles, crew), nil
	} else if !errors.Is(err, store.ErrNotFound) {
		return SetupView{}, err
	}
	wayIn := store.WayInManual
	switch {
	case s.connectReady(n.Kind, p.BaseURL):
		wayIn = store.WayInConnect
	case s.browserReady(n.Kind):
		wayIn = store.WayInBrowser
	}
	run, err := s.Store.CreateIntegrationSetup(ctx, store.IntegrationSetup{CrewID: crew.ID, Kind: n.Kind, URL: strings.TrimSpace(n.URL),
		BaseURL: p.BaseURL, Target: p.Target, WayIn: wayIn, TokenName: tokenName(crew.Slug), TokenRole: DefaultTokenRole,
		TokenScopes: DefaultTokenScopes, TokenDays: DefaultTokenDays, SecretName: DefaultSecretName, OfferedBy: a.ID,
		Steps: planSteps(wayIn, p.Target)})
	if err != nil {
		return SetupView{}, err
	}
	s.recordSetup(ctx, a, EventSetupOffered, run, fmt.Sprintf("Setup offered for %s", run.Target), map[string]any{"wayIn": run.WayIn})
	return s.setupView(run, a, roles, crew), nil
}

func tokenName(crewSlug string) string {
	return defaultTokenPrefix + crewSlug
}

// loadSetup returns a run the actor may see.
func (s *Service) loadSetup(ctx context.Context, a Actor, id string) (store.IntegrationSetup, map[string]string, store.Crew, error) {
	if id == "" {
		return store.IntegrationSetup{}, nil, store.Crew{}, invalid("id is required")
	}
	run, err := s.Store.GetIntegrationSetup(ctx, id)
	if err != nil {
		return run, nil, store.Crew{}, err
	}
	roles, err := s.roles(ctx, a)
	if err != nil {
		return run, nil, store.Crew{}, err
	}
	if !sees(a, roles, run.CrewID) {
		return run, nil, store.Crew{}, store.ErrNotFound
	}
	crew, err := s.Store.GetCrew(ctx, run.CrewID)
	if err != nil {
		return run, nil, crew, err
	}
	return run, roles, crew, nil
}

// GetSetupRun returns a run. A run by hand finishes once the project shows
// up in the crew's integrations, so the card can say so.
func (s *Service) GetSetupRun(ctx context.Context, a Actor, id string) (SetupView, error) {
	run, roles, crew, err := s.loadSetup(ctx, a, id)
	if err != nil {
		return SetupView{}, err
	}
	if run, err = s.expireSignIn(ctx, run); err != nil {
		return SetupView{}, err
	}
	if run.Status == store.SetupOffered && run.WayIn == store.WayInManual {
		if found, ok, err := s.connected(ctx, run); err != nil {
			return SetupView{}, err
		} else if ok {
			done := run
			// Whoever added it by hand carried the run out.
			done.Status, done.IntegrationID, done.StartedBy, done.StartedAt = store.SetupFinished, found.ID, found.CreatedBy, found.CreatedAt
			for i := range done.Steps {
				done.Steps[i].State = store.StepDone
			}
			check := &done.Steps[len(done.Steps)-1]
			switch found.Status {
			case store.IntegrationConnected:
			case store.IntegrationWaiting:
				check.State, check.Note = store.StepRunning, "Connected. Workbench is waiting for the first event from GitLab."
			default:
				check.State, check.Note = store.StepFailed, "Connected, but it needs a look: "+found.StatusDetail
			}
			updated, err := s.Store.UpdateIntegrationSetup(ctx, done, store.SetupOffered)
			switch {
			case err == nil:
				run = updated
				s.recordSetup(ctx, a, EventSetupFinished, run, fmt.Sprintf("Setup finished for %s", run.Target),
					map[string]any{"integrationId": found.ID, "wayIn": run.WayIn})
			case errors.Is(err, store.ErrConflict):
				// Someone else moved it on; show what they did.
				if run, err = s.Store.GetIntegrationSetup(ctx, id); err != nil {
					return SetupView{}, err
				}
			default:
				return SetupView{}, err
			}
		}
	}
	return s.setupView(run, a, roles, crew), nil
}

func (s *Service) connected(ctx context.Context, run store.IntegrationSetup) (store.Integration, bool, error) {
	list, err := s.Store.ListIntegrations(ctx, store.IntegrationFilter{CrewID: run.CrewID, Kind: run.Kind}, store.Page{Size: 500})
	if err != nil {
		return store.Integration{}, false, err
	}
	for _, i := range list {
		if i.BaseURL == run.BaseURL && i.Target == run.Target {
			return i, true, nil
		}
	}
	return store.Integration{}, false, nil
}

// CancelSetupRun stops a run that has not finished. Whoever asked for it
// and the crew's maintainers may cancel it.
func (s *Service) CancelSetupRun(ctx context.Context, a Actor, id string) (SetupView, error) {
	run, roles, crew, err := s.loadSetup(ctx, a, id)
	if err != nil {
		return SetupView{}, err
	}
	if !canCancel(a, roles, run) {
		return SetupView{}, denied("only whoever asked for this setup and the crew's maintainers can cancel it")
	}
	if run.Status != store.SetupOffered && run.Status != store.SetupStarted {
		return SetupView{}, invalid("this setup has already %s", run.Status)
	}
	from, pod := run.Status, run.BrowserPod
	run.Status = store.SetupCancelled
	run.OAuthStateHash, run.OAuthVerifier = nil, nil
	run.OAuthExpiresAt = time.Time{}
	for i := range run.Steps {
		if run.Steps[i].State == store.StepPending || run.Steps[i].State == store.StepRunning {
			run.Steps[i].State = store.StepSkipped
		}
	}
	if run, err = s.Store.UpdateIntegrationSetup(ctx, run, from); err != nil {
		if errors.Is(err, store.ErrConflict) {
			return SetupView{}, invalid("this setup moved on while you were looking: reload it")
		}
		return SetupView{}, err
	}
	s.recordSetup(ctx, a, EventSetupCancelled, run, fmt.Sprintf("Setup cancelled for %s", run.Target), nil)
	// The server driving a browser run notices and stops; removing the pod
	// here closes the browser at once.
	s.removeBrowser(ctx, run.ID, pod)
	return s.setupView(run, a, roles, crew), nil
}

func canCancel(a Actor, roles map[string]string, run store.IntegrationSetup) bool {
	return manages(a, roles, run.CrewID) || run.OfferedBy == a.ID
}

func (s *Service) setupView(run store.IntegrationSetup, a Actor, roles map[string]string, crew store.Crew) SetupView {
	open := run.Status == store.SetupOffered || run.Status == store.SetupStarted
	return SetupView{
		IntegrationSetup: run,
		CrewSlug:         crew.Slug,
		// Start again signs in again, for whoever started a run that waits
		// on their GitLab sign-in.
		CanStart: run.WayIn == store.WayInConnect && manages(a, roles, run.CrewID) &&
			(run.Status == store.SetupOffered || signInPending(run) && run.StartedBy == a.ID) ||
			run.WayIn == store.WayInBrowser && manages(a, roles, run.CrewID) && run.Status == store.SetupOffered,
		BrowserLive: run.WayIn == store.WayInBrowser && run.Status == store.SetupStarted && run.BrowserPod != "" && run.StartedBy == a.ID,
		CanCancel:   open && canCancel(a, roles, run),
	}
}

func (s *Service) recordSetup(ctx context.Context, a Actor, typ string, run store.IntegrationSetup, summary string, detail map[string]any) {
	if s.Audit == nil {
		return
	}
	if detail == nil {
		detail = map[string]any{}
	}
	detail["setupId"] = run.ID
	detail["crewId"] = run.CrewID
	detail["kind"] = run.Kind
	detail["target"] = run.Target
	s.Audit.Record(ctx, store.AuditEvent{Type: typ, ActorID: a.ID, Surface: a.Surface, Summary: summary, Detail: detail})
}
