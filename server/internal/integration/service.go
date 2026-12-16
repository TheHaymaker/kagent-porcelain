package integration

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"

	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/ingest"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
	"github.com/thehaymaker/kagent-porcelain/server/internal/writeback"
)

// Errors the API maps to status codes. Not found is store.ErrNotFound.
var (
	ErrPermission = errors.New("permission denied")
	ErrInvalid    = errors.New("invalid")
	// ErrUnavailable means the deployment cannot do it now (no queue).
	ErrUnavailable = errors.New("unavailable")
)

// Audit event types. Clients filter on the "integration." prefix. Events
// name the integration, never a credential or a secret.
const (
	EventCreated     = "integration.created"
	EventUpdated     = "integration.updated"
	EventRotated     = "integration.rotated"
	EventSecretShown = "integration.secret_shown"
	EventTested      = "integration.tested"
	EventSampleSent  = "integration.sample_sent"
	EventDeleted     = "integration.deleted"
)

// Actor is the signed-in person acting.
type Actor struct {
	ID       string
	Groups   []string
	Surface  string
	Platform bool
	// Name and Email say who the actor is in text people read (a sample's
	// body); either may be empty.
	Name  string
	Email string
}

// label names the actor for people: "Sam Lee (sam@example.com)", their
// name or email alone, or "Someone" when neither is known. Never the ID,
// which is an encoded principal no one can read.
func (a Actor) label() string {
	switch {
	case a.Name != "" && a.Email != "" && a.Name != a.Email:
		return a.Name + " (" + a.Email + ")"
	case a.Name != "":
		return a.Name
	case a.Email != "":
		return a.Email
	}
	return "Someone"
}

// Service is the integrations domain (ADR 0017).
type Service struct {
	Store *store.Store
	Audit audit.Recorder
	// PublicURL is how sources reach /hooks/ingest.
	PublicURL string
	// IntegrationKey derives webhook secrets; the receivers hold the same.
	IntegrationKey []byte
	// Sealer encrypts credentials.
	Sealer *Sealer
	// Guard limits what Workbench calls; HTTP, when set, replaces its client
	// (tests).
	Guard Guard
	HTTP  *http.Client
	// Publisher is the ingest queue, where samples go (the receivers and
	// the poller publish to the same one). Without it no sample is sent.
	Publisher ingest.Publisher
	Log       *slog.Logger
	// ConnectReady says whether the Connect way in of a setup run is set
	// up for a provider host (setuprun.go). Nil means it is set up nowhere.
	ConnectReady func(kind, baseURL string) bool
	// GitLabConnect is Workbench's GitLab OAuth application, for the
	// Connect button (connect.go). Nil: setup runs are by hand.
	GitLabConnect *GitLabConnect
	// CrewSecrets stores the token a Connect run makes as a crew secret.
	CrewSecrets CrewSecretWriter
	// SetupBrowser turns on the setup browser way in (browserrun.go). Nil:
	// a host without Connect is set up by hand.
	SetupBrowser *SetupBrowser

	once   sync.Once
	client *http.Client
	// repoRules caches each linked app's parsed routing rules (reporouting.go).
	repoRules repoRulesCache
}

func (s *Service) http() *http.Client {
	s.once.Do(func() {
		s.client = s.HTTP
		if s.client == nil {
			s.client = s.Guard.Client()
		}
	})
	return s.client
}

func (s *Service) log() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.Default()
}

func invalid(f string, a ...any) error { return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(f, a...)) }

func denied(f string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrPermission, fmt.Sprintf(f, a...))
}

// View is an integration as a caller sees it.
type View struct {
	store.Integration
	WebhookURL string
	CanManage  bool
}

func (s *Service) view(i store.Integration, a Actor, roles map[string]string) View {
	return View{Integration: i, WebhookURL: s.WebhookURL(i), CanManage: manages(a, roles, i.CrewID)}
}

// roles maps the crews the actor belongs to onto their highest role there.
func (s *Service) roles(ctx context.Context, a Actor) (map[string]string, error) {
	rows, err := s.Store.MembershipsFor(ctx, a.ID, a.Groups)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, m := range rows {
		if out[m.CrewID] != store.CrewRoleMaint {
			out[m.CrewID] = m.Role
		}
	}
	return out, nil
}

func manages(a Actor, roles map[string]string, crewID string) bool {
	return a.Platform || (crewID != "" && roles[crewID] == store.CrewRoleMaint)
}

func sees(a Actor, roles map[string]string, crewID string) bool {
	return a.Platform || (crewID != "" && roles[crewID] != "")
}

// load returns an integration the actor may see (or manage).
func (s *Service) load(ctx context.Context, a Actor, id string, manage bool) (store.Integration, map[string]string, error) {
	if id == "" {
		return store.Integration{}, nil, invalid("id is required")
	}
	i, err := s.Store.GetIntegration(ctx, id)
	if err != nil {
		return i, nil, err
	}
	roles, err := s.roles(ctx, a)
	if err != nil {
		return i, nil, err
	}
	if !sees(a, roles, i.CrewID) {
		// Not found rather than denied: whether it exists is not theirs to know.
		return i, nil, store.ErrNotFound
	}
	if manage && !manages(a, roles, i.CrewID) {
		return i, nil, denied("only the crew's maintainers and platform engineers manage its integrations")
	}
	return i, roles, nil
}

// checkRouting checks the crew and default bot an actor gives an integration.
// A newly chosen default bot must be active: a draft or paused one would take
// every unclaimed item and then fail to start (ADR 0020 section 1). A default
// bot that is kept may since have been paused; routing says so on each item.
func (s *Service) checkRouting(ctx context.Context, a Actor, roles map[string]string, crewID, bot string, newBot bool) error {
	if crewID == "" {
		if bot != "" {
			return invalid("a default bot needs a crew")
		}
		if !a.Platform {
			return denied("choose one of the crews you maintain")
		}
		return nil
	}
	c, err := s.Store.GetCrew(ctx, crewID)
	if errors.Is(err, store.ErrNotFound) || (err == nil && !sees(a, roles, crewID)) {
		return invalid("there is no crew %s", crewID)
	}
	if err != nil {
		return err
	}
	if c.Archived {
		return invalid("the crew %s is archived", c.Slug)
	}
	if !manages(a, roles, crewID) {
		return denied("only maintainers of crew %s connect integrations to it", c.Slug)
	}
	if bot == "" {
		return nil
	}
	b, err := s.Store.FindBot(ctx, crewID, bot)
	if errors.Is(err, store.ErrNotFound) {
		return invalid("crew %s has no bot named %s", c.Slug, bot)
	}
	if err != nil {
		return err
	}
	if b.Status == store.BotRetired {
		return invalid("the bot %s is retired", bot)
	}
	if newBot && b.Status != store.BotActive {
		return invalid("the bot %s is %s: turn it on first", bot, b.Status)
	}
	return nil
}

func (s *Service) record(ctx context.Context, a Actor, typ string, i store.Integration, summary string, detail map[string]any) {
	if s.Audit == nil {
		return
	}
	if detail == nil {
		detail = map[string]any{}
	}
	detail["integrationId"] = i.ID
	detail["kind"] = i.Kind
	detail["name"] = i.Name
	detail["target"] = i.Target
	if i.CrewID != "" {
		detail["crewId"] = i.CrewID
	}
	s.Audit.Record(ctx, store.AuditEvent{Type: typ, ActorID: a.ID, Surface: a.Surface, Summary: summary, Detail: detail})
}

// Parse reads a pasted URL. It calls nothing and changes nothing.
func (s *Service) Parse(raw, kind string) Parsed { return ParseURL(raw, kind) }

// NewIntegration is what Create needs.
type NewIntegration struct {
	Kind       string
	URL        string
	Name       string
	CrewID     string
	DefaultBot string
	Credential *Credential
	AddWebhook bool
}

func hasToken(c *Credential) bool { return c != nil && strings.TrimSpace(c.Token) != "" }

// Create records an integration and, with a credential, checks access and
// adds the webhook when asked. An integration whose webhook cannot be added
// is still created, in manual mode, saying why.
func (s *Service) Create(ctx context.Context, a Actor, n NewIntegration) (View, Setup, error) {
	if !slices.Contains(Kinds, n.Kind) {
		return View{}, Setup{}, invalid("choose GitLab, Jira, Cloud Monitoring or Grafana")
	}
	p := ParseURL(n.URL, n.Kind)
	if p.Problem != "" {
		return View{}, Setup{}, invalid("%s", p.Problem)
	}
	alert := n.Kind == KindCloudMonitoring || n.Kind == KindGrafana
	if alert && hasToken(n.Credential) {
		return View{}, Setup{}, invalid("%s takes no credential", label(n.Kind))
	}
	name := strings.TrimSpace(n.Name)
	if name == "" {
		name = p.SuggestedName
	}
	if len([]rune(name)) > 200 {
		return View{}, Setup{}, invalid("the name is too long")
	}
	roles, err := s.roles(ctx, a)
	if err != nil {
		return View{}, Setup{}, err
	}
	bot := strings.TrimSpace(n.DefaultBot)
	if err := s.checkRouting(ctx, a, roles, n.CrewID, bot, true); err != nil {
		return View{}, Setup{}, err
	}
	i := store.Integration{ID: store.NewID("int"), Kind: n.Kind, Name: name, BaseURL: p.BaseURL, Target: p.Target, CrewID: n.CrewID,
		DefaultBot: bot, Enabled: true, Status: store.IntegrationWaiting, WebhookMode: store.WebhookManual, CreatedBy: a.ID}
	if !alert {
		i.URL = strings.TrimSpace(n.URL)
	}
	var cred Credential
	if hasToken(n.Credential) {
		cred = Credential{Username: strings.TrimSpace(n.Credential.Username), Token: strings.TrimSpace(n.Credential.Token)}
		if i.Credential, err = s.Sealer.SealCredential(i.ID, cred); err != nil {
			return View{}, Setup{}, err
		}
		i.CredentialHint = cred.Hint()
	}
	if i, err = s.Store.CreateIntegration(ctx, i); err != nil {
		return View{}, Setup{}, err
	}
	switch {
	case i.Credential != nil:
		s.connect(ctx, &i, cred, n.AddWebhook)
	case n.AddWebhook && !alert:
		i.StatusDetail = "No credential was given, so Workbench could not add the webhook: add it by hand from the setup."
	}
	if i.Credential != nil || i.StatusDetail != "" {
		if i, err = s.Store.UpdateIntegration(ctx, i); err != nil {
			return View{}, Setup{}, err
		}
	}
	s.record(ctx, a, EventCreated, i, fmt.Sprintf("Integration %s (%s) created", i.Name, label(i.Kind)),
		map[string]any{"webhookMode": i.WebhookMode, "hasCredential": i.Credential != nil, "defaultBot": i.DefaultBot, "status": i.Status})
	return s.view(i, a, roles), s.setup(i), nil
}

// attention marks an integration as needing a person.
func attention(i *store.Integration, detail string) {
	i.Status, i.StatusDetail = store.IntegrationNeedsAttention, detail
}

// connect checks access with the credential and adds the webhook when
// asked, recording on i what happened.
func (s *Service) connect(ctx context.Context, i *store.Integration, cred Credential, addHook bool) {
	if err := s.Guard.CheckURL(i.BaseURL); err != nil {
		attention(i, fmt.Sprintf("%v. Add the webhook by hand from the setup.", err))
		return
	}
	switch i.Kind {
	case KindGitLab:
		g := s.gitlab(*i, cred)
		if _, err := g.Project(ctx, i.Target); err != nil {
			attention(i, fmt.Sprintf("Workbench could not see project %s in GitLab: %v. Check the token's scope and role, or add the webhook by hand from the setup.", i.Target, err))
			return
		}
		if !addHook {
			return
		}
		id, err := g.AddHook(ctx, i.Target, s.WebhookURL(*i), s.secret(*i))
		if err != nil {
			attention(i, fmt.Sprintf("GitLab did not let Workbench add the webhook (%v); the token needs the Maintainer role. Add it by hand from the setup.", err))
			return
		}
		i.WebhookMode, i.ExternalHookID = store.WebhookAutomatic, id
	case KindJira:
		j := s.jira(*i, cred)
		if _, err := j.Myself(ctx); err != nil {
			attention(i, fmt.Sprintf("Jira did not accept the credential: %v.", err))
			return
		}
		if _, err := j.Project(ctx, i.Target); err != nil {
			attention(i, fmt.Sprintf("Workbench could not see project %s in Jira: %v.", i.Target, err))
			return
		}
		if !addHook {
			return
		}
		id, err := j.CreateWebhook(ctx, "Workbench "+i.Name, s.WebhookURL(*i), i.Target, s.secret(*i))
		if err != nil {
			attention(i, fmt.Sprintf("Jira did not let Workbench add the webhook (%v); only Jira administrators can. A Jira administrator can add it from the setup.", err))
			return
		}
		i.WebhookMode, i.ExternalHookID = store.WebhookAutomatic, id
	}
}

func (s *Service) gitlab(i store.Integration, c Credential) GitLab {
	return GitLab{BaseURL: i.BaseURL, Token: c.Token, HTTP: s.http()}
}

func (s *Service) jira(i store.Integration, c Credential) Jira {
	return Jira{BaseURL: i.BaseURL, Username: c.Username, Token: c.Token, Cloud: c.Username != "" || ParseURL(i.URL, KindJira).Cloud, HTTP: s.http()}
}

// WriteBackAdapter implements writeback.IntegrationAdapters: a GitLab
// integration with a stored credential posts its work items' replies and
// handoff comments with that credential, through the same guarded client
// as its other calls. Other kinds, and an integration without a credential,
// leave it to the server-wide write-back configuration.
func (s *Service) WriteBackAdapter(ctx context.Context, integrationID, source string) (writeback.Adapter, bool, error) {
	i, err := s.Store.GetIntegration(ctx, integrationID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if i.Kind != KindGitLab || source != KindGitLab || i.Credential == nil {
		return nil, false, nil
	}
	c, _, err := s.credential(i)
	if err != nil {
		return nil, false, err
	}
	if err := s.Guard.CheckURL(i.BaseURL); err != nil {
		return nil, false, err
	}
	token := c.Token
	return writeback.GitLab{BaseURL: i.BaseURL, Token: func() (string, error) { return token, nil }, Client: s.http()}, true, nil
}

// WriteBackBinding implements writeback.IntegrationAdapters: what a reply
// to one of the integration's work items may reach (H5). Found is false
// when the integration no longer exists.
func (s *Service) WriteBackBinding(ctx context.Context, integrationID string) (writeback.Binding, error) {
	i, err := s.Store.GetIntegration(ctx, integrationID)
	if errors.Is(err, store.ErrNotFound) {
		return writeback.Binding{}, nil
	}
	if err != nil {
		return writeback.Binding{}, err
	}
	return writeback.Binding{Found: true, Name: i.Name, Kind: i.Kind, BaseURL: i.BaseURL, Target: i.Target}, nil
}

// GitLabCommentAuthor implements ingest.CommentAuthors: it asks GitLab,
// with a GitLab integration's own credential and in its own project, who
// wrote a merge request comment. ok is false when the integration has no
// credential.
func (s *Service) GitLabCommentAuthor(ctx context.Context, integrationID, mergeRequest, note string) (ingest.CommentAuthor, bool, error) {
	i, err := s.Store.GetIntegration(ctx, integrationID)
	if errors.Is(err, store.ErrNotFound) {
		return ingest.CommentAuthor{}, false, nil
	}
	if err != nil {
		return ingest.CommentAuthor{}, false, err
	}
	if i.Kind != KindGitLab || i.Credential == nil {
		return ingest.CommentAuthor{}, false, nil
	}
	c, _, err := s.credential(i)
	if err != nil {
		return ingest.CommentAuthor{}, false, err
	}
	if err := s.Guard.CheckURL(i.BaseURL); err != nil {
		return ingest.CommentAuthor{}, false, err
	}
	a, err := s.gitlab(i, c).CommentAuthor(ctx, i.Target, mergeRequest, note)
	return a, err == nil, err
}

func (s *Service) credential(i store.Integration) (Credential, bool, error) {
	if i.Credential == nil {
		return Credential{}, false, nil
	}
	c, err := s.Sealer.OpenCredential(i.ID, i.Credential)
	return c, err == nil, err
}

// Get returns one integration the actor may see.
func (s *Service) Get(ctx context.Context, a Actor, id string) (View, error) {
	i, roles, err := s.load(ctx, a, id, false)
	if err != nil {
		return View{}, err
	}
	return s.view(i, a, roles), nil
}

// List lists the integrations the actor may see: every one for platform
// engineers, their crews' for everyone else.
func (s *Service) List(ctx context.Context, a Actor, crewID, kind string, p store.Page) ([]View, error) {
	roles, err := s.roles(ctx, a)
	if err != nil {
		return nil, err
	}
	f := store.IntegrationFilter{CrewID: crewID, Kind: kind}
	if !a.Platform {
		f.CrewIDs = []string{}
		for id := range roles {
			f.CrewIDs = append(f.CrewIDs, id)
		}
	}
	list, err := s.Store.ListIntegrations(ctx, f, p)
	if err != nil {
		return nil, err
	}
	out := make([]View, 0, len(list))
	for _, i := range list {
		out = append(out, s.view(i, a, roles))
	}
	return out, nil
}

// Update is the changeable part of an integration.
type Update struct {
	Name       string
	CrewID     string
	DefaultBot string
	Enabled    bool
	// Credential replaces the stored one; nil or an empty token forgets it.
	Credential *Credential
	// HandoffComments turns Triage's comment on each handoff on or off.
	HandoffComments bool
	// LabelFilter replaces the "only issues with these labels" filter;
	// empty routes every issue.
	LabelFilter []string
}

// Limits on the label filter.
const (
	MaxFilterLabels = 20
	MaxLabelLength  = 100
)

// labelFilter cleans a label filter: trimmed, without empties or repeats
// (in any letter case), in the order given.
func labelFilter(in []string) ([]string, error) {
	out := []string{}
	for _, l := range in {
		l = strings.TrimSpace(l)
		if l == "" || slices.ContainsFunc(out, func(o string) bool { return strings.EqualFold(o, l) }) {
			continue
		}
		if len([]rune(l)) > MaxLabelLength {
			return nil, invalid("a label must be under %d characters", MaxLabelLength)
		}
		out = append(out, l)
	}
	if len(out) > MaxFilterLabels {
		return nil, invalid("filter on at most %d labels", MaxFilterLabels)
	}
	return out, nil
}

// Update changes the fields in mask ("name", "crew_id", "default_bot",
// "enabled", "credential", "handoff_comments", "label_filter"). The webhook
// address and secret stay the same. Like every change, only the crew's
// maintainers and platform engineers make it.
func (s *Service) Update(ctx context.Context, a Actor, id string, mask []string, u Update) (View, error) {
	i, roles, err := s.load(ctx, a, id, true)
	if err != nil {
		return View{}, err
	}
	if len(mask) == 0 {
		return View{}, invalid("say which fields to change (update_mask)")
	}
	changed := []string{}
	routing := false
	before := i
	for _, f := range mask {
		switch f {
		case "name":
			name := strings.TrimSpace(u.Name)
			if name == "" || len([]rune(name)) > 200 {
				return View{}, invalid("the name must be 1 to 200 characters")
			}
			i.Name = name
		case "crew_id":
			if i.CrewID != u.CrewID && i.AppID != "" {
				// The app is the crew's (ADR 0021 decision 9); its items
				// must not start going to another crew's bots.
				return View{}, invalid("this integration feeds a linked app that belongs to its crew; archive the app before moving the integration to another crew")
			}
			if i.CrewID != u.CrewID && !slices.Contains(mask, "default_bot") {
				i.DefaultBot = "" // the old crew's bot is not in the new crew
			}
			i.CrewID, routing = u.CrewID, true
		case "default_bot":
			i.DefaultBot, routing = strings.TrimSpace(u.DefaultBot), true
		case "enabled":
			i.Enabled = u.Enabled
		case "handoff_comments":
			i.HandoffComments = u.HandoffComments
		case "label_filter":
			if i.Kind != KindGitLab && i.Kind != KindJira {
				return View{}, invalid("only GitLab and Jira issues can be filtered by label")
			}
			if i.LabelFilter, err = labelFilter(u.LabelFilter); err != nil {
				return View{}, err
			}
		case "credential":
			if i.Kind == KindCloudMonitoring || i.Kind == KindGrafana {
				return View{}, invalid("%s takes no credential", label(i.Kind))
			}
			if hasToken(u.Credential) {
				c := Credential{Username: strings.TrimSpace(u.Credential.Username), Token: strings.TrimSpace(u.Credential.Token)}
				if i.Credential, err = s.Sealer.SealCredential(i.ID, c); err != nil {
					return View{}, err
				}
				i.CredentialHint = c.Hint()
			} else {
				i.Credential, i.CredentialHint = nil, ""
			}
			// A new credential is checked by the next test or poll, not
			// blamed for the old one's trouble.
			if i.Status == store.IntegrationNeedsAttention {
				i.Status, i.StatusDetail = settled(i), ""
			}
		default:
			return View{}, invalid("%s cannot be changed", f)
		}
		changed = append(changed, f)
	}
	if routing {
		newBot := i.DefaultBot != before.DefaultBot || i.CrewID != before.CrewID
		if err := s.checkRouting(ctx, a, roles, i.CrewID, i.DefaultBot, newBot); err != nil {
			return View{}, err
		}
	}
	if i, err = s.Store.UpdateIntegration(ctx, i); err != nil {
		return View{}, err
	}
	s.record(ctx, a, EventUpdated, i, fmt.Sprintf("Integration %s changed: %s", i.Name, strings.Join(changed, ", ")),
		map[string]any{"fields": changed, "enabled": i.Enabled, "defaultBot": i.DefaultBot, "hasCredential": i.Credential != nil,
			"handoffComments": i.HandoffComments, "labelFilter": i.LabelFilter})
	return s.view(i, a, roles), nil
}

// Status details about the credential start with these, so a passing test
// or poll can clear them without hiding a webhook that was never added.
const (
	testFailed = "Test failed: "
	pollFailed = "Looking for missed Jira events failed: "
)

func credentialTrouble(detail string) bool {
	return strings.HasPrefix(detail, testFailed) || strings.HasPrefix(detail, pollFailed)
}

// settled is the status an integration has when nothing needs attention.
func settled(i store.Integration) string {
	if i.LastDeliveryAt.IsZero() {
		return store.IntegrationWaiting
	}
	return store.IntegrationConnected
}

// Rotate issues a new webhook address and secret; the old ones stop at once.
// A webhook Workbench added is updated to match.
func (s *Service) Rotate(ctx context.Context, a Actor, id string) (View, Setup, error) {
	i, roles, err := s.load(ctx, a, id, true)
	if err != nil {
		return View{}, Setup{}, err
	}
	if i, err = s.Store.RotateIntegration(ctx, id); err != nil {
		return View{}, Setup{}, err
	}
	if i.WebhookMode == store.WebhookAutomatic {
		if err := s.updateHook(ctx, i); err != nil {
			i.WebhookMode = store.WebhookManual
			attention(&i, fmt.Sprintf("The webhook Workbench added still has the old address and secret (%v): update it by hand from the setup.", err))
		}
	} else {
		i.Status, i.StatusDetail = store.IntegrationWaiting, "The webhook address and secret changed: paste the new ones at the source."
	}
	if i, err = s.Store.UpdateIntegration(ctx, i); err != nil {
		return View{}, Setup{}, err
	}
	s.record(ctx, a, EventRotated, i, fmt.Sprintf("Webhook secret of integration %s rotated", i.Name),
		map[string]any{"generation": i.Generation, "webhookMode": i.WebhookMode})
	return s.view(i, a, roles), s.setup(i), nil
}

func (s *Service) updateHook(ctx context.Context, i store.Integration) error {
	c, ok, err := s.credential(i)
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("no credential is stored")
	}
	if err := s.Guard.CheckURL(i.BaseURL); err != nil {
		return err
	}
	switch i.Kind {
	case KindGitLab:
		return s.gitlab(i, c).UpdateHook(ctx, i.Target, i.ExternalHookID, s.WebhookURL(i), s.secret(i))
	case KindJira:
		return s.jira(i, c).UpdateWebhook(ctx, i.ExternalHookID, "Workbench "+i.Name, s.WebhookURL(i), i.Target, s.secret(i))
	}
	return nil
}

// GetSetup shows the webhook address and secret again, to managers, and
// records that it was shown.
func (s *Service) GetSetup(ctx context.Context, a Actor, id string) (Setup, error) {
	i, _, err := s.load(ctx, a, id, true)
	if err != nil {
		return Setup{}, err
	}
	s.record(ctx, a, EventSecretShown, i, fmt.Sprintf("Webhook secret of integration %s shown", i.Name), map[string]any{"generation": i.Generation})
	return s.setup(i), nil
}

// Check states: how one check of a test ended, and the test as a whole.
const (
	CheckPassed  = "passed"
	CheckFailed  = "failed"
	CheckSkipped = "skipped"
)

// Check is one check of a test, for a person.
type Check struct {
	State   string
	Message string
}

// TestResult is what a test found. A skipped check does not apply (no
// token: manual setup) and is not a failure.
type TestResult struct {
	Checks []Check
	// Skipped says why, when every check was skipped: "no token: manual
	// setup".
	Skipped string
}

// Outcome is failed if any check failed, passed if none failed and one
// passed, and skipped if every check was skipped.
func (r TestResult) Outcome() string {
	out := CheckSkipped
	for _, c := range r.Checks {
		switch c.State {
		case CheckFailed:
			return CheckFailed
		case CheckPassed:
			out = CheckPassed
		}
	}
	return out
}

// OK says no check failed.
func (r TestResult) OK() bool { return r.Outcome() != CheckFailed }

// Lines are the checks' messages.
func (r TestResult) Lines() []string {
	out := make([]string, 0, len(r.Checks))
	for _, c := range r.Checks {
		out = append(out, c.Message)
	}
	return out
}

func (r *TestResult) add(state, f string, a ...any) {
	r.Checks = append(r.Checks, Check{State: state, Message: fmt.Sprintf(f, a...)})
}

// lastFailure is the message of the last failed check.
func (r TestResult) lastFailure() string {
	for i := len(r.Checks) - 1; i >= 0; i-- {
		if r.Checks[i].State == CheckFailed {
			return r.Checks[i].Message
		}
	}
	return ""
}

// Test checks the stored credential against the source and, where the
// source can, asks it to send a test delivery. Without a credential the
// checks are skipped, not failed: manual setup is supported.
func (s *Service) Test(ctx context.Context, a Actor, id string) (TestResult, View, error) {
	i, roles, err := s.load(ctx, a, id, true)
	if err != nil {
		return TestResult{}, View{}, err
	}
	r := s.test(ctx, i)
	ok := r.OK()
	switch {
	case ok && r.Outcome() == CheckPassed && i.Status == store.IntegrationNeedsAttention &&
		(i.WebhookMode == store.WebhookAutomatic || credentialTrouble(i.StatusDetail)):
		i.Status, i.StatusDetail = settled(i), ""
	case !ok && i.Credential != nil:
		attention(&i, testFailed+r.lastFailure())
	}
	if i, err = s.Store.UpdateIntegration(ctx, i); err != nil {
		return TestResult{}, View{}, err
	}
	outcome := r.Outcome()
	said := outcome
	if outcome == CheckSkipped && r.Skipped != "" {
		said = fmt.Sprintf("%s (%s)", outcome, r.Skipped)
	}
	checks := make([]map[string]any, 0, len(r.Checks))
	for _, c := range r.Checks {
		checks = append(checks, map[string]any{"state": c.State, "message": c.Message})
	}
	s.record(ctx, a, EventTested, i, fmt.Sprintf("Integration %s tested: %s", i.Name, said),
		map[string]any{"ok": ok, "outcome": outcome, "results": r.Lines(), "checks": checks})
	return r, s.view(i, a, roles), nil
}

func (s *Service) test(ctx context.Context, i store.Integration) TestResult {
	var r TestResult
	if i.Kind == KindCloudMonitoring || i.Kind == KindGrafana {
		r.Skipped = "no credential for " + label(i.Kind)
		r.add(CheckSkipped, "Credential checks skipped: Workbench holds no credential for %s. Send a test from %s itself, or send a sample event.",
			label(i.Kind), label(i.Kind))
		return r
	}
	c, ok, err := s.credential(i)
	if err != nil {
		r.add(CheckFailed, "The stored credential cannot be read: replace it.")
		return r
	}
	if !ok {
		r.Skipped = "no token: manual setup"
		r.add(CheckSkipped, "Token checks skipped (no token: manual setup). The status turns Connected when the first delivery arrives; send a sample event to try the rest of the path.")
		return r
	}
	if err := s.Guard.CheckURL(i.BaseURL); err != nil {
		r.add(CheckFailed, "%s", err.Error())
		return r
	}
	switch i.Kind {
	case KindGitLab:
		g := s.gitlab(i, c)
		p, err := g.Project(ctx, i.Target)
		if err != nil {
			r.add(CheckFailed, "GitLab project %s is not visible to the token: %v", i.Target, err)
			return r
		}
		r.add(CheckPassed, "Project %s is visible", p.PathWithNamespace)
		if i.WebhookMode != store.WebhookAutomatic || i.ExternalHookID == "" {
			r.add(CheckSkipped, "Test delivery skipped: the webhook was added by hand. Use Test in GitLab's webhook settings, or send a sample event.")
			break
		}
		if err := g.TestHook(ctx, i.Target, i.ExternalHookID); err != nil {
			r.add(CheckFailed, "GitLab could not send a test pipeline event (%v); it needs at least one pipeline in the project", err)
			return r
		}
		r.add(CheckPassed, "GitLab sent a test pipeline event")
	case KindJira:
		j := s.jira(i, c)
		me, err := j.Myself(ctx)
		if err != nil {
			r.add(CheckFailed, "Jira did not accept the credential: %v", err)
			return r
		}
		r.add(CheckPassed, "Signed in to Jira as %s", me)
		name, err := j.Project(ctx, i.Target)
		if err != nil {
			r.add(CheckFailed, "Project %s is not visible: %v", i.Target, err)
			return r
		}
		r.add(CheckPassed, "Project %s (%s) is visible", i.Target, name)
	}
	return r
}

// Delete stops accepting the integration's deliveries, removes a webhook
// Workbench added (best effort) and forgets the credential. Work items it
// brought in stay.
func (s *Service) Delete(ctx context.Context, a Actor, id string) error {
	i, _, err := s.load(ctx, a, id, true)
	if err != nil {
		return err
	}
	removed, note := false, ""
	if i.ExternalHookID != "" {
		if err := s.removeHook(ctx, i); err != nil {
			note = err.Error()
			s.log().WarnContext(ctx, "remove an integration's webhook", "integration", i.ID, "error", err)
		} else {
			removed = true
		}
	}
	if err := s.Store.DeleteIntegration(ctx, id); err != nil {
		return err
	}
	detail := map[string]any{"hookRemoved": removed}
	if note != "" {
		detail["hookError"] = note
	}
	s.record(ctx, a, EventDeleted, i, fmt.Sprintf("Integration %s deleted", i.Name), detail)
	return nil
}

func (s *Service) removeHook(ctx context.Context, i store.Integration) error {
	c, ok, err := s.credential(i)
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("no credential is stored; remove the webhook at the source by hand")
	}
	if err := s.Guard.CheckURL(i.BaseURL); err != nil {
		return err
	}
	switch i.Kind {
	case KindGitLab:
		return s.gitlab(i, c).DeleteHook(ctx, i.Target, i.ExternalHookID)
	case KindJira:
		return s.jira(i, c).DeleteWebhook(ctx, i.ExternalHookID)
	}
	return nil
}
