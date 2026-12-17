package integration

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// fakeBrowser is the setup browser's API: the token recipe shows a token
// after a few looks at its state, and the webhook recipe finishes.
type fakeBrowser struct {
	*httptest.Server
	key      string
	mu       sync.Mutex
	st       BrowserState
	looks    int
	captured bool
	recipes  []map[string]any
	inputs   []BrowserInput
	controls []string
	stopped  bool
	token    string
	failHook bool
	hold     bool // the token never shows: the run waits on the person
}

func newFakeBrowser(t *testing.T, key, token string) *fakeBrowser {
	f := &fakeBrowser{key: key, token: token, st: BrowserState{Driver: BrowserDriverAgent, Host: "gitlab.example.com", Secure: true}}
	f.Server = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeBrowser) serve(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/healthz" {
		return
	}
	if r.Header.Get("Authorization") != "Bearer "+f.key {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	switch r.URL.Path {
	case "/v1/state":
		f.looks++
		if f.st.Recipe == RecipeGitLabToken && !f.st.RecipeDone && !f.hold {
			switch {
			case f.looks == 2:
				f.st.Step = StepToken
			case f.looks >= 4:
				f.st.TokenReady, f.st.RecipeDone = true, true
			}
		}
		if f.st.Recipe == RecipeGitLabWebhook && !f.st.RecipeDone && f.looks >= 2 {
			if f.failHook {
				f.st.RecipeError = "the webhook form wasn't there"
			} else {
				f.st.RecipeDone = true
			}
		}
		_ = json.NewEncoder(w).Encode(f.st)
	case "/v1/recipe":
		var in map[string]any
		_ = json.NewDecoder(r.Body).Decode(&in)
		// The real browser knows only these two (tools/internal/setupbrowser).
		if name, _ := in["recipe"].(string); name != RecipeGitLabToken && name != RecipeGitLabWebhook {
			http.Error(w, "unknown recipe", http.StatusBadRequest)
			return
		}
		f.recipes = append(f.recipes, in)
		f.st.Recipe, f.st.RecipeDone, f.st.RecipeError, f.st.Step = in["recipe"].(string), false, "", StepSignIn
		f.looks = 0
		w.WriteHeader(http.StatusAccepted)
		_ = json.NewEncoder(w).Encode(f.st)
	case "/v1/capture":
		if f.captured {
			w.WriteHeader(http.StatusGone)
			_, _ = w.Write([]byte(`{"error":"the token was already taken"}`))
			return
		}
		f.captured = true
		_ = json.NewEncoder(w).Encode(map[string]string{"token": f.token})
	case "/v1/input":
		var in BrowserInput
		_ = json.NewDecoder(r.Body).Decode(&in)
		if f.st.Driver != BrowserDriverPerson {
			w.WriteHeader(http.StatusConflict)
			return
		}
		f.inputs = append(f.inputs, in)
	case "/v1/control":
		var in struct{ Driver string }
		_ = json.NewDecoder(r.Body).Decode(&in)
		f.st.Driver = in.Driver
		f.controls = append(f.controls, in.Driver)
		_ = json.NewEncoder(w).Encode(f.st)
	case "/v1/stop":
		f.stopped, f.st.Ended = true, true
	default:
		http.NotFound(w, r)
	}
}

// fakePods hands out one browser.
type fakePods struct {
	mu       sync.Mutex
	browsers map[string]*fakeBrowser
	launched []BrowserLaunch
	removed  []string
	stray    []BrowserPod
	kept     []*fakeBrowser
	t        *testing.T
	token    string
	hold     bool
}

func (p *fakePods) Launch(_ context.Context, l BrowserLaunch) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	name := BrowserPodName(l.RunID)
	p.launched = append(p.launched, l)
	if p.browsers == nil {
		p.browsers = map[string]*fakeBrowser{}
	}
	b := newFakeBrowser(p.t, l.Key, p.token)
	b.hold = p.hold
	p.browsers[name] = b
	p.kept = append(p.kept, b)
	return name, nil
}

func (p *fakePods) Address(_ context.Context, pod string) (string, bool, string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	b, ok := p.browsers[pod]
	if !ok {
		return "", false, "gone", ErrBrowserGone
	}
	return b.URL, true, "", nil
}

func (p *fakePods) Remove(_ context.Context, pod string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.removed = append(p.removed, pod)
	delete(p.browsers, pod)
	return nil
}

func (p *fakePods) List(context.Context) ([]BrowserPod, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := append([]BrowserPod{}, p.stray...)
	for name := range p.browsers {
		out = append(out, BrowserPod{Name: name, Created: time.Now().Add(-time.Hour)})
	}
	return out, nil
}

func (p *fakePods) browser(pod string) *fakeBrowser {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.browsers[pod]
}

func (p *fakePods) removedPods() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.removed...)
}

func (p *fakePods) firstLaunch() BrowserLaunch {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.launched[0]
}

// waitRemoved waits for the driver to remove the pod, which it does just
// after the run ends.
func (p *fakePods) waitRemoved(t *testing.T, pod string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !p.wasRemoved(pod) {
		if time.Now().After(deadline) {
			t.Fatalf("pod %s not removed: %v", pod, p.removedPods())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func (p *fakePods) wasRemoved(pod string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, r := range p.removed {
		if r == pod {
			return true
		}
	}
	return false
}

// fakeTokenSelf answers GitLab's token self lookup and revoke in front of
// fakeGitLab, as if the token were a project token with this plan.
type fakeTokenSelf struct {
	*httptest.Server
	inner   *fakeGitLab
	mu      sync.Mutex
	self    GitLabTokenSelf
	revoked int
}

func (f *fakeTokenSelf) revokedCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.revoked
}

func newFakeTokenSelf(t *testing.T, token, project string, self GitLabTokenSelf) *fakeTokenSelf {
	f := &fakeTokenSelf{inner: &fakeGitLab{token: token, project: project, hooks: map[string]map[string]any{}, nextHook: 100, access: 30}, self: self}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v4/personal_access_tokens/self" && r.Header.Get("PRIVATE-TOKEN") == token {
			f.mu.Lock()
			defer f.mu.Unlock()
			if r.Method == http.MethodDelete {
				f.revoked++
				w.WriteHeader(http.StatusNoContent)
				return
			}
			_ = json.NewEncoder(w).Encode(f.self)
			return
		}
		f.inner.serve(w, r)
	}))
	t.Cleanup(f.Close)
	return f
}

func waitRun(t *testing.T, svc *Service, a Actor, id string, done func(SetupView) bool) SetupView {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		v, err := svc.GetSetupRun(ctx, a, id)
		if err != nil {
			t.Fatal(err)
		}
		if done(v) {
			return v
		}
		if time.Now().After(deadline) {
			t.Fatalf("run never got there: %+v", v)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func ended(v SetupView) bool { return v.Status != store.SetupOffered && v.Status != store.SetupStarted }

func browserFixture(t *testing.T, self GitLabTokenSelf) (fixture, *fakePods, *fakeTokenSelf, *fakeSecrets) {
	f := newFixture(t)
	gl := newFakeTokenSelf(t, madeToken, "platform/api", self)
	pods := &fakePods{t: t, token: madeToken}
	secrets := &fakeSecrets{}
	f.svc.CrewSecrets = secrets
	f.svc.SetupBrowser = &SetupBrowser{Pods: pods, SignInHosts: []string{"sso.example.com"}, Poll: 5 * time.Millisecond, Lease: 300 * time.Millisecond}
	return f, pods, gl, secrets
}

func planned() GitLabTokenSelf {
	return GitLabTokenSelf{ID: 58, Name: "workbench-payments", Scopes: []string{"api"}, Active: true,
		ExpiresAt: time.Now().UTC().AddDate(0, 0, 90).Format(time.DateOnly)}
}

func TestSetupBrowser(t *testing.T) {
	f, pods, gl, secrets := browserFixture(t, planned())
	svc := f.svc

	run, err := svc.OfferSetup(ctx, member, NewSetup{Kind: KindGitLab, URL: gl.URL + "/platform/api", CrewID: f.crew})
	if err != nil || run.WayIn != store.WayInBrowser || run.CanStart || len(run.Steps) != 5 || !strings.Contains(run.Steps[1].Label, "you press Create") {
		t.Fatalf("offer %+v %v", run, err)
	}
	if _, err := svc.StartSetupBrowser(ctx, member, run.ID); !errors.Is(err, ErrPermission) {
		t.Fatalf("member start: %v", err)
	}
	if _, err := svc.StartSetupBrowser(ctx, outsider, run.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("outsider start: %v", err)
	}
	started, err := svc.StartSetupBrowser(ctx, maint, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if started.Status != store.SetupStarted || started.StartedBy != maint.ID || !started.BrowserLive || started.CanStart || started.BrowserPod == "" {
		t.Fatalf("started %+v", started)
	}
	if _, err := svc.StartSetupBrowser(ctx, maint, run.ID); !errors.Is(err, ErrInvalid) {
		t.Fatalf("second start: %v", err)
	}
	l := pods.firstLaunch()
	if len(l.Key) < 32 || l.StartURL != gl.URL+"/users/sign_in" || strings.Join(l.Hosts, ",") != "127.0.0.1,sso.example.com" {
		t.Fatalf("launch %+v", l)
	}

	// Only the starter reaches the browser.
	if _, _, err := svc.Browser(ctx, member, run.ID); !errors.Is(err, ErrPermission) {
		t.Fatalf("member browser: %v", err)
	}
	if _, _, err := svc.Browser(ctx, outsider, run.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("outsider browser: %v", err)
	}

	done := waitRun(t, svc, maint, run.ID, ended)
	if done.Status != store.SetupFinished || done.IntegrationID == "" || done.ProviderTokenID != "58" || done.StoredSecretName != "gitlab-token" ||
		done.Detail != "" || done.BrowserLive || done.BrowserPod != "" || done.BrowserKey != nil {
		t.Fatalf("done %+v", done)
	}
	for _, st := range done.Steps {
		if st.State != store.StepDone {
			t.Errorf("step %s is %s: %s", st.Key, st.State, st.Note)
		}
	}
	secrets.mu.Lock()
	stored := secrets.stored[f.crew+"/gitlab-token"]
	secrets.mu.Unlock()
	if stored != madeToken {
		t.Fatalf("crew secret %v", secrets.stored)
	}
	ig, err := f.s.GetIntegration(ctx, done.IntegrationID)
	if err != nil || ig.CreatedBy != maint.ID {
		t.Fatalf("integration %+v %v", ig, err)
	}
	if c, err := svc.Sealer.OpenCredential(ig.ID, ig.Credential); err != nil || c.Token != madeToken {
		t.Fatalf("sealed credential %v", err)
	}
	pods.waitRemoved(t, started.BrowserPod)
	// The recipes got the plan and the webhook its address and secret.
	recipes := f.recipesOf(t, pods)
	if len(recipes) != 2 || recipes[0]["recipe"] != RecipeGitLabToken || recipes[1]["recipe"] != RecipeGitLabWebhook {
		t.Fatalf("recipes %v", recipes)
	}
	tp := recipes[0]["params"].(map[string]any)
	if tp["name"] != "workbench-payments" || tp["role"] != "developer" || tp["project"] != "platform/api" || tp["expires"] != planned().ExpiresAt {
		t.Fatalf("token params %v", tp)
	}
	hp := recipes[1]["params"].(map[string]any)
	if hp["url"] != svc.WebhookURL(ig) || hp["secret"] != svc.secret(ig) {
		t.Fatalf("hook params %v", hp)
	}
	// Neither the run, its view nor the audit trail holds the token.
	views, _ := json.Marshal(done)
	events, _ := json.Marshal(f.rec.All())
	for _, b := range [][]byte{views, events} {
		if strings.Contains(string(b), madeToken) {
			t.Fatalf("a token leaked: %s", b)
		}
	}
	var types []string
	for _, e := range f.rec.All() {
		if strings.HasPrefix(e.Type, "integration_setup.") {
			types = append(types, e.Type)
		}
	}
	if strings.Join(types, " ") != "integration_setup.offered integration_setup.started integration_setup.browser_started "+
		"integration_setup.token_created integration_setup.secret_stored integration_setup.finished" {
		t.Fatalf("events %v", types)
	}
	if gl.revokedCount() != 0 {
		t.Fatalf("revoked a good token")
	}
}

// recipesOf collects every recipe the run's browsers were asked for. The
// browser is gone from pods once removed, so the test keeps them.
func (f fixture) recipesOf(t *testing.T, pods *fakePods) []map[string]any {
	t.Helper()
	pods.mu.Lock()
	defer pods.mu.Unlock()
	var out []map[string]any
	for _, b := range pods.kept {
		b.mu.Lock()
		out = append(out, b.recipes...)
		b.mu.Unlock()
	}
	return out
}

func TestSetupBrowserRefusesAnotherToken(t *testing.T) {
	self := planned()
	self.Scopes = []string{"api", "write_repository"}
	f, pods, gl, secrets := browserFixture(t, self)
	svc := f.svc
	run, err := svc.OfferSetup(ctx, maint, NewSetup{Kind: KindGitLab, URL: gl.URL + "/platform/api", CrewID: f.crew})
	if err != nil {
		t.Fatal(err)
	}
	started, err := svc.StartSetupBrowser(ctx, maint, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	done := waitRun(t, svc, maint, run.ID, ended)
	if done.Status != store.SetupFailed || done.IntegrationID != "" || !strings.Contains(done.Detail, "write_repository") ||
		!strings.Contains(done.Detail, "revoked it") || done.Steps[1].State != store.StepFailed {
		t.Fatalf("done %+v", done)
	}
	pods.waitRemoved(t, started.BrowserPod)
	secrets.mu.Lock()
	nstored := len(secrets.stored)
	secrets.mu.Unlock()
	if gl.revokedCount() != 1 || nstored != 0 || len(pods.removedPods()) != 1 {
		t.Fatalf("revoked %d stored %d removed %v", gl.revokedCount(), nstored, pods.removedPods())
	}
}

func TestSetupBrowserControlAndCancel(t *testing.T) {
	f, pods, gl, _ := browserFixture(t, planned())
	svc := f.svc
	pods.hold = true
	run, err := svc.OfferSetup(ctx, maint, NewSetup{Kind: KindGitLab, URL: gl.URL + "/platform/api", CrewID: f.crew})
	if err != nil {
		t.Fatal(err)
	}
	started, err := svc.StartSetupBrowser(ctx, maint, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	c, _, err := svc.Browser(ctx, maint, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Input(ctx, BrowserInput{Kind: "text", Text: "x"}); !errors.Is(err, ErrBrowserNotYourTurn) {
		t.Fatalf("input on Workbench's turn: %v", err)
	}
	if st, err := svc.SetBrowserControl(ctx, maint, run.ID, true); err != nil || st.Driver != BrowserDriverPerson {
		t.Fatalf("take control %+v %v", st, err)
	}
	if err := c.Input(ctx, BrowserInput{Kind: "text", Text: "x"}); err != nil {
		t.Fatalf("input on the person's turn: %v", err)
	}
	if _, err := svc.SetBrowserControl(ctx, member, run.ID, true); !errors.Is(err, ErrPermission) {
		t.Fatalf("member control: %v", err)
	}

	cancelled, err := svc.CancelSetupRun(ctx, maint, run.ID)
	if err != nil || cancelled.Status != store.SetupCancelled || cancelled.BrowserLive {
		t.Fatalf("cancel %+v %v", cancelled, err)
	}
	if !pods.wasRemoved(started.BrowserPod) {
		t.Fatalf("pod not removed on cancel")
	}
	if _, _, err := svc.Browser(ctx, maint, run.ID); err == nil {
		// The cache may answer for a moment; after it, the run is over.
		time.Sleep(browserCacheTime + 100*time.Millisecond)
		if _, _, err := svc.Browser(ctx, maint, run.ID); !errors.Is(err, ErrBrowserGone) {
			t.Fatalf("browser after cancel: %v", err)
		}
	}
	var types []string
	for _, e := range f.rec.All() {
		if strings.HasPrefix(e.Type, "integration_setup.control") {
			types = append(types, e.Type)
		}
	}
	if strings.Join(types, " ") != "integration_setup.control_taken" {
		t.Fatalf("control events %v", types)
	}
}

func TestBrowserReaper(t *testing.T) {
	f, pods, gl, _ := browserFixture(t, planned())
	svc := f.svc
	run, err := svc.OfferSetup(ctx, maint, NewSetup{Kind: KindGitLab, URL: gl.URL + "/platform/api", CrewID: f.crew})
	if err != nil {
		t.Fatal(err)
	}
	// A run whose server went away: started with a pod and a lease that ran
	// out, and nobody driving it.
	r, err := f.s.GetIntegrationSetup(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	r.Status, r.StartedBy, r.StartedAt, r.Steps = store.SetupStarted, maint.ID, time.Now(), planSteps(store.WayInBrowser, r.Target)
	r.BrowserPod, r.BrowserKey, r.BrowserLeaseUntil = "setup-browser-orphan", []byte{1}, time.Now().Add(-time.Minute)
	r.Steps[0].State = store.StepRunning
	if _, err := f.s.UpdateIntegrationSetup(ctx, r, store.SetupOffered); err != nil {
		t.Fatal(err)
	}
	pods.stray = []BrowserPod{{Name: "setup-browser-stray", Created: time.Now().Add(-time.Hour)},
		{Name: "setup-browser-new", Created: time.Now()}}
	(&BrowserReaper{Service: svc}).Round(ctx)
	v, err := svc.GetSetupRun(ctx, maint, run.ID)
	if err != nil || v.Status != store.SetupFailed || v.Steps[0].State != store.StepFailed || v.BrowserPod != "" {
		t.Fatalf("reaped %+v %v", v, err)
	}
	if !pods.wasRemoved("setup-browser-orphan") || !pods.wasRemoved("setup-browser-stray") || pods.wasRemoved("setup-browser-new") {
		t.Fatalf("removed %v", pods.removedPods())
	}
}

func TestBrowserPodName(t *testing.T) {
	for in, want := range map[string]string{
		"set_01ABCdef":          "setup-browser-set-01abcdef",
		strings.Repeat("x", 80): "setup-browser-" + strings.Repeat("x", 49),
	} {
		if got := BrowserPodName(in); got != want || len(got) > 63 {
			t.Errorf("%s: %s", in, got)
		}
	}
}

func TestBrowserHostsTakeCloudflareChecks(t *testing.T) {
	s := &Service{SetupBrowser: &SetupBrowser{SignInHosts: []string{"sso.acme.example"}}}
	hosts, err := s.browserHosts("https://gitlab.com")
	if err != nil {
		t.Fatal(err)
	}
	// GitLab.com's check loads from challenges.cloudflare.com and from
	// its subdomains, such as brunhild.challenges.cloudflare.com.
	// Its "Sign in with Google" goes to accounts.google.com.
	for _, want := range []string{"gitlab.com", "challenges.cloudflare.com", "*.challenges.cloudflare.com", "accounts.google.com", "ssl.gstatic.com", "sso.acme.example"} {
		if !slices.Contains(hosts, want) {
			t.Errorf("hosts %v lack %s", hosts, want)
		}
	}
	own, err := s.browserHosts("https://gitlab.acme.example")
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(own, "*.challenges.cloudflare.com") || slices.Contains(own, "accounts.google.com") {
		t.Errorf("a company's own GitLab got GitLab.com's hosts: %v", own)
	}
}
