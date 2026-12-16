package integration

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

const (
	madeToken  = "glpat-project-made-0001"
	oauthToken = "oauth-access-0001"
)

// fakeConnect is GitLab's OAuth endpoints and project tokens in front of
// fakeGitLab: the person's OAuth sign-in reaches fakeGitLab as if it were
// the project token, so hooks and project reads work with either.
type fakeConnect struct {
	*httptest.Server
	inner     *fakeGitLab
	mu        sync.Mutex
	challenge string
	made      []NewProjectToken
	revoked   []string // "oauth:<token>" and "token:<id>"
	refuseMk  bool
}

func newFakeConnect(t *testing.T, project string) *fakeConnect {
	f := &fakeConnect{inner: &fakeGitLab{token: madeToken, project: project, hooks: map[string]map[string]any{}, nextHook: 100, access: MaintainerLevel}}
	f.Server = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeConnect) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	switch r.URL.Path {
	case "/oauth/token":
		_ = r.ParseForm()
		sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
		if r.PostForm.Get("client_id") != "app-1" || r.PostForm.Get("client_secret") != "app-secret" || r.PostForm.Get("code") != "code-1" ||
			r.PostForm.Get("grant_type") != "authorization_code" || base64.RawURLEncoding.EncodeToString(sum[:]) != f.challenge {
			f.mu.Unlock()
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))
			return
		}
		f.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": oauthToken, "token_type": "bearer"})
		return
	case "/oauth/revoke":
		_ = r.ParseForm()
		f.revoked = append(f.revoked, "oauth:"+r.PostForm.Get("token"))
		f.mu.Unlock()
		_, _ = w.Write([]byte(`{}`))
		return
	}
	bearer := r.Header.Get("Authorization") == "Bearer "+oauthToken
	if strings.HasSuffix(r.URL.Path, "/access_tokens") && r.Method == http.MethodPost {
		defer f.mu.Unlock()
		if !bearer || f.refuseMk {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"403 Forbidden"}`))
			return
		}
		var t NewProjectToken
		_ = json.NewDecoder(r.Body).Decode(&t)
		f.made = append(f.made, t)
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"id": 58, "token": madeToken, "expires_at": t.ExpiresAt, "access_level": t.AccessLevel})
		return
	}
	if strings.Contains(r.URL.Path, "/access_tokens/") && r.Method == http.MethodDelete {
		f.revoked = append(f.revoked, "token:"+r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:])
		f.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
		return
	}
	f.mu.Unlock()
	if bearer {
		r.Header.Del("Authorization")
		r.Header.Set("PRIVATE-TOKEN", madeToken)
	}
	f.inner.serve(w, r)
}

type fakeSecrets struct {
	mu     sync.Mutex
	stored map[string]string
	fail   bool
}

func (s *fakeSecrets) StoreSetupSecret(_ context.Context, crewID, name, _, value, _, _ string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fail {
		return "", errors.New("no credential key")
	}
	if s.stored == nil {
		s.stored = map[string]string{}
	}
	if _, taken := s.stored[crewID+"/"+name]; taken {
		name += "-2"
	}
	s.stored[crewID+"/"+name] = value
	return name, nil
}

func startSignIn(t *testing.T, svc *Service, fc *fakeConnect, a Actor, id string) string {
	t.Helper()
	v, to, err := svc.StartSetupConnect(ctx, a, id)
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(to)
	if err != nil || !strings.HasPrefix(to, fc.URL+"/oauth/authorize?") {
		t.Fatalf("authorize address %q", to)
	}
	q := u.Query()
	if q.Get("client_id") != "app-1" || q.Get("redirect_uri") != "https://wb.example.com"+CallbackPath || q.Get("scope") != "api" ||
		q.Get("code_challenge_method") != "S256" || !strings.HasPrefix(q.Get("state"), id+".") {
		t.Fatalf("authorize query %v", q)
	}
	if v.Status != store.SetupStarted || v.StartedBy != a.ID || v.Steps[0].State != store.StepRunning || !v.CanStart {
		t.Fatalf("started %+v", v)
	}
	fc.mu.Lock()
	fc.challenge = q.Get("code_challenge")
	fc.mu.Unlock()
	return q.Get("state")
}

func TestSetupConnect(t *testing.T) {
	f := newFixture(t)
	svc := f.svc
	fc := newFakeConnect(t, "platform/api")
	secrets := &fakeSecrets{}
	svc.GitLabConnect = &GitLabConnect{BaseURL: fc.URL, ClientID: "app-1", ClientSecret: "app-secret", RedirectURL: "https://wb.example.com" + CallbackPath}
	svc.CrewSecrets = secrets

	run, err := svc.OfferSetup(ctx, member, NewSetup{Kind: KindGitLab, URL: fc.URL + "/platform/api", CrewID: f.crew})
	if err != nil || run.WayIn != store.WayInConnect {
		t.Fatalf("offer %+v %v", run, err)
	}
	if _, _, err := svc.StartSetupConnect(ctx, member, run.ID); !errors.Is(err, ErrPermission) {
		t.Fatalf("member start: %v", err)
	}
	if _, _, err := svc.StartSetupConnect(ctx, outsider, run.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("outsider start: %v", err)
	}
	state := startSignIn(t, svc, fc, maint, run.ID)

	// Only the starter, with the exact state.
	if _, err := svc.CompleteSetupConnect(ctx, member, state, "code-1", ""); !errors.Is(err, ErrPermission) {
		t.Fatalf("member complete: %v", err)
	}
	if _, err := svc.CompleteSetupConnect(ctx, maint, run.ID+".forged", "code-1", ""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("forged state: %v", err)
	}
	if _, err := svc.CompleteSetupConnect(ctx, maint, "nonsense", "code-1", ""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("no id: %v", err)
	}

	done, err := svc.CompleteSetupConnect(ctx, maint, state, "code-1", "")
	if err != nil {
		t.Fatal(err)
	}
	if done.Status != store.SetupFinished || done.IntegrationID == "" || done.ProviderTokenID != "58" || done.StoredSecretName != "gitlab-token" ||
		done.Detail != "" || done.CanStart || done.CanCancel || len(done.OAuthStateHash) != 0 || len(done.OAuthVerifier) != 0 {
		t.Fatalf("done %+v", done)
	}
	for _, st := range done.Steps {
		if st.State != store.StepDone {
			t.Errorf("step %s is %s: %s", st.Key, st.State, st.Note)
		}
	}
	want := time.Now().UTC().AddDate(0, 0, 90).Format(time.DateOnly)
	if len(fc.made) != 1 || fc.made[0].Name != "workbench-payments" || fc.made[0].AccessLevel != 30 || strings.Join(fc.made[0].Scopes, ",") != "api" ||
		fc.made[0].ExpiresAt != want || done.ProviderTokenExpires.Format(time.DateOnly) != want {
		t.Fatalf("token asked for %+v, expires %v", fc.made, done.ProviderTokenExpires)
	}
	if secrets.stored[f.crew+"/gitlab-token"] != madeToken {
		t.Fatalf("crew secret %v", secrets.stored)
	}
	if len(fc.revoked) != 1 || fc.revoked[0] != "oauth:"+oauthToken {
		t.Fatalf("revoked %v", fc.revoked)
	}
	ig, err := f.s.GetIntegration(ctx, done.IntegrationID)
	if err != nil || ig.WebhookMode != store.WebhookAutomatic || ig.ExternalHookID == "" || len(fc.inner.tested) != 1 || ig.CreatedBy != maint.ID {
		t.Fatalf("integration %+v tested %v %v", ig, fc.inner.tested, err)
	}
	if c, err := svc.Sealer.OpenCredential(ig.ID, ig.Credential); err != nil || c.Token != madeToken {
		t.Fatalf("sealed credential %v", err)
	}
	// Neither the run, its view nor the audit trail holds a token.
	views, _ := json.Marshal(done)
	events, _ := json.Marshal(f.rec.Events)
	row, _ := f.s.GetIntegrationSetup(ctx, run.ID)
	rows, _ := json.Marshal(row)
	for _, b := range [][]byte{views, events, rows} {
		if strings.Contains(string(b), madeToken) || strings.Contains(string(b), oauthToken) {
			t.Fatalf("a token leaked: %s", b)
		}
	}
	var types []string
	for _, e := range f.rec.Events {
		if strings.HasPrefix(e.Type, "integration_setup.") {
			types = append(types, e.Type)
		}
	}
	if strings.Join(types, " ") != "integration_setup.offered integration_setup.started integration_setup.token_created integration_setup.secret_stored integration_setup.finished" {
		t.Fatalf("events %v", types)
	}

	// Coming back twice (a reload) shows the run and makes nothing more.
	again, err := svc.CompleteSetupConnect(ctx, maint, state, "code-1", "")
	if err != nil || again.Status != store.SetupFinished || len(fc.made) != 1 {
		t.Fatalf("again %+v %v", again, err)
	}
}

func TestSetupConnectFailures(t *testing.T) {
	f := newFixture(t)
	svc := f.svc
	fc := newFakeConnect(t, "platform/api")
	svc.GitLabConnect = &GitLabConnect{BaseURL: fc.URL, ClientID: "app-1", ClientSecret: "app-secret", RedirectURL: "https://wb.example.com" + CallbackPath}
	svc.CrewSecrets = &fakeSecrets{}
	offer := func() SetupView {
		t.Helper()
		v, err := svc.OfferSetup(ctx, maint, NewSetup{Kind: KindGitLab, URL: fc.URL + "/platform/api", CrewID: f.crew})
		if err != nil {
			t.Fatal(err)
		}
		return v
	}

	// The person says no in GitLab.
	r := offer()
	state := startSignIn(t, svc, fc, maint, r.ID)
	v, err := svc.CompleteSetupConnect(ctx, maint, state, "", "access_denied")
	if err != nil || v.Status != store.SetupFailed || v.Steps[0].State != store.StepFailed || !strings.Contains(v.Detail, "didn't allow") {
		t.Fatalf("refused %+v %v", v, err)
	}

	// A Developer in GitLab can't make a project token: nothing is made.
	r = offer()
	fc.inner.access = 30
	state = startSignIn(t, svc, fc, maint, r.ID)
	v, err = svc.CompleteSetupConnect(ctx, maint, state, "code-1", "")
	if err != nil || v.Status != store.SetupFailed || v.Steps[1].State != store.StepFailed || !strings.Contains(v.Detail, "Developer") || len(fc.made) != 0 {
		t.Fatalf("developer %+v %v", v, err)
	}
	fc.inner.access = MaintainerLevel

	// GitLab refuses the token (a Free plan): nothing is made.
	r = offer()
	fc.refuseMk = true
	state = startSignIn(t, svc, fc, maint, r.ID)
	v, err = svc.CompleteSetupConnect(ctx, maint, state, "code-1", "")
	if err != nil || v.Status != store.SetupFailed || v.Steps[1].State != store.StepFailed || v.IntegrationID != "" {
		t.Fatalf("refused token %+v %v", v, err)
	}
	fc.refuseMk = false

	// A sign-in left unfinished goes back to offered once it runs out.
	r = offer()
	startSignIn(t, svc, fc, maint, r.ID)
	row, _ := f.s.GetIntegrationSetup(ctx, r.ID)
	row.OAuthExpiresAt = time.Now().Add(-time.Minute)
	if _, err := f.s.UpdateIntegrationSetup(ctx, row, store.SetupStarted); err != nil {
		t.Fatal(err)
	}
	v, err = svc.GetSetupRun(ctx, maint, r.ID)
	if err != nil || v.Status != store.SetupOffered || v.StartedBy != "" || !v.CanStart || !strings.Contains(v.Detail, "Press Start") {
		t.Fatalf("expired %+v %v", v, err)
	}
	// Signing in again after it ran out, or with a stale state, needs a new Start.
	if _, err := svc.CompleteSetupConnect(ctx, maint, r.ID+".old", "code-1", ""); err != nil {
		t.Fatalf("stale state on an offered run: %v", err)
	}

	// A by-hand run can't be started.
	svc.GitLabConnect = nil
	m, err := svc.OfferSetup(ctx, maint, NewSetup{Kind: KindGitLab, URL: "https://gitlab.com/platform/other", CrewID: f.crew})
	if err != nil || m.WayIn != store.WayInManual {
		t.Fatalf("manual %+v %v", m, err)
	}
	if _, _, err := svc.StartSetupConnect(ctx, maint, m.ID); !errors.Is(err, ErrInvalid) {
		t.Fatalf("start manual: %v", err)
	}
}
