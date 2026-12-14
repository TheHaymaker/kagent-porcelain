package ingest

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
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
	// Refused, when set, says a start error is a refusal for a known reason
	// (a run cap, a spent budget) rather than trouble that may pass. Such an
	// item is not retried: it fails at once, with the reason as its last
	// error, and waits for a person. Errors wrapping ErrStartRefused count
	// as refusals without it.
	Refused func(error) bool
	// MaxSessions is how many sessions queued starts may run at a time per
	// integration; default DefaultMaxSessions.
	MaxSessions int
	// Notify, when set, tells a crew's maintainers about an item a bot left
	// for a person (ADR 0021 decision 14).
	Notify Notifier
	// WriteBack, when set, posts a handoff's reason on the item's source
	// (decision 15).
	WriteBack Writer
	// HasTemplate says whether a bot template of that name exists, so a
	// rule naming a missing crew or bot can be offered Create (P1.24). Nil
	// means none does.
	HasTemplate func(name string) bool
	// Starts, when set, says who may start each crew's bots (P5.13): a
	// crew may tighten the defaults (any member for one item, maintainers
	// for many). Nil keeps the defaults.
	Starts StartPolicies
	// RepoRules, when set, gives a linked app's own routing rules, read
	// from its repository (P5.16); they route that app's items in place of
	// the central rules. Nil leaves the central rules to route everything.
	RepoRules RepoRuleSource
	// Panel, when set, runs the Review panel a crew member asks for with a
	// /review-panel comment (P1.19); Members says who is in a crew.
	Panel   ReviewPanel
	Members Members
	// Authors, when set, asks GitLab who wrote a /review-panel comment
	// that came through an integration (N1). Without it such a comment
	// cannot start the panel; a crew member asks from Workbench.
	Authors CommentAuthors
	Log     *slog.Logger

	rules      atomic.Pointer[Rules]
	kickOnce   sync.Once
	kick       chan struct{}
	dispatchMu sync.Mutex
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
		// An imported issue waits for a start slot like a bulk start does
		// (ADR 0021 decision 11): an import of hundreds must not start
		// hundreds of sessions at once.
		_, err = c.process(ctx, rec, false, w.Imported)
		return err
	case store.WorkRouted:
		if rec.SessionID != "" || rec.Bot == "" || rec.StartQueuedAt != nil {
			return nil // routed by an earlier delivery with nothing left to do, or waiting for a slot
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
	default:
		reason = outsideTarget(ig, w)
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

// outsideTarget says why an item is not about its integration's own
// project, or "" when it is (H4). The integration's secret proves only who
// sent the delivery; the project, thread and reply target in the body are
// the sender's words, so a GitLab item must name the integration's project
// and a Jira item its project key. Alert sources have no project to check.
func outsideTarget(ig store.Integration, w WorkItem) string {
	target := strings.Trim(ig.Target, "/")
	switch ig.Kind {
	case store.IntegrationGitLab:
		if p := strings.Trim(w.Project, "/"); target == "" || !strings.EqualFold(p, target) {
			return fmt.Sprintf("the delivery is for project %q, but the integration is for project %q", w.Project, ig.Target)
		}
	case store.IntegrationJira:
		if target == "" || !strings.EqualFold(w.Project, target) {
			return fmt.Sprintf("the delivery is for Jira project %q, but the integration is for project %q", w.Project, ig.Target)
		}
		if key := w.ReplyTo["issue"]; key != "" && !JiraKeyIn(key, target) {
			return fmt.Sprintf("the delivery names issue %q, which is not in project %q", key, ig.Target)
		}
	}
	return ""
}

// JiraKeyIn reports whether an issue key (OPS-12) is in a project (OPS).
func JiraKeyIn(key, project string) bool {
	k, n, ok := strings.Cut(strings.TrimSpace(key), "-")
	if !ok || n == "" || strings.Trim(n, "0123456789") != "" {
		return false
	}
	return project != "" && strings.EqualFold(k, strings.TrimSpace(project))
}

// Routing decision codes: why an item went where it did, in a form pages
// can act on (ADR 0020 sections 1 and 3).
const (
	CodeNoCrew             = "integration.no_crew"
	CodeNoDefaultBot       = "integration.no_default_bot"
	CodeDefaultBotInactive = "integration.default_bot_inactive"
	CodeDefaultBot         = "integration.default_bot"
	// CodeFilteredByLabel: the issue has none of the labels its
	// integration routes (ADR 0021 decision 17). It is stored, not routed.
	CodeFilteredByLabel = "integration.filtered_by_label"
	// CodeThread: a later event in a thread whose item was handed off goes
	// to the bot that holds it (ADR 0020 section 8).
	CodeThread = "thread.held"
	// CodeBotBranch: a merge request or pipeline on a bot's own branch goes
	// to the rule's bot in the crew that holds the issue the branch was made
	// for, not the rule's crew (P1.24).
	CodeBotBranch = "thread.bot_branch"
	// CodeBadBotBranch: a merge request or pipeline on a branch under bot/
	// that is not named bot/<bot>/<issue>-… is ignored.
	CodeBadBotBranch = "branch.bad_bot_name"
	// CodeClosedMergeRequest and CodeMergedMergeRequest: an event for a
	// merge request that is closed or merged is ignored; comments on it
	// are routed as before.
	CodeClosedMergeRequest = "merge_request.closed"
	CodeMergedMergeRequest = "merge_request.merged"
	// CodeCrewMissing: the rule names a crew Workbench does not have. The
	// item waits, unrouted, until someone presses Create (P1.24); the
	// decision's MissingCrew and MissingBot say what Create makes.
	CodeCrewMissing = "crew.missing"
	// CodeBotMissing: the rule, handoff or integration names a bot its crew
	// does not have, and a template of that name exists, so Create can add
	// it (P1.24).
	CodeBotMissing = "bot.missing"
	// CodeNoTemplate: the rule names a crew or bot Workbench does not have,
	// and no template makes the bot, so nothing can be created; someone
	// adds the bot by hand or fixes the rule.
	CodeNoTemplate = "bot.no_template"
	// CodeOtherCrew: a rule, thread or request chose a crew other than the
	// one whose integration the item came through, so it waits, unrouted,
	// with the integration's crew (H4).
	CodeOtherCrew = "integration.other_crew"
)

// Decision codes for comments on merge requests (P1.28).
const (
	// CodeCommentFromWorkbench: Workbench or one of its bots posted the
	// comment (it carries Workbench's footer); it wakes no one.
	CodeCommentFromWorkbench = "comment.from_workbench"
	// CodeCommentNotBotBranch: the merge request is not on a bot's own
	// branch, so no bot answers its comments.
	CodeCommentNotBotBranch = "comment.not_bot_branch"
	// CodeCommentNoBot: the branch's bot is not active in the crew holding
	// the issue (or no crew holds it); a person picks it up.
	CodeCommentNoBot = "comment.no_bot"
	// CodeReviewComment: a person's comment woke the branch's bot for a
	// review/fix round.
	CodeReviewComment = "review.comment"
	// CodeHandBack: the reviewer requested changes and handed the merge
	// request back to the branch's bot, for a review/fix round.
	CodeHandBack = "review.hand_back"
	// CodeReviewLimit: the merge request has had its review/fix rounds; a
	// person takes it from here.
	CodeReviewLimit = "review.limit"
	// CodeNoNewCommits: a merge request event whose head commit the bot
	// routed to already reviewed; it is ignored and starts no run (P1.30).
	CodeNoNewCommits = store.CodeNoNewCommits
)

// RuleNoNewCommits prefixes the rule of a decision that skipped a review
// because the merge request has no new commits; the rest is the rule that
// would have started it.
const RuleNoNewCommits = "no-new-commits:"

// NoNewCommitsReason starts the reason of such a decision.
const NoNewCommitsReason = "no new commits since the last review"

// MaxReviewRounds is how many review/fix rounds a merge request on a bot's
// branch gets before it is left for a person, counted by the store like the
// CI watcher's fix attempts.
const MaxReviewRounds = 2

// ReviewLimitReason starts the reason an item records when the rounds are
// used up.
const ReviewLimitReason = "review/fix limit reached"

// RuleReviewLimit is the rule of the decision that left an item for a
// person because the rounds were used up.
const RuleReviewLimit = "review-limit:"

// RuleThread prefixes the rule of a decision that follows a thread's holder.
const RuleThread = "thread:"

// RuleBotBranch prefixes the rule of a decision that kept a bot branch's
// event with the crew of its issue; the rest is the rule that chose the bot.
const RuleBotBranch = "bot-branch:"

// RuleBadBotBranch is the rule of a decision that ignored an event on a
// branch under bot/ that breaks the naming rule.
const RuleBadBotBranch = "bad-bot-branch"

// RuleClosedMergeRequest is the rule of a decision that ignored an event
// for a closed or merged merge request.
const RuleClosedMergeRequest = "closed-merge-request"

// closedMergeRequest is "closed" or "merged" when rec is a GitLab merge
// request event for a merge request in that state, else "". The state
// GitLab sent (ReplyMergeRequestState) decides; the action (close, merge)
// covers events without it, such as items stored before the key existed.
// A reopen of a now-open merge request is "".
func closedMergeRequest(rec store.WorkItem) string {
	if rec.Source != SourceGitLab || rec.Kind != KindMergeRequest {
		return ""
	}
	switch rec.ReplyTo[ReplyMergeRequestState] {
	case "closed":
		return "closed"
	case "merged":
		return "merged"
	}
	switch rec.State {
	case "close":
		return "closed"
	case "merge":
		return "merged"
	}
	return ""
}

// rulesFor returns the rules that route an item: its linked repository's
// own file when it has a good one (P5.16), else the central rules.
func (c *Consumer) rulesFor(ctx context.Context, rec store.WorkItem) (*Rules, error) {
	if c.RepoRules != nil && rec.AppID != "" {
		own, err := c.RepoRules.RepoRules(ctx, rec.AppID)
		if err != nil {
			return nil, fmt.Errorf("read the repository's routing rules: %w", err)
		}
		if own != nil {
			return own, nil
		}
	}
	return c.Rules(), nil
}

// route decides where an item goes: its integration's label filter first,
// then the routing rules, then the bot that holds the thread after a
// handoff, then the integration's default bot.
func (c *Consumer) route(ctx context.Context, rec store.WorkItem) (Decision, error) {
	d, err := c.routeAny(ctx, rec)
	if err != nil {
		return d, err
	}
	return c.ownCrew(ctx, rec, d)
}

// ownCrew keeps an item that came through a crew's integration with that
// crew (H4; crews are a security boundary). Whatever chose another crew (a
// deploy-wide rule, a thread another crew holds, a bot branch for another
// crew's issue, a Review panel request) leaves the item unrouted with its
// integration's crew, for a person there to look at. An integration with no
// crew is a platform engineer's, and the rules alone decide.
func (c *Consumer) ownCrew(ctx context.Context, rec store.WorkItem, d Decision) (Decision, error) {
	if rec.IntegrationID == "" {
		return d, nil
	}
	other := cmp.Or(d.Crew, d.MissingCrew)
	if other == "" {
		return d, nil
	}
	ig, err := c.Store.GetIntegration(ctx, rec.IntegrationID)
	if errors.Is(err, store.ErrNotFound) {
		return Decision{Outcome: store.RouteUnrouted, Rule: d.Rule, Version: d.Version, Code: CodeOtherCrew,
			Reason: fmt.Sprintf("%s chose crew %s, but the integration this came through no longer exists, so Workbench cannot tell which crew it belongs to", choseWords(d.Rule), other)}, nil
	}
	if err != nil {
		return d, err
	}
	if ig.CrewID == "" || other == ig.CrewID {
		return d, nil
	}
	// A decision names its crew by ID or by slug (rules use slugs).
	if cr, err := c.Store.GetCrewBySlug(ctx, other); err == nil {
		if cr.ID == ig.CrewID {
			return d, nil
		}
	} else if cr, err := c.Store.GetCrew(ctx, other); err == nil {
		other = cr.Slug
	}
	return Decision{Outcome: store.RouteUnrouted, Rule: d.Rule, Crew: ig.CrewID, Version: d.Version, Code: CodeOtherCrew,
		Reason: fmt.Sprintf("%s chose crew %s, but this came through integration %s of another crew, and an integration's work stays with its own crew; a person there picks it up",
			choseWords(d.Rule), other, ig.Name)}, nil
}

// choseWords names what made a decision, for a reason.
func choseWords(rule string) string {
	if rule == "" {
		return "routing"
	}
	return ruleWords(rule)
}

// routeAny decides an item by the rules, threads and integration, before
// ownCrew keeps it with its integration's crew.
func (c *Consumer) routeAny(ctx context.Context, rec store.WorkItem) (Decision, error) {
	rules, err := c.rulesFor(ctx, rec)
	if err != nil {
		return Decision{}, err
	}
	d := rules.Route(FromRecord(rec))
	if rec.IntegrationID != "" {
		ig, err := c.Store.GetIntegration(ctx, rec.IntegrationID)
		switch {
		case errors.Is(err, store.ErrNotFound):
		case err != nil:
			return d, err
		case !labelsMatch(ig.LabelFilter, rec):
			return Decision{Outcome: store.RouteUnrouted, Rule: "integration:" + ig.ID, Version: d.Version, Code: CodeFilteredByLabel,
				Reason: fmt.Sprintf("filtered by label: integration %s routes only issues labelled %s", ig.Name, strings.Join(ig.LabelFilter, ", "))}, nil
		}
	}
	// A comment on a merge request goes only to the bot whose branch it is
	// on, never to a thread's holder or the integration's default bot.
	if rec.Kind == KindComment {
		return c.commentRoute(ctx, rec, d)
	}
	// An event for a closed or merged merge request wakes no bot: not a
	// rule's, a thread holder, a bot branch's crew or the integration's
	// default bot (closing a bot's draft MR once started a CI-fix loop).
	if st := closedMergeRequest(rec); st != "" && d.Outcome != store.RouteIgnored {
		code := CodeClosedMergeRequest
		if st == "merged" {
			code = CodeMergedMergeRequest
		}
		return Decision{Outcome: store.RouteIgnored, Rule: RuleClosedMergeRequest, Version: d.Version, Code: code,
			Reason: fmt.Sprintf("merge request !%s is %s; events for closed or merged merge requests are ignored", rec.ReplyTo["mergeRequest"], st)}, nil
	}
	// A merge request or pipeline on a branch under bot/ that breaks the
	// bot/<bot>/<issue>- naming rule is ignored with a reason, never sent
	// to a group crew by a rule.
	if b := rec.ReplyTo[ReplyBadBotBranch]; b != "" && rec.Source == SourceGitLab &&
		(rec.Kind == KindMergeRequest || rec.Kind == KindPipeline) && d.Outcome != store.RouteIgnored {
		return Decision{Outcome: store.RouteIgnored, Rule: RuleBadBotBranch, Version: d.Version, Code: CodeBadBotBranch,
			Reason: fmt.Sprintf("branch %s is under bot/ but not named bot/<bot>/<issue>-…, so no crew can be told from it; a person looks at it", b)}, nil
	}
	// A rule that drops the event (a quiet pipeline) still drops it; any
	// other event in a handed-off thread goes to the bot holding it.
	if d.Outcome != store.RouteIgnored {
		held, err := c.Store.ThreadHandedOff(ctx, rec.ThreadKey, rec.ID)
		switch {
		case errors.Is(err, store.ErrNotFound):
		case err != nil:
			return d, err
		case held.Bot != "" && held.CrewID != "" && (held.Status == store.WorkRouted || held.Status == store.WorkStarted):
			b, err := c.Store.FindBot(ctx, held.CrewID, held.Bot)
			if err != nil && !errors.Is(err, store.ErrNotFound) {
				return d, err
			}
			if err == nil && b.Status == store.BotActive {
				return Decision{Outcome: store.RouteRouted, Rule: RuleThread + held.ID, Bot: held.Bot, Crew: held.CrewID, Version: d.Version,
					Code: CodeThread, Reason: fmt.Sprintf("%s holds this thread since it was handed work item %s", held.Bot, held.ID)}, nil
			}
		}
	}
	if bd, ok, err := c.botBranchRoute(ctx, rec, d); err != nil || ok {
		return bd, err
	}
	return c.integrationRoute(ctx, rec, d)
}

// botBranchRoute keeps a merge request or pipeline on a bot's own branch
// (bot/<bot>/<issue>-…) with the crew that holds the issue it was made for:
// the rule still chooses the bot (an MR reviewer, a CI watcher), and the
// issue's crew runs it if that crew has the bot active. Otherwise the
// rule's own decision stands.
func (c *Consumer) botBranchRoute(ctx context.Context, rec store.WorkItem, d Decision) (Decision, bool, error) {
	if d.Outcome != store.RouteRouted || d.Bot == "" || rec.Source != SourceGitLab ||
		(rec.Kind != KindMergeRequest && rec.Kind != KindPipeline) {
		return d, false, nil
	}
	iid := originIssue(rec)
	pid, err := strconv.ParseInt(rec.ReplyTo["project"], 10, 64)
	if err != nil || iid <= 0 || pid <= 0 {
		return d, false, nil
	}
	crew, err := c.Store.ThreadCrew(ctx, GitLabIssueThread(pid, iid))
	if errors.Is(err, store.ErrNotFound) || crew == "" {
		return d, false, nil
	}
	if err != nil {
		return d, false, err
	}
	b, err := c.Store.FindBot(ctx, crew, d.Bot)
	if errors.Is(err, store.ErrNotFound) || (err == nil && b.Status != store.BotActive) {
		return d, false, nil
	}
	if err != nil {
		return d, false, err
	}
	return Decision{Outcome: store.RouteRouted, Rule: RuleBotBranch + d.Rule, Bot: d.Bot, Crew: crew, Version: d.Version, Code: CodeBotBranch,
		Reason: fmt.Sprintf("on a bot's branch for issue #%d, so %s of the crew holding that issue takes it (rule %s chose the bot)", iid, d.Bot, d.Rule)}, true, nil
}

// commentRoute decides who answers a comment on a merge request (P1.28).
// One Workbench or its bots posted wakes no one. A person's comment on a
// bot's own branch (bot/<bot>/<issue>-…) goes to that bot in the crew
// holding the issue, if it is active there, as a review/fix round. Any
// other comment is set aside: the MR reviewer reviews opened and updated
// merge requests, not comments. A rule may still ignore comments.
func (c *Consumer) commentRoute(ctx context.Context, rec store.WorkItem, d Decision) (Decision, error) {
	if rec.State == StateWorkbenchComment {
		return Decision{Outcome: store.RouteIgnored, Rule: "comment:workbench", Version: d.Version, Code: CodeCommentFromWorkbench,
			Reason: "posted by Workbench or one of its bots (it carries Workbench's footer), so it wakes no bot"}, nil
	}
	if d.Outcome == store.RouteIgnored {
		return d, nil
	}
	// A /review-panel comment asks for the Review panel (P1.19), on any
	// merge request; only a crew member's request starts it.
	if rec.ReplyTo[ReplyCommand] == CommandReviewPanel {
		return c.panelRoute(ctx, rec, d)
	}
	bot, iid := botBranchOf(rec)
	pid, err := strconv.ParseInt(rec.ReplyTo["project"], 10, 64)
	if bot == "" || iid <= 0 || err != nil || pid <= 0 {
		return Decision{Outcome: store.RouteIgnored, Rule: "comment:", Version: d.Version, Code: CodeCommentNotBotBranch,
			Reason: "a comment on a merge request that is not on a bot's own branch (bot/<bot>/<issue>-…): no bot answers it, " +
				"and the MR reviewer reviews opened and updated merge requests, not comments"}, nil
	}
	unrouted := func(crew, why string) (Decision, error) {
		return Decision{Outcome: store.RouteUnrouted, Rule: "comment:" + bot, Crew: crew, Version: d.Version, Code: CodeCommentNoBot,
			Reason: fmt.Sprintf("a comment on %s's merge request for issue #%d, but %s; a person picks it up", bot, iid, why)}, nil
	}
	crew, err := c.Store.ThreadCrew(ctx, GitLabIssueThread(pid, iid))
	if errors.Is(err, store.ErrNotFound) || (err == nil && crew == "") {
		return unrouted("", fmt.Sprintf("no crew holds issue #%d", iid))
	}
	if err != nil {
		return d, err
	}
	b, err := c.Store.FindBot(ctx, crew, bot)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return unrouted(crew, fmt.Sprintf("the crew holding the issue has no bot %s", bot))
	case err != nil:
		return d, err
	case b.Status != store.BotActive:
		return unrouted(crew, fmt.Sprintf("%s is %s in the crew holding the issue", bot, b.Status))
	}
	who := cmp.Or(rec.Reporter, "a person")
	return Decision{Outcome: store.RouteRouted, Bot: bot, Crew: crew, Version: d.Version, Code: CodeReviewComment, Round: store.ReviewComment,
		Reason: fmt.Sprintf("%s commented on %s's merge request for issue #%d, so %s of the crew holding that issue takes it", who, bot, iid, bot)}, nil
}

// originIssue is the issue a merge request, pipeline or comment's bot
// branch was made for, or 0.
func originIssue(rec store.WorkItem) int64 {
	_, iid := botBranchOf(rec)
	return iid
}

// botBranchOf is the bot whose own branch a merge request, pipeline or
// comment is on, and the issue the branch was made for; "" and 0 when it is
// not a bot's branch. Items stored before ReplyOriginIssue and
// ReplyBranchBot existed (and so replayed without them) carry the branch
// only in their text: a merge request's or comment's body starts
// "<source> → <target>", a pipeline's title reads
// "Pipeline <id> <status> on <ref> in <project>".
func botBranchOf(rec store.WorkItem) (string, int64) {
	var branch string
	switch rec.Kind {
	case KindMergeRequest, KindComment:
		branch, _, _ = strings.Cut(rec.Body, " → ")
	case KindPipeline:
		if _, rest, ok := strings.Cut(rec.Title, " on "); ok {
			branch, _, _ = strings.Cut(rest, " in ")
		}
	}
	bot, iid, _ := BotBranch(strings.TrimSpace(branch))
	if v, err := strconv.ParseInt(rec.ReplyTo[ReplyOriginIssue], 10, 64); err == nil && v > 0 {
		iid = v
	}
	if v := rec.ReplyTo[ReplyBranchBot]; v != "" {
		bot = v
	}
	if iid <= 0 {
		return "", 0
	}
	return bot, iid
}

// labelsMatch reports whether an issue passes an integration's label filter:
// the filter is empty, the item is not an issue (pipelines and merge
// requests are not filtered), or the issue has one of the labels, in any
// letter case.
func labelsMatch(filter []string, rec store.WorkItem) bool {
	if len(filter) == 0 || rec.Kind != KindIssue {
		return true
	}
	return slices.ContainsFunc(rec.Labels, func(l string) bool {
		return slices.ContainsFunc(filter, func(f string) bool { return strings.EqualFold(strings.TrimSpace(f), strings.TrimSpace(l)) })
	})
}

// integrationRoute sends work no rule routed to its integration's crew and
// default bot, when it has both and the bot is active. Otherwise the item
// stays unrouted, and the decision says which setting is missing instead of
// only "no rule matched".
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
	unrouted := func(code, why string) (Decision, error) {
		d.Code, d.Reason = code, fmt.Sprintf("%s, and %s", d.Reason, why)
		return d, nil
	}
	switch {
	case ig.CrewID == "":
		return unrouted(CodeNoCrew, fmt.Sprintf("integration %s has no crew", ig.Name))
	case ig.DefaultBot == "":
		return unrouted(CodeNoDefaultBot, fmt.Sprintf("integration %s has no default bot", ig.Name))
	}
	b, err := c.Store.FindBot(ctx, ig.CrewID, ig.DefaultBot)
	switch {
	case errors.Is(err, store.ErrNotFound) && c.hasTemplate(ig.DefaultBot):
		d.MissingBot, d.Crew = ig.DefaultBot, ig.CrewID
		return unrouted(CodeBotMissing, fmt.Sprintf("default bot %s of integration %s does not exist in its crew; Create adds it from its template", ig.DefaultBot, ig.Name))
	case errors.Is(err, store.ErrNotFound):
		return unrouted(CodeDefaultBotInactive, fmt.Sprintf("default bot %s of integration %s no longer exists in its crew", ig.DefaultBot, ig.Name))
	case err != nil:
		return d, err
	case b.Status != store.BotActive:
		return unrouted(CodeDefaultBotInactive, fmt.Sprintf("default bot %s of integration %s is not active (it is %s)", ig.DefaultBot, ig.Name, b.Status))
	}
	return Decision{Outcome: store.RouteRouted, Rule: "integration:" + ig.ID, Bot: ig.DefaultBot, Crew: ig.CrewID, Version: d.Version,
		Code: CodeDefaultBot, Reason: fmt.Sprintf("no rule matched; default bot %s of integration %s chosen", ig.DefaultBot, ig.Name)}, nil
}

func (c *Consumer) hasTemplate(name string) bool {
	return c.HasTemplate != nil && name != "" && c.HasTemplate(name)
}

// ruleWords names the rule a decision came from, for a reason.
func ruleWords(rule string) string {
	if rule == "default" {
		return "the routing rules' default"
	}
	return "rule " + rule
}

// missingCrew is the decision for a routed item whose crew does not exist:
// unrouted, saying what Create would make, or that nothing can be made
// because no template makes the bot (P1.24).
func (c *Consumer) missingCrew(d Decision) Decision {
	out := Decision{Outcome: store.RouteUnrouted, Rule: d.Rule, Version: d.Version, MissingCrew: d.Crew, MissingBot: d.Bot}
	if c.hasTemplate(d.Bot) {
		out.Code = CodeCrewMissing
		out.Reason = fmt.Sprintf("%s names crew %s, which does not exist; it waits until someone creates the crew (Create makes it with bot %s from its template)",
			ruleWords(d.Rule), d.Crew, d.Bot)
		return out
	}
	out.Code = CodeNoTemplate
	out.Reason = fmt.Sprintf("%s names crew %s, which does not exist, and bot %s, which no template makes; create the crew and bot by hand, or fix the rule",
		ruleWords(d.Rule), d.Crew, d.Bot)
	return out
}

// missingBot turns a routed decision whose bot its crew lacks into an
// unrouted one, saying whether Create can add the bot from a template
// (P1.24). Any other decision is returned as it is.
func (c *Consumer) missingBot(ctx context.Context, d Decision) (Decision, error) {
	if d.Bot == "" || d.Crew == "" {
		return d, nil
	}
	_, err := c.Store.FindBot(ctx, d.Crew, d.Bot)
	if err == nil || !errors.Is(err, store.ErrNotFound) {
		return d, err
	}
	out := Decision{Outcome: store.RouteUnrouted, Rule: d.Rule, Crew: d.Crew, Version: d.Version, MissingBot: d.Bot}
	name := d.Crew
	if cr, err := c.Store.GetCrew(ctx, d.Crew); err == nil {
		name = cr.Slug
	}
	if c.hasTemplate(d.Bot) {
		out.Code = CodeBotMissing
		out.Reason = fmt.Sprintf("%s names bot %s, which crew %s does not have; it waits until someone adds it (Create adds it from its template)",
			ruleWords(d.Rule), d.Bot, name)
		return out, nil
	}
	out.Code = CodeNoTemplate
	out.Reason = fmt.Sprintf("%s names bot %s, which crew %s does not have and no template makes; add the bot by hand, or fix the rule",
		ruleWords(d.Rule), d.Bot, name)
	return out, nil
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
	return c.process(ctx, rec, true, false)
}

// process routes an item and starts its bot. With queue, a routed item
// waits for a start slot instead of starting now.
func (c *Consumer) process(ctx context.Context, rec store.WorkItem, replay, queue bool) (store.WorkItem, error) {
	d, err := c.wouldDecide(ctx, rec)
	if err != nil {
		return rec, err
	}
	rd := store.RoutingDecision{WorkItemID: rec.ID, RulesVersion: d.Version, Rule: d.Rule,
		Outcome: d.Outcome, Bot: d.Bot, CrewID: d.Crew, Reason: d.Reason, Replay: replay, Code: d.Code,
		MissingCrew: d.MissingCrew, MissingBot: d.MissingBot}
	limited := false
	if d.Round != "" {
		got, _, err := c.Store.AddReviewRound(ctx, rec.ThreadKey, MaxReviewRounds, d.Round, rd)
		switch {
		case errors.Is(err, store.ErrLimit):
			limited = true
			d = reviewLimitDecision(d, rec)
			rd.Rule, rd.Outcome, rd.Bot, rd.Reason, rd.Code = d.Rule, d.Outcome, d.Bot, d.Reason, d.Code
		case err != nil:
			return rec, err
		default:
			d.Rule = got.Rule
		}
	}
	if d.Round == "" || limited {
		if _, err := c.Store.AddRoutingDecision(ctx, rd); err != nil {
			return rec, err
		}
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
		Detail: c.detail(rec, map[string]any{"outcome": d.Outcome, "rule": d.Rule, "rulesVersion": d.Version, "replay": replay, "code": d.Code})})
	if limited {
		c.leftAtReviewLimit(ctx, identity.SystemPrincipal, "", "workbench", rec, d.Reason)
	}
	if d.Outcome != store.RouteRouted {
		return rec, nil
	}
	if d.Code == CodePanelRequest {
		return c.askPanel(ctx, rec)
	}
	if queue {
		return c.enqueue(ctx, rec, "")
	}
	return c.start(ctx, rec, d.Rule, replay)
}

// wouldDecide is where an item would go now, before anything is recorded:
// route, then the crew by ID with what it lacks (P1.24), then whether the
// bot already reviewed the same commit (P1.30). It only reads, so the dry
// run (P5.5) and process decide alike.
func (c *Consumer) wouldDecide(ctx context.Context, rec store.WorkItem) (Decision, error) {
	d, err := c.route(ctx, rec)
	if err != nil {
		return d, err
	}
	if d.Crew != "" && c.Crews != nil {
		id, err := c.Crews.CrewID(ctx, d.Crew)
		switch {
		case err == nil:
			d.Crew = id
			if d.Outcome == store.RouteRouted {
				if d, err = c.missingBot(ctx, d); err != nil {
					return d, err
				}
			}
		case errors.Is(err, store.ErrNotFound) && d.Outcome == store.RouteRouted:
			// Never created silently: the item waits for someone to press
			// Create (P1.24).
			c.log().WarnContext(ctx, "routing rule names a crew that does not exist", "rule", d.Rule, "crew", d.Crew)
			d = c.missingCrew(d)
		case errors.Is(err, store.ErrNotFound):
		default:
			return d, err
		}
	}
	return c.sameCommitReviewed(ctx, rec, d)
}

// sameCommitReviewed turns a routed merge request event into an ignored
// one when the bot it goes to last reviewed the same head commit: a
// description edit, a label or a re-target is not worth a re-review
// (P1.30). An opening or reopening is always reviewed, as is an event
// without a commit, a review/fix round, and a commit whose last review run
// failed or timed out.
func (c *Consumer) sameCommitReviewed(ctx context.Context, rec store.WorkItem, d Decision) (Decision, error) {
	sha := rec.ReplyTo[store.ReplyHeadSHA]
	if d.Outcome != store.RouteRouted || d.Round != "" || d.Bot == "" || rec.Kind != KindMergeRequest || sha == "" ||
		rec.State == "open" || rec.State == "reopen" {
		return d, nil
	}
	last, session, err := c.Store.LastReviewedCommit(ctx, rec.ThreadKey, rec.ID, d.Crew, d.Bot)
	if err != nil || last != sha {
		return d, err
	}
	if r, err := c.Store.BotRunForSession(ctx, session); err == nil && (r.Outcome == store.RunFailed || r.Outcome == store.RunTimedOut) {
		return d, nil
	} else if err != nil && !errors.Is(err, store.ErrNotFound) {
		return d, err
	}
	sha7 := sha
	if len(sha7) > 8 {
		sha7 = sha7[:8]
	}
	return Decision{Outcome: store.RouteIgnored, Rule: RuleNoNewCommits + d.Rule, Crew: d.Crew, Version: d.Version, Code: CodeNoNewCommits,
		Reason: fmt.Sprintf("%s (%s)", NoNewCommitsReason, sha7)}, nil
}

// start starts the item's bot. With giveUp (a replay, or a person's
// Start) a failure marks the item failed at once, for the person to see;
// otherwise the queue retries until MaxAttempts.
func (c *Consumer) start(ctx context.Context, rec store.WorkItem, rule string, giveUp bool) (store.WorkItem, error) {
	resume, err := c.Store.ThreadSession(ctx, rec.ThreadKey, rec.ID, rec.CrewID, rec.Bot)
	if err != nil {
		return rec, err
	}
	if resume == "" {
		// The bot whose own branch a merge request is on, woken for a
		// review, continues its conversation about the issue the branch
		// was made for.
		if bot, iid := botBranchOf(rec); bot != "" && strings.EqualFold(bot, rec.Bot) {
			if pid, perr := strconv.ParseInt(rec.ReplyTo["project"], 10, 64); perr == nil && pid > 0 {
				if resume, err = c.Store.ThreadSession(ctx, GitLabIssueThread(pid, iid), rec.ID, rec.CrewID, rec.Bot); err != nil {
					return rec, err
				}
			}
		}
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
		final := giveUp || c.refused(err) || rec.Attempts+1 >= maxAttempts
		if final {
			status = store.WorkFailed
		}
		updated, uerr := c.Store.UpdateWorkItem(ctx, rec.ID, store.WorkItemUpdate{Status: status, CrewID: rec.CrewID, Bot: rec.Bot,
			LastError: err.Error(), Attempt: true})
		if uerr != nil {
			return rec, uerr
		}
		rec = updated
		if final {
			c.record(ctx, store.AuditEvent{Type: ItemFailed, ActorID: writeback.BotPrincipal(rec.Bot), OnBehalfOfID: rec.DirectedBy,
				Surface: rec.Source, Summary: fmt.Sprintf("%s could not start on %s %s", rec.Bot, rec.Source, rec.ExternalID),
				Detail: c.detail(rec, map[string]any{"error": err.Error(), "attempts": rec.Attempts})})
		}
		if final && !giveUp {
			return rec, nil // stop redelivery; replay or Start is the way back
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

// ErrStartRefused marks a start the bot side refused for a known reason;
// see Consumer.Refused.
var ErrStartRefused = errors.New("start refused")

func (c *Consumer) refused(err error) bool {
	return errors.Is(err, ErrStartRefused) || (c.Refused != nil && c.Refused(err))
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
