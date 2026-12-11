package integration

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/thehaymaker/kagent-porcelain/server/internal/ingest"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// webhookIssue is GitLab's webhook delivery of an issue's opening, as the
// receiver parses it (webhooks write times as "2006-01-02 15:04:05 UTC").
func webhookIssue(t *testing.T, iid int, action, updated string) ingest.WorkItem {
	t.Helper()
	body := fmt.Sprintf(`{"object_kind":"issue","user":{"username":"dana","name":"Dana"},
		"project":{"id":42,"path_with_namespace":"platform/api","web_url":"https://x/platform/api"},
		"object_attributes":{"iid":%d,"title":"Issue %d","description":"Do the thing.","action":%q,
			"url":"https://x/platform/api/-/issues/%d","updated_at":%q},
		"labels":[{"title":"feature"}]}`, iid, iid, action, iid, updated)
	var e ingest.GitLabIssueEvent
	if err := json.Unmarshal([]byte(body), &e); err != nil {
		t.Fatal(err)
	}
	w, err := e.WorkItem(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	w.Raw = []byte(body)
	return w
}

// consume hands published items to the consumer, as the queue would.
func consume(t *testing.T, c *ingest.Consumer, items ...ingest.WorkItem) {
	t.Helper()
	for _, w := range items {
		if err := c.Handle(ctx, w); err != nil {
			t.Fatal(err)
		}
	}
}

func workItems(t *testing.T, s *store.Store) []store.WorkItem {
	t.Helper()
	l, err := s.ListWorkItems(ctx, store.WorkItemFilter{}, store.Page{Size: 1000})
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func TestImportOpenIssues(t *testing.T) {
	f := newFixture(t)
	gl := newFakeGitLab(t, "glpat-secret-token-0001", "platform/api")
	gl.addIssues(20)
	v, _, err := f.svc.Create(ctx, maint, NewIntegration{Kind: KindGitLab, URL: gl.URL + "/platform/api", CrewID: f.crew, DefaultBot: "triage",
		Credential: &Credential{Token: "glpat-secret-token-0001"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.svc.ImportOpenIssues(ctx, maint, v.ID); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("no queue: %v", err)
	}
	pub := &capture{}
	f.svc.Publisher = pub
	// Managers only (ADR 0017).
	if _, _, err := f.svc.ImportOpenIssues(ctx, member, v.ID); !errors.Is(err, ErrPermission) {
		t.Fatalf("member: %v", err)
	}
	if _, _, err := f.svc.ImportOpenIssues(ctx, outsider, v.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("outsider: %v", err)
	}

	starter := &ingest.FakeStarter{}
	c := &ingest.Consumer{Store: f.s, Starter: starter}
	// Issue 20 already came in through a webhook test before this change,
	// when an opening's dedupe key still carried the webhook's update time.
	old := webhookIssue(t, 20, "open", "2026-11-30 09:00:00 UTC")
	old.DedupeKey += ":2026-11-30 09:00:00 UTC"
	consume(t, c, old)

	r, sv, err := f.svc.ImportOpenIssues(ctx, maint, v.ID)
	if err != nil || sv.ID != v.ID {
		t.Fatal(err)
	}
	if r != (ImportResult{Found: 20, Queued: 19, AlreadyPresent: 1}) || len(pub.items) != 19 || gl.pages[0] != "1" || len(gl.pages) != 1 {
		t.Fatalf("import %+v, %d published, pages %v", r, len(pub.items), gl.pages)
	}
	e := f.rec.Events[len(f.rec.Events)-1]
	if e.Type != EventImported || e.ActorID != "mallory" || e.Detail["integrationId"] != v.ID || e.Detail["queued"] != 19 ||
		e.Detail["alreadyPresent"] != 1 || e.Detail["found"] != 20 || e.Detail["skipped"] != 0 || !strings.Contains(e.Summary, "19 new") {
		t.Fatalf("audit %+v", e)
	}

	// An imported issue is the webhook's delivery of its opening, stamped
	// with the integration, field for field.
	got := pub.items[2]
	want := webhookIssue(t, 3, "open", "2026-12-01 10:00:00 UTC")
	if !got.Imported || got.IntegrationID != v.ID || got.IntegrationGeneration != 1 || got.Sample ||
		!strings.Contains(string(got.Raw), `"workbenchImport":true`) || !strings.Contains(string(got.Raw), `"object_kind":"issue"`) {
		t.Fatalf("imported %+v", got)
	}
	got.Imported, got.IntegrationID, got.IntegrationGeneration, got.Raw, got.ReceivedAt = false, "", 0, want.Raw, want.ReceivedAt
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("imported\n%+v\nwebhook\n%+v", got, want)
	}
	if want.DedupeKey != "gitlab:issue:42:3:open" || want.ThreadKey != "gitlab:issue:42:3" || want.ExternalID != "platform/api#3" {
		t.Fatalf("keys %+v", want)
	}

	// Importing again before the queue is drained publishes the same items;
	// the dedupe key keeps one work item per issue.
	r2, _, err := f.svc.ImportOpenIssues(ctx, platform, v.ID)
	if err != nil || r2.Queued != 19 || len(pub.items) != 38 {
		t.Fatalf("second import %+v %v", r2, err)
	}
	consume(t, c, pub.items...)
	items := workItems(t, f.s)
	if len(items) != 20 {
		t.Fatalf("%d work items, want 20", len(items))
	}
	// Imported issues wait for a start slot (ADR 0021 decision 11) until
	// the dispatcher starts them.
	if len(starter.Calls) != 0 {
		t.Fatalf("imported issues started before dispatch: %d", len(starter.Calls))
	}
	for _, it := range items {
		if it.ExternalID != "platform/api#20" && (it.Status != store.WorkRouted || it.StartQueuedAt == nil) {
			t.Fatalf("queued %+v", it)
		}
	}
	if _, err := c.Dispatch(ctx); err != nil {
		t.Fatal(err)
	}
	items = workItems(t, f.s)
	// They go where the webhook's would: the integration's default bot,
	// in its crew. An import is not a delivery: the integration still
	// waits for its webhook.
	for _, it := range items {
		if it.ExternalID == "platform/api#20" {
			continue
		}
		if it.IntegrationID != v.ID || it.Bot != "triage" || it.CrewID != f.crew || it.Status != store.WorkStarted {
			t.Fatalf("routed %+v", it)
		}
	}
	if len(starter.Calls) != 19 {
		t.Fatalf("started %d", len(starter.Calls))
	}
	if ig, _ := f.s.GetIntegration(ctx, v.ID); !ig.LastDeliveryAt.IsZero() || ig.Status != store.IntegrationWaiting {
		t.Fatalf("import marked a delivery %+v", ig)
	}

	// Now everything is there: a third import adds nothing.
	r3, _, err := f.svc.ImportOpenIssues(ctx, maint, v.ID)
	if err != nil || r3 != (ImportResult{Found: 20, AlreadyPresent: 20}) || len(pub.items) != 38 {
		t.Fatalf("third import %+v %v", r3, err)
	}
	// The webhook delivering an imported issue's opening (a redelivery, a
	// test) adds nothing either, whatever the time format; a reopen is new
	// work on the same thread, as it always was.
	hook := webhookIssue(t, 3, "open", "2026-12-01 10:00:00 UTC")
	hook.IntegrationID, hook.IntegrationGeneration = v.ID, 1
	consume(t, c, hook)
	if n := len(workItems(t, f.s)); n != 20 {
		t.Fatalf("%d work items after a webhook redelivery, want 20", n)
	}
	reopen := webhookIssue(t, 3, "reopen", "2026-12-05 10:00:00 UTC")
	consume(t, c, reopen)
	if n := len(workItems(t, f.s)); n != 21 || reopen.ThreadKey != hook.ThreadKey {
		t.Fatalf("%d work items after a reopen, want 21", n)
	}

	// GitLab integrations only, and only while on.
	jira, _, err := f.svc.Create(ctx, maint, NewIntegration{Kind: KindJira, URL: "https://acme.atlassian.net/browse/OPS-1", CrewID: f.crew})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.svc.ImportOpenIssues(ctx, maint, jira.ID); !errors.Is(err, ErrInvalid) {
		t.Fatalf("jira: %v", err)
	}
	if _, err := f.svc.Update(ctx, maint, v.ID, []string{"enabled"}, Update{Enabled: false}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.svc.ImportOpenIssues(ctx, maint, v.ID); !errors.Is(err, ErrInvalid) {
		t.Fatalf("disabled: %v", err)
	}
}

func TestImportPagesCapsAndReadsPublicProjects(t *testing.T) {
	f := newFixture(t)
	pub := &capture{}
	f.svc.Publisher = pub
	gl := newFakeGitLab(t, "glpat-secret-token-0001", "platform/api")
	gl.addIssues(650)
	gl.issues[1]["confidential"] = true
	v, _, err := f.svc.Create(ctx, maint, NewIntegration{Kind: KindGitLab, URL: gl.URL + "/platform/api", CrewID: f.crew})
	if err != nil {
		t.Fatal(err)
	}
	// No token and a private project: say a token is needed.
	_, _, err = f.svc.ImportOpenIssues(ctx, maint, v.ID)
	if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "read_api") || !strings.Contains(err.Error(), "without a token") {
		t.Fatalf("private without a token: %v", err)
	}
	// A public project is read anonymously, 100 at a time; confidential
	// issues are left out, and one import queues at most ImportLimit.
	gl.public = true
	r, _, err := f.svc.ImportOpenIssues(ctx, maint, v.ID)
	if err != nil || r != (ImportResult{Found: 650, Queued: ImportLimit, Remaining: 149, Skipped: 1, Capped: true, Anonymous: true,
		Warning: "These 500 issues will wait on Work items until you choose a default bot or start them by hand."}) ||
		strings.Join(gl.pages, ",") != "1,2,3,4,5,6,7" || len(pub.items) != ImportLimit {
		t.Fatalf("public import %+v %v, pages %v", r, err, gl.pages)
	}
	if pub.items[0].ExternalID != "platform/api#1" || pub.items[1].ExternalID != "platform/api#3" || pub.items[ImportLimit-1].ExternalID != "platform/api#501" {
		t.Fatalf("oldest first, confidential left out: %s %s", pub.items[0].ExternalID, pub.items[1].ExternalID)
	}
	if e := f.rec.Events[len(f.rec.Events)-1]; e.Detail["capped"] != true || e.Detail["anonymous"] != true || e.Detail["remaining"] != 149 ||
		!strings.Contains(e.Summary, "149 left for the next import") {
		t.Fatalf("audit %+v", e)
	}
	// Once those are in, importing again queues the rest.
	consume(t, &ingest.Consumer{Store: f.s}, pub.items...)
	r, _, err = f.svc.ImportOpenIssues(ctx, maint, v.ID)
	if err != nil || r != (ImportResult{Found: 650, Queued: 149, AlreadyPresent: ImportLimit, Skipped: 1, Anonymous: true,
		Warning: "These 149 issues will wait on Work items until you choose a default bot or start them by hand."}) ||
		pub.items[len(pub.items)-1].ExternalID != "platform/api#650" {
		t.Fatalf("second import %+v %v", r, err)
	}

	// Exactly a full last page is not capped, with or without X-Next-Page.
	for _, noPaging := range []bool{false, true} {
		gl.issues, gl.pages, gl.noPaging = nil, nil, noPaging
		gl.addIssues(200)
		g := f.svc.gitlab(store.Integration{BaseURL: gl.URL}, Credential{})
		issues, capped, err := g.OpenIssues(ctx, "platform/api", ImportLimit)
		want := "1,2"
		if noPaging {
			want = "1,2,3"
		}
		if err != nil || len(issues) != 200 || capped || strings.Join(gl.pages, ",") != want {
			t.Fatalf("noPaging=%v: %d %v %v pages %v", noPaging, len(issues), capped, err, gl.pages)
		}
		if issues, capped, _ := g.OpenIssues(ctx, "platform/api", 200); len(issues) != 200 || capped {
			t.Fatalf("noPaging=%v at the limit: %d %v", noPaging, len(issues), capped)
		}
		if issues, capped, _ := g.OpenIssues(ctx, "platform/api", 150); len(issues) != 150 || !capped {
			t.Fatalf("noPaging=%v over the limit: %d %v", noPaging, len(issues), capped)
		}
	}

	// A token without access to the project says what it needs.
	gl.public = false
	if _, err := f.svc.Update(ctx, maint, v.ID, []string{"credential"}, Update{Credential: &Credential{Token: "glpat-wrong-token-9999"}}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.svc.ImportOpenIssues(ctx, maint, v.ID); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "read_api or api scope") {
		t.Fatalf("refused token: %v", err)
	}
}

// An import says when its issues will wait for a person: no default bot, or
// one that is not active (ADR 0020 section 1).
func TestImportWarnsWhenItemsWillWait(t *testing.T) {
	f := newFixture(t)
	pub := &capture{}
	f.svc.Publisher = pub
	gl := newFakeGitLab(t, "glpat-secret-token-0001", "platform/api")
	gl.addIssues(1)
	v, _, err := f.svc.Create(ctx, maint, NewIntegration{Kind: KindGitLab, URL: gl.URL + "/platform/api", CrewID: f.crew, DefaultBot: "triage",
		Credential: &Credential{Token: "glpat-secret-token-0001"}})
	if err != nil {
		t.Fatal(err)
	}
	r, _, err := f.svc.ImportOpenIssues(ctx, maint, v.ID)
	if err != nil || r.Queued != 1 || r.Warning != "" {
		t.Fatalf("active default bot: %+v %v", r, err)
	}
	consume(t, &ingest.Consumer{Store: f.s}, pub.items...)
	// The default bot is paused after it was chosen.
	b, _ := f.s.FindBot(ctx, f.crew, "triage")
	if _, err := f.s.SetBotStatus(ctx, b.ID, []string{store.BotActive}, store.BotPaused); err != nil {
		t.Fatal(err)
	}
	gl.addIssues(1)
	r, _, err = f.svc.ImportOpenIssues(ctx, maint, v.ID)
	want := "This issue will wait on Work items: the default bot triage is paused. Activate it, then start the waiting items, or start them by hand."
	if err != nil || r.Warning != want {
		t.Fatalf("paused default bot: %q %v", r.Warning, err)
	}
	if e := f.rec.Events[len(f.rec.Events)-1]; e.Detail["waits"] != true {
		t.Fatalf("audit %+v", e.Detail)
	}
}
