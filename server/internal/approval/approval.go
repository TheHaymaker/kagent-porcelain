// Package approval is Workbench's approval service: the one place the rules
// about who may allow what are applied. It turns kagent's HITL pauses into
// approvals, routes them, takes decisions from whichever surface the decider
// uses, and sends each decision back into the paused task.
package approval

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/crew"
	"github.com/thehaymaker/kagent-porcelain/server/internal/hitl"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/kagent"
	"github.com/thehaymaker/kagent-porcelain/server/internal/notify"
	"github.com/thehaymaker/kagent-porcelain/server/internal/policy"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// Errors the API layer maps to status codes.
var (
	ErrPermission = errors.New("permission denied")
	ErrInvalid    = errors.New("invalid")
	ErrNotFound   = store.ErrNotFound
	ErrConflict   = store.ErrConflict
)

// Promoter performs an approved promotion. registry.Registry implements it.
type Promoter interface {
	Promote(ctx context.Context, a store.Approval) (store.Deployment, error)
}

// Notifier is notify.Notifier's sending half.
type Notifier interface {
	Notify(ctx context.Context, personIDs []string, n notify.Notice)
}

// CrewCeilings finds the policy of each crew that owns a session (the crew
// of the bot running it, or a crew it was shared with), by crew ID.
// crew.Service implements it.
type CrewCeilings interface {
	SessionCeilings(ctx context.Context, sessionID string) (map[string]crew.Effective, error)
}

// Service is the approval service.
type Service struct {
	Store  *store.Store
	Policy policy.Policy
	// Crews narrows the policy for sessions a crew owns (ADR 0007). Nil
	// means the organisation's policy applies to every session.
	Crews    CrewCeilings
	Kagent   kagent.Client
	Audit    audit.Recorder
	Notify   Notifier
	Promoter Promoter
	// Decided are told about every decision once it is recorded, for
	// approvals whose effect lives elsewhere (a Library publish). Each must
	// also catch up on its own, since a crash can come between the two.
	Decided []func(ctx context.Context, a store.Approval)
	// Appliers carry out approved actions that wrap no kagent pause, by
	// kind (a bot's change to itself, say). See RequestAction.
	Appliers map[policy.Kind]Applier
	// Reviewers starts a crew's approval reviewer bot on a data sharing,
	// connector deploy or workflow publish request (P3.10). Nil sends
	// those requests straight to the crew's maintainers.
	Reviewers Reviewers
	// CallbackURL is where kagent posts push notifications for watched tasks.
	CallbackURL string
	Log         *slog.Logger

	// failing holds a deliveryFailure for each decision whose last attempt
	// failed, by approval ID: when to try it next, and the reason last
	// recorded in Activity (recorded again only when it changes).
	failing sync.Map
	now     func() time.Time
	// timeout bounds one delivery attempt made as a decision is taken;
	// zero means deliverTimeout. retryTimeout bounds one made by Redeliver;
	// zero means redeliverTimeout.
	timeout      time.Duration
	retryTimeout time.Duration
	// recordWithin bounds each Activity entry and queue update; zero means
	// recordTimeout.
	recordWithin time.Duration
}

// deliveryFailure is a decision's failed delivery, kept between retries.
type deliveryFailure struct {
	reason   string
	attempts int
	next     time.Time
	// missingSince is when kagent first said it had no such task, in an
	// unbroken run of such answers. Zero when the last answer was something
	// else.
	missingSince time.Time
}

const (
	// deliverTimeout bounds the attempt made as a decision is taken, which
	// the person deciding waits for. Anything slower is left to Redeliver.
	deliverTimeout = 30 * time.Second
	// redeliverTimeout bounds one of Redeliver's attempts. It is longer:
	// kagent pauses a session's runtime when it goes quiet and has to wake
	// it, from a snapshot, before the decision can be handed over, and a
	// wake can take longer than deliverTimeout. An attempt cut short by
	// its deadline starts the wake again next time, so a shorter deadline
	// can fail for ever. It stays under the A2A client's own three-minute
	// cap on a request, so the deadline reached is always this one.
	redeliverTimeout = 150 * time.Second
	// recordTimeout bounds the Activity entry and queue update after an
	// attempt. They run on their own deadline, so an attempt that ran out
	// of time still leaves a record.
	recordTimeout = 10 * time.Second
	// missingTaskGrace is how long kagent must keep saying it has no such
	// task before a decision is set aside. kagent gives the same answer
	// when the caller may not see the task, so a passing sign-in or
	// permission fault must not drop a decision on the first try. A
	// restart starts the wait again, which only makes it longer.
	missingTaskGrace = time.Hour
	// A decision that keeps failing is retried less often, up to
	// maxRetryWait apart, so a few that never arrive cannot crowd out a
	// new one.
	firstRetryWait = 5 * time.Second
	maxRetryWait   = 5 * time.Minute
)

func (s *Service) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

// retryWait is how long to wait after the nth failed attempt.
func retryWait(attempts int) time.Duration {
	d := firstRetryWait
	for i := 1; i < attempts && d < maxRetryWait; i++ {
		d *= 2
	}
	return min(d, maxRetryWait)
}

// dueForRetry reports whether a decision's next delivery attempt is due.
func (s *Service) dueForRetry(id string) bool {
	v, ok := s.failing.Load(id)
	return !ok || !s.clock().Before(v.(deliveryFailure).next)
}

func (s *Service) log() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.Default()
}

// Observation is one look at a task's status, from a push notification or
// from reading the task.
type Observation struct {
	SessionID string
	TaskID    string
	State     string
	Message   *hitl.Message
}

// Observe brings approvals in line with a task's state. It is idempotent: the
// same pause observed twice yields one approval.
func (s *Service) Observe(ctx context.Context, o Observation) error {
	if o.SessionID == "" || o.TaskID == "" {
		return fmt.Errorf("%w: observation needs a session and a task", ErrInvalid)
	}
	ws, err := s.session(ctx, "", o.SessionID)
	if err != nil {
		return err
	}
	if o.State != hitl.StateInputRequired {
		s.supersede(ctx, o.TaskID, "")
		if hitl.Terminal(o.State) {
			s.taskEnded(ctx, ws, o)
		}
		return nil
	}
	req, ok := hitl.ReadRequest(o.TaskID, o.SessionID, o.Message)
	if !ok || req.Kind == hitl.KindAskUser {
		s.supersede(ctx, o.TaskID, "")
		key := "input:" + o.TaskID
		if ok {
			key += ":" + req.AskUserID
		}
		s.Notify.Notify(ctx, []string{ws.RequesterID}, notify.Notice{Kind: notify.InputNeeded,
			Title: "Your agent has a question", Body: hintOr(req.Hint, "The agent needs your answer to continue."),
			Link: "/c/" + o.SessionID, SessionID: o.SessionID, DedupeKey: key})
		return nil
	}
	return s.observePause(ctx, ws, req)
}

func (s *Service) observePause(ctx context.Context, ws store.WatchedSession, req hitl.Request) error {
	ceilings, err := s.ceilings(ctx, ws.SessionID)
	if err != nil {
		return err
	}
	calls := make([]store.Call, len(req.Tools))
	kinds := make([]policy.Kind, len(req.Tools))
	deniedBy := map[string]string{} // call ID -> crew whose ceiling denies it
	askEveryCall := false
	appID := ""
	for i, t := range req.Tools {
		kinds[i] = s.Policy.Classify(t.Name, t.Args)
		for _, c := range ceilings {
			// The organisation's kind is the floor: a ceiling only adds.
			kinds[i] = policy.Most(kinds[i], c.eff.Classify(t.Name, t.Args))
			if c.eff.Denied(t.Name) && deniedBy[t.ID] == "" {
				deniedBy[t.ID] = c.id
			}
			askEveryCall = askEveryCall || c.eff.AskEveryCall
		}
		calls[i] = store.Call{Tool: t, Kind: kinds[i]}
		if v, ok := t.Args["appId"].(string); ok && kinds[i] == policy.ProductionDeploy && appID == "" {
			appID = v
		}
	}
	kind := policy.Most(kinds...)
	route := s.route(kind, ws.RequesterID, ceilings)
	// Whoever steered the session caused this request as much as its
	// creator did, so they never decide it (review M18).
	steerers, err := s.Store.SessionSteerers(ctx, ws.SessionID)
	if err != nil {
		return fmt.Errorf("steerers of session %s: %w", ws.SessionID, err)
	}
	fp := req.Fingerprint()
	a, created, err := s.Store.CreateApproval(ctx, store.Approval{
		Fingerprint: fp, SessionID: ws.SessionID, TaskID: req.TaskID, Agent: ws.Agent, RequesterID: ws.RequesterID,
		Kind: kind, Hint: req.Hint, Calls: calls, ApproverGroups: route.ApproverGroups, RequesterMayDecide: route.RequesterMayDecide,
		AppID: appID, SteererIDs: steerers,
	})
	if err != nil {
		return err
	}
	if !created {
		return nil
	}
	s.supersede(ctx, req.TaskID, fp)
	s.Audit.Record(ctx, store.AuditEvent{Type: audit.ApprovalRequested, ActorID: "agent:" + ws.Agent, OnBehalfOfID: ws.RequesterID,
		SessionID: ws.SessionID, TaskID: req.TaskID, ApprovalID: a.ID, AppID: appID,
		Summary: fmt.Sprintf("Agent asked to %s (%s)", toolNames(calls), kind), Detail: map[string]any{"calls": calls, "kind": kind}})

	if len(deniedBy) > 0 {
		s.refuseDenied(ctx, a, deniedBy)
		return nil
	}
	if kind == policy.ProductionDeploy {
		why, err := s.notOwnersPromotion(ctx, calls, ws.RequesterID)
		if err != nil {
			return err
		}
		if why != "" {
			s.refuseAll(ctx, a, why)
			return nil
		}
	}
	if kind == policy.Ordinary && !askEveryCall && s.applyRemembered(ctx, a) {
		return nil
	}
	s.announce(ctx, a)
	return nil
}

// sessionCeiling is one crew's effective policy for a session.
type sessionCeiling struct {
	id  string
	eff crew.Effective
}

// ceilings returns the policies of the crews that own a session, in crew
// order. A failure is returned, not ignored: classifying a crew's call
// under the organisation's policy alone could be looser than the crew's.
func (s *Service) ceilings(ctx context.Context, sessionID string) ([]sessionCeiling, error) {
	if s.Crews == nil {
		return nil, nil
	}
	m, err := s.Crews.SessionCeilings(ctx, sessionID)
	if err != nil {
		return nil, fmt.Errorf("crew policy for session %s: %w", sessionID, err)
	}
	out := make([]sessionCeiling, 0, len(m))
	for _, id := range slices.Sorted(maps.Keys(m)) {
		out = append(out, sessionCeiling{id: id, eff: m[id]})
	}
	return out, nil
}

// route is the organisation's routing for kind, narrowed by every crew
// ceiling: the requester decides only if every policy lets them, and the
// approver groups are those every policy names. A ceiling can never add a
// decider, whatever it holds.
func (s *Service) route(kind policy.Kind, requesterID string, ceilings []sessionCeiling) policy.Routing {
	r := s.Policy.Route(kind, requesterID)
	for _, c := range ceilings {
		cr := c.eff.Route(kind, requesterID)
		r.RequesterMayDecide = r.RequesterMayDecide && cr.RequesterMayDecide
		narrowed := slices.DeleteFunc(slices.Clone(r.ApproverGroups), func(g string) bool { return !slices.Contains(cr.ApproverGroups, g) })
		if len(narrowed) > 0 {
			r.ApproverGroups = narrowed
		}
	}
	return r
}

// refuseDenied refuses, at once and for everyone, a pause that includes a
// tool a crew's ceiling denies: nobody may allow it, so nobody is asked.
func (s *Service) refuseDenied(ctx context.Context, a store.Approval, deniedBy map[string]string) {
	decisions := make([]hitl.Decision, 0, len(a.Calls))
	var crews []string
	for _, c := range a.Calls {
		d := hitl.Decision{ID: c.ID, Reason: "Refused with a call the crew's policy denies."}
		if id := deniedBy[c.ID]; id != "" {
			d.Reason = "Crew " + id + "'s policy never allows " + c.Name + "."
			crews = append(crews, id)
		}
		decisions = append(decisions, d)
	}
	const reason = "denied by crew policy ceiling"
	decided, err := s.Store.Decide(ctx, a.ID, identity.SystemPrincipal, false, decisions, reason)
	if err != nil {
		s.log().ErrorContext(ctx, "refuse a denied tool", "approval", a.ID, "error", err)
		return
	}
	s.Audit.Record(ctx, store.AuditEvent{Type: audit.ApprovalAutoDecided, ActorID: identity.SystemPrincipal, OnBehalfOfID: a.RequesterID,
		SessionID: a.SessionID, TaskID: a.TaskID, ApprovalID: a.ID,
		Summary: "Refused by crew policy: " + toolNames(a.Calls), Detail: map[string]any{"crews": slices.Compact(crews), "reason": reason}})
	s.deliver(ctx, decided)
}

// notOwnersPromotion says why a paused production deploy may not go ahead
// when an app it names is not the requester's own (review M4): the approver
// who owns it could otherwise put their own app into production, and the
// promotion tool refuses such a call anyway, but only after production has
// changed. It returns "" when every app named is the requester's.
func (s *Service) notOwnersPromotion(ctx context.Context, calls []store.Call, requesterID string) (string, error) {
	for _, c := range calls {
		if c.Kind != policy.ProductionDeploy {
			continue
		}
		appID, _ := c.Args["appId"].(string)
		if appID == "" {
			continue
		}
		app, err := s.Store.GetApp(ctx, appID)
		if errors.Is(err, store.ErrNotFound) {
			return "Workbench has no app " + appID + " to put into production.", nil
		}
		if err != nil {
			return "", fmt.Errorf("app %s: %w", appID, err)
		}
		if app.OwnerID != requesterID {
			return "The app " + app.Name + " belongs to someone else; only its owner's own conversations can ask to put it into production.", nil
		}
	}
	return "", nil
}

// refuseAll refuses, at once and for everyone, a pause nobody may allow.
func (s *Service) refuseAll(ctx context.Context, a store.Approval, reason string) {
	decisions := make([]hitl.Decision, 0, len(a.Calls))
	for _, c := range a.Calls {
		decisions = append(decisions, hitl.Decision{ID: c.ID, Reason: reason})
	}
	decided, err := s.Store.Decide(ctx, a.ID, identity.SystemPrincipal, false, decisions, reason)
	if err != nil {
		s.log().ErrorContext(ctx, "refuse a pause nobody may allow", "approval", a.ID, "error", err)
		return
	}
	s.Audit.Record(ctx, store.AuditEvent{Type: audit.ApprovalAutoDecided, ActorID: identity.SystemPrincipal, OnBehalfOfID: a.RequesterID,
		SessionID: a.SessionID, TaskID: a.TaskID, ApprovalID: a.ID, AppID: a.AppID,
		Summary: "Refused: " + toolNames(a.Calls), Detail: map[string]any{"reason": reason}})
	s.deliver(ctx, decided)
}

// applyRemembered decides an ordinary approval from the requester's
// remembered answers, if every call has one.
func (s *Service) applyRemembered(ctx context.Context, a store.Approval) bool {
	decisions := make([]hitl.Decision, 0, len(a.Calls))
	approved := true
	for _, c := range a.Calls {
		r, err := s.Store.FindRemembered(ctx, a.RequesterID, a.Agent, a.SessionID, c.Name)
		if err != nil {
			return false
		}
		d := hitl.Decision{ID: c.ID, Approved: r.Approved}
		if !r.Approved {
			d.Reason = "Refused by a remembered answer."
			approved = false
		}
		decisions = append(decisions, d)
	}
	decided, err := s.Store.Decide(ctx, a.ID, a.RequesterID, approved, decisions, "remembered answer")
	if err != nil {
		s.log().ErrorContext(ctx, "apply remembered answer", "approval", a.ID, "error", err)
		return false
	}
	s.Audit.Record(ctx, store.AuditEvent{Type: audit.ApprovalAutoDecided, ActorID: a.RequesterID, SessionID: a.SessionID,
		TaskID: a.TaskID, ApprovalID: a.ID, Summary: fmt.Sprintf("%s by a remembered answer: %s", verdict(approved), toolNames(a.Calls))})
	s.deliver(ctx, decided)
	return true
}

// announce tells the people who may decide, and tells the requester when
// someone else must.
func (s *Service) announce(ctx context.Context, a store.Approval) {
	link := "/approvals/" + a.ID
	title := "Approval needed: " + describe(a)
	if a.RequesterMayDecide {
		s.Notify.Notify(ctx, []string{a.RequesterID}, notify.Notice{Kind: notify.ApprovalNeeded, Title: title,
			Body: hintOr(a.Hint, "Your agent is waiting for you."), Link: "/c/" + a.SessionID, SessionID: a.SessionID,
			ApprovalID: a.ID, DedupeKey: "need:" + a.ID})
	}
	if a.Kind == policy.Ordinary {
		return
	}
	var approvers []string
	for _, g := range a.ApproverGroups {
		people, err := s.Store.PeopleInGroup(ctx, g)
		if err != nil {
			s.log().ErrorContext(ctx, "list approvers", "group", g, "error", err)
			continue
		}
		for _, p := range people {
			if p.ID != a.RequesterID {
				approvers = append(approvers, p.ID)
			}
		}
	}
	approvers = append(approvers, a.ApproverIDs...)
	s.Notify.Notify(ctx, approvers, notify.Notice{Kind: notify.ApprovalNeeded, Title: title,
		Body: hintOr(a.Hint, "An agent is waiting for a decision."), Link: link, SessionID: a.SessionID,
		ApprovalID: a.ID, AppID: a.AppID, DedupeKey: "need:" + a.ID})
	if !a.RequesterMayDecide {
		s.Notify.Notify(ctx, []string{a.RequesterID}, notify.Notice{Kind: notify.ApprovalNeeded,
			Title: "Waiting for approval: " + describe(a), Body: waitingOn(a),
			Link: "/c/" + a.SessionID, SessionID: a.SessionID, ApprovalID: a.ID, DedupeKey: "wait:" + a.ID})
	}
}

func (s *Service) supersede(ctx context.Context, taskID, keep string) {
	changed, err := s.Store.SupersedePending(ctx, taskID, keep)
	if err != nil {
		s.log().ErrorContext(ctx, "supersede approvals", "task", taskID, "error", err)
		return
	}
	for _, a := range changed {
		s.Audit.Record(ctx, store.AuditEvent{Type: audit.ApprovalSuperseded, SessionID: a.SessionID, TaskID: a.TaskID,
			ApprovalID: a.ID, OnBehalfOfID: a.RequesterID, Summary: "The task moved on before a decision: " + toolNames(a.Calls)})
	}
}

func (s *Service) taskEnded(ctx context.Context, ws store.WatchedSession, o Observation) {
	kind, title, body := notify.TaskFinished, "Your agent finished", "Open the conversation to see the result."
	if o.State != hitl.StateCompleted {
		kind, title, body = notify.TaskFailed, "Your agent stopped", "The task ended as "+strings.ToLower(strings.TrimPrefix(o.State, "TASK_STATE_"))+"."
	}
	s.Audit.Record(ctx, store.AuditEvent{Type: audit.TaskFinished, OnBehalfOfID: ws.RequesterID, SessionID: ws.SessionID,
		TaskID: o.TaskID, Summary: title, Detail: map[string]any{"state": o.State}})
	s.Notify.Notify(ctx, []string{ws.RequesterID}, notify.Notice{Kind: kind, Title: title, Body: body,
		Link: "/c/" + ws.SessionID, SessionID: ws.SessionID, DedupeKey: "end:" + o.TaskID})
}

// session returns the recorded session, learning it from kagent the first
// time. kagent is asked as the system principal, which may read every session.
// session returns the watched session, discovering it from kagent on first
// sight. as is the principal to read it as: a caller who created the session
// can read it directly; anyone else (including the system principal on the
// push path) relies on kagent's all-creators listing.
func (s *Service) session(ctx context.Context, as, sessionID string) (store.WatchedSession, error) {
	ws, err := s.Store.GetWatchedSession(ctx, sessionID)
	if err == nil {
		return ws, nil
	}
	if !errors.Is(err, store.ErrNotFound) {
		return ws, err
	}
	if as == "" {
		as = identity.SystemPrincipal
	}
	info, err := s.Kagent.Session(ctx, as, sessionID)
	if err != nil && as != identity.SystemPrincipal {
		// The caller may not be the creator (an approver opening the session
		// first). Discover it as the system; callers still check mayView.
		info, err = s.Kagent.Session(ctx, identity.SystemPrincipal, sessionID)
	}
	if err != nil {
		return ws, fmt.Errorf("look up session %s: %w", sessionID, err)
	}
	ws = store.WatchedSession{SessionID: info.ID, Agent: info.Agent, RequesterID: info.Creator}
	return ws, s.Store.WatchSession(ctx, ws)
}

// Session returns the agent and requester of a session, learning it from
// kagent and recording it the first time.
func (s *Service) Session(ctx context.Context, sessionID string) (store.WatchedSession, error) {
	return s.session(ctx, "", sessionID)
}

// Sync reads a task from kagent and observes it. Clients call this
// indirectly (through ListSessionApprovals), so an approval exists the moment
// anyone looks, even if a push notification is late or was never registered.
func (s *Service) Sync(ctx context.Context, caller identity.Caller, sessionID, taskID string) error {
	ws, err := s.session(ctx, caller.ID, sessionID)
	if err != nil {
		return err
	}
	if !s.mayView(caller, ws.RequesterID) {
		return ErrPermission
	}
	t, err := s.Kagent.Task(ctx, ws.RequesterID, ws.Agent, taskID)
	if err != nil {
		return err
	}
	if t.ContextID != "" && t.ContextID != sessionID {
		return fmt.Errorf("%w: task %s is not in session %s", ErrInvalid, taskID, sessionID)
	}
	if !hitl.Terminal(t.State) && s.CallbackURL != "" {
		if err := s.Kagent.Watch(ctx, ws.RequesterID, ws.Agent, taskID, s.CallbackURL); err != nil {
			s.log().WarnContext(ctx, "register push callback", "task", taskID, "error", err)
		}
	}
	return s.Observe(ctx, Observation{SessionID: sessionID, TaskID: taskID, State: t.State, Message: t.Message})
}

// SyncSession observes every paused task in a session. The approval list a
// client reads is therefore current even when no push notification arrived.
func (s *Service) SyncSession(ctx context.Context, caller identity.Caller, sessionID string) error {
	ws, err := s.session(ctx, caller.ID, sessionID)
	if err != nil {
		return err
	}
	if !s.mayView(caller, ws.RequesterID) {
		return ErrPermission
	}
	tasks, err := s.Kagent.PausedTasks(ctx, ws.RequesterID, ws.Agent, sessionID)
	if err != nil {
		return err
	}
	for _, t := range tasks {
		if s.CallbackURL != "" {
			if err := s.Kagent.Watch(ctx, ws.RequesterID, ws.Agent, t.ID, s.CallbackURL); err != nil {
				s.log().WarnContext(ctx, "register push callback", "task", t.ID, "error", err)
			}
		}
		if err := s.Observe(ctx, Observation{SessionID: sessionID, TaskID: t.ID, State: t.State, Message: t.Message}); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) mayView(c identity.Caller, requesterID string) bool {
	return c.ID == requesterID || c.Delegated
}

// View is an approval as one caller sees it.
type View struct {
	store.Approval
	CallerMayDecide bool
	// CallerMayReverse: the caller may reverse the reviewer bot's
	// approval. Set by the caller of ViewFor, which needs the crew.
	CallerMayReverse bool
}

// Viewable reports whether the caller may see an approval: the requester,
// anyone who may decide it, and anyone who did.
func (s *Service) Viewable(c identity.Caller, a store.Approval, auditor bool) bool {
	return auditor || c.ID == a.RequesterID || c.ID == a.DecidedByID || (a.Reversal != nil && c.ID == a.Reversal.ByID) ||
		a.Routing().MayDecide(policy.Decider{ID: c.ID, Groups: c.Groups})
}

// ViewFor wraps an approval for a caller.
func ViewFor(c identity.Caller, a store.Approval) View {
	may := a.State == store.ApprovalPending && a.Routing().MayDecide(policy.Decider{ID: c.ID, Groups: c.Groups})
	return View{Approval: a, CallerMayDecide: may}
}

// Decision is what a decider submits.
type Decision struct {
	ApprovalID string
	Approved   bool
	Reason     string
	// Calls overrides the overall decision per call.
	Calls    []hitl.Decision
	Remember string // "", "once", "conversation", "always"
}

// Decide records a decision and sends it to the paused task.
func (s *Service) Decide(ctx context.Context, c identity.Caller, d Decision) (store.Approval, error) {
	a, err := s.Store.GetApproval(ctx, d.ApprovalID)
	if err != nil {
		return a, err
	}
	if a.State != store.ApprovalPending {
		return a, fmt.Errorf("%w: this approval was already %s", ErrConflict, a.State)
	}
	if a.Review.Status == store.ReviewReviewing {
		return a, fmt.Errorf("%w: the crew's approval reviewer looks at this first; a person decides only if it escalates", ErrConflict)
	}
	if slices.Contains(a.Excluded(), c.ID) {
		return a, fmt.Errorf("%w: you asked for or steered this request, so someone else must decide it", ErrPermission)
	}
	if !a.Routing().MayDecide(policy.Decider{ID: c.ID, Groups: c.Groups}) {
		if c.ID == a.RequesterID {
			return a, fmt.Errorf("%w: you cannot approve your own %s; someone in %s must", ErrPermission,
				strings.ReplaceAll(string(a.Kind), "_", " "), strings.Join(a.ApproverGroups, ", "))
		}
		return a, fmt.Errorf("%w: you may not decide this approval", ErrPermission)
	}
	switch d.Remember {
	case "", "once":
	case "conversation", "always":
		if a.Kind.AlwaysAsk() {
			return a, fmt.Errorf("%w: %s always asks; its answers cannot be remembered", ErrInvalid, strings.ReplaceAll(string(a.Kind), "_", " "))
		}
		if c.ID != a.RequesterID {
			return a, fmt.Errorf("%w: only the requester can remember an answer", ErrInvalid)
		}
	default:
		return a, fmt.Errorf("%w: unknown remember scope %q", ErrInvalid, d.Remember)
	}
	reason := strings.TrimSpace(d.Reason)
	if len(reason) > 2000 {
		return a, fmt.Errorf("%w: reason is too long", ErrInvalid)
	}
	if !d.Approved && reason == "" && a.Kind.AlwaysAsk() {
		return a, fmt.Errorf("%w: give a reason when refusing a %s", ErrInvalid, strings.ReplaceAll(string(a.Kind), "_", " "))
	}
	decisions, approved, err := buildDecisions(a, d, reason)
	if err != nil {
		return a, err
	}
	decided, err := s.Store.Decide(ctx, a.ID, c.ID, approved, decisions, reason)
	if err != nil {
		return a, err
	}
	onBehalf := ""
	if c.ID != a.RequesterID {
		onBehalf = a.RequesterID
	}
	s.Audit.Record(ctx, store.AuditEvent{Type: audit.ApprovalDecided, ActorID: c.ID, OnBehalfOfID: onBehalf, SessionID: a.SessionID,
		TaskID: a.TaskID, ApprovalID: a.ID, AppID: a.AppID, Surface: c.Surface,
		Summary: fmt.Sprintf("%s %s", verdict(approved), describe(a)),
		Detail:  map[string]any{"reason": reason, "decisions": decisions, "kind": a.Kind, "remember": d.Remember}})
	if d.Remember == "conversation" || d.Remember == "always" {
		for _, call := range a.Calls {
			if _, err := s.Store.Remember(ctx, store.RememberedAnswer{PersonID: c.ID, Scope: d.Remember, ToolName: call.Name,
				Agent: a.Agent, SessionID: a.SessionID, Approved: decisionFor(decisions, call.ID)}); err != nil {
				s.log().ErrorContext(ctx, "remember answer", "error", err)
			}
		}
	}
	// A promotion runs before the task resumes, so the agent's tool call
	// reports a finished deployment rather than racing it.
	if approved && a.Kind == policy.ProductionDeploy && s.Promoter != nil {
		if _, err := s.Promoter.Promote(ctx, decided); err != nil {
			s.log().ErrorContext(ctx, "promotion after approval failed", "approval", a.ID, "error", err)
		}
	}
	for _, f := range s.Decided {
		f(ctx, decided)
	}
	if approved && a.TaskID == "" {
		s.apply(ctx, decided)
	}
	if onBehalf != "" {
		s.Notify.Notify(ctx, []string{a.RequesterID}, notify.Notice{Kind: notify.ApprovalDecided,
			Title: fmt.Sprintf("%s: %s", verdict(approved), describe(a)), Body: reasonOr(reason, approved),
			Link: "/c/" + a.SessionID, SessionID: a.SessionID, ApprovalID: a.ID, DedupeKey: "decided:" + a.ID})
	}
	// The first attempt must not end with the decider's request: a browser
	// that closes, or a proxy deadline, would otherwise cancel the send.
	s.deliver(context.WithoutCancel(ctx), decided)
	return s.Store.GetApproval(ctx, a.ID)
}

func buildDecisions(a store.Approval, d Decision, reason string) ([]hitl.Decision, bool, error) {
	byID := map[string]hitl.Decision{}
	for _, cd := range d.Calls {
		byID[cd.ID] = cd
	}
	out := make([]hitl.Decision, 0, len(a.Calls))
	all := true
	for _, call := range a.Calls {
		dec, ok := byID[call.ID]
		if ok {
			delete(byID, call.ID)
		} else {
			dec = hitl.Decision{ID: call.ID, Approved: d.Approved}
		}
		if !dec.Approved {
			all = false
			if dec.Reason == "" {
				dec.Reason = reason
			}
		} else {
			dec.Reason = ""
		}
		out = append(out, dec)
	}
	if len(byID) > 0 {
		return nil, false, fmt.Errorf("%w: a decision names a call this approval does not cover", ErrInvalid)
	}
	return out, all, nil
}

// deliver sends a decision into its paused task, if it has one and the task
// is still paused there. Failures are retried by Redeliver.
func (s *Service) deliver(parent context.Context, a store.Approval) {
	s.deliverWithin(parent, a, firstDuration(s.timeout, deliverTimeout))
}

// deliverWithin makes one attempt of at most timeout.
func (s *Service) deliverWithin(parent context.Context, a store.Approval, timeout time.Duration) {
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	// Activity and the queue are written on a clock of their own, started
	// whenever they are written, never with the attempt's: a stuck attempt
	// is the case that most needs a record.
	rec := func() (context.Context, context.CancelFunc) {
		return context.WithTimeout(context.WithoutCancel(parent), firstDuration(s.recordWithin, recordTimeout))
	}
	err := s.tryDeliver(ctx, rec, a)
	if errors.Is(err, context.DeadlineExceeded) && parent.Err() == nil {
		err = fmt.Errorf("the agent's session did not take the decision within %s; kagent may still be waking it from a pause: %w", timeout, err)
	}
	if err == nil {
		s.failing.Delete(a.ID)
		return
	}
	now := s.clock()
	f := deliveryFailure{}
	if v, ok := s.failing.Load(a.ID); ok {
		f = v.(deliveryFailure)
	}
	missing := errors.Is(err, kagent.ErrTaskNotFound)
	if !missing {
		f.missingSince = time.Time{}
	} else if f.missingSince.IsZero() {
		f.missingSince = now
	}
	recCtx, cancelRec := rec()
	defer cancelRec()
	if missing && now.Sub(f.missingSince) >= missingTaskGrace {
		// Still no such task after the grace period: its agent or session
		// was most likely removed, and retrying would keep it queued.
		s.Audit.Record(recCtx, store.AuditEvent{Type: audit.ApprovalDeliveryStale, ActorID: a.DecidedByID, OnBehalfOfID: a.RequesterID,
			SessionID: a.SessionID, TaskID: a.TaskID, ApprovalID: a.ID,
			Summary: "Workbench stopped trying: for an hour it could not find the task this decision was for, or was not allowed to see it",
			Detail:  map[string]any{"error": err.Error(), "since": f.missingSince}})
		s.failing.Delete(a.ID)
		if merr := s.Store.MarkDelivered(recCtx, a.ID); merr != nil {
			s.log().ErrorContext(recCtx, "mark undeliverable decision", "approval", a.ID, "error", merr)
		}
		return
	}
	s.log().WarnContext(recCtx, "decision not yet delivered; will retry", "approval", a.ID, "error", err)
	f.attempts++
	f.next = now.Add(retryWait(f.attempts))
	seen := f.reason == err.Error()
	f.reason = err.Error()
	s.failing.Store(a.ID, f)
	if seen {
		return
	}
	summary := "The decision has not reached the agent yet; Workbench keeps trying"
	if missing {
		summary = "Workbench cannot find the task this decision is for, or is not allowed to see it; it keeps trying for an hour"
	}
	s.Audit.Record(recCtx, store.AuditEvent{Type: audit.ApprovalDeliveryFailed, ActorID: a.DecidedByID, OnBehalfOfID: a.RequesterID,
		SessionID: a.SessionID, TaskID: a.TaskID, ApprovalID: a.ID,
		Summary: summary, Detail: map[string]any{"error": err.Error()}})
}

// tryDeliver makes one attempt: ctx bounds the calls to kagent, and each
// Activity entry and queue update around them gets a fresh deadline from
// rec, so an attempt that used up its time can still be recorded.
func (s *Service) tryDeliver(ctx context.Context, rec func() (context.Context, context.CancelFunc), a store.Approval) error {
	write := func(f func(context.Context) error) error {
		c, cancel := rec()
		defer cancel()
		return f(c)
	}
	record := func(e store.AuditEvent) {
		_ = write(func(c context.Context) error { s.Audit.Record(c, e); return nil })
	}
	delivered := func() error {
		return write(func(c context.Context) error { return s.Store.MarkDelivered(c, a.ID) })
	}
	if a.TaskID == "" {
		return delivered()
	}
	t, err := s.Kagent.Task(ctx, a.RequesterID, a.Agent, a.TaskID)
	if err != nil {
		return err
	}
	current, ok := hitl.ReadRequest(t.ID, a.SessionID, t.Message)
	if t.State != hitl.StateInputRequired || !ok || current.Fingerprint() != a.Fingerprint {
		record(store.AuditEvent{Type: audit.ApprovalDeliveryStale, SessionID: a.SessionID, TaskID: a.TaskID,
			ApprovalID: a.ID, Summary: "The task was no longer waiting for this decision", Detail: map[string]any{"state": t.State}})
		return delivered()
	}
	msg, err := hitl.ToolApprovalResponse(current, a.Decisions, "wb-"+a.ID)
	if err != nil {
		return err
	}
	if err := s.Kagent.Send(ctx, a.RequesterID, a.DecidedByID, a.Agent, msg); err != nil {
		return err
	}
	record(store.AuditEvent{Type: audit.ApprovalDelivered, ActorID: a.DecidedByID, OnBehalfOfID: a.RequesterID,
		SessionID: a.SessionID, TaskID: a.TaskID, ApprovalID: a.ID, Summary: "Decision delivered to the agent"})
	return delivered()
}

// Redeliver retries decisions that have not reached their task. It runs as a
// background worker on the leader.
type Redeliver struct {
	Service  *Service
	Interval time.Duration
}

// Start implements controller-runtime's Runnable.
func (r Redeliver) Start(ctx context.Context) error {
	interval := r.Interval
	if interval <= 0 {
		interval = 5 * time.Second
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
		r.Service.redeliver(ctx)
	}
}

// redeliver retries every undelivered decision that is due, newest first.
func (s *Service) redeliver(ctx context.Context) {
	pending, err := s.Store.ListUndelivered(ctx, maxUndelivered)
	if err != nil {
		s.log().ErrorContext(ctx, "list undelivered decisions", "error", err)
		return
	}
	tried := 0
	for _, a := range pending {
		if tried == maxRetriesPerRound || ctx.Err() != nil {
			return
		}
		if !s.dueForRetry(a.ID) {
			continue
		}
		tried++
		s.deliverWithin(ctx, a, firstDuration(s.retryTimeout, redeliverTimeout))
	}
}

const (
	// maxUndelivered is how many undelivered decisions one round reads.
	maxUndelivered = 500
	// maxRetriesPerRound bounds one round's attempts (each up to
	// redeliverTimeout), so a round ends and newer decisions get their turn.
	maxRetriesPerRound = 20
)

// NeedLeaderElection keeps one redeliverer across replicas.
func (Redeliver) NeedLeaderElection() bool { return true }

// Reassign names a colleague as an approver. The requester (for their own
// approvals) and anyone who may already decide can reassign. For an
// always-ask kind the colleague must already be able to decide it: a
// reassignment points the request at someone, it never makes a new
// decider (review C1). An ordinary call's requester may hand it to anyone.
func (s *Service) Reassign(ctx context.Context, c identity.Caller, approvalID, assignee, note string) (store.Approval, error) {
	a, err := s.Store.GetApproval(ctx, approvalID)
	if err != nil {
		return a, err
	}
	if c.ID != a.RequesterID && !a.Routing().MayDecide(policy.Decider{ID: c.ID, Groups: c.Groups}) {
		return a, ErrPermission
	}
	if a.State != store.ApprovalPending {
		return a, fmt.Errorf("%w: approval %s is no longer pending", ErrConflict, a.ID)
	}
	if a.Review.Status == store.ReviewReviewing {
		return a, fmt.Errorf("%w: the crew's approval reviewer looks at this first; it can be reassigned once it escalates", ErrConflict)
	}
	p, err := s.Store.FindPerson(ctx, assignee)
	if err != nil {
		return a, fmt.Errorf("%w: nobody called %q has signed in to Workbench", ErrInvalid, assignee)
	}
	if p.ID == a.RequesterID {
		return a, fmt.Errorf("%w: assign it to someone other than the requester", ErrInvalid)
	}
	who := firstNonEmpty(p.DisplayName, p.Email, p.ID)
	if slices.Contains(a.Excluded(), p.ID) {
		return a, fmt.Errorf("%w: %s asked for or steered this request, so they cannot decide it", ErrInvalid, who)
	}
	if a.Kind.AlwaysAsk() && !a.Routing().MayDecide(policy.Decider{ID: p.ID, Groups: p.Groups}) {
		return a, fmt.Errorf("%w: %s cannot decide a %s; assign it to someone in %s", ErrInvalid, who, kindWords(a.Kind),
			firstNonEmpty(strings.Join(a.ApproverGroups, ", "), "the crew's maintainers"))
	}
	a, err = s.Store.Reassign(ctx, approvalID, p.ID)
	if err != nil {
		return a, err
	}
	s.Audit.Record(ctx, store.AuditEvent{Type: audit.ApprovalReassigned, ActorID: c.ID, SessionID: a.SessionID, ApprovalID: a.ID,
		Summary: fmt.Sprintf("Asked %s to decide %s", who, describe(a)), Detail: map[string]any{"note": note}})
	s.Notify.Notify(ctx, []string{p.ID}, notify.Notice{Kind: notify.ApprovalNeeded, Title: "You were asked to decide: " + describe(a),
		Body: firstNonEmpty(note, a.Hint), Link: "/approvals/" + a.ID, ApprovalID: a.ID, DedupeKey: "assigned:" + a.ID + ":" + p.ID})
	return a, nil
}

// RequestPromotion creates a production-deploy approval for an app that no
// agent pause wraps: a request from the app catalogue, or from an agent whose
// template did not gate the promotion tool. Production is reached the same
// way in both cases.
func (s *Service) RequestPromotion(ctx context.Context, c identity.Caller, app store.App, revision, note, sessionID string) (store.Approval, error) {
	if app.Status == store.AppArchived {
		return store.Approval{}, fmt.Errorf("%w: app is archived", ErrInvalid)
	}
	if revision == "" {
		env, ok := app.Env(store.EnvPreview)
		if !ok || env.Revision == "" {
			return store.Approval{}, fmt.Errorf("%w: %s has no preview to promote yet", ErrInvalid, app.Name)
		}
		revision = env.Revision
	}
	if _, err := s.Store.FindPreviewDeployment(ctx, app.ID, revision); err != nil {
		return store.Approval{}, fmt.Errorf("%w: revision %s was never deployed to preview", ErrInvalid, revision)
	}
	// One open request per app and revision.
	if latest, err := s.Store.LatestApprovalForApp(ctx, app.ID); err == nil && latest.State == store.ApprovalPending {
		if _, rev := promotionArgs(latest); rev == revision {
			return latest, nil
		}
	}
	route := s.Policy.Route(policy.ProductionDeploy, app.OwnerID)
	call := store.Call{Tool: hitl.Tool{ID: "promote", Name: "workbench_request_promotion",
		Args: map[string]any{"appId": app.ID, "revision": revision, "note": note}}, Kind: policy.ProductionDeploy}
	// The app's owner is the requester. Someone else who asks (a platform
	// engineer) is recorded too, and never decides it either (review M5).
	a, _, err := s.Store.CreateApproval(ctx, store.Approval{
		Fingerprint: "promotion:" + store.NewID("p"), SessionID: sessionID, Agent: app.Agent, RequesterID: app.OwnerID,
		Kind: policy.ProductionDeploy, Hint: firstNonEmpty(note, "Put "+app.Name+" into production"), Calls: []store.Call{call},
		ApproverGroups: route.ApproverGroups, RequesterMayDecide: route.RequesterMayDecide, AppID: app.ID, RequestedBy: c.ID,
	})
	if err != nil {
		return a, err
	}
	s.Audit.Record(ctx, store.AuditEvent{Type: audit.AppPromotionRequested, ActorID: c.ID, OnBehalfOfID: app.OwnerID, AppID: app.ID,
		ApprovalID: a.ID, SessionID: sessionID, Surface: c.Surface, Summary: fmt.Sprintf("Asked to put %s revision %s into production", app.Name, revision)})
	s.announce(ctx, a)
	return a, nil
}

func promotionArgs(a store.Approval) (appID, revision string) {
	for _, c := range a.Calls {
		appID, _ = c.Args["appId"].(string)
		revision, _ = c.Args["revision"].(string)
	}
	return
}

func decisionFor(ds []hitl.Decision, id string) bool {
	for _, d := range ds {
		if d.ID == id {
			return d.Approved
		}
	}
	return false
}

func toolNames(calls []store.Call) string {
	names := make([]string, len(calls))
	for i, c := range calls {
		names[i] = c.Name
	}
	return strings.Join(names, ", ")
}

func describe(a store.Approval) string {
	switch a.Kind {
	case policy.ProductionDeploy:
		return "production deploy"
	case policy.IAMChange:
		return "access change (" + toolNames(a.Calls) + ")"
	case policy.DataDeletion:
		return "data deletion (" + toolNames(a.Calls) + ")"
	case policy.NewSpend:
		return "new spend (" + toolNames(a.Calls) + ")"
	case policy.BotChange:
		return "bot change (" + firstNonEmpty(a.Hint, toolNames(a.Calls)) + ")"
	case policy.DataSharing, policy.ConnectorDeploy, policy.WorkflowPublish:
		return kindWords(a.Kind) + " (" + firstNonEmpty(a.Hint, toolNames(a.Calls)) + ")"
	}
	return toolNames(a.Calls)
}

// waitingOn says who must allow an approval the requester cannot decide.
func waitingOn(a store.Approval) string {
	if a.Review.Status == store.ReviewEscalated {
		why := "A crew maintainer needs to allow this."
		if a.Review.Reasons != "" {
			why += " " + a.Review.Reasons
		}
		return why
	}
	return "Someone in " + strings.Join(a.ApproverGroups, ", ") + " needs to allow this."
}

func verdict(approved bool) string {
	if approved {
		return "Allowed"
	}
	return "Refused"
}

func reasonOr(reason string, approved bool) string {
	if reason != "" {
		return reason
	}
	if approved {
		return "Your agent will continue."
	}
	return "Your agent will be told it was refused."
}

func hintOr(h, fallback string) string { return firstNonEmpty(h, fallback) }

func firstNonEmpty(v ...string) string {
	for _, s := range v {
		if s != "" {
			return s
		}
	}
	return ""
}

func firstDuration(v ...time.Duration) time.Duration {
	for _, d := range v {
		if d > 0 {
			return d
		}
	}
	return 0
}
