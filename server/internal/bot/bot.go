// Package bot is the bot service: a kagent Agent plus the responsibility it
// owns over time (ADR 0010). A bot has a goal, the routing targets it takes
// work from, schedules, an optional code-first heartbeat, milestones, a
// memory scope and an explicit list of tools, and belongs to a crew.
//
// Two rules carry over from Kiro Crew. A bot asks before changing its own
// goal, tools, model or schedule: RequestChange opens a bot_change approval
// that the policy routes to someone other than the person it works for, and
// only ApplyApproved writes the change. A person with rights changes a bot
// directly with Update, and that is audited. And a bot's export carries its
// definition and lesson references, never memory, transcripts or
// credentials (DefinitionOf).
package bot

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/thehaymaker/kagent-porcelain/server/internal/approval"
	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/ingest"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// Errors the API layer maps to status codes.
var (
	ErrInvalid    = errors.New("invalid")
	ErrPermission = errors.New("permission denied")
	ErrNotActive  = errors.New("bot is not active")
	ErrNotFound   = store.ErrNotFound
	ErrConflict   = store.ErrConflict
)

// Audit event types for bots.
const (
	AuditCreated         = "bot.created"
	AuditUpdated         = "bot.updated"
	AuditStatusChanged   = "bot.status_changed"
	AuditChangeRequested = "bot.change_requested"
	AuditChangeApplied   = "bot.change_applied"
	AuditChangeFailed    = "bot.change_failed"
	AuditMilestone       = "bot.milestone"
	AuditRunStarted      = "bot.run_started"
	AuditRunFinished     = "bot.run_finished"
	AuditRunRefused      = "bot.run_refused"
	AuditExported        = "bot.exported"
	AuditImported        = "bot.imported"
)

// Approvals is the part of the approval service bots use.
type Approvals interface {
	RequestAction(ctx context.Context, r approval.ActionRequest) (store.Approval, error)
}

// Person is someone acting on a bot through the API.
type Person struct {
	ID      string
	Surface string
	// Platform is true for platform engineers, who may manage any bot.
	Platform bool
}

// Service is the bot service.
type Service struct {
	Store     *store.Store
	Audit     audit.Recorder
	Approvals Approvals
	// Sessions starts and resumes bot sessions in kagent. Nil disables runs.
	Sessions SessionStarter
	// Schedules mirrors bot schedules into kagent's ScheduledRunService.
	// Nil leaves schedules recorded but not run.
	Schedules Schedules
	// CrewTools, when set, refuses a grant of any tool the bot's crew may
	// not use: one its crew was not granted, or one its policy ceiling
	// denies. A ceiling can only refuse tools whose calls pause, so this is
	// what keeps the rest from a crew's bots (ADR 0007).
	CrewTools CrewTools
	// CrewModels refuses a bot whose model its crew does not allow
	// (P0.11); nil allows any.
	CrewModels CrewModels
	// Agents, when set, applies each bot's kagent Agent in its crew's
	// namespace as the bot is created, changed, paused, resumed or retired
	// (P1.29). Nil leaves Agents to deploy/gcp/up.sh bots.
	Agents *Agents
	// Rules returns the routing rules in force, for WorkSources. Nil, or a
	// nil result, means no rule routes to any bot.
	Rules func() *ingest.Rules
	// Pipelines, when set, reads the latest GitLab pipeline on the head
	// commit of the merge request or branch a work item is about, so the
	// bot's prompt states it as a fact (P1.30); *writeback.Writer
	// implements it. Nil leaves the bot to read it with its tools.
	Pipelines Pipelines
	// Budget, when set, refuses a run whose crew has spent its monthly
	// budget (P0.6), or whose bot is at its own cap (P0.13); *usage.Meter
	// implements it. Nil starts runs whatever
	// the crew has spent.
	Budget Budget
	// Skills resolves the Library skills bots pin (plan P2.26, option A);
	// *library.Service implements it. Nil refuses a bot with skills.
	Skills SkillSource
	Now    func() time.Time
	Log    *slog.Logger
}

// Budget says whether a crew, and a bot within it, may spend on another run.
// A refusal matches usage.ErrBudgetSpent and reads as its reason: "crew
// budget spent: ..." or, for a bot at its own cap (P0.13), "bot cap
// reached: ...".
type Budget interface {
	AllowCrew(ctx context.Context, crewID string) error
	AllowBot(ctx context.Context, botID string) error
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Service) log() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.Default()
}

// CrewTools says what a crew's bots may use; crew.Service implements it.
type CrewTools interface {
	// Allowed says whether the crew may use a tool.
	Allowed(ctx context.Context, crewID, server, tool string) (bool, error)
	// MaxAutonomy is the crew's autonomy ceiling: suggest, draft or ready,
	// or empty for the default (CrewDefaultAutonomy).
	MaxAutonomy(ctx context.Context, crewID string) (string, error)
}

// CrewModels says which models a crew's bots may run on; crew.Service
// implements it.
type CrewModels interface {
	// ModelAllowed returns an error naming the allowed models for a
	// gateway model alias the crew does not allow.
	ModelAllowed(ctx context.Context, crewID, alias string) error
}

// checkModel refuses a bot whose model its crew does not allow (ADR 0019
// decision 4; plan P0.11). A bot with no model runs on the crew's default.
func (s *Service) checkModel(ctx context.Context, b store.Bot) error {
	if s.CrewModels == nil || b.CrewID == "" || b.Model == "" {
		return nil
	}
	if err := s.CrewModels.ModelAllowed(ctx, b.CrewID, b.Model); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	return nil
}

// checkCeiling refuses a bot whose autonomy is above its crew's ceiling.
// Without a crew service the default ceiling applies, so Ready always needs
// a crew that turned it on.
func (s *Service) checkCeiling(ctx context.Context, b store.Bot) error {
	ceiling := ""
	if s.CrewTools != nil && b.CrewID != "" {
		var err error
		if ceiling, err = s.CrewTools.MaxAutonomy(ctx, b.CrewID); err != nil {
			return err
		}
	}
	return WithinCeiling(b.Autonomy, ceiling)
}

// checkCrewTools refuses grants outside what the bot's crew may use.
func (s *Service) checkCrewTools(ctx context.Context, b store.Bot) error {
	if s.CrewTools == nil || b.CrewID == "" {
		return nil
	}
	for _, g := range b.ToolGrants {
		for _, tool := range g.Tools {
			ok, err := s.CrewTools.Allowed(ctx, b.CrewID, g.Server, tool)
			if err != nil {
				return err
			}
			if !ok {
				return fmt.Errorf("%w: the crew may not use %s on %s", ErrInvalid, tool, g.Server)
			}
		}
	}
	return nil
}

// botActor is how a bot appears in the audit trail.
func botActor(b store.Bot) string { return "bot:" + b.ID }

func mayManage(p Person, b store.Bot) bool { return p.Platform || (p.ID != "" && p.ID == b.OwnerID) }

// PackNamespace is the namespace the bot pack (agents/bots) and its seeds
// name as a placeholder for a crew's own.
const PackNamespace = "crew-pilot"

// AgentInCrew places a bot's agent in its crew's namespace ns (P1.18): a
// bare name, an empty namespace or the pack's placeholder (crew-pilot)
// becomes ns, so a seed imports into any crew as written. An agent in any
// other namespace is refused with a problem for spec.agent: a crew's bots
// run as its own Agents, with its key, budget and tools. With no crew
// namespace the agent is kept as written.
func AgentInCrew(agent, ns string) (string, string) {
	if ns == "" || agent == "" {
		return agent, ""
	}
	agentNS, name, ok := strings.Cut(agent, "/")
	if !ok {
		agentNS, name = "", agent
	}
	switch agentNS {
	case ns:
		return agent, ""
	case "", PackNamespace:
		return ns + "/" + name, ""
	}
	return agent, fmt.Sprintf("spec.agent: %q is in namespace %s, but this crew's bots run in its namespace %s", agent, agentNS, ns)
}

// crewNamespace is the namespace of a bot's crew, or empty when the crew
// has no record.
func (s *Service) crewNamespace(ctx context.Context, crewID string) (string, error) {
	if crewID == "" || s.Store == nil {
		return "", nil
	}
	c, err := s.Store.GetCrew(ctx, crewID)
	if errors.Is(err, store.ErrNotFound) {
		return "", nil
	}
	return c.Namespace, err
}

// placeAgent applies AgentInCrew to a bot, returning its problem, if any.
func (s *Service) placeAgent(ctx context.Context, b *store.Bot) ([]string, error) {
	ns, err := s.crewNamespace(ctx, b.CrewID)
	if err != nil {
		return nil, err
	}
	agent, problem := AgentInCrew(b.AgentRef, ns)
	b.AgentRef = agent
	if problem == "" {
		return nil, nil
	}
	return []string{problem}, nil
}

// Create adds a bot as a draft owned by the person creating it. A draft
// does nothing until it is resumed (activated). Its agent is placed in
// its crew's namespace (AgentInCrew).
func (s *Service) Create(ctx context.Context, p Person, crewID string, d Definition) (store.Bot, error) {
	b, err := s.checked(ctx, p, crewID, d)
	if err != nil {
		return b, err
	}
	b, err = s.Store.CreateBot(ctx, b)
	if errors.Is(err, store.ErrConflict) {
		return b, fmt.Errorf("%w: this crew already has a bot called %s", ErrConflict, d.Metadata.Name)
	}
	if err != nil {
		return b, err
	}
	s.Audit.Record(ctx, store.AuditEvent{Type: AuditCreated, ActorID: p.ID, Surface: p.Surface,
		Summary: fmt.Sprintf("Created bot %s as a draft", b.Name), Detail: map[string]any{"bot": b.ID, "crew": crewID, "definition": DefinitionOf(b)}})
	return s.syncAgent(ctx, b), nil
}

// Check runs every check Create runs on a definition and saves nothing:
// the definition's own problems, where its agent runs, the crew's tools,
// its autonomy ceiling and its model. A nil error means Create would
// accept it, unless the crew already has a bot of that name. It returns
// the agent the bot would run as, placed in its crew's namespace.
func (s *Service) Check(ctx context.Context, crewID string, d Definition) (string, error) {
	b, err := s.checked(ctx, Person{}, crewID, d)
	return b.AgentRef, err
}

// checked is the draft record Create would save for d, once it passes
// Create's checks.
func (s *Service) checked(ctx context.Context, p Person, crewID string, d Definition) (store.Bot, error) {
	b := store.Bot{CrewID: crewID, Status: store.BotDraft, OwnerID: p.ID}
	d.apply(&b)
	if b.MemoryScope == "" {
		b.MemoryScope = MemoryBot
	}
	placement, err := s.placeAgent(ctx, &b)
	if err != nil {
		return b, err
	}
	if err := invalidDefinition(append(placement, problemsOf(b)...)); err != nil {
		return b, err
	}
	if err := s.checkCrewTools(ctx, b); err != nil {
		return b, err
	}
	if err := s.checkCeiling(ctx, b); err != nil {
		return b, err
	}
	if err := s.checkModel(ctx, b); err != nil {
		return b, err
	}
	if err := s.checkSkills(ctx, &b); err != nil {
		return b, err
	}
	return b, nil
}

// CreatePaused adds a bot that starts paused: made as Create makes it, then
// moved from draft straight to paused, checked as a resume would check it,
// so it is never active until a person turns it on. If the move fails the
// bot stays a draft, which does nothing either.
func (s *Service) CreatePaused(ctx context.Context, p Person, crewID string, d Definition, reason string) (store.Bot, error) {
	b, err := s.Create(ctx, p, crewID, d)
	if err != nil {
		return b, err
	}
	if err := validate(b); err != nil {
		return b, err
	}
	if err := s.checkCeiling(ctx, b); err != nil {
		return b, err
	}
	updated, err := s.Store.SetBotStatus(ctx, b.ID, []string{store.BotDraft}, store.BotPaused)
	if err != nil {
		return b, err
	}
	updated = s.syncSchedules(ctx, updated, updated.Schedules)
	s.Audit.Record(ctx, store.AuditEvent{Type: AuditStatusChanged, ActorID: p.ID, Surface: p.Surface,
		Summary: fmt.Sprintf("Bot %s: %s → %s", b.Name, store.BotDraft, store.BotPaused),
		Detail:  map[string]any{"bot": b.ID, "from": store.BotDraft, "to": store.BotPaused, "reason": reason}})
	return s.syncAgent(ctx, updated), nil
}

// Import creates a bot from an exported definition. It always arrives as a
// draft owned by the importer: an imported bot starts nothing until someone
// here reads it and turns it on.
//
// It reports every problem with the document in one answer: how it is
// written (unknown fields, wrong types, apiVersion and kind) and what it
// says (names, agent, schedules, grants).
func (s *Service) Import(ctx context.Context, p Person, crewID string, raw []byte) (store.Bot, error) {
	d, problems, read := parseDefinition(raw)
	if len(problems) > 0 {
		if read {
			b := store.Bot{CrewID: crewID, MemoryScope: MemoryBot}
			d.apply(&b)
			if b.MemoryScope == "" {
				b.MemoryScope = MemoryBot
			}
			placement, err := s.placeAgent(ctx, &b)
			if err != nil {
				return store.Bot{}, err
			}
			problems = append(append(problems, placement...), problemsOf(b)...)
		}
		return store.Bot{}, invalidDefinition(problems)
	}
	b, err := s.Create(ctx, p, crewID, d)
	if err != nil {
		return b, err
	}
	s.Audit.Record(ctx, store.AuditEvent{Type: AuditImported, ActorID: p.ID, Surface: p.Surface,
		Summary: fmt.Sprintf("Imported bot %s as a draft", b.Name), Detail: map[string]any{"bot": b.ID, "crew": crewID}})
	return b, nil
}

// Export returns a bot's definition for sharing. See Definition for what it
// leaves out.
func (s *Service) Export(ctx context.Context, p Person, id string) (Definition, error) {
	b, err := s.Store.GetBot(ctx, id)
	if err != nil {
		return Definition{}, err
	}
	s.Audit.Record(ctx, store.AuditEvent{Type: AuditExported, ActorID: p.ID, Surface: p.Surface,
		Summary: "Exported bot " + b.Name, Detail: map[string]any{"bot": b.ID}})
	return DefinitionOf(b), nil
}

// Update is a direct change by a person with rights over the bot: its
// owner or a platform engineer. It applies at once and is audited with
// what changed. version must be the version the person read.
func (s *Service) Update(ctx context.Context, p Person, id string, version int, c Change) (store.Bot, error) {
	b, err := s.Store.GetBot(ctx, id)
	if err != nil {
		return b, err
	}
	if !mayManage(p, b) {
		return b, fmt.Errorf("%w: only the bot's owner or a platform engineer can change it", ErrPermission)
	}
	if version != 0 && version != b.Version {
		return b, fmt.Errorf("%w: the bot changed since you read it; reload and try again", ErrConflict)
	}
	return s.applyChange(ctx, b, c, store.AuditEvent{Type: AuditUpdated, ActorID: p.ID, Surface: p.Surface})
}

// applyChange validates and writes a change, keeps kagent's schedules in
// step, and records it with the given attribution.
func (s *Service) applyChange(ctx context.Context, b store.Bot, c Change, ev store.AuditEvent) (store.Bot, error) {
	if c.Empty() {
		return b, fmt.Errorf("%w: nothing to change", ErrInvalid)
	}
	if b.Status == store.BotRetired {
		return b, fmt.Errorf("%w: bot %s is retired", ErrConflict, b.Name)
	}
	before := b
	next := c.applyTo(b)
	var placement []string
	if c.Agent != nil {
		var err error
		if placement, err = s.placeAgent(ctx, &next); err != nil {
			return b, err
		}
	}
	if err := invalidDefinition(append(placement, problemsOf(next)...)); err != nil {
		return b, err
	}
	if c.ToolGrants != nil {
		if err := s.checkCrewTools(ctx, next); err != nil {
			return b, err
		}
	}
	if c.Autonomy != nil {
		if err := s.checkCeiling(ctx, next); err != nil {
			return b, err
		}
	}
	if c.Model != nil {
		if err := s.checkModel(ctx, next); err != nil {
			return b, err
		}
	}
	if c.Skills != nil {
		if err := s.checkSkills(ctx, &next); err != nil {
			return b, err
		}
	}
	updated, err := s.Store.UpdateBotDefinition(ctx, next)
	if err != nil {
		return b, err
	}
	if c.Schedules != nil {
		updated = s.syncSchedules(ctx, updated, before.Schedules)
	}
	if ev.Summary == "" {
		ev.Summary = fmt.Sprintf("Changed bot %s: %s", b.Name, c.Fields())
	} else {
		// A caller's note says how the change came about.
		ev.Summary = fmt.Sprintf("Changed bot %s: %s (%s)", b.Name, strings.Join(c.Fields(), ", "), ev.Summary)
	}
	ev.Detail = map[string]any{"bot": b.ID, "fields": c.Fields(), "before": c.pick(before), "after": c.pick(updated), "version": updated.Version}
	if ev.OnBehalfOfID == "" && ev.ActorID != b.OwnerID {
		ev.OnBehalfOfID = b.OwnerID
	}
	s.Audit.Record(ctx, ev)
	s.releaseOld(ctx, before, updated)
	return s.syncAgent(ctx, updated), nil
}

// Lifecycle transitions: draft and paused bots resume to active; any bot
// not yet retired can be paused (from active) or retired.
var transitions = map[string][]string{
	store.BotActive:  {store.BotDraft, store.BotPaused},
	store.BotPaused:  {store.BotActive},
	store.BotRetired: {store.BotDraft, store.BotActive, store.BotPaused},
}

// SetStatus pauses, resumes (activates) or retires a bot.
func (s *Service) SetStatus(ctx context.Context, p Person, id, to, reason string) (store.Bot, error) {
	b, err := s.Store.GetBot(ctx, id)
	if err != nil {
		return b, err
	}
	if !mayManage(p, b) {
		return b, fmt.Errorf("%w: only the bot's owner or a platform engineer can do that", ErrPermission)
	}
	from, ok := transitions[to]
	if !ok {
		return b, fmt.Errorf("%w: unknown status %q", ErrInvalid, to)
	}
	if !slices.Contains(from, b.Status) {
		return b, fmt.Errorf("%w: a %s bot cannot become %s", ErrConflict, b.Status, to)
	}
	if to == store.BotActive {
		// A bot is checked again before it acts, in case the rules moved.
		if err := validate(b); err != nil {
			return b, err
		}
		if err := s.checkCeiling(ctx, b); err != nil {
			return b, err
		}
		if err := s.checkModel(ctx, b); err != nil {
			return b, err
		}
	}
	updated, err := s.Store.SetBotStatus(ctx, id, from, to)
	if err != nil {
		return b, err
	}
	updated = s.syncSchedules(ctx, updated, updated.Schedules)
	s.Audit.Record(ctx, store.AuditEvent{Type: AuditStatusChanged, ActorID: p.ID, Surface: p.Surface,
		Summary: fmt.Sprintf("Bot %s: %s → %s", b.Name, b.Status, to), Detail: map[string]any{"bot": b.ID, "from": b.Status, "to": to, "reason": reason}})
	return s.syncAgent(ctx, updated), nil
}

// Get returns a bot.
func (s *Service) Get(ctx context.Context, id string) (store.Bot, error) {
	return s.Store.GetBot(ctx, id)
}

// List lists bots.
func (s *Service) List(ctx context.Context, f store.BotFilter, p store.Page) ([]store.Bot, error) {
	return s.Store.ListBots(ctx, f, p)
}

// ForSession finds the bot a session belongs to: the bot whose run started
// it, or else the one working bot that uses the session's agent. Tool
// arguments never name the bot; the session decides.
func (s *Service) ForSession(ctx context.Context, sessionID string) (store.Bot, error) {
	if r, err := s.Store.BotRunForSession(ctx, sessionID); err == nil {
		return s.Store.GetBot(ctx, r.BotID)
	}
	ws, err := s.Store.GetWatchedSession(ctx, sessionID)
	if err != nil {
		return store.Bot{}, fmt.Errorf("%w: this conversation is not a bot's", ErrPermission)
	}
	var found []store.Bot
	for _, st := range []string{store.BotActive, store.BotPaused} {
		bots, err := s.Store.ListBots(ctx, store.BotFilter{AgentRef: ws.Agent, Status: st}, store.Page{Size: 2})
		if err != nil {
			return store.Bot{}, err
		}
		found = append(found, bots...)
	}
	if len(found) != 1 {
		return store.Bot{}, fmt.Errorf("%w: this conversation is not a bot's", ErrPermission)
	}
	return found[0], nil
}

// ListRuns lists a bot's runs, newest first.
func (s *Service) ListRuns(ctx context.Context, botID string, p store.Page) ([]store.BotRun, error) {
	if _, err := s.Store.GetBot(ctx, botID); err != nil {
		return nil, err
	}
	return s.Store.ListBotRuns(ctx, botID, p)
}
