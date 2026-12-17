package readiness

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/thehaymaker/kagent-porcelain/server/internal/crew"
	"github.com/thehaymaker/kagent-porcelain/server/internal/ingest"
	"github.com/thehaymaker/kagent-porcelain/server/internal/kagent"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

type fakeStore struct {
	integrations map[string]store.Integration
	crews        map[string]store.Crew
	bots         map[string]store.Bot
	grants       map[string][]store.CrewToolGrant
	spent        map[string]int64
}

func (f *fakeStore) GetIntegration(_ context.Context, id string) (store.Integration, error) {
	if i, ok := f.integrations[id]; ok {
		return i, nil
	}
	return store.Integration{}, store.ErrNotFound
}

func (f *fakeStore) GetCrew(_ context.Context, id string) (store.Crew, error) {
	if c, ok := f.crews[id]; ok {
		return c, nil
	}
	return store.Crew{}, store.ErrNotFound
}

func (f *fakeStore) GetCrewBySlug(_ context.Context, slug string) (store.Crew, error) {
	for _, c := range f.crews {
		if c.Slug == slug {
			return c, nil
		}
	}
	return store.Crew{}, store.ErrNotFound
}

func (f *fakeStore) GetBot(_ context.Context, id string) (store.Bot, error) {
	if b, ok := f.bots[id]; ok {
		return b, nil
	}
	return store.Bot{}, store.ErrNotFound
}

func (f *fakeStore) FindBot(_ context.Context, crewID, name string) (store.Bot, error) {
	for _, b := range f.bots {
		if b.CrewID == crewID && b.Name == name && b.Status != store.BotRetired {
			return b, nil
		}
	}
	return store.Bot{}, store.ErrNotFound
}

func (f *fakeStore) CrewToolGrants(_ context.Context, id string) ([]store.CrewToolGrant, error) {
	return f.grants[id], nil
}

func (f *fakeStore) CrewSpentMicros(_ context.Context, id string, _ time.Time) (int64, error) {
	return f.spent[id], nil
}

type fakeCrews struct {
	budgets map[string]crew.KeyBudget
	store   *fakeStore
}

func (f fakeCrews) KeyBudget(_ context.Context, c store.Crew) (crew.KeyBudget, error) {
	return f.budgets[c.ID], nil
}

func (f fakeCrews) Allowed(_ context.Context, crewID, server, tool string) (bool, error) {
	for _, g := range f.store.grants[crewID] {
		if g.Server == server && (g.Tool == "*" || g.Tool == tool) {
			return true, nil
		}
	}
	return false, nil
}

type fakeCluster struct {
	agents    map[string]kagent.AgentState
	harnesses map[string][]string
	servers   map[string][]string
	err       error
}

func (f fakeCluster) Agent(_ context.Context, ns, name string) (kagent.AgentState, error) {
	return f.agents[ns+"/"+name], f.err
}

func (f fakeCluster) Harnesses(_ context.Context, ns string) ([]string, error) {
	return f.harnesses[ns], f.err
}

func (f fakeCluster) ToolServers(_ context.Context, ns string) ([]string, error) {
	return f.servers[ns], f.err
}

// world is a crew that is ready for work: provisioned, a gateway key, a
// budget with room, GitLab tools granted and the bot pack deployed, an
// active Triage bot on a ready Agent, and a connected GitLab integration
// with a token and Triage as its default bot. Each test breaks one thing.
func world() (*Service, *fakeStore, *fakeCluster) {
	fs := &fakeStore{
		crews: map[string]store.Crew{"c1": {ID: "c1", Slug: "e2e", Name: "E2E", Namespace: "crew-e2e", ProvisionState: store.CrewReady,
			LiteLLMKeyRef: "crew-e2e/litellm-key"}},
		grants: map[string][]store.CrewToolGrant{"c1": {{Server: "gitlab-mcp", Tool: "*"}, {Server: "workbench-api", Tool: "*"}}},
		spent:  map[string]int64{"c1": 120 * 10_000},
		bots: map[string]store.Bot{"b1": {ID: "b1", Name: "triage", CrewID: "c1", Status: store.BotActive, AgentRef: "crew-e2e/triage",
			ToolGrants: []store.ToolGrant{{Server: "workbench-api", Tools: []string{"workbench_reply_to_work_item"}}, {Server: "gitlab-mcp", Tools: []string{"gitlab_get_file"}}}}},
		integrations: map[string]store.Integration{"i1": {ID: "i1", Kind: store.IntegrationGitLab, Name: "workbench-sample", CrewID: "c1", DefaultBot: "triage",
			Enabled: true, Status: store.IntegrationConnected, Credential: []byte("sealed"), CredentialHint: "glpat-…abcd"}},
	}
	cl := &fakeCluster{
		agents:    map[string]kagent.AgentState{"crew-e2e/triage": {Found: true, Ready: true}},
		harnesses: map[string][]string{"crew-e2e": {Harness}},
		servers:   map[string][]string{"crew-e2e": {"gitlab-mcp", "workbench-api"}},
	}
	s := &Service{Store: fs, Crews: fakeCrews{budgets: map[string]crew.KeyBudget{"c1": {Capped: true, MonthlyCents: 5000}}, store: fs}, Cluster: cl,
		Now: func() time.Time { return time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC) }}
	return s, fs, cl
}

func find(t *testing.T, checks []Check, code string) Check {
	t.Helper()
	for _, c := range checks {
		if c.Code == code {
			return c
		}
	}
	t.Fatalf("no %s check in %+v", code, checks)
	return Check{}
}

func absent(t *testing.T, checks []Check, code string) {
	t.Helper()
	for _, c := range checks {
		if c.Code == code {
			t.Fatalf("unexpected %s check: %+v", code, c)
		}
	}
}

func integration(t *testing.T, s *Service) []Check {
	t.Helper()
	checks, err := s.Integration(context.Background(), "i1")
	if err != nil {
		t.Fatal(err)
	}
	return checks
}

func crewChecks(t *testing.T, s *Service) []Check {
	t.Helper()
	checks, err := s.Crew(context.Background(), "c1")
	if err != nil {
		t.Fatal(err)
	}
	return checks
}

func botChecks(t *testing.T, s *Service) []Check {
	t.Helper()
	checks, err := s.Bot(context.Background(), "b1", false)
	if err != nil {
		t.Fatal(err)
	}
	return checks
}

func wantStatus(t *testing.T, c Check, st Status, says string) {
	t.Helper()
	if c.Status != st || !strings.Contains(c.Message, says) {
		t.Fatalf("%s: status %d %q; want %d saying %q", c.Code, c.Status, c.Message, st, says)
	}
}

func TestReadyWorld(t *testing.T) {
	s, _, _ := world()
	checks := integration(t, s)
	for _, c := range checks {
		if c.Status == NeedsYou {
			t.Errorf("%s needs you: %s", c.Code, c.Message)
		}
	}
	if !AllReady(checks) {
		t.Fatal("not ready")
	}
	// The integration's checklist carries its crew's and its default bot's.
	if find(t, checks, CrewBudgetSpent).SubjectKind != KindCrew || find(t, checks, BotAgentMissing).SubjectID != "b1" {
		t.Fatal("missing crew or bot checks")
	}
}

func TestIntegrationOff(t *testing.T) {
	s, fs, _ := world()
	ig := fs.integrations["i1"]
	ig.Enabled = false
	fs.integrations["i1"] = ig
	c := find(t, integration(t, s), IntegrationOff)
	wantStatus(t, c, NeedsYou, "Turned off")
	if c.Fix.Link != "/integrations/i1" {
		t.Fatal(c.Fix)
	}
}

func TestIntegrationNoCrew(t *testing.T) {
	s, fs, _ := world()
	ig := fs.integrations["i1"]
	ig.CrewID, ig.DefaultBot = "", ""
	fs.integrations["i1"] = ig
	checks := integration(t, s)
	wantStatus(t, find(t, checks, IntegrationNoCrew), NeedsYou, "No crew")
	absent(t, checks, CrewBudgetSpent)
}

func TestIntegrationNoDefaultBot(t *testing.T) {
	s, fs, _ := world()
	ig := fs.integrations["i1"]
	ig.DefaultBot = ""
	fs.integrations["i1"] = ig
	checks := integration(t, s)
	c := find(t, checks, IntegrationNoDefaultBot)
	wantStatus(t, c, NeedsYou, "No default bot")
	if c.Fix.Label != "Choose a default bot" || c.Fix.Link != "/integrations/i1" || AllReady(checks) {
		t.Fatal(c)
	}
}

func TestIntegrationDefaultBotInactive(t *testing.T) {
	s, fs, _ := world()
	b := fs.bots["b1"]
	b.Status = store.BotDraft
	fs.bots["b1"] = b
	checks := integration(t, s)
	c := find(t, checks, IntegrationDefaultBotInactive)
	wantStatus(t, c, NeedsYou, "triage is a draft")
	if c.Fix.Link != "/bots/b1" || c.Fix.Label != "Turn the bot on" {
		t.Fatal(c.Fix)
	}
	// Said once, by the integration, not again as the bot's own check.
	absent(t, checks, BotDraft)

	delete(fs.bots, "b1")
	wantStatus(t, find(t, integration(t, s), IntegrationDefaultBotInactive), NeedsYou, "no longer exists")
}

func TestIntegrationWaiting(t *testing.T) {
	s, fs, _ := world()
	ig := fs.integrations["i1"]
	ig.Status = store.IntegrationWaiting
	fs.integrations["i1"] = ig
	wantStatus(t, find(t, integration(t, s), IntegrationWaiting), Optional, "Nothing has arrived")
	ig.Status, ig.StatusDetail = store.IntegrationNeedsAttention, "GitLab refused the token."
	fs.integrations["i1"] = ig
	wantStatus(t, find(t, integration(t, s), IntegrationWaiting), NeedsYou, "refused the token")
}

func TestIntegrationNoToken(t *testing.T) {
	s, fs, _ := world()
	wantStatus(t, find(t, integration(t, s), IntegrationNoToken), Ready, "glpat-…abcd")
	ig := fs.integrations["i1"]
	ig.Credential = nil
	fs.integrations["i1"] = ig
	wantStatus(t, find(t, integration(t, s), IntegrationNoToken), NeedsYou, "bots cannot reply")
	s.WriteBack = func(source string) bool { return source == store.IntegrationGitLab }
	wantStatus(t, find(t, integration(t, s), IntegrationNoToken), Optional, "write-back token")
	// Alert sources have no token to store.
	ig.Kind = store.IntegrationGrafana
	fs.integrations["i1"] = ig
	absent(t, integration(t, s), IntegrationNoToken)
}

func TestIntegrationLabelFilter(t *testing.T) {
	s, _, _ := world()
	// Decision 17: never required.
	wantStatus(t, find(t, integration(t, s), IntegrationLabelFilter), Optional, "certain labels")
}

func TestCrewNotProvisioned(t *testing.T) {
	s, fs, cl := world()
	c := fs.crews["c1"]
	c.ProvisionState, c.ProvisionError = store.CrewFailed, "namespace: forbidden"
	fs.crews["c1"] = c
	cl.err = errors.New("must not be asked")
	checks := crewChecks(t, s)
	wantStatus(t, find(t, checks, CrewNotProvisioned), NeedsYou, "namespace: forbidden")
	absent(t, checks, CrewPrerequisitesMissing)
	c.ProvisionState = store.CrewPending
	fs.crews["c1"] = c
	wantStatus(t, find(t, crewChecks(t, s), CrewNotProvisioned), NeedsYou, "not set up yet")
}

func TestCrewNoGatewayKey(t *testing.T) {
	s, fs, _ := world()
	wantStatus(t, find(t, crewChecks(t, s), CrewNoGatewayKey), Ready, "gateway")
	c := fs.crews["c1"]
	c.LiteLLMKeyRef = ""
	fs.crews["c1"] = c
	wantStatus(t, find(t, crewChecks(t, s), CrewNoGatewayKey), NeedsYou, "No model gateway key")
}

func TestCrewBudgetSpent(t *testing.T) {
	s, fs, _ := world()
	wantStatus(t, find(t, crewChecks(t, s), CrewBudgetSpent), Ready, "Spent $1.20 of $50.00")
	fs.spent["c1"] = 5000 * 10_000
	c := find(t, crewChecks(t, s), CrewBudgetSpent)
	wantStatus(t, c, NeedsYou, "Spent $50.00 of $50.00")
	if c.Fix.Label != "Raise the budget" || c.Fix.Link != "/crews/c1" {
		t.Fatal(c.Fix)
	}
	s.Crews = fakeCrews{budgets: map[string]crew.KeyBudget{}, store: fs}
	wantStatus(t, find(t, crewChecks(t, s), CrewBudgetSpent), Ready, "No monthly cap")
}

func TestCrewNoToolGrants(t *testing.T) {
	s, fs, _ := world()
	wantStatus(t, find(t, crewChecks(t, s), CrewNoToolGrants), Ready, "gitlab-mcp, workbench-api")
	fs.grants["c1"] = nil
	wantStatus(t, find(t, crewChecks(t, s), CrewNoToolGrants), NeedsYou, "No tools")
}

func TestCrewPrerequisitesMissing(t *testing.T) {
	s, _, cl := world()
	wantStatus(t, find(t, crewChecks(t, s), CrewPrerequisitesMissing), Ready, "Harness")
	cl.harnesses["crew-e2e"] = nil
	cl.servers["crew-e2e"] = []string{"workbench-api"}
	wantStatus(t, find(t, crewChecks(t, s), CrewPrerequisitesMissing), NeedsYou, "Harness kagent-default, RemoteMCPServer gitlab-mcp")
	cl.err = errors.New("kagent is restarting")
	wantStatus(t, find(t, crewChecks(t, s), CrewPrerequisitesMissing), Optional, "could not check")
	s.Cluster = nil
	absent(t, crewChecks(t, s), CrewPrerequisitesMissing)
}

func TestBotDraft(t *testing.T) {
	s, fs, _ := world()
	wantStatus(t, find(t, botChecks(t, s), BotDraft), Ready, "Active")
	b := fs.bots["b1"]
	b.Status = store.BotDraft
	fs.bots["b1"] = b
	c := find(t, botChecks(t, s), BotDraft)
	wantStatus(t, c, NeedsYou, "draft")
	if c.Fix.Label != "Turn on" || c.Fix.Link != "/bots/b1" {
		t.Fatal(c.Fix)
	}
}

func TestBotPaused(t *testing.T) {
	s, fs, _ := world()
	b := fs.bots["b1"]
	b.Status = store.BotPaused
	fs.bots["b1"] = b
	checks := botChecks(t, s)
	wantStatus(t, find(t, checks, BotPaused), NeedsYou, "Paused")
	absent(t, checks, BotDraft)
}

func TestBotRetired(t *testing.T) {
	s, fs, _ := world()
	b := fs.bots["b1"]
	b.Status = store.BotRetired
	fs.bots["b1"] = b
	checks := botChecks(t, s)
	wantStatus(t, find(t, checks, BotRetired), NeedsYou, "Retired")
	if len(checks) != 1 {
		t.Fatalf("a retired bot has nothing else to fix: %+v", checks)
	}
}

func TestBotAgentMissing(t *testing.T) {
	s, fs, cl := world()
	wantStatus(t, find(t, botChecks(t, s), BotAgentMissing), Ready, "crew-e2e/triage is ready")
	delete(cl.agents, "crew-e2e/triage")
	wantStatus(t, find(t, botChecks(t, s), BotAgentMissing), NeedsYou, "does not exist")
	b := fs.bots["b1"]
	b.AgentRef = ""
	fs.bots["b1"] = b
	wantStatus(t, find(t, botChecks(t, s), BotAgentMissing), NeedsYou, "isn't linked to an agent")
}

func TestBotAgentNotReady(t *testing.T) {
	s, _, cl := world()
	cl.agents["crew-e2e/triage"] = kagent.AgentState{Found: true, Reason: "ModelConfig workbench-gemini not found"}
	checks := botChecks(t, s)
	wantStatus(t, find(t, checks, BotAgentNotReady), NeedsYou, "workbench-gemini not found")
	absent(t, checks, BotAgentMissing)
}

func TestBotNoTools(t *testing.T) {
	s, fs, _ := world()
	b := fs.bots["b1"]
	b.ToolGrants = nil
	fs.bots["b1"] = b
	checks := botChecks(t, s)
	wantStatus(t, find(t, checks, BotNoTools), NeedsYou, "No tools")
	absent(t, checks, BotToolsNotGranted)
}

func TestBotToolsNotGranted(t *testing.T) {
	s, fs, _ := world()
	wantStatus(t, find(t, botChecks(t, s), BotToolsNotGranted), Ready, "every tool")
	fs.grants["c1"] = []store.CrewToolGrant{{Server: "workbench-api", Tool: "*"}}
	c := find(t, botChecks(t, s), BotToolsNotGranted)
	wantStatus(t, c, NeedsYou, "gitlab-mcp/gitlab_get_file")
	if c.Fix.Link != "/crews/c1" {
		t.Fatal(c.Fix)
	}
}

func TestBotPrerequisitesMissing(t *testing.T) {
	s, _, cl := world()
	wantStatus(t, find(t, botChecks(t, s), BotPrerequisitesMissing), Ready, "Harness")
	cl.servers["crew-e2e"] = []string{"workbench-api"}
	wantStatus(t, find(t, botChecks(t, s), BotPrerequisitesMissing), NeedsYou, "RemoteMCPServer gitlab-mcp")
}

func TestBotWithCrew(t *testing.T) {
	s, _, _ := world()
	checks, err := s.Bot(context.Background(), "b1", true)
	if err != nil {
		t.Fatal(err)
	}
	if find(t, checks, CrewBudgetSpent).SubjectID != "c1" {
		t.Fatal("no crew checks")
	}
}

func TestKagentClusterFiltersByNamespace(t *testing.T) {
	k := KagentCluster{Kagent: inventory{}, As: "system"}
	got, err := k.ToolServers(context.Background(), "crew-e2e")
	if err != nil || len(got) != 1 || got[0] != "gitlab-mcp" {
		t.Fatal(got, err)
	}
}

type inventory struct{}

func (inventory) Agent(context.Context, string, string, string) (kagent.AgentState, error) {
	return kagent.AgentState{}, nil
}
func (inventory) Harnesses(context.Context, string, string) ([]string, error) { return nil, nil }
func (inventory) ToolServers(context.Context, string) ([]kagent.ToolServerRef, error) {
	return []kagent.ToolServerRef{{Namespace: "crew-e2e", Name: "gitlab-mcp"}, {Namespace: "kagent", Name: "workbench-api"}}, nil
}

func rules(t *testing.T, text string) func() *ingest.Rules {
	t.Helper()
	r, err := ingest.ParseRules([]byte(text))
	if err != nil {
		t.Fatal(err)
	}
	return func() *ingest.Rules { return r }
}

const missingRules = `
rules:
  - name: failed-pipelines
    match: {source: gitlab, kind: pipeline}
    bot: ci-watcher
    crew: platform
  - name: docs
    match: {source: gitlab, label: docs}
    bot: docs-writer
    crew: e2e
  - name: odd
    match: {source: jira}
    bot: no-such-bot
    crew: e2e
`

// P1.24: the rules file, integration and crew pages flag a rule naming a
// crew or bot that does not exist before any item arrives, and offer Create
// only where a template makes the bot.
func TestRulesNameMissingCrewsAndBots(t *testing.T) {
	s, _, _ := world()
	s.Rules = rules(t, missingRules)
	s.HasTemplate = func(n string) bool { return n == "ci-watcher" || n == "docs-writer" }
	checks, err := s.RoutingRules(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	c := find(t, checks, CrewMissing)
	wantStatus(t, c, NeedsYou, "Rule failed-pipelines names crew platform, which does not exist")
	if c.Create == nil || *c.Create != (Create{Crew: "platform", Bot: "ci-watcher", Rule: "rule failed-pipelines"}) || c.Fix.Label != "Create" || c.SubjectKind != KindRules {
		t.Fatalf("%+v", c)
	}
	b := find(t, checks, BotMissing)
	wantStatus(t, b, NeedsYou, "names bot docs-writer, which crew e2e does not have")
	if b.Create == nil || b.Create.Crew != "c1" || b.Create.Bot != "docs-writer" {
		t.Fatalf("%+v", b)
	}
	n := find(t, checks, NoTemplate)
	wantStatus(t, n, NeedsYou, "no template makes")
	if n.Create != nil {
		t.Fatal("an unknown template is offered Create")
	}

	// The GitLab integration sees the GitLab rules, not the Jira one
	// (which shows only as its crew's line).
	ic := integration(t, s)
	find(t, ic, CrewMissing)
	find(t, ic, BotMissing)
	if c := find(t, ic, NoTemplate); c.SubjectKind != KindCrew {
		t.Fatalf("%+v", c)
	}
	if AllReady(ic) {
		t.Fatal("ready with a missing crew")
	}
	// The crew page sees the rules naming it, as its own lines.
	cc := crewChecks(t, s)
	if c := find(t, cc, BotMissing); c.SubjectKind != KindCrew || c.Create == nil {
		t.Fatalf("%+v", c)
	}
	find(t, cc, NoTemplate)
	absent(t, cc, CrewMissing)

	// Once they exist, one line says so.
	s.Rules = rules(t, `
rules:
  - name: triage
    match: {source: gitlab}
    bot: triage
    crew: e2e
`)
	checks, _ = s.RoutingRules(context.Background())
	if len(checks) != 1 || checks[0].Status != Ready || checks[0].Code != CrewMissing {
		t.Fatalf("%+v", checks)
	}
}

func TestIntegrationDefaultBotMissingOffersCreate(t *testing.T) {
	s, fs, _ := world()
	delete(fs.bots, "b1")
	s.HasTemplate = func(n string) bool { return n == "triage" }
	c := find(t, integration(t, s), IntegrationDefaultBotInactive)
	wantStatus(t, c, NeedsYou, "does not exist in the crew")
	if c.Create == nil || c.Create.Crew != "c1" || c.Create.Bot != "triage" {
		t.Fatalf("%+v", c)
	}
}

func TestAgentNotReadyIsPlain(t *testing.T) {
	got := agentNotReady("e2e/docs-writer", "waiting for the ActorTemplate golden snapshot")
	if strings.Contains(got, "ActorTemplate") || strings.Contains(got, "golden") || !strings.Contains(got, "still being prepared") {
		t.Fatalf("snapshot wait: %q", got)
	}
	if got := agentNotReady("e2e/docs-writer", "image pull failed"); got != "Its agent e2e/docs-writer is not ready: image pull failed." {
		t.Fatalf("other reason: %q", got)
	}
}
