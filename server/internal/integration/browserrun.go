package integration

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// The setup browser (ADR 0022, phase 2). Where Workbench has no OAuth
// application on a GitLab host, a crew maintainer presses Start and
// Workbench starts a Chromium pod for the run. The Setup card streams it.
// The person signs in there themselves; Workbench's recipes, not a model,
// fill GitLab's project token form with the run's plan, and the person
// checks it and presses Create. The browser spots the new token, keeps it
// masked on screen and hands it to the server once. The server checks it
// against the plan with GitLab's API, connects the project, has the
// browser fill the webhook form for the person to add, stores the token
// as the crew's secret and removes the pod. The token never reaches the
// chat, a model, a log or the run.

// Audit event types of the setup browser. They carry names and IDs only.
const (
	EventSetupBrowserStarted = "integration_setup.browser_started"
	EventSetupControlTaken   = "integration_setup.control_taken"
	EventSetupControlGiven   = "integration_setup.control_returned"
)

// SetupBrowser turns on the browser way in.
type SetupBrowser struct {
	Pods BrowserPods
	// SignInHosts are hosts besides GitLab's own that a person's sign-in may
	// pass through: their company's single sign-on, for one.
	SignInHosts []string
	// Client, when set, replaces how the server reaches a browser (tests).
	Client func(addr, key string) BrowserClient

	// For tests; zero means the defaults below.
	Poll      time.Duration
	ReadyWait time.Duration
	Lease     time.Duration
	Lifetime  time.Duration

	mu     sync.Mutex
	cached map[string]cachedBrowser
}

const (
	defaultBrowserPoll      = time.Second
	defaultBrowserReadyWait = 3 * time.Minute
	defaultBrowserLease     = 90 * time.Second
	// defaultBrowserLifetime bounds a whole run; the pod's own limit is an
	// hour.
	defaultBrowserLifetime = 65 * time.Minute
	// tokenWait and hookWait are how long a person has to press Create and
	// Add webhook (the browser itself gives up after 15 idle minutes).
	tokenWait = 30 * time.Minute
	hookWait  = 15 * time.Minute
	// browserCacheTime is how long the address and key of a run's browser
	// are reused for the person's input before they are looked up again.
	browserCacheTime = 5 * time.Second
)

func or[T comparable](v, d T) T {
	var zero T
	if v == zero {
		return d
	}
	return v
}

// gitlabStaticHosts are the hosts GitLab.com loads its pages from:
// its assets, and the Cloudflare check it puts in front of sign-in.
var gitlabStaticHosts = []string{"*.gitlab-static.net", "challenges.cloudflare.com", "*.challenges.cloudflare.com"}

// googleSignInHosts are the hosts GitLab.com's "Sign in with Google" goes
// through: Google's sign-in page and the files it loads. Other requests
// Google's page makes (its own analytics, profile pictures) are refused
// quietly; the sign-in doesn't need them.
var googleSignInHosts = []string{"accounts.google.com", "ssl.gstatic.com", "www.gstatic.com", "fonts.gstatic.com", "fonts.googleapis.com"}

func (s *Service) browserReady(kind string) bool {
	b := s.SetupBrowser
	return kind == KindGitLab && b != nil && b.Pods != nil && s.CrewSecrets != nil && s.Sealer != nil
}

func browserKeySealID(runID string) string { return "setup-browser/" + runID }

// browserHosts are the only hosts a run's browser may load.
func (s *Service) browserHosts(baseURL string) ([]string, error) {
	u, err := url.Parse(baseURL)
	if err != nil || u.Hostname() == "" {
		return nil, invalid("%s is not a GitLab address", baseURL)
	}
	hosts := []string{strings.ToLower(u.Hostname())}
	if hosts[0] == "gitlab.com" {
		hosts = append(hosts, gitlabStaticHosts...)
		hosts = append(hosts, googleSignInHosts...)
	}
	for _, h := range s.SetupBrowser.SignInHosts {
		if !slices.Contains(hosts, h) {
			hosts = append(hosts, h)
		}
	}
	return hosts, nil
}

// StartSetupBrowser starts a browser run: only a maintainer of the crew may.
func (s *Service) StartSetupBrowser(ctx context.Context, a Actor, id string) (SetupView, error) {
	run, roles, crew, err := s.loadSetup(ctx, a, id)
	if err != nil {
		return SetupView{}, err
	}
	if !manages(a, roles, run.CrewID) {
		return SetupView{}, denied("only a maintainer of the crew can start this setup")
	}
	if run.WayIn != store.WayInBrowser {
		return SetupView{}, invalid("this setup doesn't use the setup browser")
	}
	if !s.browserReady(run.Kind) {
		return SetupView{}, invalid("the setup browser isn't turned on: add %s on the Integrations page", run.Target)
	}
	if crew.Archived {
		return SetupView{}, invalid("the crew %s is archived", crew.Slug)
	}
	switch run.Status {
	case store.SetupOffered:
	case store.SetupStarted:
		return SetupView{}, invalid("this setup is already under way")
	default:
		return SetupView{}, invalid("this setup has already %s", run.Status)
	}
	hosts, err := s.browserHosts(run.BaseURL)
	if err != nil {
		return SetupView{}, err
	}
	key, err := randomToken()
	if err != nil {
		return SetupView{}, err
	}
	sealed, err := s.Sealer.Seal(browserKeySealID(run.ID), []byte(key))
	if err != nil {
		return SetupView{}, err
	}
	b := s.SetupBrowser
	pod, err := b.Pods.Launch(ctx, BrowserLaunch{RunID: run.ID, Key: key, Hosts: hosts,
		StartURL: strings.TrimRight(run.BaseURL, "/") + "/users/sign_in"})
	if err != nil {
		s.log().WarnContext(ctx, "starting a setup browser failed", "setup", run.ID, "error", firstLineOf(err))
		return SetupView{}, fmt.Errorf("Workbench couldn't start the setup browser just now: %w", err)
	}
	run.Status, run.Detail, run.StartedBy, run.StartedAt = store.SetupStarted, "", a.ID, time.Now()
	run.Steps = planSteps(run.WayIn, run.Target)
	run.BrowserPod, run.BrowserKey, run.BrowserLeaseUntil = pod, sealed, time.Now().Add(or(b.Lease, defaultBrowserLease))
	setStep(&run, StepSignIn, store.StepRunning, "Starting the setup browser.")
	saved, err := s.Store.UpdateIntegrationSetup(ctx, run, store.SetupOffered)
	if err != nil {
		s.removeBrowser(ctx, run.ID, pod)
		if errors.Is(err, store.ErrConflict) {
			return SetupView{}, invalid("this setup moved on while you were looking: reload it")
		}
		return SetupView{}, err
	}
	s.recordSetup(ctx, a, EventSetupStarted, saved, fmt.Sprintf("Setup started for %s", saved.Target),
		map[string]any{"wayIn": saved.WayIn, "tokenName": saved.TokenName, "tokenRole": saved.TokenRole, "tokenScopes": saved.TokenScopes,
			"tokenDays": saved.TokenDays})
	s.recordSetup(ctx, a, EventSetupBrowserStarted, saved, fmt.Sprintf("Setup browser started for %s", saved.Target),
		map[string]any{"hosts": hosts})
	// The run outlives the request that started it. The drive gets its own
	// copy of the steps, since it changes them while this view is read.
	driven := saved
	driven.Steps = slices.Clone(saved.Steps)
	go s.driveBrowser(context.WithoutCancel(ctx), a, driven, key)
	return s.setupView(saved, a, roles, crew), nil
}

func (s *Service) browserClient(addr, key string) BrowserClient {
	if f := s.SetupBrowser.Client; f != nil {
		return f(addr, key)
	}
	return BrowserClient{Base: addr, Key: key}
}

func (s *Service) removeBrowser(ctx context.Context, runID, pod string) {
	b := s.SetupBrowser
	if b == nil || b.Pods == nil || pod == "" {
		return
	}
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
	defer cancel()
	if err := b.Pods.Remove(rctx, pod); err != nil {
		s.log().WarnContext(rctx, "removing a setup browser failed; the reaper will try again", "setup", runID, "pod", pod, "error", firstLineOf(err))
	}
	b.forget(runID)
}

// driveBrowser carries a browser run through: it holds the run's lease,
// runs the token recipe, takes and checks the token, connects the project,
// runs the webhook recipe and removes the browser however the run ends.
func (s *Service) driveBrowser(ctx context.Context, a Actor, run store.IntegrationSetup, key string) {
	b := s.SetupBrowser
	ctx, cancel := context.WithTimeout(ctx, or(b.Lifetime, defaultBrowserLifetime))
	defer cancel()
	log := s.log().With("setup", run.ID, "pod", run.BrowserPod)
	defer s.removeBrowser(ctx, run.ID, run.BrowserPod)

	// The lease: while this server renews it, no other ends the run. Once
	// the run ends or is cancelled elsewhere, renewing fails and the drive
	// stops.
	go func() {
		lease := or(b.Lease, defaultBrowserLease)
		t := time.NewTicker(lease / 3)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				err := s.Store.RenewIntegrationSetupBrowser(ctx, run.ID, run.BrowserPod, time.Now().Add(lease))
				if errors.Is(err, store.ErrNotFound) {
					cancel()
					return
				}
				if err != nil {
					log.WarnContext(ctx, "renewing a setup browser's lease failed", "error", firstLineOf(err))
				}
			}
		}
	}()

	d := &browserDrive{s: s, a: a, run: run, log: log}
	if err := d.drive(ctx, key); err != nil {
		if ctx.Err() != nil && errors.Is(context.Cause(ctx), context.Canceled) {
			// Cancelled: the run already says so.
			return
		}
		d.fail(ctx, err.Error())
	}
}

// browserDrive is one run being driven.
type browserDrive struct {
	s   *Service
	a   Actor
	run store.IntegrationSetup
	c   BrowserClient
	log *slog.Logger
	// step is the run's step the browser is on.
	step string
}

// errStopped means the run ended elsewhere while the drive went on.
var errStopped = errors.New("stopped")

func (d *browserDrive) save(ctx context.Context) error {
	err := d.s.progress(ctx, &d.run)
	if errors.Is(err, store.ErrConflict) {
		return errStopped
	}
	return err
}

func (d *browserDrive) fail(ctx context.Context, note string) {
	if note == errStopped.Error() {
		return
	}
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	roles, err := d.s.roles(rctx, d.a)
	if err != nil {
		roles = map[string]string{}
	}
	crew, _ := d.s.Store.GetCrew(rctx, d.run.CrewID)
	step := d.step
	if step == "" {
		step = StepSignIn
	}
	if _, err := d.s.failRun(rctx, d.a, roles, crew, d.run, step, note); err != nil {
		d.log.WarnContext(rctx, "recording a failed setup browser run failed", "error", firstLineOf(err))
	}
}

func (d *browserDrive) drive(ctx context.Context, key string) error {
	addr, err := d.waitReady(ctx)
	if err != nil {
		return err
	}
	d.c = d.s.browserClient(addr, key)
	d.step = StepSignIn
	setStep(&d.run, StepSignIn, store.StepRunning, "Sign in to GitLab in the setup browser.")
	if err := d.save(ctx); err != nil {
		return err
	}

	expires := time.Now().UTC().AddDate(0, 0, d.run.TokenDays).Format(time.DateOnly)
	if err := d.c.Recipe(ctx, RecipeGitLabToken, map[string]any{"base_url": d.run.BaseURL, "project": d.run.Target, "name": d.run.TokenName,
		"role": d.run.TokenRole, "scopes": d.run.TokenScopes, "expires": expires}); err != nil {
		return fmt.Errorf("The setup browser didn't start filling in the token form (%s). Nothing was made.", firstLineOf(err))
	}
	st, err := d.follow(ctx, tokenWait, func(st BrowserState) bool { return st.TokenReady || st.RecipeDone })
	if err != nil {
		return err
	}
	if !st.TokenReady {
		return errors.New("The setup browser didn't see a new token, so nothing was stored. If GitLab made one, revoke it in the project's access tokens.")
	}
	token, err := d.c.Capture(ctx)
	if err != nil {
		return fmt.Errorf("Workbench couldn't take the token from the setup browser (%s). Revoke the new token in the project's access tokens.", firstLineOf(err))
	}
	me := GitLab{BaseURL: d.run.BaseURL, Token: token, HTTP: d.s.http()}
	if err := d.checkToken(ctx, me, expires); err != nil {
		return err
	}
	revokeToken := func(why string) {
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		defer cancel()
		if err := me.RevokeSelf(rctx); err != nil {
			d.log.WarnContext(rctx, "revoking an unused setup token failed", "why", why, "error", firstLineOf(err))
		}
	}
	setStep(&d.run, StepToken, store.StepDone, "")
	d.step = StepIntegration
	setStep(&d.run, StepIntegration, store.StepRunning, "")
	if err := d.save(ctx); err != nil {
		revokeToken("run stopped")
		return err
	}
	roles, err := d.s.roles(ctx, d.a)
	if err != nil {
		revokeToken("run stopped")
		return err
	}
	crew, err := d.s.Store.GetCrew(ctx, d.run.CrewID)
	if err != nil {
		revokeToken("run stopped")
		return err
	}
	_, err = d.s.connectWithToken(ctx, d.a, roles, crew, d.run, token, revokeToken, func(ctx context.Context, i store.Integration) (store.Integration, string, string) {
		return d.addHook(ctx, i)
	})
	if err != nil && !errors.Is(err, store.ErrConflict) {
		d.log.WarnContext(ctx, "finishing a setup browser run failed", "error", firstLineOf(err))
	}
	if stop := d.c.Stop(ctx); stop != nil {
		d.log.InfoContext(ctx, "stopping the setup browser", "error", firstLineOf(stop))
	}
	return nil
}

// waitReady waits for the run's pod to answer and returns its address.
func (d *browserDrive) waitReady(ctx context.Context) (string, error) {
	b := d.s.SetupBrowser
	deadline := time.Now().Add(or(b.ReadyWait, defaultBrowserReadyWait))
	why := "starting"
	for {
		addr, ready, w, err := b.Pods.Address(ctx, d.run.BrowserPod)
		if errors.Is(err, ErrBrowserGone) {
			d.log.WarnContext(ctx, "the setup browser stopped before it was ready", "why", w)
			return "", fmt.Errorf("The setup browser stopped before it was ready (%s). Nothing was made; press Start to try again.", w)
		}
		if ready {
			return addr, nil
		}
		if w != "" {
			why = w
		}
		if time.Now().After(deadline) {
			d.log.WarnContext(ctx, "the setup browser didn't start in time", "why", why)
			return "", fmt.Errorf("The setup browser didn't start in time (%s). Nothing was made; ask a platform engineer to check the setup namespace.", why)
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(or(b.Poll, defaultBrowserPoll)):
		}
	}
}

// stepNotes are what the Setup card says while the browser is on a step.
var stepNotes = map[string]string{
	StepSignIn:  "Sign in to GitLab in the setup browser.",
	StepToken:   "Check the token form in the setup browser and press Create project access token.",
	StepWebhook: "Check the webhook form in the setup browser and press Add webhook.",
}

// follow watches the browser until done says so, the recipe fails, the
// browser closes or wait runs out, and keeps the run's steps in line with
// where the browser is.
func (d *browserDrive) follow(ctx context.Context, wait time.Duration, done func(BrowserState) bool) (BrowserState, error) {
	b := d.s.SetupBrowser
	deadline := time.Now().Add(wait)
	misses := 0
	for {
		st, err := d.c.State(ctx)
		switch {
		case errors.Is(err, ErrBrowserGone):
			return st, errors.New("The setup browser closed before the setup finished. Nothing more was made.")
		case err != nil:
			misses++
			if misses >= 10 {
				return st, fmt.Errorf("Workbench lost touch with the setup browser (%s).", firstLineOf(err))
			}
		default:
			misses = 0
			if st.Ended {
				return st, errors.New("The setup browser closed before the setup finished. Nothing more was made.")
			}
			if err := d.track(ctx, st); err != nil {
				return st, err
			}
			if st.RecipeError != "" {
				return st, fmt.Errorf("The setup browser stopped: %s.", clipNote(st.RecipeError))
			}
			if done(st) {
				return st, nil
			}
		}
		if time.Now().After(deadline) {
			return st, errors.New("The setup browser waited too long for you, so the setup stopped. Press Start to try again.")
		}
		select {
		case <-ctx.Done():
			return st, ctx.Err()
		case <-time.After(or(b.Poll, defaultBrowserPoll)):
		}
	}
}

// track moves the run's steps on as the browser moves through them.
func (d *browserDrive) track(ctx context.Context, st BrowserState) error {
	if st.Step == "" || st.Step == d.step || stepNotes[st.Step] == "" {
		return nil
	}
	order := []string{StepSignIn, StepToken, StepIntegration, StepWebhook, StepSecret}
	if slices.Index(order, st.Step) < slices.Index(order, d.step) {
		return nil
	}
	if d.step == StepSignIn {
		setStep(&d.run, StepSignIn, store.StepDone, "")
	}
	d.step = st.Step
	setStep(&d.run, st.Step, store.StepRunning, stepNotes[st.Step])
	return d.save(ctx)
}

func clipNote(s string) string {
	s = strings.TrimSpace(strings.TrimSuffix(s, "."))
	if len(s) > 200 {
		s = s[:200] + "…"
	}
	return s
}

// checkToken makes sure the token is the one the plan names, with GitLab's
// own answer: its name, scopes, expiry and role on the project. A token
// that is anything else is revoked.
func (d *browserDrive) checkToken(ctx context.Context, me GitLab, expires string) error {
	refuse := func(why string) error {
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		defer cancel()
		revoked := me.RevokeSelf(rctx) == nil
		note := fmt.Sprintf("The token in the setup browser wasn't the one the plan names (%s), so Workbench didn't use it.", why)
		if revoked {
			note += " Workbench revoked it."
		} else {
			note += " Revoke it in the project's access tokens."
		}
		return errors.New(note)
	}
	t, err := me.TokenSelf(ctx)
	if err != nil {
		return refuse("GitLab didn't say what it is: " + firstLineOf(err))
	}
	switch {
	case !t.Active || t.Revoked:
		return refuse("it isn't active")
	case t.Name != d.run.TokenName:
		return refuse(fmt.Sprintf("its name is %q", t.Name))
	case !sameSet(t.Scopes, d.run.TokenScopes):
		return refuse("its scopes are " + strings.Join(t.Scopes, ", "))
	}
	exp, err := time.Parse(time.DateOnly, t.ExpiresAt)
	want, _ := time.Parse(time.DateOnly, expires)
	// GitLab may count the day in another time zone.
	if err != nil || exp.Before(want.AddDate(0, 0, -1)) || exp.After(want.AddDate(0, 0, 1)) {
		return refuse("it expires on " + t.ExpiresAt)
	}
	level, err := me.ProjectAccess(ctx, d.run.Target)
	if err != nil {
		return refuse("it can't see " + d.run.Target)
	}
	if level != tokenLevels[d.run.TokenRole] {
		return refuse("its role is " + GitLabRole(level))
	}
	d.run.ProviderTokenID = fmt.Sprint(t.ID)
	d.run.ProviderTokenExpires = exp
	d.s.recordSetup(ctx, d.a, EventSetupTokenCreated, d.run, fmt.Sprintf("Project token %s made for %s", d.run.TokenName, d.run.Target),
		map[string]any{"tokenName": d.run.TokenName, "tokenId": d.run.ProviderTokenID, "tokenRole": d.run.TokenRole, "tokenScopes": d.run.TokenScopes,
			"expiresOn": t.ExpiresAt, "hint": Credential{Token: me.Token}.Hint(), "wayIn": store.WayInBrowser})
	return nil
}

func sameSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for _, x := range a {
		if !slices.Contains(b, x) {
			return false
		}
	}
	return true
}

// hookEvents are the events the webhook form ticks, as the Connect way in's
// webhook has them.
var hookEvents = []string{"pipeline", "merge_requests", "issues", "note"}

// addHook has the browser fill the webhook form; the person presses Add
// webhook with their own sign-in, since the project token is a Developer's.
func (d *browserDrive) addHook(ctx context.Context, i store.Integration) (store.Integration, string, string) {
	d.step = StepWebhook
	err := d.c.Recipe(ctx, RecipeGitLabWebhook, map[string]any{"base_url": d.run.BaseURL, "project": d.run.Target,
		"url": d.s.WebhookURL(i), "secret": d.s.secret(i), "events": hookEvents})
	if err != nil {
		return i, store.StepFailed, fmt.Sprintf("The setup browser didn't start the webhook form (%s). Add the webhook by hand from the integration's setup.", firstLineOf(err))
	}
	setStep(&d.run, StepWebhook, store.StepRunning, stepNotes[StepWebhook])
	_ = d.save(ctx)
	if _, err := d.follow(ctx, hookWait, func(st BrowserState) bool { return st.Recipe == RecipeGitLabWebhook && st.RecipeDone }); err != nil {
		return i, store.StepFailed, clipNote(err.Error()) + ". Add the webhook by hand from the integration's setup."
	}
	return i, store.StepDone, "Added in GitLab. The first event from GitLab will show it works."
}

// Browser is how the person reaches their run's browser: its client while
// the run is started, its way in is the browser and they started it.
func (s *Service) Browser(ctx context.Context, a Actor, id string) (BrowserClient, store.IntegrationSetup, error) {
	b := s.SetupBrowser
	if b == nil || b.Pods == nil || s.Sealer == nil {
		return BrowserClient{}, store.IntegrationSetup{}, invalid("the setup browser isn't turned on")
	}
	if c, run, ok := b.lookup(id, a.ID); ok {
		return c, run, nil
	}
	run, _, _, err := s.loadSetup(ctx, a, id)
	if err != nil {
		return BrowserClient{}, run, err
	}
	if run.WayIn != store.WayInBrowser {
		return BrowserClient{}, run, invalid("this setup doesn't use the setup browser")
	}
	if run.StartedBy != a.ID {
		return BrowserClient{}, run, denied("only the person who started this setup can use its browser")
	}
	if run.Status != store.SetupStarted || run.BrowserPod == "" {
		return BrowserClient{}, run, ErrBrowserGone
	}
	addr, ready, why, err := b.Pods.Address(ctx, run.BrowserPod)
	if err != nil {
		return BrowserClient{}, run, err
	}
	if !ready {
		return BrowserClient{}, run, &BrowserError{Status: http.StatusServiceUnavailable, Message: "the setup browser is " + why}
	}
	key, err := s.Sealer.Open(browserKeySealID(run.ID), run.BrowserKey)
	if err != nil {
		return BrowserClient{}, run, err
	}
	c := s.browserClient(addr, string(key))
	b.remember(id, a.ID, c, run)
	return c, run, nil
}

type cachedBrowser struct {
	actor string
	c     BrowserClient
	run   store.IntegrationSetup
	until time.Time
}

func (b *SetupBrowser) lookup(id, actor string) (BrowserClient, store.IntegrationSetup, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	c, ok := b.cached[id]
	if !ok || c.actor != actor || time.Now().After(c.until) {
		return BrowserClient{}, store.IntegrationSetup{}, false
	}
	return c.c, c.run, true
}

func (b *SetupBrowser) remember(id, actor string, c BrowserClient, run store.IntegrationSetup) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.cached == nil {
		b.cached = map[string]cachedBrowser{}
	}
	for k, v := range b.cached {
		if time.Now().After(v.until) {
			delete(b.cached, k)
		}
	}
	b.cached[id] = cachedBrowser{actor: actor, c: c, run: run, until: time.Now().Add(browserCacheTime)}
}

func (b *SetupBrowser) forget(id string) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.cached, id)
}

// SetBrowserControl gives the run's browser to the person who started it,
// or back to Workbench.
func (s *Service) SetBrowserControl(ctx context.Context, a Actor, id string, person bool) (BrowserState, error) {
	c, run, err := s.Browser(ctx, a, id)
	if err != nil {
		return BrowserState{}, err
	}
	driver, prompt, event, summary := BrowserDriverAgent, "Workbench has the browser back", EventSetupControlGiven, "Control of the setup browser handed back for %s"
	if person {
		driver, prompt, event, summary = BrowserDriverPerson, "You have control", EventSetupControlTaken, "Control of the setup browser taken for %s"
	}
	st, err := c.Control(ctx, driver, prompt)
	if err != nil {
		return st, err
	}
	s.recordSetup(ctx, a, event, run, fmt.Sprintf(summary, run.Target), nil)
	return st, nil
}

// BrowserReaper ends browser runs whose driving server has gone (their
// lease ran out) and removes setup browser pods that no run holds.
type BrowserReaper struct {
	Service  *Service
	Interval time.Duration
}

// Start implements manager.Runnable.
func (r *BrowserReaper) Start(ctx context.Context) error {
	t := time.NewTicker(or(r.Interval, time.Minute))
	defer t.Stop()
	for {
		r.Round(ctx)
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}

// Round is one pass of the reaper.
func (r *BrowserReaper) Round(ctx context.Context) {
	s := r.Service
	if s.SetupBrowser == nil || s.SetupBrowser.Pods == nil {
		return
	}
	log := s.log()
	runs, err := s.Store.ListIntegrationSetupBrowsers(ctx)
	if err != nil {
		log.WarnContext(ctx, "listing setup browser runs failed", "error", firstLineOf(err))
		return
	}
	held := map[string]bool{}
	for _, run := range runs {
		if time.Now().Before(run.BrowserLeaseUntil) {
			held[run.BrowserPod] = true
			continue
		}
		// Whoever drove it is gone. End it as it stands.
		d := &browserDrive{s: s, a: Actor{ID: run.StartedBy, Surface: "setup-browser"}, run: run, log: log}
		for _, st := range run.Steps {
			if st.State == store.StepRunning {
				d.step = st.Key
			}
		}
		d.fail(ctx, "Workbench stopped looking after the setup browser (a restart), so the setup stopped. Check the steps above; press Start on a new setup to try again.")
		s.removeBrowser(ctx, run.ID, run.BrowserPod)
	}
	pods, err := s.SetupBrowser.Pods.List(ctx)
	if err != nil {
		log.WarnContext(ctx, "listing setup browser pods failed", "error", firstLineOf(err))
		return
	}
	for _, p := range pods {
		// A pod a moment old may belong to a start still saving its run.
		if held[p.Name] || time.Since(p.Created) < 2*time.Minute {
			continue
		}
		if err := s.SetupBrowser.Pods.Remove(ctx, p.Name); err != nil {
			log.WarnContext(ctx, "removing a stray setup browser failed", "pod", p.Name, "error", firstLineOf(err))
		}
	}
}
