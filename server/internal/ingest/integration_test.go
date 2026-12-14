package ingest

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

var testIntegrationKey = []byte("0123456789abcdef0123456789abcdef")

func TestHookKey(t *testing.T) {
	if k := HookKey("int_abc", 3); k != "int_abc.3" {
		t.Fatal(k)
	}
	for key, want := range map[string]bool{
		"int_abc.3": true, "int_a.b.12": false, "int_abc.0": false, "int_abc.": false, ".3": false, "int_abc": false,
		"int_abc.03": false, "int_abc.-1": false, "INT_ABC.1": false, "int abc.1": false, "int_abc.1x": false,
		"int_" + strings.Repeat("a", 200) + ".1": false,
	} {
		id, gen, ok := ParseHookKey(key)
		if ok != want {
			t.Errorf("%q: ok %v, want %v", key, ok, want)
		}
		if ok && HookKey(id, gen) != key {
			t.Errorf("%q round trip: %s %d", key, id, gen)
		}
	}
	// The secret is the documented derivation, and differs by source and
	// generation.
	a := HookSecret(testIntegrationKey, SourceGitLab, "int_abc.1")
	if a != sign(testIntegrationKey, []byte("gitlab/int_abc.1")) || len(a) != 64 {
		t.Fatalf("secret %s", a)
	}
	if a == HookSecret(testIntegrationKey, SourceJira, "int_abc.1") || a == HookSecret(testIntegrationKey, SourceGitLab, "int_abc.2") {
		t.Fatal("secrets must differ by source and generation")
	}
	if HookPath(SourceGitLab, "int_abc.1") != "/hooks/ingest/gitlab/int_abc.1" {
		t.Fatal(HookPath(SourceGitLab, "int_abc.1"))
	}

	dir := t.TempDir()
	p := filepath.Join(dir, "k")
	_ = os.WriteFile(p, []byte("short\n"), 0o600)
	if _, err := LoadIntegrationKey(p); err == nil {
		t.Fatal("a short key was accepted")
	}
	_ = os.WriteFile(p, append(testIntegrationKey, '\n'), 0o600)
	if k, err := LoadIntegrationKey(p); err != nil || string(k) != string(testIntegrationKey) {
		t.Fatalf("%q %v", k, err)
	}
}

func TestIntegrationReceivers(t *testing.T) {
	pub := &capture{}
	r := &Receivers{Publisher: pub, IntegrationKey: testIntegrationKey, now: func() time.Time { return fixed }}
	key := "int_abc.2"
	secret := func(source string) string { return HookSecret(testIntegrationKey, source, key) }

	// GitLab: the derived secret as X-Gitlab-Token; another integration's,
	// another generation's or the other source's secret is refused.
	path := HookPath(SourceGitLab, key)
	for _, bad := range []string{"", secret(SourceJira), HookSecret(testIntegrationKey, SourceGitLab, "int_abc.1"), HookSecret(testIntegrationKey, SourceGitLab, "int_abd.2")} {
		if code := post(r, path, []byte(pipelineFailed), map[string]string{"X-Gitlab-Token": bad}); code != http.StatusUnauthorized {
			t.Fatalf("token %q: %d", bad, code)
		}
	}
	if code := post(r, path, []byte(pipelineFailed), map[string]string{"X-Gitlab-Token": secret(SourceGitLab)}); code != http.StatusAccepted {
		t.Fatalf("gitlab: %d", code)
	}
	if code := post(r, HookPath(SourceGitLab, "not-a-key"), []byte(pipelineFailed), nil); code != http.StatusNotFound {
		t.Fatalf("bad key: %d", code)
	}
	// The deploy-wide address is not mounted without its own token.
	if code := post(r, GitLabPath, []byte(pipelineFailed), map[string]string{"X-Gitlab-Token": secret(SourceGitLab)}); code != http.StatusMethodNotAllowed && code != http.StatusNotFound {
		t.Fatalf("deploy-wide path: %d", code)
	}

	// Jira: HMAC signature with the derived secret.
	body := []byte(jiraEvent)
	if code := post(r, HookPath(SourceJira, key), body, map[string]string{"X-Hub-Signature": "sha256=" + sign([]byte(secret(SourceGitLab)), body)}); code != http.StatusUnauthorized {
		t.Fatalf("jira wrong secret: %d", code)
	}
	if code := post(r, HookPath(SourceJira, key), body, map[string]string{"X-Hub-Signature": "sha256=" + sign([]byte(secret(SourceJira)), body)}); code != http.StatusAccepted {
		t.Fatalf("jira: %d", code)
	}

	// Cloud Monitoring: auth_token in the address.
	cm := HookPath(SourceCloudMonitoring, key)
	if code := post(r, cm+"?auth_token=nope", []byte(incident), nil); code != http.StatusUnauthorized {
		t.Fatalf("cm wrong: %d", code)
	}
	if code := post(r, cm+"?auth_token="+secret(SourceCloudMonitoring), []byte(incident), nil); code != http.StatusAccepted {
		t.Fatalf("cm: %d", code)
	}

	// Grafana: the contact point's HMAC signature.
	gb := []byte(grafanaAlerts)
	if code := post(r, HookPath(SourceGrafana, key), gb, map[string]string{GrafanaSignatureHeader: sign([]byte(secret(SourceGrafana)), gb)}); code != http.StatusAccepted {
		t.Fatalf("grafana: %d", code)
	}

	if len(pub.items) != 5 {
		t.Fatalf("items %d", len(pub.items))
	}
	for _, it := range pub.items {
		if it.IntegrationID != "int_abc" || it.IntegrationGeneration != 2 {
			t.Fatalf("item not stamped: %+v", it)
		}
	}
	// The stamp travels on the queue.
	b, _ := json.Marshal(pub.items[0])
	var back WorkItem
	if err := json.Unmarshal(b, &back); err != nil || back.IntegrationID != "int_abc" || back.IntegrationGeneration != 2 {
		t.Fatalf("%s", b)
	}

	// Without an integration key, no integration address exists.
	plain := newReceivers(pub)
	if code := post(plain, path, []byte(pipelineFailed), map[string]string{"X-Gitlab-Token": secret(SourceGitLab)}); code == http.StatusAccepted {
		t.Fatal("integration address served without a key")
	}
}

func TestConsumerChecksIntegrations(t *testing.T) {
	c, s, st, _, rec := newConsumer(t)
	ctx := context.Background()
	// No rule matches Jira issues.
	crew, err := s.CreateCrew(ctx, store.Crew{Slug: "ops", Name: "Ops", Namespace: "crew-ops", CreatedBy: "pat"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateBot(ctx, store.Bot{Name: "triage", CrewID: crew.ID, Goal: "triage", AgentRef: "crew-ops/triage", Status: store.BotActive,
		OwnerID: "pat"}); err != nil {
		t.Fatal(err)
	}
	ig, err := s.CreateIntegration(ctx, store.Integration{Kind: store.IntegrationJira, Name: "OPS", URL: "https://acme.atlassian.net/browse/OPS-1",
		BaseURL: "https://acme.atlassian.net", Target: "OPS", CrewID: crew.ID, DefaultBot: "triage", Enabled: true, CreatedBy: "pat"})
	if err != nil {
		t.Fatal(err)
	}
	issue := func(n string, gen int) WorkItem {
		return WorkItem{Project: "OPS", Source: SourceJira, Kind: KindIssue, State: "issue_created", ExternalID: "OPS-" + n, DedupeKey: "jira:OPS-" + n + ":t",
			ThreadKey: "jira:OPS-" + n, Title: "OPS-" + n, ReceivedAt: fixed, IntegrationID: ig.ID, IntegrationGeneration: gen}
	}

	if err := c.Handle(ctx, issue("1", 1)); err != nil {
		t.Fatal(err)
	}
	items, _ := s.ListWorkItems(ctx, store.WorkItemFilter{}, store.Page{})
	if len(items) != 1 || items[0].Bot != "triage" || items[0].CrewID != crew.ID || items[0].Status != store.WorkStarted || items[0].IntegrationID != ig.ID {
		t.Fatalf("routed to the default bot: %+v", items)
	}
	ds, _ := s.ListRoutingDecisions(ctx, store.RoutingFilter{WorkItemID: items[0].ID}, store.Page{})
	if len(ds) != 1 || ds[0].Rule != "integration:"+ig.ID || ds[0].Outcome != store.RouteRouted || ds[0].Code != CodeDefaultBot ||
		ds[0].Reason != "no rule matched; default bot triage of integration OPS chosen" {
		t.Fatalf("decision %+v", ds)
	}
	got, _ := s.GetIntegration(ctx, ig.ID)
	if got.Status != store.IntegrationConnected || !got.LastDeliveryAt.Equal(fixed) {
		t.Fatalf("delivery not stamped: %+v", got)
	}
	if len(st.Calls) != 1 || st.Calls[0].Rule != "integration:"+ig.ID {
		t.Fatalf("starts %+v", st.Calls)
	}

	// A sample is routed and started like a delivery, but does not turn a
	// waiting integration connected.
	fresh, err := s.CreateIntegration(ctx, store.Integration{Kind: store.IntegrationJira, Name: "PLAT", BaseURL: "https://acme.atlassian.net",
		Target: "PLAT", CrewID: crew.ID, DefaultBot: "triage", Enabled: true, CreatedBy: "pat"})
	if err != nil {
		t.Fatal(err)
	}
	sample := WorkItem{Project: "PLAT", Source: SourceJira, Kind: KindIssue, State: "issue_created", ExternalID: "PLAT-SAMPLE", DedupeKey: "sample:" + fresh.ID + ":1",
		ThreadKey: "sample:" + fresh.ID + ":1", Title: "[Sample] PLAT", ReceivedAt: fixed, IntegrationID: fresh.ID, IntegrationGeneration: 1, Sample: true}
	if err := c.Handle(ctx, sample); err != nil {
		t.Fatal(err)
	}
	if last := st.Calls[len(st.Calls)-1]; last.Item.ExternalID != "PLAT-SAMPLE" || last.Bot != "triage" || last.Rule != "integration:"+fresh.ID {
		t.Fatalf("sample start %+v", last)
	}
	if got, _ := s.GetIntegration(ctx, fresh.ID); got.Status != store.IntegrationWaiting || !got.LastDeliveryAt.IsZero() {
		t.Fatalf("a sample stamped the integration: %+v", got)
	}
	if err := s.DeleteIntegration(ctx, fresh.ID); err != nil {
		t.Fatal(err)
	}

	// Work no bot takes still belongs to the integration's crew, so its
	// members see it: a sample through an integration with a crew and no
	// default bot is unrouted, in that crew.
	nobot, err := s.CreateIntegration(ctx, store.Integration{Kind: store.IntegrationJira, Name: "DOCS", BaseURL: "https://acme.atlassian.net",
		Target: "DOCS", CrewID: crew.ID, Enabled: true, CreatedBy: "pat"})
	if err != nil {
		t.Fatal(err)
	}
	quiet := WorkItem{Project: "DOCS", Source: SourceJira, Kind: KindIssue, State: "issue_created", ExternalID: "DOCS-SAMPLE", DedupeKey: "sample:" + nobot.ID + ":1",
		ThreadKey: "sample:" + nobot.ID + ":1", Title: "[Sample] DOCS", ReceivedAt: fixed, IntegrationID: nobot.ID, IntegrationGeneration: 1, Sample: true}
	if err := c.Handle(ctx, quiet); err != nil {
		t.Fatal(err)
	}
	all, _ := s.ListWorkItems(ctx, store.WorkItemFilter{Source: SourceJira}, store.Page{})
	var unrouted store.WorkItem
	for _, it := range all {
		if it.DedupeKey == quiet.DedupeKey {
			unrouted = it
		}
	}
	if unrouted.Status != store.WorkUnrouted || unrouted.CrewID != crew.ID || unrouted.Bot != "" {
		t.Fatalf("unrouted item keeps its integration's crew: %+v", unrouted)
	}
	if err := s.DeleteIntegration(ctx, nobot.ID); err != nil {
		t.Fatal(err)
	}

	// A rule still comes first, but it cannot take an integration's work
	// to another crew: the ci rule names platform's ci-watcher, so the
	// pipeline stays with ops for a person instead of going to the default
	// bot or to platform (review H4).
	gl, _ := s.CreateIntegration(ctx, store.Integration{Kind: store.IntegrationGitLab, Name: "p", BaseURL: "https://gitlab.com", Target: "g/p",
		CrewID: crew.ID, DefaultBot: "triage", Enabled: true, CreatedBy: "pat"})
	p := pipeline("90", "failed")
	p.IntegrationID, p.IntegrationGeneration, p.Project = gl.ID, 1, "g/p"
	starts := len(st.Calls)
	if err := c.Handle(ctx, p); err != nil {
		t.Fatal(err)
	}
	glItems, err := s.ListWorkItems(ctx, store.WorkItemFilter{IntegrationID: gl.ID}, store.Page{Size: 1})
	if err != nil || len(glItems) != 1 {
		t.Fatalf("%v %v", glItems, err)
	}
	if d := lastDecision(t, s, glItems[0].ID); len(st.Calls) != starts || d.Rule != "ci" || d.Code != CodeOtherCrew ||
		d.Outcome != store.RouteUnrouted || d.CrewID != crew.ID || glItems[0].CrewID != crew.ID ||
		!strings.Contains(d.Reason, "chose crew platform") {
		t.Fatalf("rule first, own crew: %+v %+v", glItems[0], d)
	}

	// An old generation, a disabled or a deleted integration: dropped and recorded.
	if _, err := s.RotateIntegration(ctx, ig.ID); err != nil {
		t.Fatal(err)
	}
	if err := c.Handle(ctx, issue("2", 1)); err != nil {
		t.Fatal(err)
	}
	if err := c.Handle(ctx, issue("3", 2)); err != nil {
		t.Fatal(err)
	}
	ig, _ = s.GetIntegration(ctx, ig.ID)
	ig.Enabled = false
	if _, err := s.UpdateIntegration(ctx, ig); err != nil {
		t.Fatal(err)
	}
	if err := c.Handle(ctx, issue("4", 2)); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteIntegration(ctx, ig.ID); err != nil {
		t.Fatal(err)
	}
	if err := c.Handle(ctx, issue("5", 2)); err != nil {
		t.Fatal(err)
	}
	items, _ = s.ListWorkItems(ctx, store.WorkItemFilter{Source: SourceJira}, store.Page{})
	var keys []string
	for _, it := range items {
		keys = append(keys, it.ExternalID)
	}
	slices.Sort(keys)
	if !slices.Equal(keys, []string{"DOCS-SAMPLE", "OPS-1", "OPS-3", "PLAT-SAMPLE"}) {
		t.Fatalf("accepted %v", keys)
	}
	var refused []string
	for _, e := range rec.Events {
		if e.Type == ItemRefused {
			refused = append(refused, e.Detail["externalId"].(string))
		}
	}
	if !slices.Equal(refused, []string{"OPS-2", "OPS-4", "OPS-5"}) {
		t.Fatalf("refused %v", refused)
	}

	// Replaying an item whose integration is gone leaves it unrouted.
	var three store.WorkItem
	for _, it := range items {
		if it.ExternalID == "OPS-3" {
			three = it
		}
	}
	again, err := c.Replay(ctx, identity.Caller{ID: "pat"}, three.ID)
	if err != nil || again.Status != store.WorkUnrouted {
		t.Fatalf("replay %+v %v", again, err)
	}
}
