package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/ingest"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
	"github.com/thehaymaker/kagent-porcelain/server/internal/testdb"
)

var (
	ctx      = context.Background()
	hookKey0 = []byte("0123456789abcdef0123456789abcdef-integration-key")
	platform = Actor{ID: "pat", Platform: true}
	maint    = Actor{ID: "mallory"}
	member   = Actor{ID: "alice"}
	outsider = Actor{ID: "bob"}
)

type fixture struct {
	svc   *Service
	s     *store.Store
	rec   *audit.Memory
	crew  string
	other string
}

func newFixture(t *testing.T) fixture {
	s := testdb.New(t)
	crew, err := s.CreateCrew(ctx, store.Crew{Slug: "payments", Name: "Payments", Namespace: "crew-payments", CreatedBy: "pat"}, []store.CrewMember{
		{Kind: store.CrewMemberPerson, Subject: "mallory", Role: store.CrewRoleMaint},
		{Kind: store.CrewMemberPerson, Subject: "alice", Role: store.CrewRoleMember}})
	if err != nil {
		t.Fatal(err)
	}
	other, err := s.CreateCrew(ctx, store.Crew{Slug: "search", Name: "Search", Namespace: "crew-search", CreatedBy: "pat"}, []store.CrewMember{
		{Kind: store.CrewMemberPerson, Subject: "mallory", Role: store.CrewRoleMember}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateBot(ctx, store.Bot{Name: "triage", CrewID: crew.ID, Goal: "triage", AgentRef: "crew-payments/triage", Status: store.BotActive, OwnerID: "mallory"}); err != nil {
		t.Fatal(err)
	}
	sealer, _ := NewSealer(bytes.Repeat([]byte{3}, 32))
	rec := &audit.Memory{}
	svc := &Service{Store: s, Audit: rec, PublicURL: "https://wb.example.com/", IntegrationKey: hookKey0, Sealer: sealer,
		Guard: Guard{AllowInsecure: true}}
	return fixture{svc: svc, s: s, rec: rec, crew: crew.ID, other: other.ID}
}

func TestGitLabIntegration(t *testing.T) {
	f := newFixture(t)
	gl := newFakeGitLab(t, "glpat-secret-token-0001", "platform/api")
	svc := f.svc
	url := gl.URL + "/platform/api/-/merge_requests/3"
	cred := &Credential{Token: "glpat-secret-token-0001"}

	// Who may create.
	if _, _, err := svc.Create(ctx, member, NewIntegration{Kind: KindGitLab, URL: url, CrewID: f.crew}); !errors.Is(err, ErrPermission) {
		t.Fatalf("member: %v", err)
	}
	if _, _, err := svc.Create(ctx, maint, NewIntegration{Kind: KindGitLab, URL: url, CrewID: f.other}); !errors.Is(err, ErrPermission) {
		t.Fatalf("not a maintainer there: %v", err)
	}
	if _, _, err := svc.Create(ctx, maint, NewIntegration{Kind: KindGitLab, URL: url}); !errors.Is(err, ErrPermission) {
		t.Fatalf("crewless by a maintainer: %v", err)
	}
	if _, _, err := svc.Create(ctx, maint, NewIntegration{Kind: KindGitLab, URL: url, CrewID: f.crew, DefaultBot: "nobody"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unknown bot: %v", err)
	}
	if _, _, err := svc.Create(ctx, maint, NewIntegration{Kind: KindGitLab, URL: gl.URL + "/platform", CrewID: f.crew}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a group URL: %v", err)
	}

	v, setup, err := svc.Create(ctx, maint, NewIntegration{Kind: KindGitLab, URL: url, CrewID: f.crew, DefaultBot: "triage", Credential: cred, AddWebhook: true})
	if err != nil {
		t.Fatal(err)
	}
	if v.WebhookMode != store.WebhookAutomatic || v.ExternalHookID == "" || v.Status != store.IntegrationWaiting || v.Name != "platform/api" ||
		v.Target != "platform/api" || v.BaseURL != gl.URL || !v.CanManage || v.CredentialHint != "token …0001" || v.StatusDetail != "" {
		t.Fatalf("created %+v", v)
	}
	key := ingest.HookKey(v.ID, 1)
	wantURL := "https://wb.example.com/hooks/ingest/gitlab/" + key
	if v.WebhookURL != wantURL || setup.URL != wantURL || setup.Secret != ingest.HookSecret(hookKey0, "gitlab", key) || !setup.AddedAutomatically ||
		setup.SourceSettingsURL != gl.URL+"/platform/api/-/hooks" || len(setup.Steps) == 0 {
		t.Fatalf("setup %+v", setup)
	}
	h := gl.hook(v.ExternalHookID)
	if h["url"] != wantURL || h["token"] != setup.Secret || h["pipeline_events"] != true || h["merge_requests_events"] != true || h["issues_events"] != true || h["note_events"] != true ||
		h["push_events"] != false || h["enable_ssl_verification"] != true {
		t.Fatalf("hook at GitLab %+v", h)
	}

	// Members see it without managing it; outsiders do not see it.
	if got, err := svc.Get(ctx, member, v.ID); err != nil || got.CanManage {
		t.Fatalf("member get %+v %v", got, err)
	}
	if _, err := svc.GetSetup(ctx, member, v.ID); !errors.Is(err, ErrPermission) {
		t.Fatalf("member setup: %v", err)
	}
	if _, err := svc.Get(ctx, outsider, v.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("outsider: %v", err)
	}
	if l, _ := svc.List(ctx, outsider, "", "", store.Page{}); len(l) != 0 {
		t.Fatalf("outsider list %d", len(l))
	}
	if l, _ := svc.List(ctx, member, "", "", store.Page{}); len(l) != 1 {
		t.Fatalf("member list %d", len(l))
	}

	// Test: the project is visible and GitLab sends a test.
	r, _, err := svc.Test(ctx, maint, v.ID)
	if err != nil || !r.OK() || r.Outcome() != CheckPassed || len(r.Checks) != 2 || len(gl.tested) != 1 || gl.tested[0] != v.ExternalHookID+"/pipeline_events" {
		t.Fatalf("test %+v %v %v", r, gl.tested, err)
	}

	// Rotate: generation 2, and the hook at GitLab follows.
	rv, rs, err := svc.Rotate(ctx, maint, v.ID)
	if err != nil || rv.Generation != 2 || rv.WebhookMode != store.WebhookAutomatic || rs.Secret == setup.Secret {
		t.Fatalf("rotate %+v %v", rv, err)
	}
	if h := gl.hook(v.ExternalHookID); h["url"] != rs.URL || h["token"] != rs.Secret || !strings.HasSuffix(rs.URL, "."+"2") {
		t.Fatalf("hook after rotate %+v", h)
	}

	// Update: mask, routing rules, a credential that stops working.
	if _, err := svc.Update(ctx, maint, v.ID, []string{"crew_id"}, Update{CrewID: f.other}); !errors.Is(err, ErrPermission) {
		t.Fatalf("move to a crew not maintained: %v", err)
	}
	if _, err := svc.Update(ctx, maint, v.ID, []string{"url"}, Update{}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unknown field: %v", err)
	}
	if _, err := svc.Update(ctx, maint, v.ID, nil, Update{}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("empty mask: %v", err)
	}
	if _, err := svc.Update(ctx, member, v.ID, []string{"name"}, Update{Name: "x"}); !errors.Is(err, ErrPermission) {
		t.Fatalf("member update: %v", err)
	}
	uv, err := svc.Update(ctx, maint, v.ID, []string{"name", "credential"}, Update{Name: "API", Credential: &Credential{Token: "glpat-wrong-token-9999"}})
	if err != nil || uv.Name != "API" || uv.CredentialHint != "token …9999" || uv.DefaultBot != "triage" {
		t.Fatalf("update %+v %v", uv, err)
	}
	r, tv, err := svc.Test(ctx, maint, v.ID)
	if err != nil || r.OK() || r.Outcome() != CheckFailed || tv.Status != store.IntegrationNeedsAttention || !strings.Contains(tv.StatusDetail, "401") {
		t.Fatalf("failing test %+v %+v %v", r, tv, err)
	}
	if e := f.rec.Events[len(f.rec.Events)-1]; e.Type != EventTested || !strings.HasSuffix(e.Summary, "tested: failed") || e.Detail["outcome"] != CheckFailed {
		t.Fatalf("failed test audit %+v", e)
	}
	if _, err := svc.Update(ctx, maint, v.ID, []string{"credential"}, Update{Credential: cred}); err != nil {
		t.Fatal(err)
	}
	if r, tv, _ := svc.Test(ctx, maint, v.ID); !r.OK() || tv.Status != store.IntegrationWaiting {
		t.Fatalf("passing test settles it: %+v %+v", r, tv)
	}

	// Setup shown again is audited.
	if _, err := svc.GetSetup(ctx, maint, v.ID); err != nil {
		t.Fatal(err)
	}

	// Delete removes the hook at GitLab.
	if err := svc.Delete(ctx, member, v.ID); !errors.Is(err, ErrPermission) {
		t.Fatalf("member delete: %v", err)
	}
	if err := svc.Delete(ctx, maint, v.ID); err != nil {
		t.Fatal(err)
	}
	if gl.hook(v.ExternalHookID) != nil {
		t.Fatal("hook left at GitLab")
	}
	if _, err := svc.Get(ctx, platform, v.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("after delete: %v", err)
	}

	want := []string{EventCreated, EventTested, EventRotated, EventUpdated, EventTested, EventUpdated, EventTested, EventSecretShown, EventDeleted}
	if !slices.Equal(f.rec.Types(), want) {
		t.Fatalf("audit %v", f.rec.Types())
	}
	// No event carries a token or a webhook secret.
	for _, e := range f.rec.Events {
		b, _ := json.Marshal(e)
		for _, secret := range []string{"glpat-secret-token-0001", "glpat-wrong-token-9999", setup.Secret, rs.Secret} {
			if strings.Contains(string(b), secret) {
				t.Fatalf("%s leaks a secret: %s", e.Type, b)
			}
		}
		if e.Detail["integrationId"] != v.ID {
			t.Fatalf("%s does not name the integration", e.Type)
		}
	}
}

func TestGitLabFallsBackToManual(t *testing.T) {
	f := newFixture(t)
	gl := newFakeGitLab(t, "tok-0123456789", "g/p")
	gl.refuse = true
	v, setup, err := f.svc.Create(ctx, maint, NewIntegration{Kind: KindGitLab, URL: gl.URL + "/g/p.git", CrewID: f.crew,
		Credential: &Credential{Token: "tok-0123456789"}, AddWebhook: true})
	if err != nil {
		t.Fatal(err)
	}
	if v.WebhookMode != store.WebhookManual || v.Status != store.IntegrationNeedsAttention || !strings.Contains(v.StatusDetail, "Maintainer") ||
		setup.AddedAutomatically || setup.Secret == "" {
		t.Fatalf("%+v %+v", v, setup)
	}
	// Without a credential the webhook is manual from the start, and says why.
	v, _, err = f.svc.Create(ctx, maint, NewIntegration{Kind: KindGitLab, URL: gl.URL + "/g/p", CrewID: f.crew, AddWebhook: true})
	if err != nil || v.WebhookMode != store.WebhookManual || v.Status != store.IntegrationWaiting || !strings.Contains(v.StatusDetail, "No credential") {
		t.Fatalf("%+v %v", v, err)
	}
	// Testing it skips the token checks: manual setup is not a failure, and
	// leaves the status alone.
	r, tv, err := f.svc.Test(ctx, maint, v.ID)
	if err != nil || !r.OK() || r.Outcome() != CheckSkipped || len(r.Checks) != 1 || r.Checks[0].State != CheckSkipped ||
		!strings.Contains(r.Checks[0].Message, "skipped (no token: manual setup)") || tv.Status != store.IntegrationWaiting {
		t.Fatalf("no-token test %+v %+v %v", r, tv, err)
	}
	if e := f.rec.Events[len(f.rec.Events)-1]; e.Type != EventTested || !strings.HasSuffix(e.Summary, "tested: skipped (no token: manual setup)") ||
		e.Detail["ok"] != true || e.Detail["outcome"] != CheckSkipped {
		t.Fatalf("no-token audit %+v", e)
	}
	// Rotating a manual webhook waits for the new one.
	rv, _, err := f.svc.Rotate(ctx, maint, v.ID)
	if err != nil || rv.Generation != 2 || rv.Status != store.IntegrationWaiting || !strings.Contains(rv.StatusDetail, "changed") {
		t.Fatalf("%+v %v", rv, err)
	}
	// With a token but a webhook added by hand, the access checks pass and
	// the test delivery is skipped.
	tok, _, err := f.svc.Create(ctx, maint, NewIntegration{Kind: KindGitLab, URL: gl.URL + "/g/p", CrewID: f.crew,
		Credential: &Credential{Token: "tok-0123456789"}})
	if err != nil {
		t.Fatal(err)
	}
	if r, _, err := f.svc.Test(ctx, maint, tok.ID); err != nil || r.Outcome() != CheckPassed || len(r.Checks) != 2 || r.Checks[1].State != CheckSkipped {
		t.Fatalf("manual hook test %+v %v", r, err)
	}
	// The guard applies: a host outside allowedHosts is not called.
	f.svc.Guard.AllowedHosts = []string{"gitlab.com"}
	v, _, err = f.svc.Create(ctx, maint, NewIntegration{Kind: KindGitLab, URL: gl.URL + "/g/p", CrewID: f.crew,
		Credential: &Credential{Token: "tok-0123456789"}, AddWebhook: true})
	if err != nil || v.WebhookMode != store.WebhookManual || !strings.Contains(v.StatusDetail, "allowedHosts") {
		t.Fatalf("%+v %v", v, err)
	}
}

func TestJiraIntegration(t *testing.T) {
	f := newFixture(t)
	jc := newFakeJira(t, "ops@example.com", "atl-token-abcd1234", "OPS")
	// Not a Jira administrator: checked, then manual for an administrator.
	v, setup, err := f.svc.Create(ctx, maint, NewIntegration{Kind: KindJira, URL: jc.URL + "/browse/OPS-12", CrewID: f.crew,
		Credential: &Credential{Username: "ops@example.com", Token: "atl-token-abcd1234"}, AddWebhook: true})
	if err != nil {
		t.Fatal(err)
	}
	if v.Target != "OPS" || v.WebhookMode != store.WebhookManual || v.Status != store.IntegrationNeedsAttention ||
		!strings.Contains(v.StatusDetail, "administrators") || v.CredentialHint != "ops@example.com, token …1234" {
		t.Fatalf("%+v", v)
	}
	if setup.SourceSettingsURL != jc.URL+"/plugins/servlet/webhooks" || !strings.Contains(strings.Join(setup.Steps, " "), "project = OPS") {
		t.Fatalf("%+v", setup)
	}
	// An administrator's credential adds it, with the JQL and the secret.
	jc.admin = true
	v, setup, err = f.svc.Create(ctx, platform, NewIntegration{Kind: KindJira, URL: jc.URL + "/projects/OPS",
		Credential: &Credential{Username: "ops@example.com", Token: "atl-token-abcd1234"}, AddWebhook: true})
	if err != nil || v.WebhookMode != store.WebhookAutomatic || v.CrewID != "" {
		t.Fatalf("%+v %v", v, err)
	}
	h := jc.webhooks[v.ExternalHookID]
	if h["url"] != setup.URL || h["secret"] != setup.Secret || h["filters"].(map[string]any)["issue-related-events-section"] != "project = OPS" ||
		len(h["events"].([]any)) != 3 {
		t.Fatalf("webhook %+v", h)
	}
	r, _, err := f.svc.Test(ctx, platform, v.ID)
	if results := r.Lines(); err != nil || !r.OK() || results[0] != "Signed in to Jira as Ops Bot" || !strings.Contains(results[1], "Operations") {
		t.Fatalf("%+v %v", r, err)
	}
	// Members of no crew see no crewless integration.
	if _, err := f.svc.Get(ctx, maint, v.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("crewless for a maintainer: %v", err)
	}

	// The missed-event poller publishes on the integration's generation.
	jc.issues = `[{"id":"1","key":"OPS-9","self":"` + jc.URL + `/rest/api/3/issue/1","fields":{"summary":"Down","updated":"2026-12-11T10:00:00.000+0000","project":{"key":"OPS"}}}]`
	pub := &capture{}
	p := &Pollers{Service: f.svc, Publisher: pub}
	p.Round(ctx)
	if len(pub.items) != 2 {
		t.Fatalf("polled %d", len(pub.items))
	}
	for _, it := range pub.items {
		if it.IntegrationID == "" || it.IntegrationGeneration != 1 || it.ExternalID != "OPS-9" {
			t.Fatalf("%+v", it)
		}
	}
	if !strings.Contains(jc.searches[0], "/rest/api/3/search/jql?(project = OPS) AND updated >= -") {
		t.Fatalf("searches %v", jc.searches)
	}
	// A poll that fails needs attention; one that passes again clears it.
	jc.token = "rotated-at-jira"
	p.Round(ctx)
	got, _ := f.s.GetIntegration(ctx, v.ID)
	if got.Status != store.IntegrationNeedsAttention || !strings.HasPrefix(got.StatusDetail, pollFailed) {
		t.Fatalf("%+v", got)
	}
	jc.token = "atl-token-abcd1234"
	p.Round(ctx)
	got, _ = f.s.GetIntegration(ctx, v.ID)
	if got.Status != store.IntegrationWaiting || got.StatusDetail != "" {
		t.Fatalf("%+v", got)
	}

	// Delete removes the webhook at Jira.
	if err := f.svc.Delete(ctx, platform, v.ID); err != nil || len(jc.webhooks) != 0 {
		t.Fatalf("%v %v", err, jc.webhooks)
	}
}

func TestJiraDataCenterAndAlerts(t *testing.T) {
	f := newFixture(t)
	jc := newFakeJira(t, "", "dc-pat-0000aaaa", "PLAT")
	jc.admin = true
	v, _, err := f.svc.Create(ctx, maint, NewIntegration{Kind: KindJira, URL: jc.URL + "/jira/browse/PLAT-1", CrewID: f.crew,
		Credential: &Credential{Token: "dc-pat-0000aaaa"}, AddWebhook: true})
	if err != nil {
		t.Fatal(err)
	}
	// The context path is part of the base; the bearer PAT was accepted.
	if v.BaseURL != jc.URL+"/jira" || v.WebhookMode != store.WebhookAutomatic || v.Status != store.IntegrationWaiting {
		t.Fatalf("%+v", v)
	}

	// Cloud Monitoring: no URL, no credential; the token is in the address.
	cm, setup, err := f.svc.Create(ctx, platform, NewIntegration{Kind: KindCloudMonitoring})
	if err != nil || cm.Name != "Cloud Monitoring" || cm.URL != "" {
		t.Fatalf("%+v %v", cm, err)
	}
	if !strings.HasSuffix(setup.URL, "?auth_token="+setup.Secret) || strings.Contains(cm.WebhookURL, "auth_token") || setup.SourceSettingsURL != "" {
		t.Fatalf("%+v %+v", setup, cm)
	}
	if _, _, err := f.svc.Create(ctx, platform, NewIntegration{Kind: KindGrafana, Credential: &Credential{Token: "x"}}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("grafana with a credential: %v", err)
	}
	if _, _, err := f.svc.Create(ctx, platform, NewIntegration{Kind: "github"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unknown kind: %v", err)
	}
	if r, _, err := f.svc.Test(ctx, platform, cm.ID); err != nil || !r.OK() || r.Outcome() != CheckSkipped || len(r.Checks) != 1 {
		t.Fatalf("%+v %v", r, err)
	}
}

type capture struct {
	mu    sync.Mutex
	items []ingest.WorkItem
}

func (c *capture) Publish(_ context.Context, w ingest.WorkItem) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.items = append(c.items, w)
	return nil
}

func TestSendSample(t *testing.T) {
	f := newFixture(t)
	v, _, err := f.svc.Create(ctx, maint, NewIntegration{Kind: KindGitLab, URL: "https://gitlab.example.com/platform/api", CrewID: f.crew, DefaultBot: "triage"})
	if err != nil {
		t.Fatal(err)
	}
	// Without a queue there is nowhere to send it.
	if _, _, err := f.svc.SendSample(ctx, maint, v.ID); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("no queue: %v", err)
	}
	pub := &capture{}
	f.svc.Publisher = pub
	// Only managers send samples (ADR 0017).
	if _, _, err := f.svc.SendSample(ctx, member, v.ID); !errors.Is(err, ErrPermission) {
		t.Fatalf("member: %v", err)
	}
	if _, _, err := f.svc.SendSample(ctx, outsider, v.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("outsider: %v", err)
	}
	if _, _, err := f.svc.Rotate(ctx, maint, v.ID); err != nil {
		t.Fatal(err)
	}
	w, sv, err := f.svc.SendSample(ctx, maint, v.ID)
	if err != nil || sv.ID != v.ID || len(pub.items) != 1 {
		t.Fatalf("%+v %v", w, err)
	}
	got := pub.items[0]
	if got.Source != ingest.SourceGitLab || got.Kind != ingest.KindIssue || got.State != "open" || !got.Sample ||
		got.IntegrationID != v.ID || got.IntegrationGeneration != 2 || got.Project != "platform/api" || got.DirectedBy != "mallory" ||
		!strings.HasPrefix(got.Title, SamplePrefix) || !slices.Contains(got.Labels, SampleLabel) || len(got.ReplyTo) != 0 ||
		!strings.HasPrefix(got.DedupeKey, "sample:"+v.ID+":") || got.ThreadKey != got.DedupeKey || !strings.Contains(string(got.Raw), `"workbenchSample":true`) ||
		!strings.Contains(got.Body, "sample") {
		t.Fatalf("sample %+v", got)
	}
	// Each sample is new work, not a duplicate of the last.
	if w2, _, _ := f.svc.SendSample(ctx, platform, v.ID); w2.DedupeKey == w.DedupeKey {
		t.Fatal("samples share a dedupe key")
	}
	e := f.rec.Events[len(f.rec.Events)-1]
	if e.Type != EventSampleSent || e.ActorID != "pat" || e.Detail["integrationId"] != v.ID || e.Detail["dedupeKey"] == "" {
		t.Fatalf("audit %+v", e)
	}
	// Each kind sends what its source would.
	for kind, want := range map[string]string{KindJira: ingest.KindIssue, KindCloudMonitoring: ingest.KindAlert, KindGrafana: ingest.KindAlert} {
		i := store.Integration{ID: "int_x", Kind: kind, Name: "x", Target: "OPS", Generation: 1}
		if s := sampleItem(i, platform, time.Now()); s.Source != kind || s.Kind != want || s.ExternalID == "" || s.State == "" {
			t.Fatalf("%s sample %+v", kind, s)
		}
	}
	// The text names who sent it, never their encoded principal ID; their
	// name comes from the sign-in, else from their person record.
	if strings.Contains(got.Body, "mallory") || !strings.Contains(got.Body, "Someone sent it") {
		t.Fatalf("unknown sender in body: %q", got.Body)
	}
	_ = f.s.UpsertPerson(ctx, store.Person{ID: "mallory", Email: "mallory@example.com", DisplayName: "Mallory Kim"})
	if _, _, err := f.svc.SendSample(ctx, maint, v.ID); err != nil {
		t.Fatal(err)
	}
	if b := pub.items[len(pub.items)-1].Body; !strings.Contains(b, "Mallory Kim (mallory@example.com) sent it") {
		t.Fatalf("body %q", b)
	}
	if b := sampleItem(store.Integration{ID: "int_y", Kind: KindGrafana, Name: "y", Generation: 1},
		Actor{ID: "aHR0cHM6Ly9hY2NvdW50cy5nb29nbGUuY29t.MTA5", Email: "sam@example.com"}, time.Now()); strings.Contains(b.Body, "aHR0cHM6") ||
		!strings.Contains(b.Body, "sam@example.com sent it") || b.DirectedBy != "aHR0cHM6Ly9hY2NvdW50cy5nb29nbGUuY29t.MTA5" {
		t.Fatalf("sample by email %+v", b)
	}
	// A turned-off integration refuses deliveries, samples included.
	if _, err := f.svc.Update(ctx, maint, v.ID, []string{"enabled"}, Update{Enabled: false}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.svc.SendSample(ctx, maint, v.ID); !errors.Is(err, ErrInvalid) {
		t.Fatalf("disabled: %v", err)
	}
}

// A default bot that cannot run cannot be chosen (ADR 0020 build step 2).
func TestDefaultBotMustBeActive(t *testing.T) {
	f := newFixture(t)
	for _, b := range []store.Bot{
		{Name: "drafty", CrewID: f.crew, Goal: "x", AgentRef: "crew-payments/x", Status: store.BotDraft, OwnerID: "mallory"},
		{Name: "napping", CrewID: f.crew, Goal: "x", AgentRef: "crew-payments/x", Status: store.BotPaused, OwnerID: "mallory"},
	} {
		if _, err := f.s.CreateBot(ctx, b); err != nil {
			t.Fatal(err)
		}
	}
	url := "https://gitlab.example.com/platform/api"
	_, _, err := f.svc.Create(ctx, maint, NewIntegration{Kind: KindGitLab, URL: url, CrewID: f.crew, DefaultBot: "drafty"})
	if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "the bot drafty is draft: activate it first") {
		t.Fatalf("draft default bot: %v", err)
	}
	v, _, err := f.svc.Create(ctx, maint, NewIntegration{Kind: KindGitLab, URL: url, CrewID: f.crew, DefaultBot: "triage"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Update(ctx, maint, v.ID, []string{"default_bot"}, Update{DefaultBot: "napping"}); !errors.Is(err, ErrInvalid) ||
		!strings.Contains(err.Error(), "the bot napping is paused: activate it first") {
		t.Fatalf("paused default bot: %v", err)
	}
	// A default bot paused after it was chosen does not block other edits;
	// routing says why its items wait.
	b, _ := f.s.FindBot(ctx, f.crew, "triage")
	if _, err := f.s.SetBotStatus(ctx, b.ID, []string{store.BotActive}, store.BotPaused); err != nil {
		t.Fatal(err)
	}
	if uv, err := f.svc.Update(ctx, maint, v.ID, []string{"name", "default_bot"}, Update{Name: "API", DefaultBot: "triage"}); err != nil || uv.Name != "API" {
		t.Fatalf("rename with a paused default bot: %+v %v", uv, err)
	}
}
