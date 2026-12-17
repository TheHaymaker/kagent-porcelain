// Package autocreate makes the crews and bots that routing rules, handoffs
// and integrations name but Workbench does not have (P1.24), once someone
// presses Create: on the readiness checklist, or on the work item that is
// waiting for them. Nothing is created silently; until someone presses
// Create the item stays unrouted with its reason (decisions crew.missing
// and bot.missing).
//
// A created crew is provisioned like one made through CreateCrew, owned by
// the person who pressed Create (Platform admins own the Platform crew), on
// a small monthly budget an admin can raise. Its bots come from the
// standard templates (agents/bots/seeds), at the template's autonomy and no
// higher than the crew's ceiling. Each creation is audited and announced to
// the crew's maintainers, and the waiting item is then routed again under
// the current rules and started, the way Replay does.
package autocreate

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/bot"
	"github.com/thehaymaker/kagent-porcelain/server/internal/crew"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/ingest"
	"github.com/thehaymaker/kagent-porcelain/server/internal/notify"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// EventCreated records a Create: what was made, for what, by whom.
const EventCreated = "crew.missing_created"

// PlatformCrew is the Platform crew's slug. Platform admins own it.
const PlatformCrew = "platform"

// PlatformBot is one of the Platform crew's bots (P1.25), with the autonomy
// it starts at when P1.25 sets one below its template's.
type PlatformBot struct {
	Name     string
	Autonomy string
}

// PlatformBots are the Platform crew's bots, per P1.25, from the default
// crews (agents/crews/defaults.yaml): Triage (the bot an integration of the
// crew names as its default), the Implementer at draft, the MR reviewer,
// the CI watcher (its template allows two fix attempts), the Dependency
// maintainer report-only, the Docs writer at suggest and the On-call
// investigator. One with no template is skipped and reported.
var PlatformBots = platformBots()

// Errors, beside crew.ErrPermission and crew.ErrInvalid.
var (
	// ErrNothing: the crew and bot exist already.
	ErrNothing = errors.New("nothing to create")
	// ErrNoTemplate: no template makes the bot, so Create cannot.
	ErrNoTemplate = errors.New("no template")
)

// Target is what a decision or readiness check found missing: a crew, by
// the slug the rule names (or the ID of one that exists), and a bot.
type Target struct {
	Crew string
	Bot  string
	// Rule is the rule, handoff or integration that names them, for the
	// audit trail and the crew's description.
	Rule string
}

// Replayer routes a work item again under the current rules and starts its
// bot; *ingest.Consumer implements it.
type Replayer interface {
	Replay(ctx context.Context, by identity.Caller, id string) (store.WorkItem, error)
}

// Notifier tells people; *notify.Notifier implements it.
type Notifier interface {
	Notify(ctx context.Context, personIDs []string, n notify.Notice)
}

// Service carries out Create.
type Service struct {
	Store *store.Store
	Crews *crew.Service
	Bots  *bot.Service
	// Items, when set, restarts the item Create was pressed on.
	Items  Replayer
	Notify Notifier
	Audit  audit.Recorder
	// PlatformGroups are the platform engineers' directory groups: the
	// Platform crew's maintainers.
	PlatformGroups []string
	// Rules returns the routing rules in force, so Duplicate can say which
	// rules name the crew it copies; nil leaves them out.
	Rules func() *ingest.Rules
	// BudgetCents is a created crew's monthly budget (config
	// crews.createdCrewBudgetCents, default $20).
	BudgetCents int64
}

// Plan is what Create would do, and whether the actor may.
type Plan struct {
	Target Target
	// Crew is the crew when it exists; NewCrew is true when Create makes it.
	Crew    store.Crew
	NewCrew bool
	Slug    string
	// Bots are the templates Create makes bots from, in order.
	Bots []string
	// Skipped are bots the crew should have but no template makes.
	Skipped []string
	// Grants are the tools the crew is granted for its new bots.
	Grants []store.CrewToolGrant
	// Allowed is whether the actor may press Create; Why says why not, in
	// words for the page.
	Allowed bool
	Why     string
	err     error
}

func (p Plan) refuse(err error, why string) Plan {
	p.Allowed, p.Why, p.err = false, why, err
	return p
}

// Plan works out what Create would make for a target and whether the
// actor may press it. It changes nothing.
func (s *Service) Plan(ctx context.Context, a crew.Actor, t Target) (Plan, error) {
	t.Crew, t.Bot = strings.TrimSpace(t.Crew), strings.TrimSpace(t.Bot)
	p := Plan{Target: t, Slug: t.Crew}
	c, err := s.Crews.Lookup(ctx, t.Crew)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return s.planCrew(ctx, a, p)
	case err != nil:
		return p, err
	}
	p.Crew, p.Slug = c, c.Slug
	if c.Archived {
		return p.refuse(crew.ErrArchived, "Crew "+c.Slug+" is archived."), nil
	}
	if t.Bot == "" {
		return p.refuse(ErrNothing, "Crew "+c.Slug+" exists."), nil
	}
	if _, err := s.Store.FindBot(ctx, c.ID, t.Bot); err == nil {
		return p.refuse(ErrNothing, "Crew "+c.Slug+" already has bot "+t.Bot+"."), nil
	} else if !errors.Is(err, store.ErrNotFound) {
		return p, err
	}
	if !bot.HasTemplate(t.Bot) {
		return p.refuse(ErrNoTemplate, "No template makes a bot called "+t.Bot+": add it by hand, or fix the rule."), nil
	}
	p.Bots = []string{t.Bot}
	role, err := s.Crews.RoleOf(ctx, a.ID, a.Groups, c.ID)
	if err != nil {
		return p, err
	}
	if role != crew.Maintainer && !a.Platform {
		return p.refuse(crew.ErrPermission, "Only the crew's maintainers or a platform engineer add bots to crew "+c.Slug+"."), nil
	}
	level, err := s.Crews.MaxAutonomy(ctx, c.ID)
	if err != nil {
		return p, err
	}
	def, _ := s.definition(t.Bot, level, s.platformLevel(c.Slug, t.Bot))
	var missing []string
	for _, g := range def.Spec.ToolGrants {
		for _, tool := range g.Tools {
			ok, err := s.Crews.Allowed(ctx, c.ID, g.Server, tool)
			if err != nil {
				return p, err
			}
			if !ok {
				missing = append(missing, g.Server+"/"+tool)
				p.Grants = append(p.Grants, store.CrewToolGrant{Server: g.Server, Tool: tool})
			}
		}
	}
	if len(missing) > 0 && !a.Platform {
		return p.refuse(crew.ErrPermission, fmt.Sprintf("Bot %s needs tools crew %s may not use (%s); a platform engineer grants them, or presses Create.",
			t.Bot, c.Slug, strings.Join(missing, ", "))), nil
	}
	p.Allowed = true
	return p, nil
}

func (s *Service) planCrew(_ context.Context, a crew.Actor, p Plan) (Plan, error) {
	t := p.Target
	p.NewCrew = true
	if !crew.ValidSlug(t.Crew) {
		return p.refuse(crew.ErrInvalid, fmt.Sprintf("%q is not a crew's slug (2 to 40 lowercase letters, digits and dashes): fix the rule.", t.Crew)), nil
	}
	if t.Bot != "" && !bot.HasTemplate(t.Bot) {
		return p.refuse(ErrNoTemplate, "No template makes a bot called "+t.Bot+": create crew "+t.Crew+" and its bot by hand, or fix the rule."), nil
	}
	if t.Crew == PlatformCrew {
		for _, pb := range PlatformBots {
			if bot.HasTemplate(pb.Name) {
				p.Bots = append(p.Bots, pb.Name)
			} else {
				p.Skipped = append(p.Skipped, pb.Name)
			}
		}
	}
	if t.Bot != "" && !slices.Contains(p.Bots, t.Bot) {
		p.Bots = append(p.Bots, t.Bot)
	}
	if len(p.Bots) == 0 {
		return p.refuse(crew.ErrInvalid, "Say which bot crew "+t.Crew+" needs."), nil
	}
	for _, name := range p.Bots {
		def, _ := s.definition(name, bot.CrewDefaultAutonomy, s.platformLevel(t.Crew, name))
		for _, g := range def.Spec.ToolGrants {
			for _, tool := range g.Tools {
				cg := store.CrewToolGrant{Server: g.Server, Tool: tool}
				if !slices.Contains(p.Grants, cg) {
					p.Grants = append(p.Grants, cg)
				}
			}
		}
	}
	if !a.Platform {
		return p.refuse(crew.ErrPermission, "Only platform engineers create crews."), nil
	}
	p.Allowed = true
	return p, nil
}

// platformLevel is the autonomy P1.25 starts a Platform crew bot at, or "".
func (s *Service) platformLevel(slug, name string) string {
	if slug != PlatformCrew {
		return ""
	}
	for _, pb := range PlatformBots {
		if pb.Name == name {
			return pb.Autonomy
		}
	}
	return ""
}

// definition is the template, at its own autonomy, no higher than the
// crew's ceiling or the given level, and the tools that dropped. A bot
// Create makes report-only (ReportOnlyBots) is made so.
func (s *Service) definition(name, ceiling, level string) (bot.Definition, []string) {
	d, _ := bot.Template(name)
	d, dropped := d.AtMost(cmp.Or(ceiling, bot.CrewDefaultAutonomy))
	if level != "" {
		var more []string
		d, more = d.AtMost(level)
		dropped = append(dropped, more...)
	}
	if slices.Contains(ReportOnlyBots, name) {
		var more []string
		d, more = ReportOnly(d)
		dropped = append(dropped, more...)
	}
	return d, dropped
}

// presetDefinition is definition for a preset's bot. A bot the preset marks
// linkedRepos is the crew's own maintainer of its linked repositories
// (P1.22): it drafts when the crew's ceiling and the preset's level allow
// draft, and is report-only like any other maintainer when they do not.
func (s *Service) presetDefinition(b DefaultBot, ceiling string) (bot.Definition, []string) {
	d, dropped := s.definition(b.Name, ceiling, b.Autonomy)
	if !b.LinkedRepos {
		return d, dropped
	}
	draft := store.AutonomyRank(store.AutonomyDraft)
	if store.AutonomyRank(cmp.Or(ceiling, bot.CrewDefaultAutonomy)) < draft || store.AutonomyRank(cmp.Or(b.Autonomy, store.AutonomyDraft)) < draft {
		return d, dropped
	}
	tmpl, _ := bot.Template(b.Name)
	return LinkedRepos(tmpl), nil
}

// LinkedReposTools are the GitLab tools a crew's own maintainer drafts with.
var LinkedReposTools = []string{"gitlab_create_branch", "gitlab_commit_files", "gitlab_create_draft_merge_request"}

// LinkedReposNote ends the goal and is the scope of the schedule prompts of
// a crew's own maintainer. Which repositories it may write to is its
// instructions; that the shared maintainer cannot write at all is its tools.
const LinkedReposNote = "Scope: only the repositories linked to this crew. One draft merge request per repository. Never open a branch or a merge request on an app a maker made in Workbench: those are reported, not changed."

// LinkedRepos makes the maintainer template a crew's own maintainer of its
// linked repositories (P1.22): draft, with the tools to open a branch,
// commit and open a draft merge request, and a goal and schedule prompts
// scoped to the crew's linked repositories. The template itself is
// report-only, which is what every other maintainer stays.
func LinkedRepos(d bot.Definition) bot.Definition {
	d.Spec.Autonomy = store.AutonomyDraft
	grants := make([]store.ToolGrant, 0, len(d.Spec.ToolGrants)+1)
	seen := false
	for _, g := range d.Spec.ToolGrants {
		g.Tools = slices.Clone(g.Tools)
		if g.Server == "gitlab-mcp" {
			seen = true
			for _, t := range LinkedReposTools {
				if !slices.Contains(g.Tools, t) {
					g.Tools = append(g.Tools, t)
				}
			}
		}
		grants = append(grants, g)
	}
	if !seen {
		grants = append(grants, store.ToolGrant{Server: "gitlab-mcp", Tools: slices.Clone(LinkedReposTools)})
	}
	d.Spec.ToolGrants = grants
	d.Spec.Goal = "Keep this crew's linked repositories on supported, patched dependencies: weekly, one draft merge request per repository, checks run, through the usual review. Never merge or deploy. " + LinkedReposNote
	schedules := slices.Clone(d.Spec.Schedules)
	for i := range schedules {
		schedules[i].Prompt = "Weekly dependency run. " + LinkedReposNote
	}
	d.Spec.Schedules = schedules
	return d
}

// ReportOnlyBots are the bots Create makes report-only: the Dependency
// maintainer (P1.25). Its template is report-only too (P1.22), so this
// holds whatever the template becomes.
var ReportOnlyBots = []string{"dependency-maintainer"}

// ReportOnlyNote ends a report-only bot's goal and schedule prompts. Its
// prompt (agents/bots/prompts) says what to do when it has no write tools.
const ReportOnlyNote = "Report-only: report findings with bot_milestone or on the work item; never open a branch or a merge request, and never comment on GitLab."

// ReportOnly makes a definition report-only. There is no such autonomy
// level, so it is the lowest (suggest) with GitLab narrowed to its read
// tools (gitlab_get_*, gitlab_list_*): no branch, commit, merge request or
// comment. It may reply on the work item it was started for, and its goal
// and schedule prompts say it reports only. It returns the tools it took
// away.
func ReportOnly(d bot.Definition) (bot.Definition, []string) {
	d, dropped := d.AtMost(store.AutonomySuggest)
	grants := make([]store.ToolGrant, 0, len(d.Spec.ToolGrants)+1)
	replies := false
	for _, g := range d.Spec.ToolGrants {
		kept := store.ToolGrant{Server: g.Server}
		for _, t := range g.Tools {
			if g.Server == "gitlab-mcp" && !GitLabReadTool(t) {
				dropped = append(dropped, g.Server+"/"+t)
				continue
			}
			kept.Tools = append(kept.Tools, t)
		}
		if g.Server == "workbench-api" && !slices.Contains(kept.Tools, "workbench_reply_to_work_item") {
			kept.Tools, replies = append(kept.Tools, "workbench_reply_to_work_item"), true
		}
		if len(kept.Tools) > 0 {
			grants = append(grants, kept)
		}
	}
	if !replies && !slices.ContainsFunc(grants, func(g store.ToolGrant) bool { return g.Server == "workbench-api" }) {
		grants = append(grants, store.ToolGrant{Server: "workbench-api", Tools: []string{"bot_milestone", "workbench_reply_to_work_item"}})
	}
	d.Spec.ToolGrants = grants
	if !strings.Contains(d.Spec.Goal, ReportOnlyNote) {
		d.Spec.Goal = strings.TrimSpace(d.Spec.Goal) + " " + ReportOnlyNote
	}
	schedules := slices.Clone(d.Spec.Schedules)
	for i, sch := range schedules {
		if !strings.Contains(sch.Prompt, ReportOnlyNote) {
			schedules[i].Prompt = strings.TrimSpace(sch.Prompt) + " " + ReportOnlyNote
		}
	}
	d.Spec.Schedules = schedules
	return d, dropped
}

// GitLabReadTool says whether a gitlab-mcp tool only reads.
func GitLabReadTool(tool string) bool {
	return strings.HasPrefix(tool, "gitlab_get_") || strings.HasPrefix(tool, "gitlab_list_")
}

// Result is what Create made.
type Result struct {
	Crew    store.Crew
	NewCrew bool
	Bots    []store.Bot
	// Skipped are bots not made, each with why.
	Skipped []string
	// Steps are the crew's provisioning steps, for a new crew.
	Steps []string
	// Item is the work item Create was pressed on, routed and started
	// again; nil when there was none.
	Item *store.WorkItem
	// ItemErr is why the item's bot did not start, if it did not.
	ItemErr error
}

// Create makes what the plan says, then routes and starts the work item, if
// one is given, under the current rules. by is the person pressing Create.
func (s *Service) Create(ctx context.Context, a crew.Actor, by identity.Caller, t Target, workItemID string) (Result, error) {
	return s.create(ctx, a, by, t, workItemID, "")
}

// create is Create; with a paused reason, the bots it makes start paused
// (bot.CreatePaused) instead of turned on, and are never active.
func (s *Service) create(ctx context.Context, a crew.Actor, by identity.Caller, t Target, workItemID, paused string) (Result, error) {
	p, err := s.Plan(ctx, a, t)
	if err != nil {
		return Result{}, err
	}
	if !p.Allowed {
		return Result{}, fmt.Errorf("%w: %s", cmp.Or(p.err, crew.ErrPermission), p.Why)
	}
	res := Result{Crew: p.Crew, NewCrew: p.NewCrew}
	for _, name := range p.Skipped {
		res.Skipped = append(res.Skipped, name+": no template")
	}
	if p.NewCrew {
		n := crew.NewCrew{Slug: p.Slug, Name: crewName(p.Slug), MonthlyBudgetCents: s.BudgetCents, Grants: p.Grants,
			Description: "Created by Workbench when " + cmp.Or(p.Target.Rule, "a routing rule") + " named it (P1.24)."}
		if p.Slug == PlatformCrew {
			if d, err := LoadDefaults(); err == nil && d.Platform.Slug == PlatformCrew {
				n.Name, n.Description = d.Platform.Name, cmp.Or(d.Platform.Description, n.Description)
			}
			for _, g := range s.PlatformGroups {
				n.Owners = append(n.Owners, store.CrewMember{Kind: store.CrewMemberGroup, Subject: g})
			}
		}
		c, steps, err := s.Crews.Create(ctx, a, n)
		if err != nil {
			return res, err
		}
		res.Crew, res.Steps = c, steps
	} else if len(p.Grants) > 0 {
		have, err := s.Store.CrewToolGrants(ctx, p.Crew.ID)
		if err != nil {
			return res, err
		}
		for _, g := range p.Grants {
			if !slices.Contains(have, g) {
				have = append(have, g)
			}
		}
		if _, err := s.Crews.SetGrants(ctx, a, p.Crew.ID, have); err != nil {
			return res, err
		}
	}
	ceiling, err := s.Crews.MaxAutonomy(ctx, res.Crew.ID)
	if err != nil {
		return res, err
	}
	person := bot.Person{ID: a.ID, Surface: a.Surface, Platform: a.Platform}
	for _, name := range p.Bots {
		def, dropped := s.definition(name, ceiling, s.platformLevel(p.Slug, name))
		var b store.Bot
		if paused != "" {
			b, err = s.Bots.CreatePaused(ctx, person, res.Crew.ID, def, paused)
		} else {
			b, err = s.Bots.Create(ctx, person, res.Crew.ID, def)
			if err == nil {
				b, err = s.Bots.SetStatus(ctx, person, b.ID, store.BotActive, "created and turned on by Create")
			}
		}
		if err != nil {
			if name == p.Target.Bot {
				return res, fmt.Errorf("bot %s: %w", name, err)
			}
			res.Skipped = append(res.Skipped, name+": "+err.Error())
			continue
		}
		if len(dropped) > 0 {
			res.Skipped = append(res.Skipped, fmt.Sprintf("%s starts at %s without %s", name, def.Spec.Autonomy, strings.Join(dropped, ", ")))
		}
		res.Bots = append(res.Bots, b)
	}
	s.announce(ctx, a, p, res, workItemID)
	if workItemID != "" && s.Items != nil {
		it, err := s.Items.Replay(ctx, by, workItemID)
		if it.ID != "" {
			res.Item = &it
		}
		res.ItemErr = err
	}
	return res, nil
}

func crewName(slug string) string {
	words := strings.Split(slug, "-")
	for i, w := range words {
		if w != "" {
			words[i] = strings.ToUpper(w[:1]) + w[1:]
		}
	}
	return strings.Join(words, " ")
}

// announce audits the creation and tells the crew's maintainers.
func (s *Service) announce(ctx context.Context, a crew.Actor, p Plan, res Result, workItemID string) {
	names := make([]string, 0, len(res.Bots))
	for _, b := range res.Bots {
		names = append(names, b.Name)
	}
	what := fmt.Sprintf("bot %s to crew %s", strings.Join(names, ", "), res.Crew.Slug)
	title := fmt.Sprintf("Bot %s was added to crew %s", strings.Join(names, ", "), res.Crew.Slug)
	if res.NewCrew {
		what = fmt.Sprintf("crew %s with bots %s", res.Crew.Slug, strings.Join(names, ", "))
		title = fmt.Sprintf("Crew %s was created", res.Crew.Slug)
	}
	why := cmp.Or(p.Target.Rule, "a routing rule")
	if s.Audit != nil {
		s.Audit.Record(ctx, store.AuditEvent{Type: EventCreated, ActorID: a.ID, Surface: a.Surface,
			Summary: fmt.Sprintf("Created %s, which %s named", what, why),
			Detail: map[string]any{"crewId": res.Crew.ID, "crewSlug": res.Crew.Slug, "newCrew": res.NewCrew, "bots": names,
				"skipped": res.Skipped, "rule": p.Target.Rule, "workItemId": workItemID, "monthlyBudgetCents": s.budget(res)}})
	}
	if s.Notify == nil {
		return
	}
	to, err := s.maintainers(ctx, res.Crew.ID)
	if err != nil || len(to) == 0 {
		return
	}
	body := fmt.Sprintf("Created because %s named it; someone pressed Create.", why)
	if res.NewCrew {
		body += fmt.Sprintf(" Its monthly budget is $%d.%02d; a platform engineer can raise it on the crew page.", s.BudgetCents/100, s.BudgetCents%100)
	}
	if len(res.Skipped) > 0 {
		body += " Not made: " + strings.Join(res.Skipped, "; ") + "."
	}
	s.Notify.Notify(ctx, to, notify.Notice{Kind: notify.TaskFinished, Title: title, Body: body, Link: "/crews/" + res.Crew.ID,
		DedupeKey: "crew-created:" + res.Crew.ID + ":" + strings.Join(names, ",")})
}

func (s *Service) budget(res Result) int64 {
	if res.NewCrew {
		return s.BudgetCents
	}
	return 0
}

// maintainers lists the people who maintain a crew, directly or through a
// group.
func (s *Service) maintainers(ctx context.Context, crewID string) ([]string, error) {
	members, err := s.Store.CrewMembers(ctx, crewID)
	if err != nil {
		return nil, err
	}
	var to []string
	for _, m := range members {
		if m.Role != store.CrewRoleMaint {
			continue
		}
		if m.Kind == store.CrewMemberPerson {
			to = append(to, m.Subject)
			continue
		}
		people, err := s.Store.PeopleInGroup(ctx, m.Subject)
		if err != nil {
			return nil, err
		}
		for _, p := range people {
			to = append(to, p.ID)
		}
	}
	slices.Sort(to)
	return slices.Compact(to), nil
}
