// Package readiness says what an integration, a crew or a bot still needs
// before work that reaches it can run, and where each fix is (ADR 0020
// section 3). Each check comes from state that already exists: the stored
// records, the crew's gateway key and spend, and the objects in kagent.
// Nothing here changes anything, and nothing here decides who may see what:
// the API layer checks the caller first.
package readiness

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/thehaymaker/kagent-porcelain/server/internal/crew"
	"github.com/thehaymaker/kagent-porcelain/server/internal/ingest"
	"github.com/thehaymaker/kagent-porcelain/server/internal/kagent"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// Status is how a check stands.
type Status int

const (
	// Ready: nothing to do.
	Ready Status = iota + 1
	// NeedsYou: work stops here until someone acts.
	NeedsYou
	// Optional: worth knowing, but work runs without it.
	Optional
)

// Subject kinds.
const (
	KindIntegration = "integration"
	KindCrew        = "crew"
	KindBot         = "bot"
	// KindRules is the routing rules file (deploy/routing/rules.yaml).
	KindRules = "rules"
)

// Check codes. Each names the problem the check looks for; a check that
// passes keeps its code with the status Ready.
const (
	IntegrationOff                = "integration.off"
	IntegrationNoCrew             = "integration.no_crew"
	IntegrationNoDefaultBot       = "integration.no_default_bot"
	IntegrationDefaultBotInactive = "integration.default_bot_inactive"
	IntegrationWaiting            = "integration.waiting"
	IntegrationNoToken            = "integration.no_token"
	IntegrationLabelFilter        = "integration.label_filter"

	CrewNotProvisioned       = "crew.not_provisioned"
	CrewNoGatewayKey         = "crew.no_gateway_key"
	CrewBudgetSpent          = "crew.budget_spent"
	CrewNoToolGrants         = "crew.no_tool_grants"
	CrewPrerequisitesMissing = "crew.prerequisites_missing"

	BotDraft                = "bot.draft"
	BotPaused               = "bot.paused"
	BotRetired              = "bot.retired"
	BotAgentMissing         = "bot.agent_missing"
	BotAgentNotReady        = "bot.agent_not_ready"
	BotNoTools              = "bot.no_tools"
	BotToolsNotGranted      = "bot.tools_not_granted"
	BotPrerequisitesMissing = "bot.prerequisites_missing"

	// Routing rules that name a crew or bot Workbench does not have
	// (P1.24). The codes are the routing decisions' for the same gap.
	CrewMissing = "crew.missing"
	BotMissing  = "bot.missing"
	NoTemplate  = "bot.no_template"
)

// Harness is the Harness every bot in the pack runs on (agents/bots).
const Harness = "kagent-default"

// Fix is where a check's fix is.
type Fix struct {
	Label string
	// Link is a Workbench page; empty when the fix is the deployment's.
	Link string
}

// Check is one line of a checklist.
type Check struct {
	Code        string
	Status      Status
	Message     string
	Fix         Fix
	SubjectKind string
	SubjectID   string
	SubjectName string
	// Create, when set, is what pressing Create would make: the crew (by
	// slug, or the ID of one that exists) and bot a rule or integration
	// names but Workbench does not have (P1.24). Whether the reader may
	// press it is the API layer's to say.
	Create *Create
}

// Create is the crew and bot a check offers to create, and the rule (or
// integration) that names them.
type Create struct {
	Crew string
	Bot  string
	Rule string
}

// AllReady reports whether no check needs someone.
func AllReady(checks []Check) bool {
	return !slices.ContainsFunc(checks, func(c Check) bool { return c.Status == NeedsYou })
}

// Store is what the checks read; *store.Store implements it.
type Store interface {
	GetIntegration(ctx context.Context, id string) (store.Integration, error)
	GetCrew(ctx context.Context, id string) (store.Crew, error)
	GetBot(ctx context.Context, id string) (store.Bot, error)
	FindBot(ctx context.Context, crewID, name string) (store.Bot, error)
	GetCrewBySlug(ctx context.Context, slug string) (store.Crew, error)
	CrewToolGrants(ctx context.Context, crewID string) ([]store.CrewToolGrant, error)
	CrewSpentMicros(ctx context.Context, crewID string, since time.Time) (int64, error)
}

// Crews is what the checks need from the crew service; *crew.Service
// implements it.
type Crews interface {
	// KeyBudget is what the crew's gateway key may spend a month.
	KeyBudget(ctx context.Context, c store.Crew) (crew.KeyBudget, error)
	// Allowed says whether the crew's bots may use a tool.
	Allowed(ctx context.Context, crewID, server, tool string) (bool, error)
}

// Cluster is what the checks read from kagent.
type Cluster interface {
	Agent(ctx context.Context, namespace, name string) (kagent.AgentState, error)
	// Harnesses names the Harnesses in a namespace.
	Harnesses(ctx context.Context, namespace string) ([]string, error)
	// ToolServers names the tool servers (RemoteMCPServers) in a namespace.
	ToolServers(ctx context.Context, namespace string) ([]string, error)
}

// Service runs the checks.
type Service struct {
	Store Store
	Crews Crews
	// Cluster, when set, checks bots' Agents and the bot pack's objects in
	// crew namespaces. Nil skips those checks.
	Cluster Cluster
	// WriteBack says whether the server can reply on a source's items with
	// a token of its own (the write-back configuration). Nil means it cannot.
	WriteBack func(source string) bool
	// Rules returns the routing rules in force; nil, or a nil result, means
	// there are none to check.
	Rules func() *ingest.Rules
	// HasTemplate says whether a bot template of that name exists, so a
	// missing bot can be offered Create. Nil means none does.
	HasTemplate func(name string) bool
	Now         func() time.Time
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func link(kind, id string) string {
	switch kind {
	case KindIntegration:
		return "/integrations/" + id
	case KindCrew:
		return "/crews/" + id
	case KindBot:
		return "/bots/" + id
	}
	return ""
}

// list collects one subject's checks.
type list struct {
	kind, id, name string
	checks         []Check
}

func (l *list) add(code string, st Status, msg string, fix Fix) {
	l.checks = append(l.checks, Check{Code: code, Status: st, Message: msg, Fix: fix, SubjectKind: l.kind, SubjectID: l.id, SubjectName: l.name})
}

// offer adds a check that offers Create.
func (l *list) offer(code, msg string, c Create) {
	l.add(code, NeedsYou, msg, Fix{Label: "Create"})
	l.checks[len(l.checks)-1].Create = &c
}

func (l *list) here(label string) Fix { return Fix{Label: label, Link: link(l.kind, l.id)} }

// Integration checks an integration, then its crew and its default bot.
func (s *Service) Integration(ctx context.Context, id string) ([]Check, error) {
	ig, err := s.Store.GetIntegration(ctx, id)
	if err != nil {
		return nil, err
	}
	l := &list{kind: KindIntegration, id: ig.ID, name: ig.Name}
	if ig.Enabled {
		l.add(IntegrationOff, Ready, "Turned on: it accepts deliveries.", Fix{})
	} else {
		l.add(IntegrationOff, NeedsYou, "Turned off: Workbench refuses its deliveries.", l.here("Turn it on"))
	}
	switch ig.Status {
	case store.IntegrationConnected:
		l.add(IntegrationWaiting, Ready, "Connected: deliveries arrive.", Fix{})
	case store.IntegrationNeedsAttention:
		l.add(IntegrationWaiting, NeedsYou, cmp.Or(ig.StatusDetail, "The connection needs attention."), l.here("Check the setup"))
	default:
		l.add(IntegrationWaiting, Optional, "Nothing has arrived yet. Send a sample, or check the webhook setup.", l.here("See the setup"))
	}
	s.tokenCheck(l, ig)
	// Decision 17: a label filter is the maintainers' choice, never required.
	l.add(IntegrationLabelFilter, Optional, "Every issue reaches the crew. Maintainers can limit this to issues with certain labels.", l.here("Edit the integration"))

	var bot *store.Bot
	switch {
	case ig.CrewID == "":
		l.add(IntegrationNoCrew, NeedsYou, "No crew: only routing rules decide where its work goes.", l.here("Choose a crew"))
	case ig.DefaultBot == "":
		l.add(IntegrationNoCrew, Ready, "Its work belongs to a crew.", Fix{})
		l.add(IntegrationNoDefaultBot, NeedsYou, "No default bot: work no routing rule claims waits for a person.", l.here("Choose a default bot"))
	default:
		l.add(IntegrationNoCrew, Ready, "Its work belongs to a crew.", Fix{})
		l.add(IntegrationNoDefaultBot, Ready, "Default bot: "+ig.DefaultBot+".", Fix{})
		b, err := s.Store.FindBot(ctx, ig.CrewID, ig.DefaultBot)
		switch {
		case errors.Is(err, store.ErrNotFound) && s.hasTemplate(ig.DefaultBot):
			l.offer(IntegrationDefaultBotInactive, "The default bot "+ig.DefaultBot+" does not exist in the crew: its work waits until someone creates it from its template, or picks another default bot.",
				Create{Crew: ig.CrewID, Bot: ig.DefaultBot, Rule: "integration " + ig.Name})
		case errors.Is(err, store.ErrNotFound):
			l.add(IntegrationDefaultBotInactive, NeedsYou, "The default bot "+ig.DefaultBot+" no longer exists in the crew.", l.here("Pick another default bot"))
		case err != nil:
			return nil, err
		case b.Status != store.BotActive:
			l.add(IntegrationDefaultBotInactive, NeedsYou, fmt.Sprintf("The default bot %s is %s, so it cannot start work.", b.Name, statusWord(b.Status)),
				Fix{Label: activateLabel(b.Status), Link: link(KindBot, b.ID)})
			bot = &b
		default:
			l.add(IntegrationDefaultBotInactive, Ready, "The default bot "+b.Name+" is active.", Fix{})
			bot = &b
		}
	}
	rc, err := s.ruleChecks(ctx, func(r ingest.Rule) bool { return matchesSource(r.Match.Source, ig.Kind) }, true)
	if err != nil {
		return nil, err
	}
	out := append(l.checks, rc...)
	if ig.CrewID != "" {
		cc, err := s.crew(ctx, ig.CrewID)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return nil, err
		}
		out = append(out, cc...)
	}
	if bot != nil {
		bc, err := s.botChecks(ctx, *bot)
		if err != nil {
			return nil, err
		}
		// Whether it is active is already the integration's check.
		out = append(out, slices.DeleteFunc(bc, func(c Check) bool { return c.Code == BotDraft || c.Code == BotPaused })...)
	}
	// A rule naming the integration's crew shows under the rules and the
	// crew; say it once.
	seen := map[string]bool{}
	return slices.DeleteFunc(out, func(c Check) bool {
		if c.Create == nil && c.Code != NoTemplate {
			return false
		}
		k := c.Code + "\x00" + c.Message
		dup := seen[k]
		seen[k] = true
		return dup
	}), nil
}

// tokenCheck: a GitLab or Jira integration without a stored token still
// receives webhooks, but Workbench cannot add the webhook, test, import or
// poll, and bots reply on its items only with the server's own write-back
// token for the source.
func (s *Service) tokenCheck(l *list, ig store.Integration) {
	if ig.Kind != store.IntegrationGitLab && ig.Kind != store.IntegrationJira {
		return
	}
	if len(ig.Credential) > 0 {
		l.add(IntegrationNoToken, Ready, "A token is stored"+hint(ig.CredentialHint)+".", Fix{})
		return
	}
	const base = "No token stored: webhooks still arrive, but Workbench cannot add the webhook, test the connection or import."
	if s.WriteBack != nil && s.WriteBack(ig.Kind) {
		l.add(IntegrationNoToken, Optional, base+" Bots reply on its items with this server's own write-back token.", l.here("Add a token"))
		return
	}
	l.add(IntegrationNoToken, NeedsYou, base+" This server has no write-back token for "+ig.Kind+" either, so bots cannot reply on its items.", l.here("Add a token"))
}

func hint(h string) string {
	if h == "" {
		return ""
	}
	return " (" + h + ")"
}

// Crew checks a crew.
func (s *Service) Crew(ctx context.Context, id string) ([]Check, error) { return s.crew(ctx, id) }

func (s *Service) crew(ctx context.Context, id string) ([]Check, error) {
	c, err := s.Store.GetCrew(ctx, id)
	if err != nil {
		return nil, err
	}
	l := &list{kind: KindCrew, id: c.ID, name: c.Name}
	switch c.ProvisionState {
	case store.CrewReady:
		l.add(CrewNotProvisioned, Ready, "Its namespace "+c.Namespace+" is ready.", Fix{})
	case store.CrewFailed:
		l.add(CrewNotProvisioned, NeedsYou, "Setting up its namespace failed: "+cmp.Or(c.ProvisionError, "no reason given")+".", l.here("Ask a platform engineer to retry"))
	default:
		l.add(CrewNotProvisioned, NeedsYou, "Its namespace is not set up yet, so its bots cannot run.", l.here("Ask a platform engineer to set it up"))
	}
	if c.LiteLLMKeyRef != "" {
		l.add(CrewNoGatewayKey, Ready, "Its bots call models through the gateway with the crew's key.", Fix{})
	} else {
		l.add(CrewNoGatewayKey, NeedsYou, "No model gateway key: its bots' model calls are not metered or capped by its budget.", l.here("Ask a platform engineer to provision it"))
	}
	if err := s.budget(ctx, l, c); err != nil {
		return nil, err
	}
	grants, err := s.Store.CrewToolGrants(ctx, c.ID)
	if err != nil {
		return nil, err
	}
	if len(grants) == 0 {
		l.add(CrewNoToolGrants, NeedsYou, "No tools are granted to the crew, so its bots may use none.", l.here("Grant tools"))
	} else {
		l.add(CrewNoToolGrants, Ready, fmt.Sprintf("Tools granted on %s.", strings.Join(servers(grants), ", ")), Fix{})
	}
	rc, err := s.ruleChecks(ctx, func(r ingest.Rule) bool { return r.Crew == c.ID || r.Crew == c.Slug }, false)
	if err != nil {
		return nil, err
	}
	// The rules naming this crew are the crew's own lines.
	for _, ch := range rc {
		ch.SubjectKind, ch.SubjectID, ch.SubjectName = l.kind, l.id, l.name
		l.checks = append(l.checks, ch)
	}
	if s.Cluster != nil && c.ProvisionState == store.CrewReady {
		missing, err := s.missing(ctx, c.Namespace, servers(grants))
		switch {
		case err != nil:
			l.add(CrewPrerequisitesMissing, Optional, "Workbench could not check the namespace just now: "+err.Error()+".", Fix{})
		case len(missing) > 0:
			l.add(CrewPrerequisitesMissing, NeedsYou, "The namespace "+c.Namespace+" lacks what the bot pack needs: "+strings.Join(missing, ", ")+
				". A platform engineer needs to set them up.", Fix{Label: "Ask a platform engineer"})
		default:
			l.add(CrewPrerequisitesMissing, Ready, "The namespace has the bot pack's Harness and tool servers.", Fix{})
		}
	}
	return l.checks, nil
}

func (s *Service) budget(ctx context.Context, l *list, c store.Crew) error {
	if s.Crews == nil {
		return nil
	}
	b, err := s.Crews.KeyBudget(ctx, c)
	if err != nil {
		return err
	}
	spent, err := s.Store.CrewSpentMicros(ctx, c.ID, monthStart(s.now()))
	if err != nil {
		return err
	}
	cents := spent / 10_000
	switch {
	case !b.Capped:
		l.add(CrewBudgetSpent, Ready, fmt.Sprintf("No monthly cap; %s spent this month.", dollars(cents)), Fix{})
	case cents >= b.MonthlyCents:
		l.add(CrewBudgetSpent, NeedsYou, fmt.Sprintf("Spent %s of %s this month: the gateway refuses its bots' model calls until the budget is raised or the month ends.",
			dollars(cents), dollars(b.MonthlyCents)), l.here("Raise the budget"))
	default:
		l.add(CrewBudgetSpent, Ready, fmt.Sprintf("Spent %s of %s this month.", dollars(cents), dollars(b.MonthlyCents)), Fix{})
	}
	return nil
}

func monthStart(t time.Time) time.Time {
	t = t.UTC()
	return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC)
}

func dollars(cents int64) string { return fmt.Sprintf("$%d.%02d", cents/100, cents%100) }

func servers(grants []store.CrewToolGrant) []string {
	var out []string
	for _, g := range grants {
		if !slices.Contains(out, g.Server) {
			out = append(out, g.Server)
		}
	}
	return out
}

// missing names what of the bot pack's Harness and the given tool servers
// a namespace lacks.
func (s *Service) missing(ctx context.Context, namespace string, toolServers []string) ([]string, error) {
	var out []string
	hs, err := s.Cluster.Harnesses(ctx, namespace)
	if err != nil {
		return nil, err
	}
	if !slices.Contains(hs, Harness) {
		out = append(out, "Harness "+Harness)
	}
	have, err := s.Cluster.ToolServers(ctx, namespace)
	if err != nil {
		return nil, err
	}
	for _, t := range toolServers {
		if !slices.Contains(have, t) {
			out = append(out, "RemoteMCPServer "+t)
		}
	}
	return out, nil
}

// Bot checks a bot, then its crew.
func (s *Service) Bot(ctx context.Context, id string, withCrew bool) ([]Check, error) {
	b, err := s.Store.GetBot(ctx, id)
	if err != nil {
		return nil, err
	}
	out, err := s.botChecks(ctx, b)
	if err != nil {
		return nil, err
	}
	if withCrew && b.CrewID != "" {
		cc, err := s.crew(ctx, b.CrewID)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return nil, err
		}
		out = append(out, cc...)
	}
	return out, nil
}

func (s *Service) botChecks(ctx context.Context, b store.Bot) ([]Check, error) {
	l := &list{kind: KindBot, id: b.ID, name: b.Name}
	switch b.Status {
	case store.BotDraft:
		l.add(BotDraft, NeedsYou, "A draft: it starts nothing until you turn it on.", l.here("Turn on"))
	case store.BotPaused:
		l.add(BotPaused, NeedsYou, "Paused: it starts no new work.", l.here("Resume"))
	case store.BotRetired:
		l.add(BotRetired, NeedsYou, "Retired: it takes no more work. Make a new bot instead.", Fix{Label: "New bot", Link: "/bots"})
		return l.checks, nil
	default:
		l.add(BotDraft, Ready, "Active.", Fix{})
	}
	if err := s.agentCheck(ctx, l, b); err != nil {
		return nil, err
	}
	var granted []string
	for _, g := range b.ToolGrants {
		if len(g.Tools) > 0 {
			granted = append(granted, g.Server)
		}
	}
	if len(granted) == 0 {
		l.add(BotNoTools, NeedsYou, "No tools: it cannot reply, read code or change anything.", l.here("Add tools"))
	} else {
		l.add(BotNoTools, Ready, fmt.Sprintf("Tools on %s.", strings.Join(granted, ", ")), Fix{})
	}
	if s.Crews != nil && b.CrewID != "" && len(granted) > 0 {
		var refused []string
		for _, g := range b.ToolGrants {
			for _, t := range g.Tools {
				ok, err := s.Crews.Allowed(ctx, b.CrewID, g.Server, t)
				if err != nil {
					return nil, err
				}
				if !ok {
					refused = append(refused, g.Server+"/"+t)
				}
			}
		}
		if len(refused) > 0 {
			l.add(BotToolsNotGranted, NeedsYou, "Its crew may not use "+strings.Join(refused, ", ")+": calls to them are refused.",
				Fix{Label: "Grant them to the crew", Link: link(KindCrew, b.CrewID)})
		} else {
			l.add(BotToolsNotGranted, Ready, "Its crew may use every tool it has.", Fix{})
		}
	}
	return l.checks, nil
}

// agentCheck looks up the bot's kagent Agent, and the bot pack's objects
// in the Agent's namespace.
func (s *Service) agentCheck(ctx context.Context, l *list, b store.Bot) error {
	ns, name, ok := strings.Cut(b.AgentRef, "/")
	if !ok || ns == "" || name == "" {
		l.add(BotAgentMissing, NeedsYou, "This bot isn't linked to an agent. Pick one, or ask a platform engineer.", l.here("Choose its agent"))
		return nil
	}
	if s.Cluster == nil {
		return nil
	}
	st, err := s.Cluster.Agent(ctx, ns, name)
	switch {
	case err != nil:
		l.add(BotAgentMissing, Optional, "Workbench could not look up its Agent "+b.AgentRef+" just now: "+err.Error()+".", Fix{})
		return nil
	case !st.Found:
		l.add(BotAgentMissing, NeedsYou, "Its agent "+b.AgentRef+" does not exist in the crew yet. Pick another agent, or ask a platform engineer to set it up.",
			l.here("Choose its agent"))
		return nil
	case !st.Ready:
		l.add(BotAgentNotReady, NeedsYou, agentNotReady(b.AgentRef, st.Reason), Fix{Label: "Ask a platform engineer"})
	default:
		l.add(BotAgentMissing, Ready, "Its Agent "+b.AgentRef+" is ready.", Fix{})
	}
	var want []string
	for _, g := range b.ToolGrants {
		want = append(want, g.Server)
	}
	missing, err := s.missing(ctx, ns, want)
	switch {
	case err != nil:
		l.add(BotPrerequisitesMissing, Optional, "Workbench could not check the namespace "+ns+" just now: "+err.Error()+".", Fix{})
	case len(missing) > 0:
		l.add(BotPrerequisitesMissing, NeedsYou, "The namespace "+ns+" lacks "+strings.Join(missing, ", ")+", which it needs. A platform engineer needs to set them up.",
			Fix{Label: "Ask a platform engineer"})
	default:
		l.add(BotPrerequisitesMissing, Ready, "Its namespace has the Harness and tool servers it uses.", Fix{})
	}
	return nil
}

// agentNotReady says why a bot's agent isn't ready in plain words. While
// kagent is still preparing the agent's runtime its condition names its own
// machinery (an ActorTemplate, its golden snapshot, the bootstrap bundle),
// which tells a bot's owner nothing, so that case gets one plain sentence.
func agentNotReady(ref, reason string) string {
	r := strings.ToLower(reason)
	for _, w := range []string{"actortemplate", "golden", "snapshot", "bootstrap"} {
		if strings.Contains(r, w) {
			return "Its agent " + ref + " is still being prepared. This usually takes a minute or two after the bot is turned on."
		}
	}
	return "Its agent " + ref + " is not ready: " + reason + "."
}

func statusWord(s string) string {
	if s == store.BotDraft {
		return "a draft"
	}
	return s
}

func activateLabel(s string) string {
	if s == store.BotPaused {
		return "Resume the bot"
	}
	return "Turn the bot on"
}

func (s *Service) hasTemplate(name string) bool {
	return s.HasTemplate != nil && name != "" && s.HasTemplate(name)
}

// RoutingRules checks the routing rules in force: that every crew and bot they
// route to exists, offering Create for those a template makes (P1.24).
func (s *Service) RoutingRules(ctx context.Context) ([]Check, error) {
	return s.ruleChecks(ctx, func(ingest.Rule) bool { return true }, true)
}

// matchesSource reports whether a rule's source match can match an
// integration's items: no source, or a pattern matching its kind.
func matchesSource(sources ingest.Values, kind string) bool {
	if len(sources) == 0 {
		return true
	}
	return slices.ContainsFunc(sources, func(p string) bool { ok, _ := path.Match(p, kind); return ok })
}

// ruleChecks checks the route rules (and a routing default) that want
// keeps. With ready, a passing set adds one Ready line; without, only what
// needs someone is listed.
func (s *Service) ruleChecks(ctx context.Context, want func(ingest.Rule) bool, ready bool) ([]Check, error) {
	if s.Rules == nil {
		return nil, nil
	}
	rules := s.Rules()
	if rules == nil {
		return nil, nil
	}
	var routes []ingest.Rule
	for _, r := range rules.Rules {
		if (r.Action == "" || r.Action == ingest.ActionRoute) && want(r) {
			routes = append(routes, r)
		}
	}
	if d := rules.Default; d != nil && d.Action == ingest.ActionRoute {
		if r := (ingest.Rule{Name: "default", Bot: d.Bot, Crew: d.Crew}); want(r) {
			routes = append(routes, r)
		}
	}
	if len(routes) == 0 {
		return nil, nil
	}
	l := &list{kind: KindRules, name: "Routing rules"}
	needs := 0
	for _, r := range routes {
		rule := "Rule " + r.Name
		if r.Name == "default" {
			rule = "The routing rules' default"
		}
		c, err := s.Store.GetCrew(ctx, r.Crew)
		if errors.Is(err, store.ErrNotFound) {
			c, err = s.Store.GetCrewBySlug(ctx, r.Crew)
		}
		switch {
		case errors.Is(err, store.ErrNotFound) && s.hasTemplate(r.Bot):
			l.offer(CrewMissing, fmt.Sprintf("%s names crew %s, which does not exist: its work waits, unrouted, until someone creates the crew (with bot %s).",
				rule, r.Crew, r.Bot), Create{Crew: r.Crew, Bot: r.Bot, Rule: "rule " + r.Name})
			needs++
			continue
		case errors.Is(err, store.ErrNotFound):
			l.add(NoTemplate, NeedsYou, fmt.Sprintf("%s names crew %s, which does not exist, and bot %s, which no template makes: create them by hand, or fix the rule.",
				rule, r.Crew, r.Bot), Fix{Label: "Fix the rule (deploy/routing/rules.yaml)"})
			needs++
			continue
		case err != nil:
			return nil, err
		}
		_, err = s.Store.FindBot(ctx, c.ID, r.Bot)
		switch {
		case errors.Is(err, store.ErrNotFound) && s.hasTemplate(r.Bot):
			l.offer(BotMissing, fmt.Sprintf("%s names bot %s, which crew %s does not have: its work waits, unrouted, until someone adds it from its template.",
				rule, r.Bot, c.Slug), Create{Crew: c.ID, Bot: r.Bot, Rule: "rule " + r.Name})
			needs++
		case errors.Is(err, store.ErrNotFound):
			l.add(NoTemplate, NeedsYou, fmt.Sprintf("%s names bot %s, which crew %s does not have and no template makes: add it by hand, or fix the rule.",
				rule, r.Bot, c.Slug), Fix{Label: "Fix the rule (deploy/routing/rules.yaml)"})
			needs++
		case err != nil:
			return nil, err
		}
	}
	if needs == 0 && ready {
		l.add(CrewMissing, Ready, "Every crew and bot the routing rules name exists.", Fix{})
	}
	return l.checks, nil
}
