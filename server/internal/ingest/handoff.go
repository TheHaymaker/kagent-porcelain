package ingest

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/thehaymaker/kagent-porcelain/server/internal/notify"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
	"github.com/thehaymaker/kagent-porcelain/server/internal/writeback"
)

// Notifier tells people something; notify.Notifier implements it.
type Notifier interface {
	Notify(ctx context.Context, personIDs []string, n notify.Notice)
}

// Writer posts on a work item's source; writeback.Writer implements it.
type Writer interface {
	Write(ctx context.Context, m writeback.Message) (string, error)
}

// MaxReason is the most characters a bot's one-line reason may have.
const MaxReason = 300

// onBehalfOf is whom a bot acts for on an item: the person who directed the
// item, or else the bot's owner. People act for themselves.
func (a Actor) onBehalfOf(rec store.WorkItem) string {
	if a.Bot == nil {
		return ""
	}
	if rec.DirectedBy != "" {
		return rec.DirectedBy
	}
	return a.Bot.OwnerID
}

// oneLine trims a reason to one line of words, and refuses an empty or a
// long one.
func oneLine(reason, missing string) (string, error) {
	r := strings.Join(strings.Fields(reason), " ")
	if r == "" {
		return "", invalidf("%s", missing)
	}
	if utf8.RuneCountInString(r) > MaxReason {
		return "", invalidf("keep the reason to one line, under %d characters", MaxReason)
	}
	return r, nil
}

// botDirect carries out a bot's action on the item it holds: hand it to
// another bot, set it aside, or leave it for a person (ADR 0020 section 8).
// The bot may act only on the item routed to it in its crew, from the
// session working on it; once it hands the item on, it holds it no more.
func (c *Consumer) botDirect(ctx context.Context, a Actor, rec store.WorkItem, act Action) (store.WorkItem, error) {
	b := a.Bot
	if rec.Bot != b.Name || rec.CrewID != b.CrewID || (b.SessionID != "" && rec.SessionID != b.SessionID) {
		return rec, fmt.Errorf("%w: work item %s is not %s's to act on", ErrPermission, rec.ID, b.Name)
	}
	if rec.Status != store.WorkStarted && rec.Status != store.WorkRouted {
		return rec, fmt.Errorf("%w: work item %s is %s", ErrConflict, rec.ID, rec.Status)
	}
	switch act.Kind {
	case DirectHandoff:
		return c.handoff(ctx, a, rec, act)
	case DirectIgnore:
		if !b.Handoff {
			return rec, fmt.Errorf("%w: only a bot whose definition allows handoff (Triage) sets items aside", ErrPermission)
		}
		return c.direct(ctx, a, rec, act, false)
	case DirectWait:
		reason, err := oneLine(act.Reason, "say what a person needs to decide")
		if err != nil {
			return rec, err
		}
		return c.leaveForPerson(ctx, a, rec, reason)
	}
	return rec, invalidf("a bot cannot %s a work item", act.Kind)
}

// handoff hands rec to another active bot of the same crew, once. Only a bot
// whose definition says spec.handoff may hand on, so the bot it hands to
// cannot pass it along again; and an item handed off once is never handed
// off again (ADR 0021 decision 12). The handoff is a routing decision with
// rule "handoff:<bot>" and the bot's reason, and the target starts a new
// session of its own.
func (c *Consumer) handoff(ctx context.Context, a Actor, rec store.WorkItem, act Action) (store.WorkItem, error) {
	b := a.Bot
	if !b.Handoff {
		return rec, fmt.Errorf("%w: %s cannot hand work on: only a bot whose definition allows handoff (Triage) may, once per item", ErrPermission, b.Name)
	}
	reason, err := oneLine(act.Reason, "say in one line why that bot should take it")
	if err != nil {
		return rec, err
	}
	to := strings.TrimSpace(act.Bot)
	switch {
	case to == "":
		return rec, invalidf("name the bot to hand it to, or leave it for a person")
	case strings.EqualFold(to, b.Name):
		return rec, invalidf("a bot cannot hand an item to itself")
	}
	handed, err := c.Store.WorkItemHandedOff(ctx, rec.ID)
	if err != nil {
		return rec, err
	}
	if handed {
		return rec, fmt.Errorf("%w: work item %s was handed off once already; a person decides from here", ErrConflict, rec.ID)
	}
	target, err := c.Store.FindBot(ctx, rec.CrewID, to)
	if errors.Is(err, store.ErrNotFound) && c.hasTemplate(to) {
		return c.handoffToMissing(ctx, a, rec, to, reason)
	}
	if errors.Is(err, store.ErrNotFound) {
		return rec, invalidf("the crew has no bot named %s", to)
	}
	if err != nil {
		return rec, err
	}
	if target.Status != store.BotActive {
		return rec, invalidf("the bot %s is %s: only an active bot can take work", target.Name, target.Status)
	}
	if branchBot, _ := botBranchOf(rec); branchBot != "" && strings.EqualFold(branchBot, target.Name) && isMergeRequestThread(rec) {
		return c.handBack(ctx, a, rec, target, reason)
	}
	rule := RuleHandoff + b.Name
	if err := c.decideBy(ctx, rec, rule, store.RouteRouted, target.Name, CodeHandoff, reason); err != nil {
		return rec, err
	}
	rec, err = c.Store.DirectWorkItem(ctx, rec.ID, store.WorkItemDirection{Status: store.WorkRouted, CrewID: rec.CrewID, Bot: target.Name})
	if err != nil {
		return rec, err
	}
	c.record(ctx, store.AuditEvent{Type: ItemHandedOff, ActorID: a.ID, OnBehalfOfID: a.onBehalfOf(rec), SessionID: b.SessionID, Surface: a.Surface,
		Summary: fmt.Sprintf("%s handed %s %s to %s: %s", b.label(), rec.Source, rec.ExternalID, target.Name, reason),
		Detail:  c.detail(rec, map[string]any{"from": b.Name, "fromBotId": b.ID, "to": target.Name, "reason": reason})})
	started, err := c.start(ctx, rec, rule, true)
	if err != nil {
		return started, fmt.Errorf("%w: the handoff is recorded, but %s could not start: %s; a person takes it from here", ErrStartFailed,
			target.Name, started.LastError)
	}
	c.handoffComment(ctx, started, *b, target, reason)
	return started, nil
}

// handoffToMissing leaves an item for a person when the bot handing it on
// names a bot its crew does not have but a template makes: the decision
// (code bot.missing) lets the work item page offer Create, which adds the
// bot and starts it on the item (P1.24). Nothing is created silently. The
// handing bot is told, as an ErrConflict, that a person takes it from here.
func (c *Consumer) handoffToMissing(ctx context.Context, a Actor, rec store.WorkItem, to, reason string) (store.WorkItem, error) {
	b := a.Bot
	why := fmt.Sprintf("%s would hand it to %s, which the crew does not have; it waits until someone adds the bot (Create adds it from its template). %s's reason: %s",
		b.label(), to, b.Name, reason)
	if _, err := c.Store.AddRoutingDecision(ctx, store.RoutingDecision{WorkItemID: rec.ID, Rule: RuleHandoff + b.Name, Outcome: store.RouteUnrouted,
		CrewID: rec.CrewID, Reason: why, Code: CodeBotMissing, MissingBot: to}); err != nil {
		return rec, err
	}
	left, err := c.Store.DirectWorkItem(ctx, rec.ID, store.WorkItemDirection{Status: store.WorkUnrouted, CrewID: rec.CrewID})
	if err != nil {
		return rec, err
	}
	c.record(ctx, store.AuditEvent{Type: ItemLeftForPerson, ActorID: a.ID, OnBehalfOfID: a.onBehalfOf(rec), SessionID: b.SessionID, Surface: a.Surface,
		Summary: fmt.Sprintf("%s left %s %s for a person: the crew has no bot %s", b.label(), rec.Source, rec.ExternalID, to),
		Detail:  c.detail(left, map[string]any{"from": b.Name, "fromBotId": b.ID, "to": to, "reason": reason, "code": CodeBotMissing})})
	c.tellMaintainers(ctx, left, b.label(), fmt.Sprintf("it should go to %s, which the crew does not have yet; open the item to create it", to))
	return left, fmt.Errorf("%w: the crew has no bot named %s; the item is left for a person, who can add it from its template", ErrConflict, to)
}

// ItemHandedBack records a reviewer handing a merge request back to the
// bot whose branch it is on, to fix what the review asked for (P1.28).
const ItemHandedBack = "work_item.handed_back"

// isMergeRequestThread reports whether the item is about a merge request
// (the merge request itself, its pipelines or its comments).
func isMergeRequestThread(rec store.WorkItem) bool {
	return strings.HasPrefix(rec.ThreadKey, "gitlab:mr:")
}

// handBack hands a merge request on a bot's own branch back to that bot,
// after a review that requested changes. It is a review/fix round, counted
// by the store (at most MaxReviewRounds per merge request), and recorded
// with rule "review-round:<n>:handback:<reviewer>", not "handoff:": the
// bot fixing the branch does not hold the merge request's thread, so the
// next update (its fix) goes to the reviewer again. The checks of a handoff
// still hold: the caller checked spec.handoff, same crew, an active target
// and one hop per item. The woken bot continues its session on the issue.
// Nothing is posted: the review itself is the comment.
func (c *Consumer) handBack(ctx context.Context, a Actor, rec store.WorkItem, target store.Bot, reason string) (store.WorkItem, error) {
	b := a.Bot
	d := store.RoutingDecision{WorkItemID: rec.ID, Outcome: store.RouteRouted, Bot: target.Name, CrewID: rec.CrewID, Reason: reason, Code: CodeHandBack}
	got, round, err := c.Store.AddReviewRound(ctx, rec.ThreadKey, MaxReviewRounds, store.ReviewHandBack+b.Name, d)
	if errors.Is(err, store.ErrLimit) {
		ld := reviewLimitDecision(Decision{Bot: target.Name, Crew: rec.CrewID}, rec)
		if err := c.decideBy(ctx, rec, ld.Rule, ld.Outcome, "", ld.Code, ld.Reason); err != nil {
			return rec, err
		}
		left, err := c.Store.DirectWorkItem(ctx, rec.ID, store.WorkItemDirection{Status: store.WorkUnrouted, CrewID: rec.CrewID})
		if err != nil {
			return rec, err
		}
		c.leftAtReviewLimit(ctx, a.ID, a.onBehalfOf(left), a.Surface, left, ld.Reason)
		return left, fmt.Errorf("%w: %s; the merge request is left for a person and the crew's maintainers are told", ErrConflict, ld.Reason)
	}
	if err != nil {
		return rec, err
	}
	rec, err = c.Store.DirectWorkItem(ctx, rec.ID, store.WorkItemDirection{Status: store.WorkRouted, CrewID: rec.CrewID, Bot: target.Name})
	if err != nil {
		return rec, err
	}
	c.record(ctx, store.AuditEvent{Type: ItemHandedBack, ActorID: a.ID, OnBehalfOfID: a.onBehalfOf(rec), SessionID: b.SessionID, Surface: a.Surface,
		Summary: fmt.Sprintf("%s handed %s %s back to %s (review round %d): %s", b.label(), rec.Source, rec.ExternalID, target.Name, round, reason),
		Detail:  c.detail(rec, map[string]any{"from": b.Name, "fromBotId": b.ID, "to": target.Name, "reason": reason, "round": round})})
	started, err := c.start(ctx, rec, got.Rule, true)
	if err != nil {
		return started, fmt.Errorf("%w: the hand-back is recorded, but %s could not start: %s; a person takes it from here", ErrStartFailed,
			target.Name, started.LastError)
	}
	return started, nil
}

// reviewLimitDecision is what an item records instead of a review/fix
// round past the limit: it waits for a person.
func reviewLimitDecision(d Decision, rec store.WorkItem) Decision {
	return Decision{Outcome: store.RouteUnrouted, Rule: RuleReviewLimit + d.Bot, Crew: cmp.Or(d.Crew, rec.CrewID), Version: d.Version,
		Code: CodeReviewLimit, Reason: fmt.Sprintf("%s: %s has had its %d review/fix rounds on this merge request; a person takes it from here",
			ReviewLimitReason, d.Bot, MaxReviewRounds)}
}

// leftAtReviewLimit audits an item left for a person at the review/fix
// limit, and tells its crew's maintainers.
func (c *Consumer) leftAtReviewLimit(ctx context.Context, actor, onBehalfOf, surface string, rec store.WorkItem, reason string) {
	c.record(ctx, store.AuditEvent{Type: ItemLeftForPerson, ActorID: actor, OnBehalfOfID: onBehalfOf, Surface: surface,
		Summary: fmt.Sprintf("%s %s left for a person: %s", rec.Source, rec.ExternalID, reason),
		Detail:  c.detail(rec, map[string]any{"reason": reason, "code": CodeReviewLimit})})
	c.tellMaintainers(ctx, rec, "Workbench", reason)
}

// HandoffComment is what Triage posts on the issue when it hands it on
// (ADR 0021 decision 15).
func HandoffComment(from, to, reason string) string {
	reason = strings.TrimRight(strings.TrimSpace(reason), ".")
	// "because The export job" reads badly; "because API keys" must stay.
	if r, n := utf8.DecodeRuneInString(reason); unicode.IsUpper(r) {
		if next, _ := utf8.DecodeRuneInString(reason[n:]); !unicode.IsUpper(next) {
			reason = string(unicode.ToLower(r)) + reason[n:]
		}
	}
	return fmt.Sprintf("%s (Workbench): handed to %s, because %s. A draft merge request will link here. "+
		"Anyone on the crew can take it back from the Workbench Inbox.", from, to, reason)
}

// handoffComment posts the handoff's reason where the item came from,
// unless its integration has handoff comments turned off. A comment that
// cannot be posted does not undo the handoff; write-back records the
// failure.
func (c *Consumer) handoffComment(ctx context.Context, rec store.WorkItem, from ActingBot, to store.Bot, reason string) {
	if c.WriteBack == nil || len(rec.ReplyTo) == 0 {
		return
	}
	if rec.IntegrationID != "" {
		ig, err := c.Store.GetIntegration(ctx, rec.IntegrationID)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			c.log().WarnContext(ctx, "handoff comment: read integration", "item", rec.ID, "error", err)
			return
		}
		if err == nil && !ig.HandoffComments {
			return
		}
	}
	name := ""
	if rec.DirectedBy != "" {
		if p, err := c.Store.GetPerson(ctx, rec.DirectedBy); err == nil {
			name = p.DisplayName
		}
	}
	msg := writeback.ForWorkItem(rec, HandoffComment(from.label(), cmp.Or(to.DisplayName, to.Name), reason), name)
	msg.By.Bot, msg.By.BotID, msg.SessionID = from.Name, from.ID, from.SessionID
	if cr, err := c.Store.GetCrew(ctx, rec.CrewID); err == nil {
		msg.By.Crew = cr.Slug
	}
	if _, err := c.WriteBack.Write(ctx, msg); err != nil && !errors.Is(err, writeback.ErrNoTarget) {
		c.log().WarnContext(ctx, "handoff comment not posted", "item", rec.ID, "error", err)
	}
}

// leaveForPerson leaves rec waiting for a person, with the bot's reason:
// unrouted, in its crew, with no bot. There is no fallback bot; the crew's
// maintainers are told (ADR 0021 decision 14).
func (c *Consumer) leaveForPerson(ctx context.Context, a Actor, rec store.WorkItem, reason string) (store.WorkItem, error) {
	b := a.Bot
	why := fmt.Sprintf("%s left it for a person: %s", b.label(), reason)
	if err := c.decideBy(ctx, rec, RuleBot+b.Name, store.RouteUnrouted, "", CodeBotUndecided, why); err != nil {
		return rec, err
	}
	rec, err := c.Store.DirectWorkItem(ctx, rec.ID, store.WorkItemDirection{Status: store.WorkUnrouted, CrewID: rec.CrewID})
	if err != nil {
		return rec, err
	}
	c.record(ctx, store.AuditEvent{Type: ItemLeftForPerson, ActorID: a.ID, OnBehalfOfID: a.onBehalfOf(rec), SessionID: b.SessionID, Surface: a.Surface,
		Summary: fmt.Sprintf("%s left %s %s for a person: %s", b.label(), rec.Source, rec.ExternalID, reason),
		Detail:  c.detail(rec, map[string]any{"from": b.Name, "fromBotId": b.ID, "reason": reason})})
	c.tellMaintainers(ctx, rec, b.label(), reason)
	return rec, nil
}

// tellMaintainers tells the item's crew's maintainers that it waits for
// one of them.
func (c *Consumer) tellMaintainers(ctx context.Context, rec store.WorkItem, who, reason string) {
	if c.Notify == nil || rec.CrewID == "" {
		return
	}
	to, err := c.maintainers(ctx, rec.CrewID)
	if err != nil {
		c.log().WarnContext(ctx, "list crew maintainers", "crew", rec.CrewID, "error", err)
		return
	}
	if len(to) == 0 {
		return
	}
	c.Notify.Notify(ctx, to, notify.Notice{Kind: notify.InputNeeded,
		Title:     fmt.Sprintf("%s left a work item for a person", who),
		Body:      fmt.Sprintf("%s: %s", rec.Title, reason),
		Link:      "/work-items/" + rec.ID,
		SessionID: rec.SessionID,
		DedupeKey: "work-item-left:" + rec.ID + ":" + rec.UpdatedAt.UTC().Format(time.RFC3339Nano)})
}

// maintainers lists the people who maintain a crew, directly or through a
// group.
func (c *Consumer) maintainers(ctx context.Context, crewID string) ([]string, error) {
	members, err := c.Store.CrewMembers(ctx, crewID)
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
		people, err := c.Store.PeopleInGroup(ctx, m.Subject)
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

// RunFinished is told when a bot's run on a work item ends. A bot that hands
// work on (Triage) and ended without handing its item on, setting it aside
// or leaving it for a person leaves it for a person now, and the crew's
// maintainers are told (ADR 0020 section 8). Other bots' runs, and runs on
// a merge request (the MR reviewer hands back only to ask for changes),
// change nothing.
func (c *Consumer) RunFinished(ctx context.Context, b ActingBot, sessionID, outcome string) error {
	if !b.Handoff || sessionID == "" {
		return nil
	}
	rec, err := c.Store.WorkItemForSession(ctx, sessionID)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if rec.Bot != b.Name || rec.CrewID != b.CrewID || rec.SessionID != sessionID || rec.Status != store.WorkStarted {
		return nil
	}
	// A review ends with the review: the MR reviewer hands a merge request
	// back only when it asks a bot for changes on its own branch.
	if isMergeRequestThread(rec) {
		return nil
	}
	b.SessionID = sessionID
	reason := fmt.Sprintf("its session ended (%s) without handing the item to a bot", outcome)
	_, err = c.leaveForPerson(ctx, Actor{ID: writeback.BotPrincipal(b.ID), Surface: "workbench", Bot: &b}, rec, reason)
	return err
}
