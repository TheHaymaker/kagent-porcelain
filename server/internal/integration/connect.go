package integration

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// The Connect button (ADR 0022). A crew maintainer presses Start on the
// Setup card and signs in to GitLab with Workbench's OAuth application.
// With that sign-in the server, not a model, makes the project token the
// run's plan names, connects the project with it, adds the webhook, stores
// the token as the crew's secret and revokes the sign-in. The token goes
// from GitLab's answer straight into sealed storage: it never reaches the
// chat, a model, a log or the run.

// GitLabConnect is Workbench's OAuth application on one GitLab host.
type GitLabConnect struct {
	// BaseURL is the GitLab host, e.g. https://gitlab.com.
	BaseURL      string
	ClientID     string
	ClientSecret string
	// RedirectURL is the web app's callback page, registered with the
	// application: <publicUrl>/integrations/setup/gitlab/callback.
	RedirectURL string
}

// CallbackPath is the web app's page GitLab sends the person back to.
const CallbackPath = "/integrations/setup/gitlab/callback"

// CrewSecretWriter stores a value as one of a crew's secrets under name or,
// if that is taken, the first free name-2 … name-9, and returns the name it
// used. It seals the value and audits names only.
type CrewSecretWriter interface {
	StoreSetupSecret(ctx context.Context, crewID, name, purpose, value, by, surface string) (string, error)
}

// signInTime is how long the person has to finish signing in to GitLab.
const signInTime = 10 * time.Minute

// MaintainerLevel is GitLab's Maintainer access level: making a project
// token and adding a webhook both need it.
const MaintainerLevel = 40

// tokenLevels are the access levels a plan may give its token.
var tokenLevels = map[string]int{"guest": 10, "reporter": 20, "developer": 30}

func sameBase(a, b string) bool {
	return strings.EqualFold(strings.TrimRight(a, "/"), strings.TrimRight(b, "/"))
}

// gitlabApp returns the OAuth application for a host, if Workbench has one.
func (s *Service) gitlabApp(baseURL string) (*GitLabConnect, bool) {
	app := s.GitLabConnect
	if app == nil || app.ClientID == "" || app.ClientSecret == "" || app.RedirectURL == "" || s.CrewSecrets == nil || s.Sealer == nil {
		return nil, false
	}
	return app, sameBase(app.BaseURL, baseURL)
}

func verifierSealID(runID string) string { return "setup-oauth/" + runID }

func randomToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func stateHash(state string) []byte {
	h := sha256.Sum256([]byte(state))
	return h[:]
}

func setStep(run *store.IntegrationSetup, key, state, note string) {
	for i := range run.Steps {
		if run.Steps[i].Key == key {
			run.Steps[i].State, run.Steps[i].Note = state, note
		}
	}
}

// signInPending says whether the run waits for its starter to come back
// from GitLab.
func signInPending(run store.IntegrationSetup) bool {
	return run.Status == store.SetupStarted && len(run.OAuthStateHash) > 0
}

// StartSetupConnect starts a Connect run, or signs in again for one the
// same person started, and returns the GitLab address to send them to.
// Only a maintainer of the crew may start one.
func (s *Service) StartSetupConnect(ctx context.Context, a Actor, id string) (SetupView, string, error) {
	run, roles, crew, err := s.loadSetup(ctx, a, id)
	if err != nil {
		return SetupView{}, "", err
	}
	if !manages(a, roles, run.CrewID) {
		return SetupView{}, "", denied("only a maintainer of the crew can start this setup")
	}
	if run.WayIn != store.WayInConnect {
		return SetupView{}, "", invalid("this setup is done by hand: add %s on the Integrations page", run.Target)
	}
	app, ok := s.gitlabApp(run.BaseURL)
	if !ok {
		return SetupView{}, "", invalid("the Connect button isn't set up for %s yet: add %s on the Integrations page", run.BaseURL, run.Target)
	}
	if crew.Archived {
		return SetupView{}, "", invalid("the crew %s is archived", crew.Slug)
	}
	from := run.Status
	switch {
	case run.Status == store.SetupOffered:
		run.StartedBy, run.StartedAt = a.ID, time.Now()
		run.Steps = planSteps(run.WayIn, run.Target)
	case signInPending(run) && run.StartedBy == a.ID:
		// They closed the GitLab window, or it timed out: sign in again.
	case run.Status == store.SetupStarted:
		return SetupView{}, "", invalid("this setup is already under way")
	default:
		return SetupView{}, "", invalid("this setup has already %s", run.Status)
	}
	random, err := randomToken()
	if err != nil {
		return SetupView{}, "", err
	}
	verifier, err := randomToken()
	if err != nil {
		return SetupView{}, "", err
	}
	state := run.ID + "." + random
	sealed, err := s.Sealer.Seal(verifierSealID(run.ID), []byte(verifier))
	if err != nil {
		return SetupView{}, "", err
	}
	run.Status, run.Detail = store.SetupStarted, ""
	run.OAuthStateHash, run.OAuthVerifier, run.OAuthExpiresAt = stateHash(state), sealed, time.Now().Add(signInTime)
	setStep(&run, StepSignIn, store.StepRunning, "Waiting for you to sign in to GitLab and allow Workbench.")
	if run, err = s.Store.UpdateIntegrationSetup(ctx, run, from); err != nil {
		if errors.Is(err, store.ErrConflict) {
			return SetupView{}, "", invalid("this setup moved on while you were looking: reload it")
		}
		return SetupView{}, "", err
	}
	if from == store.SetupOffered {
		s.recordSetup(ctx, a, EventSetupStarted, run, fmt.Sprintf("Setup started for %s", run.Target),
			map[string]any{"tokenName": run.TokenName, "tokenRole": run.TokenRole, "tokenScopes": run.TokenScopes, "tokenDays": run.TokenDays})
	}
	challenge := sha256.Sum256([]byte(verifier))
	q := url.Values{
		"client_id":             {app.ClientID},
		"redirect_uri":          {app.RedirectURL},
		"response_type":         {"code"},
		"state":                 {state},
		"scope":                 {"api"},
		"code_challenge":        {base64.RawURLEncoding.EncodeToString(challenge[:])},
		"code_challenge_method": {"S256"},
	}
	return s.setupView(run, a, roles, crew), strings.TrimRight(app.BaseURL, "/") + "/oauth/authorize?" + q.Encode(), nil
}

// expireSignIn puts a run whose sign-in ran out back to offered, so it
// can be started again. Nothing was made.
func (s *Service) expireSignIn(ctx context.Context, run store.IntegrationSetup) (store.IntegrationSetup, error) {
	if !signInPending(run) || time.Now().Before(run.OAuthExpiresAt) {
		return run, nil
	}
	back := run
	back.Status, back.StartedBy, back.StartedAt = store.SetupOffered, "", time.Time{}
	back.OAuthStateHash, back.OAuthVerifier, back.OAuthExpiresAt = nil, nil, time.Time{}
	back.Steps = planSteps(run.WayIn, run.Target)
	back.Detail = "The last GitLab sign-in wasn't finished, so nothing was made. Press Start to try again."
	updated, err := s.Store.UpdateIntegrationSetup(ctx, back, store.SetupStarted)
	if errors.Is(err, store.ErrConflict) {
		return s.Store.GetIntegrationSetup(ctx, run.ID)
	}
	return updated, err
}

// CompleteSetupConnect is the person coming back from GitLab with the
// state Workbench gave them and either a code or GitLab's error. Only the
// person who pressed Start may complete it, and each state works once.
func (s *Service) CompleteSetupConnect(ctx context.Context, a Actor, state, code, providerError string) (SetupView, error) {
	id, _, ok := strings.Cut(state, ".")
	if !ok || id == "" {
		return SetupView{}, invalid("this sign-in wasn't started from a Workbench setup")
	}
	run, roles, crew, err := s.loadSetup(ctx, a, id)
	if err != nil {
		return SetupView{}, err
	}
	if run.Status != store.SetupStarted {
		// Already done (a reload of the page): show how it went.
		return s.setupView(run, a, roles, crew), nil
	}
	if run.StartedBy != a.ID {
		return SetupView{}, denied("only the person who pressed Start can finish this sign-in")
	}
	app, ok := s.gitlabApp(run.BaseURL)
	if !ok {
		return SetupView{}, invalid("the Connect button isn't set up for %s any more", run.BaseURL)
	}
	claimed, err := s.Store.ClaimIntegrationSetupSignIn(ctx, id, stateHash(state))
	if errors.Is(err, store.ErrNotFound) {
		return SetupView{}, invalid("this sign-in has run out or was already used: press Start on the setup again")
	}
	if err != nil {
		return SetupView{}, err
	}
	verifier, err := s.Sealer.Open(verifierSealID(id), claimed.OAuthVerifier)
	claimed.OAuthVerifier = nil
	switch {
	case err != nil:
		return s.failRun(ctx, a, roles, crew, claimed, StepSignIn, "Workbench couldn't finish the sign-in. Nothing was made; press Start to try again.")
	case providerError != "":
		return s.failRun(ctx, a, roles, crew, claimed, StepSignIn, "You didn't allow Workbench in GitLab, so nothing was made.")
	case code == "":
		return s.failRun(ctx, a, roles, crew, claimed, StepSignIn, "GitLab didn't send Workbench back a sign-in, so nothing was made.")
	}
	return s.runConnect(ctx, a, roles, crew, claimed, app, code, string(verifier))
}

// failRun ends a run at a step, with what a person should know.
func (s *Service) failRun(ctx context.Context, a Actor, roles map[string]string, crew store.Crew, run store.IntegrationSetup, step, note string) (SetupView, error) {
	setStep(&run, step, store.StepFailed, note)
	for i := range run.Steps {
		if run.Steps[i].State == store.StepPending || run.Steps[i].State == store.StepRunning {
			run.Steps[i].State = store.StepSkipped
		}
	}
	run.Status, run.Detail = store.SetupFailed, note
	run.OAuthStateHash, run.OAuthVerifier, run.OAuthExpiresAt = nil, nil, time.Time{}
	saved, err := s.Store.UpdateIntegrationSetup(ctx, run, store.SetupStarted)
	if errors.Is(err, store.ErrConflict) {
		if saved, err = s.Store.GetIntegrationSetup(ctx, run.ID); err != nil {
			return SetupView{}, err
		}
		return s.setupView(saved, a, roles, crew), nil
	}
	if err != nil {
		return SetupView{}, err
	}
	s.recordSetup(ctx, a, EventSetupFailed, saved, fmt.Sprintf("Setup failed for %s", saved.Target), map[string]any{"step": step})
	return s.setupView(saved, a, roles, crew), nil
}

// progress saves a run part way through. A run cancelled meanwhile gives
// ErrConflict.
func (s *Service) progress(ctx context.Context, run *store.IntegrationSetup) error {
	saved, err := s.Store.UpdateIntegrationSetup(ctx, *run, store.SetupStarted)
	if err == nil {
		*run = saved
	}
	return err
}

func (s *Service) runConnect(ctx context.Context, a Actor, roles map[string]string, crew store.Crew, run store.IntegrationSetup,
	app *GitLabConnect, code, verifier string) (SetupView, error) {
	hc := s.http()
	signIn, err := app.exchange(ctx, hc, code, verifier)
	if err != nil {
		return s.failRun(ctx, a, roles, crew, run, StepSignIn, fmt.Sprintf("GitLab didn't accept the sign-in (%v). Nothing was made; press Start to try again.", err))
	}
	// The sign-in is only for this run: revoke it however the run ends.
	defer func() {
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		defer cancel()
		if err := app.revoke(rctx, hc, signIn); err != nil {
			s.log().WarnContext(rctx, "revoking the GitLab sign-in of a setup failed", "setup", run.ID, "error", firstLineOf(err))
		}
	}()
	me := GitLab{BaseURL: run.BaseURL, Token: signIn, Bearer: true, HTTP: hc}
	setStep(&run, StepSignIn, store.StepDone, "")
	setStep(&run, StepToken, store.StepRunning, "")
	if err := s.progress(ctx, &run); err != nil {
		return s.stopped(ctx, a, roles, crew, run, err)
	}

	level, err := me.ProjectAccess(ctx, run.Target)
	if err != nil {
		return s.failRun(ctx, a, roles, crew, run, StepToken, fmt.Sprintf("Workbench couldn't see %s with your GitLab sign-in (%v). Nothing was made.", run.Target, err))
	}
	if level < MaintainerLevel {
		return s.failRun(ctx, a, roles, crew, run, StepToken, fmt.Sprintf(
			"Your role on %s is %s, and making a project token and adding a webhook need Maintainer. Nothing was made. "+
				"A maintainer of the project can press Start, or someone can add it by hand on the Integrations page.", run.Target, GitLabRole(level)))
	}
	expires := time.Now().UTC().AddDate(0, 0, run.TokenDays)
	pat, err := me.CreateProjectToken(ctx, run.Target, NewProjectToken{Name: run.TokenName, Scopes: run.TokenScopes,
		AccessLevel: tokenLevels[run.TokenRole], ExpiresAt: expires.Format(time.DateOnly),
		Description: "Made by Workbench for crew " + crew.Slug + "'s bots."})
	if err != nil {
		note := fmt.Sprintf("GitLab didn't make the project token (%v). Nothing was made.", err)
		if sameBase(run.BaseURL, "https://gitlab.com") {
			note += " On GitLab.com, project tokens need the Premium or Ultimate plan."
		}
		return s.failRun(ctx, a, roles, crew, run, StepToken, note)
	}
	run.ProviderTokenID = strconv.FormatInt(pat.ID, 10)
	if t, err := time.Parse(time.DateOnly, pat.ExpiresAt); err == nil {
		run.ProviderTokenExpires = t
	} else {
		run.ProviderTokenExpires = expires
	}
	s.recordSetup(ctx, a, EventSetupTokenCreated, run, fmt.Sprintf("Project token %s made for %s", run.TokenName, run.Target),
		map[string]any{"tokenName": run.TokenName, "tokenId": run.ProviderTokenID, "tokenRole": run.TokenRole, "tokenScopes": run.TokenScopes,
			"expiresOn": run.ProviderTokenExpires.Format(time.DateOnly), "hint": Credential{Token: pat.Token}.Hint()})
	// Until the integration holds it, an unused token is revoked.
	revokeToken := func(why string) {
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		defer cancel()
		if err := me.RevokeProjectToken(rctx, run.Target, run.ProviderTokenID); err != nil {
			s.log().WarnContext(rctx, "revoking an unused setup token failed", "setup", run.ID, "why", why, "error", firstLineOf(err))
		}
	}
	setStep(&run, StepToken, store.StepDone, "")
	setStep(&run, StepIntegration, store.StepRunning, "")
	if err := s.progress(ctx, &run); err != nil {
		revokeToken("run stopped")
		return s.stopped(ctx, a, roles, crew, run, err)
	}

	// The webhook is added with the person's own sign-in: the project token
	// is a Developer's, and GitLab lets only maintainers add webhooks.
	return s.connectWithToken(ctx, a, roles, crew, run, pat.Token, revokeToken, func(ctx context.Context, i store.Integration) (store.Integration, string, string) {
		hookID, err := me.AddHook(ctx, i.Target, s.WebhookURL(i), s.secret(i))
		if err != nil {
			return i, store.StepFailed, fmt.Sprintf("GitLab didn't let Workbench add the webhook (%v). Add it by hand from the integration's setup.", err)
		}
		i.WebhookMode, i.ExternalHookID = store.WebhookAutomatic, hookID
		saved, err := s.Store.UpdateIntegration(ctx, i)
		if err != nil {
			return i, store.StepFailed, "The webhook was added in GitLab, but Workbench couldn't note it. Check the integration's setup."
		}
		if err := me.TestHook(ctx, saved.Target, hookID); err != nil {
			return saved, store.StepDone, fmt.Sprintf("Added. GitLab didn't send the test event (%v); the first real event will show it works.", err)
		}
		return saved, store.StepDone, "Added, and GitLab sent a test event."
	})
}

// hookAdder adds the run's webhook for an integration and says how it went:
// the integration as now saved, the webhook step's state and its note.
type hookAdder func(ctx context.Context, i store.Integration) (store.Integration, string, string)

// connectWithToken carries a run on from a token that matches its plan: it
// connects the project with the token, adds the webhook, stores the token
// as the crew's secret and finishes the run. revokeToken is called if the
// project can't be connected, so an unused token doesn't linger.
func (s *Service) connectWithToken(ctx context.Context, a Actor, roles map[string]string, crew store.Crew, run store.IntegrationSetup,
	token string, revokeToken func(why string), addHook hookAdder) (SetupView, error) {
	v, _, err := s.Create(ctx, a, NewIntegration{Kind: run.Kind, URL: run.URL, CrewID: run.CrewID, Credential: &Credential{Token: token}})
	if err != nil {
		revokeToken("integration not created")
		return s.failRun(ctx, a, roles, crew, run, StepIntegration, fmt.Sprintf("Workbench couldn't connect %s (%s). The token it made was revoked.", run.Target, firstLineOf(err)))
	}
	run.IntegrationID = v.ID
	if v.Status == store.IntegrationNeedsAttention {
		setStep(&run, StepIntegration, store.StepFailed, "Connected, but it needs a look: "+v.StatusDetail)
	} else {
		setStep(&run, StepIntegration, store.StepDone, "")
	}

	i := v.Integration
	setStep(&run, StepWebhook, store.StepRunning, "")
	if err := s.progress(ctx, &run); err != nil {
		// The integration exists whatever the run says.
		return s.stopped(ctx, a, roles, crew, run, err)
	}
	_, hookState, hookNote := addHook(ctx, i)
	setStep(&run, StepWebhook, hookState, hookNote)

	setStep(&run, StepSecret, store.StepRunning, "")
	stored, err := s.CrewSecrets.StoreSetupSecret(ctx, run.CrewID, run.SecretName,
		fmt.Sprintf("GitLab project token for %s, made by setup (expires %s)", run.Target, run.ProviderTokenExpires.Format(time.DateOnly)),
		token, a.ID, a.Surface)
	if err != nil {
		setStep(&run, StepSecret, store.StepFailed, fmt.Sprintf("Workbench couldn't store the token for the crew's bots (%s). The project is connected; the bots that need it can't use it yet.", firstLineOf(err)))
	} else {
		run.StoredSecretName = stored
		setStep(&run, StepSecret, store.StepDone, "Stored as the crew secret "+stored+".")
		s.recordSetup(ctx, a, EventSetupSecretStored, run, fmt.Sprintf("Crew secret %s stored for %s", stored, run.Target), map[string]any{"secret": stored})
	}

	run.Status = store.SetupFinished
	var trouble []string
	for _, st := range run.Steps {
		if st.State == store.StepFailed {
			trouble = append(trouble, st.Label)
		}
	}
	if len(trouble) > 0 {
		run.Detail = "Connected, but these steps need a look: " + strings.Join(trouble, "; ") + "."
	}
	saved, err := s.Store.UpdateIntegrationSetup(ctx, run, store.SetupStarted)
	if err != nil {
		// The integration and secret exist whatever the run says.
		return s.stopped(ctx, a, roles, crew, run, err)
	}
	s.recordSetup(ctx, a, EventSetupFinished, saved, fmt.Sprintf("Setup finished for %s", saved.Target),
		map[string]any{"integrationId": saved.IntegrationID, "wayIn": saved.WayIn, "secret": saved.StoredSecretName})
	return s.setupView(saved, a, roles, crew), nil
}

// stopped answers when a run could not be saved part way, usually because
// someone cancelled it: show the run as it now stands.
func (s *Service) stopped(ctx context.Context, a Actor, roles map[string]string, crew store.Crew, run store.IntegrationSetup, err error) (SetupView, error) {
	if !errors.Is(err, store.ErrConflict) {
		return SetupView{}, err
	}
	now, gerr := s.Store.GetIntegrationSetup(ctx, run.ID)
	if gerr != nil {
		return SetupView{}, gerr
	}
	return s.setupView(now, a, roles, crew), nil
}

func firstLineOf(err error) string {
	m, _, _ := strings.Cut(err.Error(), "\n")
	return m
}

// exchange trades the code for the person's OAuth access token.
func (app *GitLabConnect) exchange(ctx context.Context, hc *http.Client, code, verifier string) (string, error) {
	var out struct {
		AccessToken string `json:"access_token"`
	}
	err := postForm(ctx, hc, strings.TrimRight(app.BaseURL, "/")+"/oauth/token", url.Values{
		"client_id":     {app.ClientID},
		"client_secret": {app.ClientSecret},
		"code":          {code},
		"grant_type":    {"authorization_code"},
		"redirect_uri":  {app.RedirectURL},
		"code_verifier": {verifier},
	}, &out)
	if err != nil {
		return "", err
	}
	if out.AccessToken == "" {
		return "", errors.New("GitLab sent no access token")
	}
	return out.AccessToken, nil
}

// revoke ends the person's OAuth sign-in.
func (app *GitLabConnect) revoke(ctx context.Context, hc *http.Client, token string) error {
	return postForm(ctx, hc, strings.TrimRight(app.BaseURL, "/")+"/oauth/revoke", url.Values{
		"client_id":     {app.ClientID},
		"client_secret": {app.ClientSecret},
		"token":         {token},
	}, nil)
}

// postForm sends a form and decodes a JSON answer. Its errors never hold
// the form's values.
func postForm(ctx context.Context, hc *http.Client, u string, form url.Values, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := hc.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			return ue.Err
		}
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode/100 != 2 {
		return &SourceError{Status: resp.StatusCode, Message: errorMessage(b)}
	}
	if out != nil {
		if err := json.Unmarshal(b, out); err != nil {
			return fmt.Errorf("unreadable answer from GitLab: %w", err)
		}
	}
	return nil
}

// NewProjectToken is the project access token Workbench asks GitLab for.
type NewProjectToken struct {
	Name        string   `json:"name"`
	Description string   `json:"description,omitempty"`
	Scopes      []string `json:"scopes"`
	AccessLevel int      `json:"access_level"`
	ExpiresAt   string   `json:"expires_at"`
}

// ProjectToken is GitLab's answer: Token is the only time GitLab shows it.
type ProjectToken struct {
	ID        int64  `json:"id"`
	Token     string `json:"token"`
	ExpiresAt string `json:"expires_at"`
}

// CreateProjectToken makes a project access token.
func (g GitLab) CreateProjectToken(ctx context.Context, project string, t NewProjectToken) (ProjectToken, error) {
	var out ProjectToken
	if err := g.do(ctx, http.MethodPost, projectRef(project)+"/access_tokens", t, &out); err != nil {
		return out, err
	}
	if out.ID == 0 || out.Token == "" {
		return out, errors.New("GitLab did not send the token back")
	}
	return out, nil
}

// RevokeProjectToken revokes a project access token; one already gone is
// not an error.
func (g GitLab) RevokeProjectToken(ctx context.Context, project, tokenID string) error {
	err := g.do(ctx, http.MethodDelete, projectRef(project)+"/access_tokens/"+url.PathEscape(tokenID), nil, nil)
	if se, ok := err.(*SourceError); ok && se.Status == http.StatusNotFound {
		return nil
	}
	return err
}
