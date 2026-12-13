package api

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc/codes"

	wb "github.com/thehaymaker/kagent-porcelain/server/gen/workbench/v1"
	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/autocreate"
	"github.com/thehaymaker/kagent-porcelain/server/internal/bot"
	"github.com/thehaymaker/kagent-porcelain/server/internal/crew"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/ingest"
	"github.com/thehaymaker/kagent-porcelain/server/internal/notify"
	"github.com/thehaymaker/kagent-porcelain/server/internal/readiness"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// creds stands in for Substrate's credential provider.
type creds struct {
	mu      sync.Mutex
	allowed []string
}

func (c *creds) Allow(_ context.Context, namespaces []string) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	changed := false
	for _, n := range namespaces {
		if !slices.Contains(c.allowed, n) {
			c.allowed, changed = append(c.allowed, n), true
		}
	}
	return changed, nil
}

type notices struct {
	mu   sync.Mutex
	sent []struct {
		to []string
		n  notify.Notice
	}
}

func (n *notices) Notify(_ context.Context, to []string, notice notify.Notice) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.sent = append(n.sent, struct {
		to []string
		n  notify.Notice
	}{to, notice})
}

const createRules = `
rules:
  - name: failed-pipelines
    match: {source: gitlab, kind: pipeline, state: failed}
    bot: ci-watcher
    crew: platform
  - name: merge-requests
    match: {source: gitlab, kind: merge_request}
    bot: mr-reviewer
    crew: apps
  - name: odd
    match: {source: gitlab, kind: issue}
    bot: no-such-bot
    crew: apps
`

type createWorld struct {
	srv      *Server
	s        *store.Store
	as       *identity.Caller
	consumer *ingest.Consumer
	crews    *crew.Service
	keys     *crew.FakeKeys
	creds    *creds
	notices  *notices
	rec      *audit.Memory
	apps     store.Crew
}

var (
	pat    = identity.Caller{ID: "pat", Groups: []string{"platform", "requesters"}}
	bobM   = identity.Caller{ID: "bob", Groups: []string{"requesters", "approvers"}}
	aliceR = identity.Caller{ID: "alice", Groups: []string{"requesters"}}
)

func newCreateWorld(t *testing.T) createWorld {
	t.Helper()
	srv, s, as := newServer(t)
	ctx := context.Background()
	_ = s.UpsertPerson(ctx, store.Person{ID: "pat", Groups: []string{"platform", "requesters"}})
	rec := &audit.Memory{}
	keys, cr := &crew.FakeKeys{}, &creds{}
	crews := &crew.Service{Store: s, Audit: rec, Org: srv.Policy,
		Provisioner: &crew.Provisioner{Kube: &crew.FakeKube{}, Keys: keys, Credentials: cr}}
	apps, err := s.CreateCrew(ctx, store.Crew{Slug: "apps", Name: "Apps", Namespace: "crew-apps", CreatedBy: "pat"}, []store.CrewMember{
		{Kind: store.CrewMemberPerson, Subject: "bob", Role: store.CrewRoleMaint},
		{Kind: store.CrewMemberPerson, Subject: "alice", Role: store.CrewRoleMember}})
	if err != nil {
		t.Fatal(err)
	}
	bots := &bot.Service{Store: s, Audit: rec, CrewTools: crews, Sessions: &botSessions{fail: map[string]bool{}}}
	consumer := &ingest.Consumer{Store: s, Starter: bots, Crews: crews, Audit: rec, HasTemplate: bot.HasTemplate}
	r, err := ingest.ParseRules([]byte(createRules))
	if err != nil {
		t.Fatal(err)
	}
	consumer.SetRules(r)
	n := &notices{}
	srv.Crews, srv.WorkCrews, srv.Bots, srv.Ingest = crews, crews, bots, consumer
	srv.Missing = &autocreate.Service{Store: s, Crews: crews, Bots: bots, Items: consumer, Notify: n, Audit: rec,
		PlatformGroups: []string{"platform"}, BudgetCents: 2000}
	srv.Missing.Rules = consumer.Rules
	srv.Readiness = &readiness.Service{Store: s, Crews: crews, Rules: consumer.Rules, HasTemplate: bot.HasTemplate}
	return createWorld{srv: srv, s: s, as: as, consumer: consumer, crews: crews, keys: keys, creds: cr, notices: n, rec: rec, apps: apps}
}

func (w createWorld) arrive(t *testing.T, kind, state, id string) store.WorkItem {
	t.Helper()
	ctx := context.Background()
	if err := w.consumer.Handle(ctx, ingest.WorkItem{Source: ingest.SourceGitLab, Kind: kind, State: state, ExternalID: id,
		DedupeKey: "gitlab:" + kind + ":" + id + ":" + state, ThreadKey: "gitlab:" + kind + ":" + id, Title: kind + " " + id,
		ReplyTo: map[string]string{"project": "42"}, ReceivedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	items, err := w.s.ListWorkItems(ctx, store.WorkItemFilter{}, store.Page{Size: 50})
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range items {
		if it.ExternalID == id {
			return it
		}
	}
	t.Fatalf("no item %s", id)
	return store.WorkItem{}
}

func (w createWorld) item(t *testing.T, as identity.Caller, id string) *wb.GetWorkItemResponse {
	t.Helper()
	*w.as = as
	got, err := w.srv.GetWorkItem(context.Background(), &wb.GetWorkItemRequest{Id: id})
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// A rule naming crew platform, which does not exist, leaves the item
// unrouted with crew.missing; only a platform engineer is offered Create;
// pressing it makes the Platform crew, owned by the platform admins, on the
// created-crew budget, with its bots from the templates, and starts the
// item's bot (P1.24).
func TestCreateMissingPlatformCrew(t *testing.T) {
	w := newCreateWorld(t)
	ctx := context.Background()
	it := w.arrive(t, ingest.KindPipeline, "failed", "p1")
	if it.Status != store.WorkUnrouted || it.SessionID != "" || it.Bot != "" {
		t.Fatalf("waits, unrouted, without starting: %+v", it)
	}
	got := w.item(t, pat, it.ID)
	d := got.Decisions[0]
	if d.Code != ingest.CodeCrewMissing || d.MissingCrew != "platform" || d.MissingBot != "ci-watcher" || !strings.Contains(d.Reason, "crew platform, which does not exist") {
		t.Fatalf("%+v", d)
	}
	o := d.Create
	if o == nil || !o.CanCreate || !o.NewCrew || o.Crew != "platform" || o.Rule != "rule failed-pipelines" ||
		!slices.Equal(o.Bots, []string{"triage", "implementer", "mr-reviewer", "ci-watcher", "dependency-maintainer", "docs-writer", "oncall-investigator"}) {
		t.Fatalf("%+v", o)
	}

	// Someone who may not create crews is not offered it, and is refused.
	*w.as = aliceR
	if _, err := w.srv.CreateMissing(ctx, &wb.CreateMissingRequest{Crew: "platform", Bot: "ci-watcher"}); code(err) != codes.PermissionDenied {
		t.Fatalf("a requester creates crews: %v", err)
	}
	rr, err := w.srv.GetReadiness(ctx, &wb.GetReadinessRequest{Kind: wb.ReadinessKind_READINESS_KIND_ROUTING_RULES})
	if err != nil {
		t.Fatal(err)
	}
	var flag *wb.ReadinessCheck
	for _, c := range rr.Checks {
		if c.Code == readiness.CrewMissing {
			flag = c
		}
	}
	if flag == nil || flag.Create == nil || flag.Create.CanCreate || !strings.Contains(flag.Create.WhyNot, "Only platform engineers") ||
		!strings.Contains(flag.Message, "Rule failed-pipelines names crew platform, which does not exist") {
		t.Fatalf("%+v", flag)
	}
	if _, err := w.s.GetCrewBySlug(ctx, "platform"); err == nil {
		t.Fatal("created without Create")
	}

	*w.as = pat
	res, err := w.srv.CreateMissing(ctx, &wb.CreateMissingRequest{WorkItemId: it.ID})
	if err != nil {
		t.Fatal(err)
	}
	if !res.NewCrew || res.Crew.Slug != "platform" || res.Crew.MonthlyBudgetCents != 2000 || len(res.Bots) != 7 {
		t.Fatalf("%+v", res)
	}
	if res.Item == nil || res.Item.Status != store.WorkStarted || res.Item.Bot != "ci-watcher" || res.Item.CrewId != res.Crew.Id {
		t.Fatalf("the item starts its bot: %+v", res.Item)
	}
	// Platform admins own it: the platform group, not pat by name.
	members, _ := w.s.CrewMembers(ctx, res.Crew.Id)
	if len(members) != 1 || members[0].Kind != store.CrewMemberGroup || members[0].Subject != "platform" || members[0].Role != store.CrewRoleMaint {
		t.Fatalf("%+v", members)
	}
	// Provisioned as CreateCrew does: a key with the budget, and the
	// credential provider lets its namespace use its Secrets.
	if b, ok := w.keys.Budget("crew-platform"); !ok || !b.Capped || b.MonthlyCents != 2000 {
		t.Fatalf("key budget %+v %v", b, ok)
	}
	if !slices.Contains(w.creds.allowed, "crew-platform") {
		t.Fatalf("credential policy %v", w.creds.allowed)
	}
	bots, _ := w.s.ListBots(ctx, store.BotFilter{CrewID: res.Crew.Id}, store.Page{Size: 50})
	level := map[string]string{}
	for _, b := range bots {
		if b.Status != store.BotActive || b.OwnerID != "pat" || b.AgentRef != "crew-platform/"+b.Name {
			t.Fatalf("%+v", b)
		}
		level[b.Name] = b.Autonomy
	}
	if level["implementer"] != store.AutonomyDraft || level["dependency-maintainer"] != store.AutonomySuggest || level["docs-writer"] != store.AutonomySuggest {
		t.Fatalf("%v", level)
	}
	if !slices.ContainsFunc(w.rec.Events, func(e store.AuditEvent) bool { return e.Type == autocreate.EventCreated && e.ActorID == "pat" }) {
		t.Fatal("not audited")
	}
	if len(w.notices.sent) != 1 || !slices.Contains(w.notices.sent[0].to, "pat") || !strings.Contains(w.notices.sent[0].n.Title, "Crew platform was created") {
		t.Fatalf("%+v", w.notices.sent)
	}
	// Pressing it again finds nothing to make.
	if _, err := w.srv.CreateMissing(ctx, &wb.CreateMissingRequest{Crew: "platform", Bot: "ci-watcher"}); code(err) != codes.AlreadyExists {
		t.Fatalf("%v", err)
	}
}

// A rule naming a bot an existing crew lacks leaves the item with
// bot.missing; the crew's maintainer adds it from its template once the
// crew may use its tools, and the item starts it. A member may not.
func TestCreateMissingBot(t *testing.T) {
	w := newCreateWorld(t)
	ctx := context.Background()
	it := w.arrive(t, ingest.KindMergeRequest, "opened", "mr1")
	if it.Status != store.WorkUnrouted || it.CrewID != w.apps.ID {
		t.Fatalf("%+v", it)
	}
	d := w.item(t, bobM, it.ID).Decisions[0]
	if d.Code != ingest.CodeBotMissing || d.MissingBot != "mr-reviewer" || d.CrewId != w.apps.ID || d.MissingCrew != "" {
		t.Fatalf("%+v", d)
	}
	// The crew may not use the reviewer's tools yet: a maintainer cannot
	// grant them, so is not offered Create.
	if o := d.Create; o == nil || o.CanCreate || !strings.Contains(o.WhyNot, "platform engineer grants") {
		t.Fatalf("%+v", o)
	}
	tmpl, _ := bot.Template("mr-reviewer")
	var grants []store.CrewToolGrant
	for _, g := range tmpl.Spec.ToolGrants {
		grants = append(grants, store.CrewToolGrant{Server: g.Server, Tool: "*"})
	}
	if _, err := w.crews.SetGrants(ctx, crew.Actor{ID: "pat", Platform: true}, w.apps.ID, grants); err != nil {
		t.Fatal(err)
	}
	if o := w.item(t, aliceR, it.ID).Decisions[0].Create; o == nil || o.CanCreate || !strings.Contains(o.WhyNot, "maintainers") {
		t.Fatalf("a member is offered Create: %+v", o)
	}
	*w.as = aliceR
	if _, err := w.srv.CreateMissing(ctx, &wb.CreateMissingRequest{WorkItemId: it.ID}); code(err) != codes.PermissionDenied {
		t.Fatalf("%v", err)
	}
	if o := w.item(t, bobM, it.ID).Decisions[0].Create; o == nil || !o.CanCreate || o.NewCrew || !slices.Equal(o.Bots, []string{"mr-reviewer"}) {
		t.Fatalf("%+v", o)
	}
	*w.as = bobM
	res, err := w.srv.CreateMissing(ctx, &wb.CreateMissingRequest{WorkItemId: it.ID})
	if err != nil {
		t.Fatal(err)
	}
	if res.NewCrew || res.Crew.Id != w.apps.ID || !slices.Equal(res.Bots, []string{"mr-reviewer"}) {
		t.Fatalf("%+v", res)
	}
	if res.Item == nil || res.Item.Status != store.WorkStarted || res.Item.Bot != "mr-reviewer" {
		t.Fatalf("%+v", res.Item)
	}
	b, err := w.s.FindBot(ctx, w.apps.ID, "mr-reviewer")
	if err != nil || b.OwnerID != "bob" || b.Status != store.BotActive || b.AgentRef != "crew-apps/mr-reviewer" {
		t.Fatalf("%+v %v", b, err)
	}
	if len(w.notices.sent) != 1 || !slices.Contains(w.notices.sent[0].to, "bob") || !strings.Contains(w.notices.sent[0].n.Title, "mr-reviewer was added to crew apps") {
		t.Fatalf("%+v", w.notices.sent)
	}
}

// A rule naming a bot no template makes still fails with a clear reason,
// and no Create is offered or carried out.
func TestCreateMissingUnknownTemplate(t *testing.T) {
	w := newCreateWorld(t)
	ctx := context.Background()
	it := w.arrive(t, ingest.KindIssue, "opened", "i1")
	d := w.item(t, pat, it.ID).Decisions[0]
	if it.Status != store.WorkUnrouted || d.Code != ingest.CodeNoTemplate || d.Create != nil || !strings.Contains(d.Reason, "no template makes") {
		t.Fatalf("%+v %+v", it, d)
	}
	*w.as = pat
	if _, err := w.srv.CreateMissing(ctx, &wb.CreateMissingRequest{WorkItemId: it.ID}); code(err) != codes.FailedPrecondition {
		t.Fatalf("%v", err)
	}
	if _, err := w.srv.CreateMissing(ctx, &wb.CreateMissingRequest{Crew: "apps", Bot: "no-such-bot"}); code(err) != codes.FailedPrecondition {
		t.Fatalf("%v", err)
	}
	if _, err := w.srv.CreateMissing(ctx, &wb.CreateMissingRequest{Crew: "ops", Bot: "no-such-bot"}); code(err) != codes.FailedPrecondition {
		t.Fatalf("%v", err)
	}
	if _, err := w.s.GetCrewBySlug(ctx, "ops"); err == nil {
		t.Fatal("a crew was made for an unknown template")
	}
}

// Another named crew gets at least the bot the rule names, owned by the
// person who pressed Create.
func TestCreateMissingOtherCrew(t *testing.T) {
	w := newCreateWorld(t)
	ctx := context.Background()
	*w.as = pat
	res, err := w.srv.CreateMissing(ctx, &wb.CreateMissingRequest{Crew: "data-team", Bot: "docs-writer", Rule: "rule docs"})
	if err != nil {
		t.Fatal(err)
	}
	if !res.NewCrew || res.Crew.Name != "Data Team" || !slices.Equal(res.Bots, []string{"docs-writer"}) || res.Crew.MonthlyBudgetCents != 2000 {
		t.Fatalf("%+v", res)
	}
	members, _ := w.s.CrewMembers(ctx, res.Crew.Id)
	if len(members) != 1 || members[0].Subject != "pat" || members[0].Role != store.CrewRoleMaint {
		t.Fatalf("%+v", members)
	}
}

// Create's crew gets its bots' Agents from the server, with no deploy
// (P1.29): provisioning copies the prerequisites into the new namespace,
// then each bot's AgentTemplate and Agent are applied there, labelled as
// the server's; the Dependency maintainer's binds no GitLab write tool.
func TestCreatedCrewBotsGetAgents(t *testing.T) {
	w := newCreateWorld(t)
	ctx := context.Background()
	kube := &crew.FakeKube{}
	_ = kube.EnsureNamespace(ctx, "kagent", nil)
	kube.PutObject(crew.HarnessGVK, "kagent", "kagent-default", crew.Object{Spec: map[string]any{
		"substrate": map[string]any{"workerPoolRef": map[string]any{"name": "kagent-default"}}}})
	kube.PutObject(crew.WorkerPoolGVK, "kagent", "kagent-default", crew.Object{Spec: map[string]any{"replicas": int64(1)}})
	for _, s := range append(slices.Clone(crew.DefaultBotServers), crew.DefaultOptionalBotServers...) {
		kube.PutObject(crew.RemoteMCPServerGVK, "kagent", s, crew.Object{Spec: map[string]any{"url": "http://" + s}})
	}
	p := w.crews.Provisioner
	p.Kube = kube
	p.Model = &crew.GatewayModel{Name: "workbench-gemini", BaseURL: "http://gateway/v1", Model: "gemini-x"}
	p.Bots = &crew.BotPrerequisites{From: "kagent", Harness: crew.DefaultBotHarness, Servers: crew.DefaultBotServers,
		OptionalServers: crew.DefaultOptionalBotServers}
	w.srv.Bots.Agents = &bot.Agents{Kube: kube, Models: p}

	it := w.arrive(t, ingest.KindPipeline, "failed", "p1")
	*w.as = pat
	res, err := w.srv.CreateMissing(ctx, &wb.CreateMissingRequest{WorkItemId: it.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Bots) != 7 || res.Item == nil || res.Item.Status != store.WorkStarted {
		t.Fatalf("%+v", res)
	}
	bots, _ := w.s.ListBots(ctx, store.BotFilter{CrewID: res.Crew.Id}, store.Page{Size: 50})
	for _, b := range bots {
		if b.AgentError != "" {
			t.Errorf("%s: %s", b.Name, b.AgentError)
		}
		a, ok := kube.Object(bot.AgentGVK, "crew-platform", b.Name)
		if !ok || a.Labels[bot.LabelManagedBy] != bot.ManagedByServer || a.Labels[bot.LabelBotID] != b.ID {
			t.Errorf("%s: Agent %v %v", b.Name, ok, a.Labels)
		}
		tpl, ok := kube.Object(bot.AgentTemplateGVK, "crew-platform", b.Name)
		if !ok {
			t.Errorf("%s: no AgentTemplate", b.Name)
			continue
		}
		if b.Name != "dependency-maintainer" {
			continue
		}
		tools, _ := tpl.Spec["tools"].([]any)
		for _, x := range tools {
			mcp := x.(map[string]any)["mcp"].(map[string]any)
			if mcp["server"].(map[string]any)["name"] != "gitlab-mcp" {
				continue
			}
			for _, n := range mcp["tools"].([]any) {
				if !autocreate.GitLabReadTool(n.(string)) {
					t.Errorf("the report-only Dependency maintainer's Agent binds %s", n)
				}
			}
		}
		if b.Autonomy != store.AutonomySuggest || !strings.Contains(b.Goal, autocreate.ReportOnlyNote) {
			t.Errorf("%+v", b)
		}
	}
	if _, ok := kube.ConfigMaps["crew-platform/workbench-bot-prompts"]; !ok {
		t.Error("no prompts ConfigMap")
	}
}
