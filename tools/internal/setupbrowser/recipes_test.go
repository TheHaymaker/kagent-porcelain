package setupbrowser

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakePage is a Page for the checks that need no browser.
type fakePage struct {
	mu sync.Mutex
	st State
}

func (f *fakePage) Navigate(string) error                      { return nil }
func (f *fakePage) Click(context.Context, string) error        { return nil }
func (f *fakePage) Type(context.Context, string, string) error { return nil }
func (f *fakePage) State() State                               { f.mu.Lock(); defer f.mu.Unlock(); return f.st }
func (f *fakePage) SetDriver(d Driver, p string) (State, error) {
	f.update(func(s *State) { s.Driver, s.Prompt = d, p })
	return f.State(), nil
}
func (f *fakePage) SetPrompt(step, p string)                { f.update(func(s *State) { s.Step, s.Prompt = step, p }) }
func (f *fakePage) SetTokenReady(v bool)                    { f.update(func(s *State) { s.TokenReady = v }) }
func (f *fakePage) AgentTurn(context.Context) error         { return nil }
func (f *fakePage) eval(context.Context, string, any) error { return errors.New("no page") }
func (f *fakePage) secretPatterns() []string                { return DefaultSecretPatterns }
func (f *fakePage) allowsBase(u *url.URL) bool              { return u.Scheme == "https" && u.Host == "gitlab.com" }
func (f *fakePage) touch()                                  {}
func (f *fakePage) update(fn func(*State))                  { f.mu.Lock(); fn(&f.st); f.mu.Unlock() }

func TestRecipeParamsAreChecked(t *testing.T) {
	r := &Runner{P: &fakePage{}}
	good := map[string]any{"base_url": "https://gitlab.com", "project": "acme/app", "name": "workbench-crew",
		"role": "Developer", "scopes": []string{"api"}, "expires": "2027-03-16"}
	if _, err := r.recipe("gitlab-project-token", good); err != nil {
		t.Fatalf("good params: %v", err)
	}
	bad := []map[string]any{
		{"base_url": "https://evil.example", "project": "acme/app", "name": "x", "role": "Developer", "scopes": []string{"api"}, "expires": "2027-03-16"},
		{"base_url": "https://gitlab.com/path", "project": "acme/app", "name": "x", "role": "Developer", "scopes": []string{"api"}, "expires": "2027-03-16"},
		{"base_url": "https://gitlab.com", "project": "app", "name": "x", "role": "Developer", "scopes": []string{"api"}, "expires": "2027-03-16"},
		{"base_url": "https://gitlab.com", "project": "acme/../x", "name": "x", "role": "Developer", "scopes": []string{"api"}, "expires": "2027-03-16"},
		{"base_url": "https://gitlab.com", "project": "acme/app", "name": "x<script>", "role": "Developer", "scopes": []string{"api"}, "expires": "2027-03-16"},
		{"base_url": "https://gitlab.com", "project": "acme/app", "name": "x", "role": "Owner", "scopes": []string{"api"}, "expires": "2027-03-16"},
		{"base_url": "https://gitlab.com", "project": "acme/app", "name": "x", "role": "Developer", "scopes": []string{}, "expires": "2027-03-16"},
		{"base_url": "https://gitlab.com", "project": "acme/app", "name": "x", "role": "Developer", "scopes": []string{"api"}, "expires": "2027-13-40"},
		{"base_url": "https://gitlab.com", "project": "acme/app", "name": "x", "role": "Developer", "scopes": []string{"api"}, "expires": "2027-03-16", "extra": 1},
	}
	for i, p := range bad {
		if _, err := r.recipe("gitlab-project-token", p); err == nil {
			t.Errorf("bad params %d should fail", i)
		}
	}
	hook := map[string]any{"base_url": "https://gitlab.com", "project": "acme/app", "url": "https://wb.example/hooks/gitlab",
		"secret": strings.Repeat("s", 32), "events": []string{"push", "merge_requests"}}
	if _, err := r.recipe("gitlab-webhook", hook); err != nil {
		t.Fatalf("good webhook: %v", err)
	}
	hook["url"] = "http://wb.example/hooks"
	if _, err := r.recipe("gitlab-webhook", hook); err == nil {
		t.Error("an http webhook URL should fail")
	}
	if _, err := r.recipe("rm-rf", nil); err == nil {
		t.Error("an unknown recipe should fail")
	}
}

func TestCaptureOnce(t *testing.T) {
	r := &Runner{P: &fakePage{}}
	if _, err := r.Capture(); !errors.Is(err, errNoToken) {
		t.Errorf("capture with no token: %v", err)
	}
	r.token = testToken
	r.P.SetTokenReady(true)
	tok, err := r.Capture()
	if err != nil || tok != testToken {
		t.Fatalf("capture = %q, %v", tok, err)
	}
	if r.P.State().TokenReady {
		t.Error("token_ready should clear after capture")
	}
	if _, err := r.Capture(); !errors.Is(err, errCaptured) {
		t.Errorf("second capture: %v", err)
	}
	// Through the API, inside the relay key.
	r.token, r.captured = testToken, false
	srv := httptest.NewServer((&API{C: newFake(), RelayKey: testKey, Extra: r.Handler()}).Handler())
	defer srv.Close()
	if res := do(t, srv, "POST", "/v1/capture", "", ""); res.StatusCode != 401 {
		t.Errorf("capture without the key = %d", res.StatusCode)
	}
	if res := do(t, srv, "POST", "/v1/capture", testKey, ""); res.StatusCode != 200 {
		t.Errorf("capture = %d", res.StatusCode)
	}
	if res := do(t, srv, "POST", "/v1/capture", testKey, ""); res.StatusCode != http.StatusGone {
		t.Errorf("second capture = %d", res.StatusCode)
	}
	if res := do(t, srv, "POST", "/v1/recipe", testKey, `{"recipe":"nope","params":{}}`); res.StatusCode != 400 {
		t.Errorf("unknown recipe = %d", res.StatusCode)
	}
}

// fakeGitLab serves the few pages the recipes use.
func fakeGitLab(t *testing.T) *httptest.Server {
	t.Helper()
	signedIn := func(r *http.Request) bool { c, err := r.Cookie("s"); return err == nil && c.Value == "1" }
	page := func(w http.ResponseWriter, title, body string, user bool) {
		w.Header().Set("Content-Type", "text/html")
		gon := "window.gon = {};"
		if user {
			gon = "window.gon = {current_username: 'pat'};"
		}
		fmt.Fprintf(w, `<!doctype html><html><head><title>%s</title><script>%s</script></head><body>%s</body></html>`, title, gon, body)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/users/sign_in", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" {
			http.SetCookie(w, &http.Cookie{Name: "s", Value: "1", Path: "/"})
			http.Redirect(w, r, r.FormValue("back"), http.StatusFound)
			return
		}
		page(w, "Sign in", `<form method="post" id="f"><input type="hidden" name="back" value="`+r.URL.Query().Get("back")+`">
<label for="u">Username</label><input id="u"><label for="p">Password</label><input id="p" type="password"><button>Sign in</button></form>`, false)
	})
	gate := func(next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if !signedIn(r) {
				http.Redirect(w, r, "/users/sign_in?back="+url.QueryEscape(r.URL.Path), http.StatusFound)
				return
			}
			next(w, r)
		}
	}
	mux.HandleFunc("/acme/app/-/settings/access_tokens", gate(func(w http.ResponseWriter, _ *http.Request) {
		page(w, "Project access tokens", `<button id="add">Add new token</button>
<form id="form" style="display:none" onsubmit="return false">
<label for="n">Token name</label><input id="n">
<label for="e">Expiration date</label><input id="e">
<label for="role">Select a role</label><select id="role"><option>Guest</option><option>Reporter</option><option>Developer</option><option>Maintainer</option></select>
<div><input type="checkbox" id="s-api" value="api"><label for="s-api">api</label>
<input type="checkbox" id="s-read" value="read_api"><label for="s-read">read_api</label></div>
<button id="create">Create project access token</button></form>
<div id="done"></div>
<script>
document.getElementById('add').onclick = () => { document.getElementById('form').style.display = 'block'; };
document.getElementById('create').onclick = () => {
  const ok = document.getElementById('n').value && document.getElementById('s-api').checked;
  document.getElementById('done').innerHTML = ok ? '<p>Your new project access token</p><input readonly id="tok" value="`+testToken+`">' : '<p>Fill the form</p>';
};
</script>`, true)
	}))
	mux.HandleFunc("/acme/app/-/hooks", gate(func(w http.ResponseWriter, _ *http.Request) {
		page(w, "Webhooks", `<form id="hf" onsubmit="return false">
<label for="hu">URL</label><input id="hu"><label for="hs">Secret token</label><input id="hs">
<input type="checkbox" id="ev-push"><label for="ev-push">Push events</label>
<input type="checkbox" id="ev-mr"><label for="ev-mr">Merge request events</label>
<button id="addhook">Add webhook</button></form><ul id="hooks"></ul>
<script>
document.getElementById('addhook').onclick = () => {
  const u = document.getElementById('hu').value;
  document.getElementById('hf').remove();
  document.getElementById('hooks').innerHTML = '<li>' + u + '</li>';
};
</script>`, true)
	}))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func startOn(t *testing.T, srv *httptest.Server) *Browser {
	t.Helper()
	chrome := chromePath(t)
	start, _ := url.Parse(srv.URL + "/users/sign_in")
	hs, _ := ParseHosts([]string{"gitlab.com"})
	b, err := Start(Config{StartURL: start, Hosts: hs, ChromePath: chrome, NoSandbox: true, testOrigin: srv.URL}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.Close)
	return b
}

func TestGitLabTokenRecipe(t *testing.T) {
	srv := fakeGitLab(t)
	b := startOn(t, srv)
	ctx := context.Background()
	r := &Runner{P: b, SignInWait: 30 * time.Second}
	run, err := r.recipe("gitlab-project-token", map[string]any{"base_url": srv.URL, "project": "acme/app",
		"name": "workbench-crew", "role": "developer", "scopes": []string{"api"}, "expires": "2027-03-16"})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Start("gitlab-project-token", run); err != nil {
		t.Fatal(err)
	}
	// The person is asked to sign in, and signs in.
	waitFor(t, "the sign-in turn", func() bool { st := b.State(); return st.Driver == DriverPerson && st.Step == "sign_in" })
	if !strings.Contains(b.State().Prompt, "sign in to 127.0.0.1") {
		t.Errorf("prompt = %q", b.State().Prompt)
	}
	if _, err := Eval[bool](ctx, b, `(document.getElementById('f').submit(), true)`); err != nil {
		t.Fatal(err)
	}
	// Workbench fills the form, then hands it over for Create.
	waitPage(t, b, "the Create turn", func() bool { st := b.State(); return st.Driver == DriverPerson && st.Step == "token" })
	if p := b.State().Prompt; p != "Your turn: check the token and press Create project access token" {
		t.Errorf("prompt = %q (something was left unfilled)", p)
	}
	type form struct {
		Name, Expires, Role string
		API, Read           bool
	}
	f, err := Eval[form](ctx, b, `({Name: document.getElementById('n').value, Expires: document.getElementById('e').value,
		Role: document.getElementById('role').value, API: document.getElementById('s-api').checked, Read: document.getElementById('s-read').checked})`)
	if err != nil {
		t.Fatal(err)
	}
	if f != (form{Name: "workbench-crew", Expires: "2027-03-16", Role: "Developer", API: true}) {
		t.Errorf("form = %+v", f)
	}
	if _, err := r.Capture(); err == nil {
		t.Error("nothing should be captured before Create")
	}
	if _, err := Eval[bool](ctx, b, `(document.getElementById('create').click(), true)`); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the token", func() bool { st := b.State(); return st.TokenReady && st.RecipeDone })
	if ok, err := Eval[bool](ctx, b, checkScript(b.cfg.mask())); err != nil || !ok {
		t.Errorf("the new token must be masked: %v %v", ok, err)
	}
	tok, err := r.Capture()
	if err != nil || tok != testToken {
		t.Fatalf("capture = %q, %v", tok, err)
	}
	for _, s := range []string{b.State().Prompt, b.State().URL, fmt.Sprint(b.State())} {
		if strings.Contains(s, testToken) {
			t.Error("the token leaked into the state")
		}
	}
}

func TestGitLabWebhookRecipe(t *testing.T) {
	srv := fakeGitLab(t)
	b := startOn(t, srv)
	ctx := context.Background()
	if _, err := Eval[bool](ctx, b, `(document.cookie = 's=1; path=/', true)`); err != nil {
		t.Fatal(err)
	}
	r := &Runner{P: b, SignInWait: 30 * time.Second}
	secret := strings.Repeat("k", 32)
	run, err := r.recipe("gitlab-webhook", map[string]any{"base_url": srv.URL, "project": "acme/app",
		"url": "https://wb.example/hooks/gitlab/crew-1", "secret": secret, "events": []string{"push", "merge_requests"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Start("gitlab-webhook", run); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the Add webhook turn", func() bool { st := b.State(); return st.Driver == DriverPerson && st.Step == "webhook" })
	type form struct {
		URL, Secret bool
		Push, MR    bool
		Masked      bool
	}
	f, err := Eval[form](ctx, b, fmt.Sprintf(`({URL: document.getElementById('hu').value === 'https://wb.example/hooks/gitlab/crew-1',
		Secret: document.getElementById('hs').value === %s, Push: document.getElementById('ev-push').checked,
		MR: document.getElementById('ev-mr').checked, Masked: getComputedStyle(document.getElementById('hs')).webkitTextSecurity === 'disc'})`, jsString(secret)))
	if err != nil {
		t.Fatal(err)
	}
	if f != (form{true, true, true, true, true}) {
		t.Errorf("form = %+v", f)
	}
	if _, err := Eval[bool](ctx, b, `(document.getElementById('addhook').click(), true)`); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the webhook", func() bool { return b.State().RecipeDone })
	if strings.Contains(fmt.Sprint(b.State()), secret) {
		t.Error("the webhook secret leaked into the state")
	}
}

// waitPage is waitFor that says, on a timeout, where the browser and the
// recipe got to.
func waitPage(t *testing.T, b *Browser, what string, f func() bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for !f() {
		if time.Now().After(deadline) {
			type where struct{ URL, Title, Cookie, Body string }
			w, err := Eval[where](context.Background(), b, `({URL: location.href, Title: document.title, Cookie: document.cookie,
  Body: (document.body ? document.body.innerText : '').slice(0, 300)})`)
			t.Fatalf("timed out waiting for %s\nstate: %+v\npage: %+v (%v)", what, b.State(), w, err)
		}
		time.Sleep(100 * time.Millisecond)
	}
}
