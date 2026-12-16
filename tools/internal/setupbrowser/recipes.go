package setupbrowser

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Recipes are fixed page scripts for one provider's pages. They fill in
// what the setup plan says, then hand the page to the person for the steps
// that are theirs: signing in and pressing Create. No model chooses what to
// type or click, and the token is found by its pattern, not by reading the
// page into a prompt.
//
// The API adds:
//
//	POST /v1/recipe   {"recipe":"gitlab-project-token","params":{...}}
//	POST /v1/capture  the new token, once
//
// A recipe runs in the background; its progress is in the state.

// Page is what a recipe needs from the browser. *Browser implements it.
type Page interface {
	Navigate(raw string) error
	Click(ctx context.Context, css string) error
	Type(ctx context.Context, css, text string) error
	State() State
	SetDriver(d Driver, prompt string) (State, error)
	SetPrompt(step, prompt string)
	SetTokenReady(v bool)
	AgentTurn(ctx context.Context) error
	eval(ctx context.Context, expr string, out any) error
	secretPatterns() []string
	allowsBase(u *url.URL) bool
	touch()
	update(f func(*State))
}

func (b *Browser) eval(ctx context.Context, expr string, out any) error {
	v, err := Eval[any](ctx, b, expr)
	if err != nil {
		return err
	}
	return jsonRaw{v}.decode(out)
}

func (b *Browser) secretPatterns() []string { return b.cfg.SecretPatterns }

func (b *Browser) allowsBase(u *url.URL) bool { return b.cfg.allows(u) }

// GitLabTokenParams is the plan for a project access token.
type GitLabTokenParams struct {
	BaseURL string   `json:"base_url"` // https://gitlab.com
	Project string   `json:"project"`  // group/subgroup/project
	Name    string   `json:"name"`
	Role    string   `json:"role"` // Guest, Reporter, Developer, Maintainer
	Scopes  []string `json:"scopes"`
	Expires string   `json:"expires"` // YYYY-MM-DD
}

// GitLabWebhookParams is the plan for a project webhook.
type GitLabWebhookParams struct {
	BaseURL string   `json:"base_url"`
	Project string   `json:"project"`
	URL     string   `json:"url"`
	Secret  string   `json:"secret"` // typed masked; never in the state
	Events  []string `json:"events"` // push, merge_requests, pipeline, issues, note, job
}

var (
	projectPath = regexp.MustCompile(`^[A-Za-z0-9_.\-]+(/[A-Za-z0-9_.\-]+){1,20}$`)
	tokenName   = regexp.MustCompile(`^[A-Za-z0-9 _.\-]{1,100}$`)
	isoDate     = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)
	scopeName   = regexp.MustCompile(`^[a-z_]{1,40}$`)
)

var gitlabRoles = map[string]bool{"guest": true, "reporter": true, "developer": true, "maintainer": true}

func (p *GitLabTokenParams) check(pg Page) error {
	if err := checkBase(pg, p.BaseURL); err != nil {
		return err
	}
	switch {
	case !projectPath.MatchString(p.Project) || strings.Contains(p.Project, ".."):
		return errors.New("project must be a project path such as group/project")
	case !tokenName.MatchString(p.Name):
		return errors.New("name must be letters, digits, spaces, dots, dashes or underscores")
	case !gitlabRoles[strings.ToLower(p.Role)]:
		return fmt.Errorf("unknown role %q", p.Role)
	case !isoDate.MatchString(p.Expires):
		return errors.New("expires must be YYYY-MM-DD")
	case len(p.Scopes) == 0 || len(p.Scopes) > 10:
		return errors.New("one to ten scopes")
	}
	if _, err := time.Parse(time.DateOnly, p.Expires); err != nil {
		return errors.New("expires is not a date")
	}
	for _, s := range p.Scopes {
		if !scopeName.MatchString(s) {
			return fmt.Errorf("unknown scope %q", s)
		}
	}
	return nil
}

var webhookEvents = map[string]string{
	"push": "Push events", "merge_requests": "Merge request events", "pipeline": "Pipeline events",
	"issues": "Issues events", "note": "Comments", "job": "Job events", "tag_push": "Tag push events",
}

func (p *GitLabWebhookParams) check(pg Page) error {
	if err := checkBase(pg, p.BaseURL); err != nil {
		return err
	}
	if !projectPath.MatchString(p.Project) || strings.Contains(p.Project, "..") {
		return errors.New("project must be a project path such as group/project")
	}
	u, err := url.Parse(p.URL)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || len(p.URL) > 500 {
		return errors.New("the webhook URL must be an https URL")
	}
	if len(p.Secret) < 16 || len(p.Secret) > 200 || strings.ContainsAny(p.Secret, "\r\n\t") {
		return errors.New("the webhook secret must be 16 to 200 characters")
	}
	if len(p.Events) == 0 {
		return errors.New("at least one event")
	}
	for _, e := range p.Events {
		if webhookEvents[e] == "" {
			return fmt.Errorf("unknown webhook event %q", e)
		}
	}
	return nil
}

// checkBase makes sure the recipe's site is one the browser may open.
func checkBase(pg Page, base string) error {
	u, err := url.Parse(base)
	if err != nil || u.Host == "" || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.User != nil {
		return errors.New("base_url must be an https origin such as https://gitlab.com")
	}
	if !pg.allowsBase(u) {
		return fmt.Errorf("this browser may not open %s", u.Host)
	}
	return nil
}

func projectURL(base, project, rest string) string {
	return strings.TrimSuffix(base, "/") + "/" + project + rest
}

// Runner runs one recipe at a time and holds the token it found.
type Runner struct {
	P   Page
	mu  sync.Mutex
	run context.CancelFunc
	// token is the new token, held until /v1/capture takes it.
	token    string
	captured bool
	// SignInWait bounds how long a recipe waits for the person.
	SignInWait time.Duration
	// Log, if set, says how each recipe ended, with the step and page it
	// was on, so a run that stops can be read back from the pod's log.
	Log *slog.Logger
}

// ErrBusy means a recipe is already under way.
var ErrBusy = errors.New("a recipe is already under way")

// Start runs a recipe in the background.
func (r *Runner) Start(name string, run func(ctx context.Context) error) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.run != nil {
		return ErrBusy
	}
	ctx, cancel := context.WithCancel(context.Background())
	r.run = cancel
	r.P.update(func(s *State) { s.Recipe, s.RecipeDone, s.RecipeError = name, false, "" })
	began := time.Now()
	go func() {
		err := run(ctx)
		r.logEnd(name, began, err)
		r.mu.Lock()
		r.run = nil
		r.mu.Unlock()
		cancel()
		r.P.update(func(s *State) {
			s.RecipeDone = err == nil
			if err != nil {
				s.RecipeError = clip(err.Error(), 300)
			}
			if s.Driver == DriverAgent {
				s.Prompt = ""
			}
		})
	}()
	return nil
}

// logEnd writes how a recipe ended. The page's URL in State has no query,
// so no code or token in one reaches the log.
func (r *Runner) logEnd(name string, began time.Time, err error) {
	if r.Log == nil {
		return
	}
	st := r.P.State()
	attrs := []any{"recipe", name, "step", st.Step, "url", st.URL, "after", time.Since(began).Round(time.Second)}
	if err != nil {
		r.Log.Warn("recipe ended with an error", append(attrs, "err", err)...)
		return
	}
	r.Log.Info("recipe done", attrs...)
}

// Stop ends the recipe under way.
func (r *Runner) Stop() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.run != nil {
		r.run()
	}
}

func (r *Runner) wait() time.Duration {
	if r.SignInWait > 0 {
		return r.SignInWait
	}
	return 10 * time.Minute
}

// GitLabToken signs the person in if needed, fills the project access token
// form from the plan, and hands the page to the person to press Create.
// Once the new token is on the page, it is held for /v1/capture.
func (r *Runner) GitLabToken(ctx context.Context, p GitLabTokenParams) error {
	host := hostOf(p.BaseURL)
	tokens := projectURL(p.BaseURL, p.Project, "/-/settings/access_tokens")
	if err := r.signIn(ctx, host, tokens); err != nil {
		return err
	}
	r.P.SetPrompt("token", "Workbench is filling in the token form")
	if err := r.P.Navigate(tokens); err != nil {
		return err
	}
	if !onPath(r.P.State(), "/-/settings/access_tokens") {
		return errors.New("the access tokens page did not open: you may need to be a Maintainer of the project")
	}
	left := r.fillTokenForm(ctx, p)
	prompt := "Your turn: check the token and press Create project access token"
	if len(left) > 0 {
		prompt = "Your turn: " + strings.Join(left, ", ") + ", then press Create project access token"
	}
	if _, err := r.P.SetDriver(DriverPerson, prompt); err != nil {
		return err
	}
	tok, err := r.waitForToken(ctx)
	if err != nil {
		return err
	}
	r.mu.Lock()
	r.token, r.captured = tok, false
	r.mu.Unlock()
	r.P.SetTokenReady(true)
	_, _ = r.P.SetDriver(DriverAgent, "Workbench is storing the token")
	return nil
}

// fillTokenForm fills what it can and returns what the person still has to
// do, in words for the prompt.
func (r *Runner) fillTokenForm(ctx context.Context, p GitLabTokenParams) []string {
	var left []string
	// The form may sit behind an "Add new token" button.
	if !r.has(ctx, fieldByLabel, "Token name") {
		_ = r.clickText(ctx, "Add new token")
	}
	if err := r.fillLabel(ctx, "Token name", p.Name); err != nil {
		left = append(left, fmt.Sprintf("name it %s", p.Name))
	}
	if err := r.fillLabel(ctx, "Expiration date", p.Expires); err != nil {
		left = append(left, "set it to expire on "+p.Expires)
	}
	role := strings.ToUpper(p.Role[:1]) + strings.ToLower(p.Role[1:])
	if err := r.chooseRole(ctx, role); err != nil {
		left = append(left, "pick the role "+role)
	}
	for _, s := range p.Scopes {
		if err := r.tick(ctx, s); err != nil {
			left = append(left, "tick the scope "+s)
		}
	}
	return left
}

// GitLabWebhook fills the project's webhook form and hands the page to the
// person to press Add webhook.
func (r *Runner) GitLabWebhook(ctx context.Context, p GitLabWebhookParams) error {
	host := hostOf(p.BaseURL)
	hooks := projectURL(p.BaseURL, p.Project, "/-/hooks")
	if err := r.signIn(ctx, host, hooks); err != nil {
		return err
	}
	r.P.SetPrompt("webhook", "Workbench is filling in the webhook form")
	if err := r.P.Navigate(hooks); err != nil {
		return err
	}
	if !onPath(r.P.State(), "/-/hooks") {
		return errors.New("the webhooks page did not open: you may need to be a Maintainer of the project")
	}
	if !r.has(ctx, fieldByLabel, "URL") {
		_ = r.clickText(ctx, "Add new webhook")
	}
	var left []string
	if err := r.fillLabel(ctx, "URL", p.URL); err != nil {
		left = append(left, "paste the URL Workbench shows")
	}
	if err := r.fillSecret(ctx, "Secret token", p.Secret); err != nil {
		return errors.New("could not fill in the webhook's secret token, so the webhook was not added")
	}
	for _, e := range p.Events {
		if err := r.tickLabel(ctx, webhookEvents[e]); err != nil {
			left = append(left, "tick "+webhookEvents[e])
		}
	}
	prompt := "Your turn: check the webhook and press Add webhook"
	if len(left) > 0 {
		prompt = "Your turn: " + strings.Join(left, ", ") + ", then press Add webhook"
	}
	if _, err := r.P.SetDriver(DriverPerson, prompt); err != nil {
		return err
	}
	// Added once the hooks list shows the URL and the form is gone.
	deadline := time.Now().Add(r.wait())
	for time.Now().Before(deadline) {
		var added bool
		if err := r.P.eval(ctx, fmt.Sprintf(`(function(u){ const t = document.body ? document.body.innerText : '';
  return t.includes(u) && !Array.from(document.querySelectorAll('input')).some(i => i.value === u); })(%s)`, jsString(p.URL)), &added); err == nil && added {
			_, _ = r.P.SetDriver(DriverAgent, "")
			r.P.SetPrompt("webhook", "Webhook added")
			return nil
		}
		if err := sleep(ctx, time.Second); err != nil {
			return err
		}
	}
	return errors.New("the webhook was not added in time")
}

// signIn opens target; if the site wants a sign-in, it hands the page to
// the person and waits until they are signed in on host.
func (r *Runner) signIn(ctx context.Context, host, target string) error {
	if err := r.P.AgentTurn(ctx); err != nil {
		return err
	}
	r.P.SetPrompt("sign_in", "Workbench is opening "+host)
	if err := r.P.Navigate(target); err != nil {
		return err
	}
	if r.signedIn(ctx, host) {
		return nil
	}
	if _, err := r.P.SetDriver(DriverPerson, "Your turn: sign in to "+host); err != nil {
		return err
	}
	deadline := time.Now().Add(r.wait())
	for time.Now().Before(deadline) {
		if r.signedIn(ctx, host) {
			_, _ = r.P.SetDriver(DriverAgent, "Signed in")
			return r.P.AgentTurn(ctx)
		}
		if err := sleep(ctx, time.Second); err != nil {
			return err
		}
	}
	return errors.New("the sign-in did not finish in time")
}

// signedIn reports a GitLab page, on host, that knows its user.
func (r *Runner) signedIn(ctx context.Context, host string) bool {
	st := r.P.State()
	if st.Host != host || strings.HasPrefix(pathOf(st.URL), "/users/") {
		return false
	}
	var ok bool
	err := r.P.eval(ctx, `!!(window.gon && window.gon.current_username) || !!document.querySelector('[data-testid="user-menu"], .header-user-dropdown-toggle, [data-user-id]')`, &ok)
	return err == nil && ok
}

// waitForToken waits until the page shows a new token, then reads it.
func (r *Runner) waitForToken(ctx context.Context) (string, error) {
	find := tokenFindScript(r.P.secretPatterns())
	deadline := time.Now().Add(r.wait())
	for time.Now().Before(deadline) {
		var tok string
		if err := r.P.eval(ctx, find, &tok); err == nil && tok != "" {
			return tok, nil
		}
		if err := sleep(ctx, 500*time.Millisecond); err != nil {
			return "", err
		}
	}
	return "", errors.New("no new token appeared in time")
}

// Capture hands over the token once. The caller is the Workbench server,
// which seals it into the crew's secret and the integration.
func (r *Runner) Capture() (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.token == "" {
		if r.captured {
			return "", errCaptured
		}
		return "", errNoToken
	}
	tok := r.token
	r.token, r.captured = "", true
	r.P.SetTokenReady(false)
	return tok, nil
}

var (
	errNoToken  = errors.New("there is no new token to capture")
	errCaptured = errors.New("the token was already captured")
)

// Handler serves /v1/recipe and /v1/capture (inside the API's auth).
func (r *Runner) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/recipe", func(w http.ResponseWriter, req *http.Request) {
		var body struct {
			Recipe string         `json:"recipe"`
			Params map[string]any `json:"params"`
		}
		if !ReadJSON(w, req, &body) {
			return
		}
		run, err := r.recipe(body.Recipe, body.Params)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if err := r.Start(body.Recipe, run); err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		WriteJSON(w, http.StatusAccepted, r.P.State())
	})
	mux.HandleFunc("POST /v1/recipe/stop", func(w http.ResponseWriter, _ *http.Request) {
		r.Stop()
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /v1/capture", func(w http.ResponseWriter, _ *http.Request) {
		tok, err := r.Capture()
		switch {
		case errors.Is(err, errCaptured):
			http.Error(w, err.Error(), http.StatusGone)
		case err != nil:
			http.Error(w, err.Error(), http.StatusConflict)
		default:
			WriteJSON(w, http.StatusOK, map[string]string{"token": tok})
		}
	})
	return mux
}

func (r *Runner) recipe(name string, params map[string]any) (func(context.Context) error, error) {
	switch name {
	case "gitlab-project-token":
		var p GitLabTokenParams
		if err := remarshal(params, &p); err != nil {
			return nil, err
		}
		if err := p.check(r.P); err != nil {
			return nil, err
		}
		return func(ctx context.Context) error { return r.GitLabToken(ctx, p) }, nil
	case "gitlab-webhook":
		var p GitLabWebhookParams
		if err := remarshal(params, &p); err != nil {
			return nil, err
		}
		if err := p.check(r.P); err != nil {
			return nil, err
		}
		return func(ctx context.Context) error { return r.GitLabWebhook(ctx, p) }, nil
	}
	return nil, fmt.Errorf("unknown recipe %q", name)
}

func hostOf(base string) string {
	u, _ := url.Parse(base)
	if u == nil {
		return ""
	}
	return u.Hostname()
}

func pathOf(shown string) string {
	u, err := url.Parse(shown)
	if err != nil {
		return ""
	}
	return u.Path
}

func onPath(st State, suffix string) bool {
	return strings.HasSuffix(strings.TrimSuffix(pathOf(st.URL), "/"), suffix)
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
