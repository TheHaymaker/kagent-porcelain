package ingest

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
	"time"
)

type capture struct {
	mu    sync.Mutex
	items []WorkItem
	err   error
}

func (c *capture) Publish(_ context.Context, w WorkItem) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != nil {
		return c.err
	}
	c.items = append(c.items, w)
	return nil
}

var fixed = time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)

func newReceivers(pub Publisher) *Receivers {
	return &Receivers{Publisher: pub, GitLabToken: []byte("gl-secret"), JiraSecret: []byte("jira-secret"),
		CloudMonitoringToken: []byte("cm-token"), CloudMonitoringUser: "monitoring", GrafanaSecret: []byte("gf-secret"),
		GrafanaToken: []byte("gf-token"), now: func() time.Time { return fixed }}
}

func post(r *Receivers, path string, body []byte, hdr map[string]string) int {
	mux := http.NewServeMux()
	r.Mount(mux)
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec.Code
}

const pipelineFailed = `{"object_kind":"pipeline","object_attributes":{"id":31,"name":"build","ref":"main","sha":"abc123","status":"failed","source":"push","url":"https://gitlab.example/p/-/pipelines/31"},
"merge_request":{"iid":7,"title":"Add cats","url":"https://gitlab.example/p/-/merge_requests/7"},"user":{"username":"alice"},
"project":{"id":42,"path_with_namespace":"thehaymaker-workbench/apps/cat-todo"},
"builds":[{"stage":"test","name":"unit","status":"failed","failure_reason":"script_failure"},{"stage":"build","name":"image","status":"success"}]}`

func TestGitLabReceiver(t *testing.T) {
	pub := &capture{}
	r := newReceivers(pub)
	if code := post(r, GitLabPath, []byte(pipelineFailed), nil); code != http.StatusUnauthorized {
		t.Fatalf("no token: %d", code)
	}
	if code := post(r, GitLabPath, []byte(pipelineFailed), map[string]string{"X-Gitlab-Token": "gl-secreT"}); code != http.StatusUnauthorized {
		t.Fatalf("wrong token: %d", code)
	}
	ok := map[string]string{"X-Gitlab-Token": "gl-secret"}
	if code := post(r, GitLabPath, []byte(pipelineFailed), ok); code != http.StatusAccepted {
		t.Fatalf("good token: %d", code)
	}
	running := bytes.Replace([]byte(pipelineFailed), []byte(`"status":"failed","source"`), []byte(`"status":"running","source"`), 1)
	if code := post(r, GitLabPath, running, ok); code != http.StatusOK {
		t.Fatalf("running pipeline should be acknowledged and dropped: %d", code)
	}
	if code := post(r, GitLabPath, []byte(`{"object_kind":"push"}`), ok); code != http.StatusOK {
		t.Fatalf("push: %d", code)
	}
	if code := post(r, GitLabPath, []byte(`{"object_kind":"pipeline","object_attributes":{}}`), ok); code != http.StatusBadRequest {
		t.Fatalf("empty pipeline: %d", code)
	}
	mr := `{"object_kind":"merge_request","user":{"username":"bob"},"project":{"id":42,"path_with_namespace":"thehaymaker-workbench/apps/cat-todo"},
"object_attributes":{"iid":7,"title":"Add cats","description":"Meow","action":"open","url":"https://gitlab.example/p/-/merge_requests/7",
"source_branch":"cats","target_branch":"main","updated_at":"2026-12-03 10:00:00 UTC","last_commit":{"id":"def456"}},"labels":[{"title":"needs-review"}]}`
	if code := post(r, GitLabPath, []byte(mr), ok); code != http.StatusAccepted {
		t.Fatalf("merge request: %d", code)
	}
	if len(pub.items) != 2 {
		t.Fatalf("published %d", len(pub.items))
	}
	p, m := pub.items[0], pub.items[1]
	if p.Kind != KindPipeline || p.State != "failed" || p.DedupeKey != "gitlab:pipeline:42:31:failed" || p.ThreadKey != "gitlab:mr:42:7" ||
		p.ReplyTo["mergeRequest"] != "7" || p.ReplyTo["project"] != "42" || p.Pipeline != "build" || p.Reporter != "alice" ||
		!bytes.Contains([]byte(p.Body), []byte("test/unit: script_failure")) || len(p.Raw) == 0 || !p.ReceivedAt.Equal(fixed) {
		t.Fatalf("pipeline item %+v", p)
	}
	if m.Kind != KindMergeRequest || m.State != "open" || m.ThreadKey != p.ThreadKey || m.Labels[0] != "needs-review" ||
		m.ExternalID != "thehaymaker-workbench/apps/cat-todo!7" || m.Project != "thehaymaker-workbench/apps/cat-todo" {
		t.Fatalf("merge request item %+v", m)
	}

	// A pipeline outside a merge request replies on the commit.
	noMR := bytes.Replace([]byte(pipelineFailed), []byte(`"merge_request":{"iid":7,"title":"Add cats","url":"https://gitlab.example/p/-/merge_requests/7"}`), []byte(`"merge_request":null`), 1)
	pub.items = nil
	post(r, GitLabPath, noMR, ok)
	if pub.items[0].ReplyTo["commit"] != "abc123" || pub.items[0].ThreadKey != "gitlab:ref:42:main" {
		t.Fatalf("no MR %+v", pub.items[0])
	}

	// The queue being down makes GitLab retry.
	pub.err = errors.New("down")
	if code := post(r, GitLabPath, []byte(pipelineFailed), ok); code != http.StatusServiceUnavailable {
		t.Fatalf("publish failure: %d", code)
	}
}

const gitlabIssue = `{"object_kind":"issue","event_type":"issue","user":{"username":"dana"},
"project":{"id":42,"path_with_namespace":"thehaymaker-workbench/apps/cat-todo"},
"object_attributes":{"iid":5,"title":"Cats are not saved","description":"Reload loses them.","action":"open",
"url":"https://gitlab.example/p/-/issues/5","updated_at":"2026-12-03 10:00:00 UTC"},"labels":[{"title":"bug"}]}`

func TestGitLabIssues(t *testing.T) {
	pub := &capture{}
	r := newReceivers(pub)
	ok := map[string]string{"X-Gitlab-Token": "gl-secret"}
	if code := post(r, GitLabPath, []byte(gitlabIssue), ok); code != http.StatusAccepted {
		t.Fatalf("opened issue: %d", code)
	}
	reopened := bytes.Replace([]byte(gitlabIssue), []byte(`"action":"open"`), []byte(`"action":"reopen"`), 1)
	reopened = bytes.Replace(reopened, []byte(`10:00:00 UTC`), []byte(`11:00:00 UTC`), 1)
	if code := post(r, GitLabPath, reopened, ok); code != http.StatusAccepted {
		t.Fatalf("reopened issue: %d", code)
	}
	// Updates and closes are authentic but not work.
	for _, action := range []string{"update", "close", ""} {
		b := bytes.Replace([]byte(gitlabIssue), []byte(`"action":"open"`), []byte(`"action":"`+action+`"`), 1)
		if code := post(r, GitLabPath, b, ok); code != http.StatusOK {
			t.Fatalf("%q issue: %d", action, code)
		}
	}
	if code := post(r, GitLabPath, []byte(`{"object_kind":"issue","object_attributes":{"action":"open"}}`), ok); code != http.StatusBadRequest {
		t.Fatalf("issue without IID: %d", code)
	}
	if len(pub.items) != 2 {
		t.Fatalf("published %d", len(pub.items))
	}
	o, re := pub.items[0], pub.items[1]
	if o.Source != SourceGitLab || o.Kind != KindIssue || o.State != "open" || o.ExternalID != "thehaymaker-workbench/apps/cat-todo#5" ||
		o.DedupeKey != "gitlab:issue:42:5:open" || o.ThreadKey != "gitlab:issue:42:5" ||
		o.Title != "#5: Cats are not saved" || o.Body != "Reload loses them." || o.Reporter != "dana" ||
		o.Project != "thehaymaker-workbench/apps/cat-todo" || len(o.Labels) != 1 || o.Labels[0] != "bug" ||
		len(o.Links) != 1 || o.Links[0] != "https://gitlab.example/p/-/issues/5" ||
		o.ReplyTo["project"] != "42" || o.ReplyTo["issue"] != "5" || len(o.Raw) == 0 {
		t.Fatalf("issue item %+v", o)
	}
	// A reopen is a new event on the same thread.
	if re.State != "reopen" || re.ThreadKey != o.ThreadKey || re.DedupeKey == o.DedupeKey {
		t.Fatalf("reopened item %+v", re)
	}
	// Issues route like any other kind.
	rules, err := ParseRules([]byte(`rules:
  - name: gitlab-issues
    match: {source: gitlab, kind: issue, state: [open, reopen]}
    bot: triager
    crew: platform
`))
	if err != nil {
		t.Fatal(err)
	}
	if d := rules.Route(o); d.Rule != "gitlab-issues" || d.Bot != "triager" {
		t.Fatalf("routing %+v", d)
	}
}

func TestUnconfiguredSourcesAreNotMounted(t *testing.T) {
	r := &Receivers{Publisher: &capture{}, GitLabToken: []byte("x")}
	if code := post(r, JiraPath, []byte(`{}`), nil); code != http.StatusNotFound {
		t.Fatalf("jira without a secret: %d", code)
	}
}

const jiraEvent = `{"webhookEvent":"jira:issue_created","issue":{"id":"10001","key":"OPS-12","self":"https://acme.atlassian.net/rest/api/3/issue/10001",
"fields":{"summary":"Login is slow","description":{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"Since Monday."}]}]},
"labels":["perf"],"components":[{"name":"Auth"}],"project":{"key":"OPS"},"reporter":{"displayName":"Carol","emailAddress":"carol@example.com"},
"updated":"2026-12-03T10:00:00.000+0000"}}}`

func TestJiraReceiver(t *testing.T) {
	pub := &capture{}
	r := newReceivers(pub)
	body := []byte(jiraEvent)
	if code := post(r, JiraPath, body, map[string]string{"X-Hub-Signature": "sha256=" + sign([]byte("wrong"), body)}); code != http.StatusUnauthorized {
		t.Fatalf("bad signature: %d", code)
	}
	if code := post(r, JiraPath, body, map[string]string{"X-Hub-Signature": "sha256=" + sign([]byte("jira-secret"), body)}); code != http.StatusAccepted {
		t.Fatalf("good signature: %d", code)
	}
	w := pub.items[0]
	if w.ExternalID != "OPS-12" || w.DedupeKey != "jira:OPS-12:2026-12-03T10:00:00.000+0000" || w.State != "issue_created" ||
		w.Component != "Auth" || w.Body != "Since Monday." || w.Reporter != "carol@example.com" || w.Links[0] != "https://acme.atlassian.net/browse/OPS-12" ||
		w.ReplyTo["issue"] != "OPS-12" || w.Project != "OPS" {
		t.Fatalf("jira item %+v", w)
	}
	del := []byte(`{"webhookEvent":"jira:issue_deleted","issue":{"key":"OPS-12","fields":{}}}`)
	if code := post(r, JiraPath, del, map[string]string{"X-Hub-Signature": "sha256=" + sign([]byte("jira-secret"), del)}); code != http.StatusOK {
		t.Fatalf("deleted issue: %d", code)
	}
}

const incident = `{"version":"1.2","incident":{"incident_id":"0.abc","scoping_project_id":"acme-prod","url":"https://console.cloud.google.com/x",
"state":"open","summary":"Latency above 2s","policy_name":"High latency","condition_name":"p99","severity":"Critical",
"policy_user_labels":{"team":"payments","component":"checkout"},"documentation":{"content":"See runbook."}}}`

func TestCloudMonitoringReceiver(t *testing.T) {
	pub := &capture{}
	r := newReceivers(pub)
	if code := post(r, CloudMonitoringPath+"?auth_token=nope", []byte(incident), nil); code != http.StatusUnauthorized {
		t.Fatalf("bad token: %d", code)
	}
	if code := post(r, CloudMonitoringPath+"?auth_token=cm-token", []byte(incident), nil); code != http.StatusAccepted {
		t.Fatalf("token: %d", code)
	}
	mux := http.NewServeMux()
	r.Mount(mux)
	for user, want := range map[string]int{"monitoring": http.StatusAccepted, "someone": http.StatusUnauthorized} {
		req := httptest.NewRequest(http.MethodPost, CloudMonitoringPath, bytes.NewReader([]byte(incident)))
		req.SetBasicAuth(user, "cm-token")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("basic auth as %s: %d", user, rec.Code)
		}
	}
	w := pub.items[0]
	if w.Kind != KindAlert || w.AlertName != "High latency" || w.State != "open" || w.DedupeKey != "cloudmonitoring:0.abc:open" ||
		w.Component != "checkout" || w.Labels[1] != "team=payments" || w.Project != "acme-prod" {
		t.Fatalf("incident item %+v", w)
	}
}

const grafanaAlerts = `{"status":"firing","alerts":[
{"status":"firing","labels":{"alertname":"DiskFull","team":"payments","grafana_folder":"prod"},"annotations":{"summary":"Disk 95%"},"startsAt":"2026-12-03T09:59:00Z","fingerprint":"f1","generatorURL":"https://grafana.example/alerting/f1"},
{"status":"resolved","labels":{"alertname":"CPUHigh"},"annotations":{},"startsAt":"2026-12-03T09:00:00Z","fingerprint":"f2"}]}`

func TestGrafanaReceiver(t *testing.T) {
	pub := &capture{}
	r := newReceivers(pub)
	body := []byte(grafanaAlerts)
	ts := strconv.FormatInt(fixed.Unix(), 10)
	good := sign([]byte("gf-secret"), append([]byte(ts+":"), body...))
	if code := post(r, GrafanaPath, body, map[string]string{GrafanaSignatureHeader: good, GrafanaTimestampHeader: ts}); code != http.StatusAccepted {
		t.Fatalf("signed: %d", code)
	}
	old := strconv.FormatInt(fixed.Add(-time.Hour).Unix(), 10)
	if code := post(r, GrafanaPath, body, map[string]string{GrafanaSignatureHeader: sign([]byte("gf-secret"), append([]byte(old+":"), body...)),
		GrafanaTimestampHeader: old}); code != http.StatusUnauthorized {
		t.Fatalf("stale timestamp: %d", code)
	}
	if code := post(r, GrafanaPath, body, map[string]string{GrafanaSignatureHeader: sign([]byte("gf-secret"), body)}); code != http.StatusAccepted {
		t.Fatalf("signed without timestamp: %d", code)
	}
	if code := post(r, GrafanaPath, body, map[string]string{"Authorization": "Bearer gf-token"}); code != http.StatusAccepted {
		t.Fatalf("bearer: %d", code)
	}
	if code := post(r, GrafanaPath, body, map[string]string{"Authorization": "Bearer nope"}); code != http.StatusUnauthorized {
		t.Fatalf("bad bearer: %d", code)
	}
	if len(pub.items) != 6 {
		t.Fatalf("each delivery has two alerts: %d", len(pub.items))
	}
	a, b := pub.items[0], pub.items[1]
	if a.AlertName != "DiskFull" || a.State != "firing" || a.DedupeKey != "grafana:f1:firing:2026-12-03T09:59:00Z" || a.Project != "prod" ||
		a.Links[0] != "https://grafana.example/alerting/f1" || b.State != "resolved" || b.AlertName != "CPUHigh" {
		t.Fatalf("grafana items %+v %+v", a, b)
	}
}

func TestTeamsMention(t *testing.T) {
	pub := &capture{}
	r := newReceivers(pub)
	if err := r.Teams(context.Background(), TeamsMessage{Text: "hi"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("missing IDs: %v", err)
	}
	err := r.Teams(context.Background(), TeamsMessage{ConversationID: "19:abc", MessageID: "m2", ThreadID: "m1", ServiceURL: "https://smba.example",
		Crew: "platform", Channel: "ops", Text: "@platform the deploy is stuck\nmore detail", Sender: "Dana", PersonID: "dana"})
	if err != nil {
		t.Fatal(err)
	}
	w := pub.items[0]
	if w.Source != SourceTeams || w.DedupeKey != "teams:19:abc:m2" || w.ThreadKey != "teams:19:abc:m1" || w.DirectedBy != "dana" ||
		w.Labels[0] != "@platform" || w.Title != "@platform the deploy is stuck" || w.ReplyTo["replyTo"] != "m1" || w.ReplyTo["conversation"] != "19:abc" {
		t.Fatalf("teams item %+v", w)
	}
}

// The GitLab receiver takes merge request comments (P1.28) and drops other
// comments as not work.
func TestGitLabComments(t *testing.T) {
	pub := &capture{}
	r := newReceivers(pub)
	ok := map[string]string{"X-Gitlab-Token": "gl-secret", "X-Gitlab-Event": "Note Hook"}
	if code := post(r, GitLabPath, []byte(noteEvent(9, "brett", "bot/implementer/21-x", "Please fix.")), ok); code != http.StatusAccepted {
		t.Fatalf("merge request comment: %d", code)
	}
	issueNote := `{"object_kind":"note","object_attributes":{"id":10,"note":"x","noteable_type":"Issue"},"project":{"id":7}}`
	if code := post(r, GitLabPath, []byte(issueNote), ok); code != http.StatusOK {
		t.Fatalf("issue comment: %d", code)
	}
	if len(pub.items) != 1 || pub.items[0].Kind != KindComment || pub.items[0].DedupeKey != "gitlab:note:7:9" || len(pub.items[0].Raw) == 0 {
		t.Fatalf("published %+v", pub.items)
	}
}
