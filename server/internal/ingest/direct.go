package ingest

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// Audit event types for what people do to work items (ADR 0020 section 2).
const (
	// ItemDirected records a person starting or assigning an item.
	ItemDirected = "work_item.directed"
	// ItemIgnored records a person setting an item aside, with a reason.
	ItemIgnored = "work_item.ignored"
	// ItemIgnoreUndone records a person taking an ignored item back.
	ItemIgnoreUndone = "work_item.ignore_undone"
	// ItemQueued records an item waiting for a free start slot.
	ItemQueued = "work_item.queued"
	// ItemBulk records one bulk action over many items.
	ItemBulk = "work_item.bulk_action"
	// ItemHandedOff records a bot (Triage) handing its item to another bot
	// of the crew (ADR 0020 section 8).
	ItemHandedOff = "work_item.handed_off"
	// ItemLeftForPerson records a bot leaving its item for a person to
	// decide (ADR 0021 decision 14).
	ItemLeftForPerson = "work_item.left_for_person"
)

// Routing decision codes of people's actions.
const (
	CodeManualStart    = "manual.start"
	CodeManualAssign   = "manual.assign"
	CodeManualIgnore   = "manual.ignore"
	CodeManualUnignore = "manual.unignore"
	CodeBulkStart      = "manual.bulk_start"
	// CodeHandoff: a bot handed the item on, with its reason.
	CodeHandoff = "bot.handoff"
	// CodeBotIgnore: a bot (Triage) set the item aside, with its reason.
	CodeBotIgnore = "bot.ignore"
	// CodeBotUndecided: a bot could not tell who should take the item; a
	// person decides.
	CodeBotUndecided = "bot.undecided"
)

// RuleManual is the rule a person's decision records.
const RuleManual = "manual"

// Rules of decisions bots make: "handoff:<bot>" for a handoff, which is
// also how one hop per item is counted, and "bot:<bot>" for the rest.
const (
	RuleHandoff = "handoff:"
	RuleBot     = "bot:"
)

// Errors Direct returns; the API maps them to status codes. A work item the
// actor may not see is store.ErrNotFound.
var (
	ErrPermission = errors.New("permission denied")
	// ErrConflict means the item is not in a state the action applies to.
	ErrConflict = errors.New("conflict")
	// ErrStartFailed means the bot could not start; the item records why.
	ErrStartFailed = errors.New("start failed")
)

// Actions a person can take on a work item.
const (
	DirectStart    = "start"
	DirectAssign   = "assign"
	DirectIgnore   = "ignore"
	DirectUnignore = "unignore"
	// DirectHandoff hands the item to another bot of the crew. Only a bot
	// acts so, from its own session, and only once per item.
	DirectHandoff = "handoff"
	// DirectWait leaves the item for a person, with the bot's reason.
	DirectWait = "wait"
)

// Actor is the person acting on work items.
type Actor struct {
	ID      string
	Name    string
	Groups  []string
	Surface string
	// Platform is true for platform engineers, who may act on every crew's
	// work.
	Platform bool
	// Bot, when set, is a bot acting from its own session rather than a
	// person: it may act only on the item it holds (ID is then the bot's
	// audit principal).
	Bot *ActingBot
}

// ActingBot is the bot behind an Actor, as its session identifies it.
type ActingBot struct {
	ID          string
	Name        string
	DisplayName string
	CrewID      string
	OwnerID     string
	SessionID   string
	// Handoff is the bot's spec.handoff: only such a bot may hand work on
	// or ignore it (ADR 0021 decisions 12 and 13).
	Handoff bool
}

func (b ActingBot) label() string { return cmp.Or(b.DisplayName, b.Name) }

func (a Actor) label() string {
	if a.Bot != nil {
		return a.Bot.label()
	}
	if a.Name != "" {
		return a.Name
	}
	return "a person"
}

// Action is what a person asks for one item.
type Action struct {
	Kind string // DirectStart, DirectAssign, DirectIgnore, DirectUnignore, DirectHandoff or DirectWait
	// Bot names a bot of the item's crew, for start, assign and handoff.
	// Empty means the default bot of the integration the item came through
	// (not for a handoff).
	Bot string
	// Reason is required to ignore, hand off and wait.
	Reason string
}

func invalidf(f string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(f, a...))
}

// roles maps the crews the actor belongs to onto their highest role there.
func (c *Consumer) roles(ctx context.Context, a Actor) (map[string]string, error) {
	rows, err := c.Store.MembershipsFor(ctx, a.ID, a.Groups)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, m := range rows {
		if out[m.CrewID] != store.CrewRoleMaint {
			out[m.CrewID] = m.Role
		}
	}
	return out, nil
}

// Direct carries out a person's action on one work item: start it with a
// bot, assign it to a bot without starting, ignore it with a reason, or undo
// an ignore. Any member of the item's crew may act, and platform engineers
// may act on any item (ADR 0021 decision 7). Each action is a routing
// decision with rule "manual" and an audit event. Ignoring changes nothing
// at the source: a GitLab issue stays open (decision 13).
func (c *Consumer) Direct(ctx context.Context, a Actor, id string, act Action) (store.WorkItem, error) {
	rec, err := c.Store.GetWorkItem(ctx, id)
	if err != nil {
		return rec, err
	}
	if a.Bot != nil {
		return c.botDirect(ctx, a, rec, act)
	}
	if rec, err = c.mayDirect(ctx, a, rec, act); err != nil {
		return rec, err
	}
	return c.direct(ctx, a, rec, act, false)
}

// mayDirect is Direct's permission check for a person: the item must be in
// one of their crews (or they are a platform engineer), and the crew's
// start policy must let them start its bots.
func (c *Consumer) mayDirect(ctx context.Context, a Actor, rec store.WorkItem, act Action) (store.WorkItem, error) {
	if act.Kind == DirectHandoff || act.Kind == DirectWait {
		return rec, fmt.Errorf("%w: only a bot hands off or leaves an item for a person; people start or assign it", ErrPermission)
	}
	roles, err := c.roles(ctx, a)
	if err != nil {
		return rec, err
	}
	if !a.Platform && (rec.CrewID == "" || roles[rec.CrewID] == "") {
		// Not found rather than denied: whether it exists is not theirs to know.
		return store.WorkItem{}, store.ErrNotFound
	}
	return rec, c.mayStart(ctx, a, rec.CrewID, roles[rec.CrewID], act.Kind, false)
}

// StartPreview says what starting one item would do, changing nothing: the
// item and the bot that would take it. It fails exactly as Direct would
// for the same person, so a surface that asks first (chat, P2.11) never
// asks about something that would then be refused.
func (c *Consumer) StartPreview(ctx context.Context, a Actor, id, bot string) (store.WorkItem, store.Bot, error) {
	rec, err := c.Store.GetWorkItem(ctx, id)
	if err != nil {
		return rec, store.Bot{}, err
	}
	if a.Bot != nil {
		return rec, store.Bot{}, fmt.Errorf("%w: bots hand work on; only people start bots", ErrPermission)
	}
	if rec, err = c.mayDirect(ctx, a, rec, Action{Kind: DirectStart}); err != nil {
		return rec, store.Bot{}, err
	}
	if err := startable(rec); err != nil {
		return rec, store.Bot{}, err
	}
	b, err := c.chooseBot(ctx, rec, bot)
	return rec, b, err
}

// StartPolicies says who may start a crew's bots (P5.13): "members",
// "maintainers" or "platform", for one item and for many. crew.Service
// implements it.
type StartPolicies interface {
	StartRoles(ctx context.Context, crewID string) (single, bulk string, err error)
}

// mayStart applies the crew's start policy to a person starting or
// assigning its bots. Ignoring and undoing an ignore are not starts.
// Platform engineers may always act (ADR 0021 decision 7).
func (c *Consumer) mayStart(ctx context.Context, a Actor, crewID, role, kind string, bulk bool) error {
	if a.Platform || (kind != DirectStart && kind != DirectAssign) {
		return nil
	}
	single, many := "members", "maintainers"
	if c.Starts != nil {
		var err error
		if single, many, err = c.Starts.StartRoles(ctx, crewID); err != nil {
			return fmt.Errorf("crew %s's start policy: %w", crewID, err)
		}
	}
	need, scope := single, ""
	if bulk {
		need, scope = many, " on many items"
	}
	switch {
	case need == "members" && role != "":
		return nil
	case need == "maintainers" && role == store.CrewRoleMaint:
		return nil
	case need == "platform":
		return fmt.Errorf("%w: this crew lets only platform engineers start its bots%s", ErrPermission, scope)
	}
	return fmt.Errorf("%w: this crew lets only its maintainers start its bots%s", ErrPermission, scope)
}

// direct applies act to rec, whose permission the caller checked. With
// queue, a start waits for a free slot.
func (c *Consumer) direct(ctx context.Context, a Actor, rec store.WorkItem, act Action, queue bool) (store.WorkItem, error) {
	switch act.Kind {
	case DirectStart, DirectAssign:
		if err := startable(rec); err != nil {
			return rec, err
		}
		bot, err := c.chooseBot(ctx, rec, act.Bot)
		if err != nil {
			return rec, err
		}
		code, verb := CodeManualStart, "started"
		if act.Kind == DirectAssign {
			code, verb = CodeManualAssign, "assigned"
		}
		if queue {
			code = CodeBulkStart
		}
		reason := fmt.Sprintf("%s by %s", verb, a.label())
		if err := c.decide(ctx, rec, store.RouteRouted, bot.Name, code, reason); err != nil {
			return rec, err
		}
		rec, err = c.Store.DirectWorkItem(ctx, rec.ID, store.WorkItemDirection{Status: store.WorkRouted, CrewID: rec.CrewID, Bot: bot.Name,
			DirectedBy: a.ID, Queue: queue})
		if err != nil {
			return rec, err
		}
		c.record(ctx, store.AuditEvent{Type: ItemDirected, ActorID: a.ID, Surface: a.Surface,
			Summary: fmt.Sprintf("%s %s %s on %s %s: %s", a.label(), verb, bot.Name, rec.Source, rec.Kind, rec.Title),
			Detail:  c.detail(rec, map[string]any{"action": act.Kind, "queued": queue})})
		switch {
		case act.Kind == DirectAssign:
			return rec, nil
		case queue:
			c.record(ctx, store.AuditEvent{Type: ItemQueued, ActorID: a.ID, Surface: a.Surface,
				Summary: fmt.Sprintf("%s %s waits for a free slot", rec.Source, rec.ExternalID), Detail: c.detail(rec, nil)})
			c.Kick()
			return rec, nil
		}
		started, err := c.start(ctx, rec, RuleManual, true)
		if err != nil {
			return started, fmt.Errorf("%w: %s could not start: %s", ErrStartFailed, bot.Name, started.LastError)
		}
		return started, nil
	case DirectIgnore:
		reason := strings.TrimSpace(act.Reason)
		if reason == "" {
			return rec, invalidf("say why the item is ignored")
		}
		if len([]rune(reason)) > 500 {
			return rec, invalidf("keep the reason under 500 characters")
		}
		if rec.Status == store.WorkStarted && rec.SessionID != "" && a.Bot == nil {
			return rec, fmt.Errorf("%w: a bot session is working on it; ignoring would not stop it", ErrConflict)
		}
		if rec.Status == store.WorkIgnored {
			return rec, fmt.Errorf("%w: it is already ignored", ErrConflict)
		}
		rule, code := RuleManual, CodeManualIgnore
		if a.Bot != nil {
			rule, code = RuleBot+a.Bot.Name, CodeBotIgnore
		}
		if err := c.decideBy(ctx, rec, rule, store.RouteIgnored, "", code, fmt.Sprintf("ignored by %s: %s", a.label(), reason)); err != nil {
			return rec, err
		}
		rec, err := c.Store.DirectWorkItem(ctx, rec.ID, store.WorkItemDirection{Status: store.WorkIgnored, CrewID: rec.CrewID, Bot: rec.Bot})
		if err != nil {
			return rec, err
		}
		c.record(ctx, store.AuditEvent{Type: ItemIgnored, ActorID: a.ID, OnBehalfOfID: a.onBehalfOf(rec), Surface: a.Surface,
			Summary: fmt.Sprintf("%s ignored %s %s: %s", a.label(), rec.Source, rec.ExternalID, reason),
			Detail:  c.detail(rec, map[string]any{"reason": reason})})
		return rec, nil
	case DirectUnignore:
		if rec.Status != store.WorkIgnored {
			return rec, fmt.Errorf("%w: only an ignored item can be taken back", ErrConflict)
		}
		if err := c.decide(ctx, rec, store.RouteUnrouted, "", CodeManualUnignore, "ignore undone by "+a.label()); err != nil {
			return rec, err
		}
		rec, err := c.Store.DirectWorkItem(ctx, rec.ID, store.WorkItemDirection{Status: store.WorkUnrouted, CrewID: rec.CrewID})
		if err != nil {
			return rec, err
		}
		c.record(ctx, store.AuditEvent{Type: ItemIgnoreUndone, ActorID: a.ID, Surface: a.Surface,
			Summary: fmt.Sprintf("%s took back %s %s", a.label(), rec.Source, rec.ExternalID), Detail: c.detail(rec, nil)})
		return rec, nil
	}
	return rec, invalidf("unknown action %q", act.Kind)
}

// startable says whether a bot may be set to work on the item.
func startable(rec store.WorkItem) error {
	switch {
	case rec.Status == store.WorkReceived:
		return fmt.Errorf("%w: it is still being routed; try again in a moment", ErrConflict)
	case rec.Status == store.WorkStarted && rec.SessionID != "":
		return fmt.Errorf("%w: a bot session already works on it", ErrConflict)
	case rec.CrewID == "":
		return invalidf("it belongs to no crew: connect its integration to a crew first")
	}
	return nil
}

// chooseBot returns the active bot of the item's crew a person named, or the
// default bot of the item's integration.
func (c *Consumer) chooseBot(ctx context.Context, rec store.WorkItem, name string) (store.Bot, error) {
	name = strings.TrimSpace(name)
	if name == "" && rec.IntegrationID != "" {
		if ig, err := c.Store.GetIntegration(ctx, rec.IntegrationID); err == nil && ig.CrewID == rec.CrewID {
			name = ig.DefaultBot
		} else if err != nil && !errors.Is(err, store.ErrNotFound) {
			return store.Bot{}, err
		}
	}
	if name == "" {
		return store.Bot{}, invalidf("choose a bot: the item's integration has no default bot")
	}
	b, err := c.Store.FindBot(ctx, rec.CrewID, name)
	if errors.Is(err, store.ErrNotFound) {
		return b, invalidf("the item's crew has no bot named %s", name)
	}
	if err != nil {
		return b, err
	}
	if b.Status != store.BotActive {
		return b, invalidf("the bot %s is %s: activate it first", name, b.Status)
	}
	return b, nil
}

func (c *Consumer) decide(ctx context.Context, rec store.WorkItem, outcome, bot, code, reason string) error {
	return c.decideBy(ctx, rec, RuleManual, outcome, bot, code, reason)
}

func (c *Consumer) decideBy(ctx context.Context, rec store.WorkItem, rule, outcome, bot, code, reason string) error {
	_, err := c.Store.AddRoutingDecision(ctx, store.RoutingDecision{WorkItemID: rec.ID, Rule: rule, Outcome: outcome, Bot: bot,
		CrewID: rec.CrewID, Reason: reason, Code: code})
	return err
}

// BulkResult is what a bulk action found and did.
type BulkResult struct {
	// Count is how many items the action covers.
	Count int
	// Applied is false for a preview: nothing was changed.
	Applied bool
	// Queued starts wait for a free slot; Done counts the other actions
	// carried out.
	Queued int
	Done   int
	// Problems are items the action could not be applied to, by ID.
	Problems map[string]string
}

// ErrCountChanged means the items changed between the preview a person
// confirmed and the action.
var ErrCountChanged = errors.New("count changed")

// MaxBulk is the most items one bulk action covers.
const MaxBulk = 500

// DirectMany applies one action to many items. It is for the maintainers of
// every item's crew, and platform engineers (ADR 0021 decision 7). The count
// is shown first: with confirm 0 nothing changes and only Count is filled;
// otherwise confirm must equal Count (decision 8). Starts wait for a free
// slot, at most MaxSessions at a time per integration (decision 11).
func (c *Consumer) DirectMany(ctx context.Context, a Actor, ids []string, act Action, confirm int) (BulkResult, error) {
	ids = slices.Compact(slices.Sorted(slices.Values(ids)))
	if len(ids) == 0 {
		return BulkResult{}, invalidf("choose at least one item")
	}
	if len(ids) > MaxBulk {
		return BulkResult{}, invalidf("choose at most %d items at once", MaxBulk)
	}
	if act.Kind == DirectUnignore {
		return BulkResult{}, invalidf("undo ignores one at a time")
	}
	roles, err := c.roles(ctx, a)
	if err != nil {
		return BulkResult{}, err
	}
	items := make([]store.WorkItem, 0, len(ids))
	for _, id := range ids {
		rec, err := c.Store.GetWorkItem(ctx, id)
		if errors.Is(err, store.ErrNotFound) || (err == nil && !a.Platform && (rec.CrewID == "" || roles[rec.CrewID] == "")) {
			return BulkResult{}, fmt.Errorf("%w: work item %s", store.ErrNotFound, id)
		}
		if err != nil {
			return BulkResult{}, err
		}
		if !a.Platform && roles[rec.CrewID] != store.CrewRoleMaint {
			return BulkResult{}, fmt.Errorf("%w: bulk actions are for the crew's maintainers", ErrPermission)
		}
		if err := c.mayStart(ctx, a, rec.CrewID, roles[rec.CrewID], act.Kind, true); err != nil {
			return BulkResult{}, err
		}
		items = append(items, rec)
	}
	return c.bulk(ctx, a, items, act, confirm, fmt.Sprintf("%d chosen items", len(items)))
}

// StartWaiting starts every waiting item an integration brought in (unrouted,
// or assigned and not started), at most MaxSessions at a time. For the
// maintainers of the integration's crew and platform engineers; the count is
// shown first, as for DirectMany.
func (c *Consumer) StartWaiting(ctx context.Context, a Actor, integrationID, bot string, confirm int) (BulkResult, error) {
	if integrationID == "" {
		return BulkResult{}, invalidf("integration_id is required")
	}
	ig, err := c.Store.GetIntegration(ctx, integrationID)
	if err != nil {
		return BulkResult{}, err
	}
	if !a.Platform {
		roles, err := c.roles(ctx, a)
		if err != nil {
			return BulkResult{}, err
		}
		switch {
		case ig.CrewID == "" || roles[ig.CrewID] == "":
			return BulkResult{}, store.ErrNotFound
		case roles[ig.CrewID] != store.CrewRoleMaint:
			return BulkResult{}, fmt.Errorf("%w: bulk actions are for the crew's maintainers", ErrPermission)
		}
		if err := c.mayStart(ctx, a, ig.CrewID, roles[ig.CrewID], DirectStart, true); err != nil {
			return BulkResult{}, err
		}
	}
	items, err := c.Store.WaitingWorkItems(ctx, ig.ID, MaxBulk)
	if err != nil {
		return BulkResult{}, err
	}
	return c.bulk(ctx, a, items, Action{Kind: DirectStart, Bot: bot}, confirm, "every waiting item from integration "+ig.Name)
}

func (c *Consumer) bulk(ctx context.Context, a Actor, items []store.WorkItem, act Action, confirm int, what string) (BulkResult, error) {
	r := BulkResult{Count: len(items), Problems: map[string]string{}}
	if confirm == 0 {
		return r, nil
	}
	if confirm != r.Count {
		return r, fmt.Errorf("%w: you confirmed %d items, and the action now covers %d: look again", ErrCountChanged, confirm, r.Count)
	}
	if act.Kind == DirectIgnore && strings.TrimSpace(act.Reason) == "" {
		return r, invalidf("say why the items are ignored")
	}
	r.Applied = true
	for _, rec := range items {
		_, err := c.direct(ctx, a, rec, act, act.Kind == DirectStart)
		switch {
		case err != nil && (errors.Is(err, ErrInvalid) || errors.Is(err, ErrConflict)):
			r.Problems[rec.ID] = strings.TrimPrefix(strings.TrimPrefix(err.Error(), ErrInvalid.Error()+": "), ErrConflict.Error()+": ")
		case err != nil:
			return r, err
		case act.Kind == DirectStart:
			r.Queued++
		default:
			r.Done++
		}
	}
	c.record(ctx, store.AuditEvent{Type: ItemBulk, ActorID: a.ID, Surface: a.Surface,
		Summary: fmt.Sprintf("%s: %s on %s (%d items, %d could not)", a.label(), act.Kind, what, r.Count, len(r.Problems)),
		Detail:  map[string]any{"action": act.Kind, "count": r.Count, "queued": r.Queued, "done": r.Done, "problems": len(r.Problems), "bot": act.Bot}})
	return r, nil
}
