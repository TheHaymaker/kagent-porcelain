package ingest

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync/atomic"
	"time"

	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
	"github.com/thehaymaker/kagent-porcelain/server/internal/writeback"
)

// Audit event types.
const (
	ItemReceived = "work_item.received"
	ItemRouted   = "work_item.routed"
	ItemStarted  = "work_item.started"
	ItemFailed   = "work_item.failed"
	ItemReplayed = "work_item.replayed"
	// ItemRefused records a delivery on an integration's address that the
	// integration no longer accepts (ADR 0017).
	ItemRefused = "work_item.refused"
)

// ErrInvalid is returned for a work item that cannot be processed.
var ErrInvalid = errors.New("invalid work item")

// CrewResolver turns the crew a routing rule names (by slug, as rules in
// Git do, or by ID) into the crew's ID. crew.Service implements it.
type CrewResolver interface {
	CrewID(ctx context.Context, ref string) (string, error)
}

// Consumer takes work items off the queue: it drops duplicates, routes,
// wakes the pool and starts a bot.
type Consumer struct {
	Store   *store.Store
	Starter BotStarter
	// Crews, when set, records routed items under the crew's ID, which is
	// what bots, crew membership and the work ledger use. Without it the
	// rule's name for the crew is recorded as is.
	Crews CrewResolver
	Waker Waker
	Audit audit.Recorder
	// Queue is what Start subscribes to.
	Queue Subscriber
	// MaxAttempts marks an item failed after this many failed starts, and
	// stops redelivery. Default 10.
	MaxAttempts int
	Log         *slog.Logger

	rules atomic.Pointer[Rules]
}

// SetRules replaces the routing rules; nil leaves everything unrouted.
func (c *Consumer) SetRules(r *Rules) { c.rules.Store(r) }

// Rules returns the routing rules in force.
func (c *Consumer) Rules() *Rules { return c.rules.Load() }

func (c *Consumer) log() *slog.Logger {
	if c.Log != nil {
		return c.Log
	}
	return slog.Default()
}

// Start subscribes until ctx ends. It is a controller-runtime Runnable.
func (c *Consumer) Start(ctx context.Context) error { return c.Queue.Subscribe(ctx, c.Handle) }

// NeedLeaderElection is false: the queue hands each message to one
// consumer, so every replica may pull.
func (*Consumer) NeedLeaderElection() bool { return false }

// Handle processes one delivery. It returns an error only when the item
// should be delivered again.
func (c *Consumer) Handle(ctx context.Context, w WorkItem) error {
	if err := w.validate(); err != nil {
		c.log().ErrorContext(ctx, "work item dropped", "dedupe", w.DedupeKey, "error", err)
		return nil
	}
	if w.IntegrationID != "" {
		ok, err := c.acceptIntegration(ctx, w)
		if err != nil || !ok {
			return err
		}
	}
	rec, created, err := c.Store.ReceiveWorkItem(ctx, w.record(), w.Raw)
	if err != nil {
		return err
	}
	if created {
		c.record(ctx, store.AuditEvent{Type: ItemReceived, ActorID: identity.SystemPrincipal, Surface: rec.Source,
			Summary: fmt.Sprintf("%s %s arrived: %s", rec.Source, rec.Kind, rec.Title), Detail: c.detail(rec, nil)})
	}
	switch rec.Status {
	case store.WorkReceived:
		_, err = c.process(ctx, rec, false)
		return err
	case store.WorkRouted:
		if rec.SessionID != "" || rec.Bot == "" {
			return nil // routed by an earlier delivery with nothing left to do
		}
		// An earlier delivery routed it but could not start the bot.
		_, err = c.start(ctx, rec, "", false)
		return err
	}
	c.log().DebugContext(ctx, "duplicate work item", "item", rec.ID, "dedupe", rec.DedupeKey, "status", rec.Status)
	return nil
}

// acceptIntegration checks the integration an item arrived through: an
// unknown, deleted or disabled one, or an old generation (the address was
// rotated), means the item is dropped and recorded. Otherwise the delivery
// is stamped, which is what turns the integration connected; a sample or an
// import is not a delivery from the source's webhook and is not stamped.
func (c *Consumer) acceptIntegration(ctx context.Context, w WorkItem) (bool, error) {
	ig, err := c.Store.GetIntegration(ctx, w.IntegrationID)
	reason := ""
	switch {
	case errors.Is(err, store.ErrNotFound):
		reason = "the integration does not exist (it may have been deleted)"
	case err != nil:
		return false, err
	case !ig.Enabled:
		reason = "the integration is turned off"
	case ig.Generation != w.IntegrationGeneration:
		reason = fmt.Sprintf("the webhook address was rotated (generation %d, now %d)", w.IntegrationGeneration, ig.Generation)
	case ig.Kind != w.Source:
		reason = fmt.Sprintf("the integration is for %s, not %s", ig.Kind, w.Source)
	}
	if reason != "" {
		c.log().WarnContext(ctx, "work item refused", "integration", w.IntegrationID, "dedupe", w.DedupeKey, "reason", reason)
		c.record(ctx, store.AuditEvent{Type: ItemRefused, ActorID: identity.SystemPrincipal, Surface: w.Source,
			Summary: fmt.Sprintf("%s %s refused: %s", w.Source, w.Kind, reason),
			Detail: map[string]any{"integrationId": w.IntegrationID, "generation": w.IntegrationGeneration, "source": w.Source,
				"kind": w.Kind, "externalId": w.ExternalID, "dedupeKey": w.DedupeKey, "reason": reason}})
		return false, nil
	}
	if w.Sample || w.Imported {
		return true, nil
	}
	at := w.ReceivedAt
	if at.IsZero() {
		at = time.Now()
	}
	if err := c.Store.IntegrationDelivered(ctx, ig.ID, at); err != nil && !errors.Is(err, store.ErrNotFound) {
		return false, err
	}
	return true, nil
}

// integrationRoute sends work no rule routed to its integration's crew and
// default bot, when it has both.
func (c *Consumer) integrationRoute(ctx context.Context, rec store.WorkItem, d Decision) (Decision, error) {
	if d.Outcome != store.RouteUnrouted || rec.IntegrationID == "" {
		return d, nil
	}
	ig, err := c.Store.GetIntegration(ctx, rec.IntegrationID)
	if errors.Is(err, store.ErrNotFound) {
		return d, nil
	}
	if err != nil {
		return d, err
	}
	if ig.CrewID == "" || ig.DefaultBot == "" {
		return d, nil
	}
	return Decision{Outcome: store.RouteRouted, Rule: "integration:" + ig.ID, Bot: ig.DefaultBot, Crew: ig.CrewID, Version: d.Version,
		Reason: "no rule matched; the default bot of integration " + ig.Name}, nil
}

// itemCrew is the crew a work item belongs to after routing: the crew the
// decision routed it to or, when it went to no bot (unrouted or ignored),
// the crew of the integration it came through, so that crew sees it.
func (c *Consumer) itemCrew(ctx context.Context, rec store.WorkItem, d Decision) (string, error) {
	if d.Crew != "" || d.Outcome == store.RouteRouted || rec.IntegrationID == "" {
		return d.Crew, nil
	}
	ig, err := c.Store.GetIntegration(ctx, rec.IntegrationID)
	if errors.Is(err, store.ErrNotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return ig.CrewID, nil
}

func (w WorkItem) validate() error {
	switch {
	case !slices.Contains(Sources, w.Source):
		return fmt.Errorf("%w: unknown source %q", ErrInvalid, w.Source)
	case w.DedupeKey == "" || w.ExternalID == "":
		return fmt.Errorf("%w: dedupe key and external ID are required", ErrInvalid)
	}
	return nil
}

// Replay routes a stored item again under the current rules and starts its
// bot, whatever happened to it before. by is the person who asked.
func (c *Consumer) Replay(ctx context.Context, by identity.Caller, id string) (store.WorkItem, error) {
	rec, err := c.Store.GetWorkItem(ctx, id)
	if err != nil {
		return rec, err
	}
	c.record(ctx, store.AuditEvent{Type: ItemReplayed, ActorID: by.ID, Surface: rec.Source, SessionID: rec.SessionID,
		Summary: fmt.Sprintf("Work item %s replayed: %s", rec.ID, rec.Title), Detail: c.detail(rec, nil)})
	return c.process(ctx, rec, true)
}

func (c *Consumer) process(ctx context.Context, rec store.WorkItem, replay bool) (store.WorkItem, error) {
	d, err := c.integrationRoute(ctx, rec, c.Rules().Route(FromRecord(rec)))
	if err != nil {
		return rec, err
	}
	if d.Crew != "" && c.Crews != nil {
		id, err := c.Crews.CrewID(ctx, d.Crew)
		switch {
		case err == nil:
			d.Crew = id
		case errors.Is(err, store.ErrNotFound):
			// Recorded as named; the bot start fails and says so.
			c.log().WarnContext(ctx, "routing rule names an unknown crew", "rule", d.Rule, "crew", d.Crew)
		default:
			return rec, err
		}
	}
	if _, err := c.Store.AddRoutingDecision(ctx, store.RoutingDecision{WorkItemID: rec.ID, RulesVersion: d.Version, Rule: d.Rule,
		Outcome: d.Outcome, Bot: d.Bot, CrewID: d.Crew, Reason: d.Reason, Replay: replay}); err != nil {
		return rec, err
	}
	crew, err := c.itemCrew(ctx, rec, d)
	if err != nil {
		return rec, err
	}
	status := map[string]string{store.RouteRouted: store.WorkRouted, store.RouteIgnored: store.WorkIgnored, store.RouteUnrouted: store.WorkUnrouted}[d.Outcome]
	rec, err = c.Store.UpdateWorkItem(ctx, rec.ID, store.WorkItemUpdate{Status: status, CrewID: crew, Bot: d.Bot})
	if err != nil {
		return rec, err
	}
	summary := fmt.Sprintf("%s %s %s: %s", rec.Source, rec.Kind, d.Outcome, d.Reason)
	if d.Outcome == store.RouteRouted {
		summary = fmt.Sprintf("%s %s routed to %s in crew %s by rule %s", rec.Source, rec.Kind, d.Bot, d.Crew, d.Rule)
	}
	c.record(ctx, store.AuditEvent{Type: ItemRouted, ActorID: identity.SystemPrincipal, Surface: rec.Source, Summary: summary,
		Detail: c.detail(rec, map[string]any{"outcome": d.Outcome, "rule": d.Rule, "rulesVersion": d.Version, "replay": replay})})
	if d.Outcome != store.RouteRouted {
		return rec, nil
	}
	return c.start(ctx, rec, d.Rule, replay)
}

func (c *Consumer) start(ctx context.Context, rec store.WorkItem, rule string, replay bool) (store.WorkItem, error) {
	resume, err := c.Store.ThreadSession(ctx, rec.ThreadKey, rec.ID)
	if err != nil {
		return rec, err
	}
	if c.Waker != nil {
		if err := c.Waker.Wake(ctx); err != nil {
			// Not fatal: the pool may be running, and if it is not, the
			// start fails and the queue retries.
			c.log().WarnContext(ctx, "wake the workload pool", "error", err)
		}
	}
	starter := c.Starter
	if starter == nil {
		starter = LogStarter{Log: c.Log}
	}
	res, err := starter.StartWork(ctx, StartRequest{WorkItemID: rec.ID, Item: FromRecord(rec), Bot: rec.Bot, Crew: rec.CrewID, Rule: rule,
		ResumeSessionID: resume})
	if err != nil {
		maxAttempts := c.MaxAttempts
		if maxAttempts <= 0 {
			maxAttempts = 10
		}
		status := store.WorkRouted
		giveUp := replay || rec.Attempts+1 >= maxAttempts
		if giveUp {
			status = store.WorkFailed
		}
		updated, uerr := c.Store.UpdateWorkItem(ctx, rec.ID, store.WorkItemUpdate{Status: status, CrewID: rec.CrewID, Bot: rec.Bot,
			LastError: err.Error(), Attempt: true})
		if uerr != nil {
			return rec, uerr
		}
		rec = updated
		if giveUp {
			c.record(ctx, store.AuditEvent{Type: ItemFailed, ActorID: writeback.BotPrincipal(rec.Bot), OnBehalfOfID: rec.DirectedBy,
				Surface: rec.Source, Summary: fmt.Sprintf("%s could not start on %s %s", rec.Bot, rec.Source, rec.ExternalID),
				Detail: c.detail(rec, map[string]any{"error": err.Error(), "attempts": rec.Attempts})})
		}
		if giveUp && !replay {
			return rec, nil // stop redelivery; replay is the way back
		}
		return rec, fmt.Errorf("start %s for %s: %w", rec.Bot, rec.ID, err)
	}
	status := store.WorkStarted
	if res.SessionID == "" {
		status = store.WorkRouted
	}
	rec, err = c.Store.UpdateWorkItem(ctx, rec.ID, store.WorkItemUpdate{Status: status, CrewID: rec.CrewID, Bot: rec.Bot,
		SessionID: res.SessionID, Attempt: true})
	if err != nil {
		return rec, err
	}
	if res.SessionID != "" {
		verb := "started on"
		if res.Resumed {
			verb = "resumed with"
		}
		c.record(ctx, store.AuditEvent{Type: ItemStarted, ActorID: writeback.BotPrincipal(cmp.Or(res.BotID, rec.Bot)), OnBehalfOfID: rec.DirectedBy,
			SessionID: res.SessionID, Surface: rec.Source, Summary: fmt.Sprintf("%s %s %s %s: %s", rec.Bot, verb, rec.Source, rec.Kind, rec.Title),
			Detail: c.detail(rec, map[string]any{"resumed": res.Resumed})})
	}
	return rec, nil
}

func (c *Consumer) detail(rec store.WorkItem, extra map[string]any) map[string]any {
	d := map[string]any{"workItemId": rec.ID, "source": rec.Source, "kind": rec.Kind, "externalId": rec.ExternalID,
		"crew": rec.CrewID, "bot": rec.Bot, "reporter": rec.Reporter}
	if rec.IntegrationID != "" {
		d["integrationId"] = rec.IntegrationID
	}
	for k, v := range extra {
		d[k] = v
	}
	return d
}

func (c *Consumer) record(ctx context.Context, e store.AuditEvent) {
	if c.Audit != nil {
		c.Audit.Record(ctx, e)
	}
}
