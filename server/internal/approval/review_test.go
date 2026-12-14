package approval

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/hitl"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/notify"
	"github.com/thehaymaker/kagent-porcelain/server/internal/policy"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

type fakeReviewers struct {
	bot     ReviewerBot
	started []string
	fail    error
}

func (f *fakeReviewers) StartReview(_ context.Context, crewID, approvalID, _, _, prompt string) (ReviewerBot, error) {
	if f.fail != nil {
		return ReviewerBot{}, f.fail
	}
	f.started = append(f.started, approvalID)
	return f.bot, nil
}

type fakeEffect struct{ applied, reversed []string }

func (f *fakeEffect) ApplyApproved(_ context.Context, a store.Approval) error {
	f.applied = append(f.applied, a.ID)
	return nil
}
func (f *fakeEffect) ReverseApproved(_ context.Context, a store.Approval) error {
	f.reversed = append(f.reversed, a.ID)
	return nil
}

type reviewEnv struct {
	env
	crew   string
	rev    *fakeReviewers
	effect *fakeEffect
	bot    ReviewerBot
}

// In the crew: bob and dave maintain it, carol is a member (a maker).
// Erin is in Workbench but not in the crew. Alice is an org approver.
func setupReview(t *testing.T) reviewEnv {
	e := setup(t)
	ctx := context.Background()
	for _, p := range []store.Person{{ID: "dave"}, {ID: "erin"}} {
		if err := e.s.UpsertPerson(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	c, err := e.s.CreateCrew(ctx, store.Crew{Slug: "makers", Name: "Makers", Namespace: "crew-makers", CreatedBy: "bob"}, []store.CrewMember{
		{Kind: store.CrewMemberPerson, Subject: "bob", Role: store.CrewRoleMaint, AddedBy: "bob"},
		{Kind: store.CrewMemberPerson, Subject: "dave", Role: store.CrewRoleMaint, AddedBy: "bob"},
		{Kind: store.CrewMemberPerson, Subject: "carol", Role: store.CrewRoleMember, AddedBy: "bob"},
	})
	if err != nil {
		t.Fatal(err)
	}
	bot := ReviewerBot{ID: "bot_rev", Name: ReviewerBotName, OwnerID: "dave"}
	r := reviewEnv{env: e, crew: c.ID, rev: &fakeReviewers{bot: bot}, effect: &fakeEffect{}, bot: bot}
	e.svc.Reviewers = r.rev
	e.svc.Appliers = map[policy.Kind]Applier{policy.WorkflowPublish: r.effect, policy.DataSharing: r.effect}
	return r
}

func (r reviewEnv) request(t *testing.T, requester string, f policy.ReviewFacts) store.Approval {
	t.Helper()
	a, err := r.svc.RequestReview(context.Background(), ReviewRequest{Kind: policy.WorkflowPublish, CrewID: r.crew, RequesterID: requester,
		ActorID: requester, Agent: "workbench/concierge", Hint: "Publish the weekly orders digest",
		Call: hitl.Tool{Name: "workflow_publish", Args: map[string]any{"workflowId": "wf_1"}}, Facts: f})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

var routineFacts = policy.ReviewFacts{Declared: true, DataSources: []string{"sales.orders"}, Audience: []string{"carol", "bob"}}

// approveFirstSource makes sales.orders a source the crew has had approved,
// the way it happens in use: a maintainer approved its first request.
func (r reviewEnv) approveFirstSource(t *testing.T) {
	t.Helper()
	a := r.request(t, "carol", routineFacts)
	if a.Review.Rule != policy.RuleNewDataSource {
		t.Fatalf("first use of a source: rule %s", a.Review.Rule)
	}
	if _, err := r.svc.BotDecide(context.Background(), r.bot, BotVerdict{ApprovalID: a.ID, Reasons: "New source."}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.svc.Decide(context.Background(), identity.Caller{ID: "bob"}, Decision{ApprovalID: a.ID, Approved: true}); err != nil {
		t.Fatal(err)
	}
}

func TestBotApprovesRoutineRequestWithReasons(t *testing.T) {
	r := setupReview(t)
	ctx := context.Background()
	r.approveFirstSource(t)
	a := r.request(t, "carol", routineFacts)
	if a.Review.Status != store.ReviewReviewing || a.Review.BotID != r.bot.ID || !slices.Contains(r.rev.started, a.ID) {
		t.Fatalf("not handed to the bot: %+v, started %v", a.Review, r.rev.started)
	}
	// Nobody is asked while the bot looks.
	if len(a.ApproverIDs)+len(a.ApproverGroups) != 0 || len(r.n.notices["bob"]) > 1 {
		t.Fatalf("people were asked before the bot: %v %v %v", a.ApproverIDs, a.ApproverGroups, r.n.notices["bob"])
	}
	got, err := r.svc.BotDecide(ctx, r.bot, BotVerdict{ApprovalID: a.ID, Approve: true, Reasons: "Uses the orders table the crew already shares, only within the crew."})
	if err != nil {
		t.Fatal(err)
	}
	if got.State != store.ApprovalApproved || got.DecidedByID != "bot:"+r.bot.ID || got.Review.Status != store.ReviewApproved ||
		got.Review.Rule != policy.RuleRoutine || !strings.Contains(got.Review.Reasons, "orders table") || got.Reason == "" {
		t.Fatalf("bot approval: %+v", got)
	}
	if !slices.Contains(r.effect.applied, a.ID) {
		t.Fatal("the approved workflow was not published")
	}
	// The maintainers may see it, so they can reverse it; the requester
	// still cannot decide anything.
	if !slices.Contains(got.ApproverIDs, "bob") || slices.Contains(got.ApproverIDs, "carol") {
		t.Fatalf("routing after approval: %v", got.ApproverIDs)
	}
	var found bool
	for _, ev := range r.audit.Events {
		if ev.Type == audit.ApprovalDecided && ev.ApprovalID == a.ID && ev.ActorID == "bot:"+r.bot.ID &&
			ev.Detail["rule"] == policy.RuleRoutine && strings.Contains(ev.Detail["reason"].(string), "orders table") {
			found = true
		}
	}
	if !found {
		t.Fatal("the bot's decision, rule and reasons are not in the audit log")
	}
	if _, err := r.svc.BotDecide(ctx, r.bot, BotVerdict{ApprovalID: a.ID, Approve: true, Reasons: "again"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("deciding twice: %v", err)
	}
}

func TestRiskyRequestsEscalate(t *testing.T) {
	cases := map[string]policy.ReviewFacts{
		policy.RuleNewDataSource: {Declared: true, DataSources: []string{"sales.orders", "hr.salaries"}, Audience: []string{"carol"}},
		policy.RuleCostsMoney:    {Declared: true, DataSources: []string{"sales.orders"}, MonthlyCostCents: 4000},
		policy.RuleOutsideCrew:   {Declared: true, DataSources: []string{"sales.orders"}, Audience: []string{"carol", "erin"}},
		policy.RuleFactsMissing:  {},
	}
	for rule, facts := range cases {
		t.Run(rule, func(t *testing.T) {
			r := setupReview(t)
			ctx := context.Background()
			r.approveFirstSource(t)
			a := r.request(t, "carol", facts)
			if a.Review.Rule != rule {
				t.Fatalf("rule %s, want %s", a.Review.Rule, rule)
			}
			if _, err := r.svc.BotDecide(ctx, r.bot, BotVerdict{ApprovalID: a.ID, Approve: true, Reasons: "Looks fine."}); !errors.Is(err, ErrRisky) {
				t.Fatalf("the bot approved a risky request: %v", err)
			}
			got, err := r.svc.BotDecide(ctx, r.bot, BotVerdict{ApprovalID: a.ID, Reasons: "It " + rule + "; a maintainer should look."})
			if err != nil {
				t.Fatal(err)
			}
			if got.State != store.ApprovalPending || got.Review.Status != store.ReviewEscalated || got.Review.Rule != rule {
				t.Fatalf("not escalated: %+v", got.Review)
			}
			if !slices.Equal(got.ApproverIDs, []string{"bob", "dave"}) {
				t.Fatalf("escalated to %v, want the maintainers", got.ApproverIDs)
			}
			if !slices.ContainsFunc(r.n.notices["dave"], func(n notify.Notice) bool { return n.ApprovalID == a.ID }) {
				t.Fatal("the maintainers were not told")
			}
			// The requester can't approve an escalated request.
			if _, err := r.svc.Decide(ctx, identity.Caller{ID: "carol", Groups: []string{"requesters"}}, Decision{ApprovalID: a.ID, Approved: true}); !errors.Is(err, ErrPermission) {
				t.Fatalf("requester approved: %v", err)
			}
			if _, err := r.svc.Decide(ctx, identity.Caller{ID: "erin"}, Decision{ApprovalID: a.ID, Approved: true}); !errors.Is(err, ErrPermission) {
				t.Fatalf("someone outside the crew approved: %v", err)
			}
			done, err := r.svc.Decide(ctx, identity.Caller{ID: "dave"}, Decision{ApprovalID: a.ID, Approved: true})
			if err != nil || done.State != store.ApprovalApproved || done.DecidedByID != "dave" {
				t.Fatalf("maintainer decision: %+v %v", done, err)
			}
		})
	}
}

// A maintainer asking for their own workflow is still the requester: the
// other maintainer decides.
func TestMaintainerRequesterCannotDecide(t *testing.T) {
	r := setupReview(t)
	ctx := context.Background()
	a := r.request(t, "bob", policy.ReviewFacts{Declared: true, CostsMoney: true})
	a, err := r.svc.BotDecide(ctx, r.bot, BotVerdict{ApprovalID: a.ID, Reasons: "It costs money."})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(a.ApproverIDs, []string{"dave"}) {
		t.Fatalf("escalated to %v", a.ApproverIDs)
	}
	if _, err := r.svc.Decide(ctx, identity.Caller{ID: "bob"}, Decision{ApprovalID: a.ID, Approved: true}); !errors.Is(err, ErrPermission) {
		t.Fatalf("requester approved their own: %v", err)
	}
}

// With no maintainer but the requester, the policy's approvers decide.
func TestSoleMaintainerFallsBackToApprovers(t *testing.T) {
	r := setupReview(t)
	ctx := context.Background()
	if err := r.s.RemoveCrewMember(ctx, r.crew, store.CrewMemberPerson, "dave"); err != nil {
		t.Fatal(err)
	}
	a := r.request(t, "bob", policy.ReviewFacts{})
	a, err := r.svc.BotDecide(ctx, r.bot, BotVerdict{ApprovalID: a.ID, Reasons: "No facts."})
	if err != nil {
		t.Fatal(err)
	}
	if len(a.ApproverIDs) != 0 || !slices.Equal(a.ApproverGroups, []string{"approvers"}) {
		t.Fatalf("routing %v %v", a.ApproverIDs, a.ApproverGroups)
	}
	if _, err := r.svc.Decide(ctx, identity.Caller{ID: "bob", Groups: []string{"approvers"}}, Decision{ApprovalID: a.ID, Approved: true}); !errors.Is(err, ErrPermission) {
		t.Fatalf("requester in the approver group approved their own: %v", err)
	}
	if _, err := r.svc.Decide(ctx, identity.Caller{ID: "alice", Groups: []string{"approvers"}}, Decision{ApprovalID: a.ID, Approved: true}); err != nil {
		t.Fatal(err)
	}
}

func TestBotEscalatesRoutineWhenUnsure(t *testing.T) {
	r := setupReview(t)
	r.approveFirstSource(t)
	a := r.request(t, "carol", routineFacts)
	got, err := r.svc.BotDecide(context.Background(), r.bot, BotVerdict{ApprovalID: a.ID, Reasons: "The description does not match the workflow."})
	if err != nil || got.Review.Status != store.ReviewEscalated || got.Review.Rule != policy.RuleBotEscalated {
		t.Fatalf("%+v %v", got.Review, err)
	}
}

// The bot's tool refuses every other approval kind, any other bot, and a
// request it was not handed.
func TestReviewerDecidesNothingElse(t *testing.T) {
	r := setupReview(t)
	ctx := context.Background()
	for _, k := range []policy.Kind{policy.ProductionDeploy, policy.IAMChange, policy.DataDeletion, policy.BotChange, policy.NewSpend, policy.WorkflowChange, policy.LibraryPublish} {
		if _, err := r.svc.RequestReview(ctx, ReviewRequest{Kind: k, CrewID: r.crew, RequesterID: "carol", Agent: "a"}); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s handed to the reviewer: %v", k, err)
		}
		// Even an approval of that kind that names the bot as reviewer.
		a, _, err := r.s.CreateApproval(ctx, store.Approval{Fingerprint: "x:" + string(k), Agent: "a", RequesterID: "carol", Kind: k,
			Calls: []store.Call{{Tool: hitl.Tool{ID: "c", Name: "t"}, Kind: k}}, ApproverGroups: []string{"approvers"},
			Review: store.Review{CrewID: r.crew, BotID: r.bot.ID, Status: store.ReviewReviewing, Facts: policy.ReviewFacts{Declared: true}}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := r.svc.BotDecide(ctx, r.bot, BotVerdict{ApprovalID: a.ID, Approve: true, Reasons: "ok"}); !errors.Is(err, ErrPermission) {
			t.Errorf("the bot decided a %s: %v", k, err)
		}
		if _, err := r.svc.ReviewFor(ctx, r.bot, a.ID); !errors.Is(err, ErrPermission) {
			t.Errorf("the bot read a %s: %v", k, err)
		}
		// The database holds the rule too.
		if _, err := r.s.Decide(ctx, a.ID, "bot:"+r.bot.ID, true, nil, "ok"); err == nil {
			t.Errorf("the database let a bot decide a %s", k)
		}
	}
	a := r.request(t, "carol", routineFacts)
	if _, err := r.svc.BotDecide(ctx, ReviewerBot{ID: "bot_other", Name: ReviewerBotName}, BotVerdict{ApprovalID: a.ID, Approve: true, Reasons: "x"}); !errors.Is(err, ErrNotReviewer) {
		t.Errorf("another crew's reviewer decided: %v", err)
	}
	if _, err := r.svc.BotDecide(ctx, ReviewerBot{ID: r.bot.ID, Name: "triage"}, BotVerdict{ApprovalID: a.ID, Reasons: "x"}); !errors.Is(err, ErrPermission) {
		t.Errorf("a bot that is not the reviewer decided: %v", err)
	}
	if _, err := r.svc.BotDecide(ctx, r.bot, BotVerdict{ApprovalID: a.ID, Reasons: "  "}); !errors.Is(err, ErrInvalid) {
		t.Errorf("a verdict without reasons: %v", err)
	}
}

func TestMaintainerReversesBotApproval(t *testing.T) {
	r := setupReview(t)
	ctx := context.Background()
	r.approveFirstSource(t)
	a := r.request(t, "carol", routineFacts)
	if _, err := r.svc.BotDecide(ctx, r.bot, BotVerdict{ApprovalID: a.ID, Approve: true, Reasons: "Routine."}); err != nil {
		t.Fatal(err)
	}
	a, _ = r.s.GetApproval(ctx, a.ID)
	if !r.svc.MayReverse(ctx, identity.Caller{ID: "bob"}, a) || r.svc.MayReverse(ctx, identity.Caller{ID: "carol"}, a) {
		t.Fatal("MayReverse is wrong")
	}
	for _, c := range []identity.Caller{{ID: "carol"}, {ID: "erin"}} {
		if _, err := r.svc.Reverse(ctx, c, a.ID, "no"); !errors.Is(err, ErrPermission) {
			t.Errorf("%s reversed: %v", c.ID, err)
		}
	}
	if _, err := r.svc.Reverse(ctx, identity.Caller{ID: "bob"}, a.ID, ""); !errors.Is(err, ErrInvalid) {
		t.Errorf("reversed without a reason: %v", err)
	}
	got, err := r.svc.Reverse(ctx, identity.Caller{ID: "bob"}, a.ID, "It sends the digest to the whole crew every hour.")
	if err != nil {
		t.Fatal(err)
	}
	if got.Reversal == nil || got.Reversal.ByID != "bob" || !slices.Contains(r.effect.reversed, a.ID) {
		t.Fatalf("not reversed: %+v %v", got.Reversal, r.effect.reversed)
	}
	if _, err := r.svc.Reverse(ctx, identity.Caller{ID: "dave"}, a.ID, "again"); !errors.Is(err, ErrConflict) {
		t.Errorf("reversed twice: %v", err)
	}
	if !slices.ContainsFunc(r.n.notices["carol"], func(n notify.Notice) bool { return strings.HasPrefix(n.Title, "Approval reversed") }) {
		t.Error("the requester was not told")
	}
	// A decision a person made is theirs to stand by; there is nothing to reverse.
	first, _ := r.s.ListByRequester(ctx, "carol", store.Page{Size: 10})
	for _, x := range first {
		if x.DecidedByID == "bob" {
			if _, err := r.svc.Reverse(ctx, identity.Caller{ID: "dave"}, x.ID, "no"); !errors.Is(err, ErrInvalid) {
				t.Errorf("reversed a person's decision: %v", err)
			}
		}
	}
}

func TestNoReviewerEscalatesAtOnce(t *testing.T) {
	r := setupReview(t)
	r.rev.fail = errors.New("crew has no approval reviewer")
	a := r.request(t, "carol", routineFacts)
	if a.Review.Status != store.ReviewEscalated || a.Review.Rule != policy.RuleNoReviewer || !slices.Equal(a.ApproverIDs, []string{"bob", "dave"}) {
		t.Fatalf("%+v %v", a.Review, a.ApproverIDs)
	}
}

func TestSweepEscalatesUndecidedReviews(t *testing.T) {
	r := setupReview(t)
	ctx := context.Background()
	a := r.request(t, "carol", routineFacts)
	r.svc.SweepReviews(ctx, time.Hour)
	if got, _ := r.s.GetApproval(ctx, a.ID); got.Review.Status != store.ReviewReviewing {
		t.Fatal("swept too early")
	}
	r.svc.SweepReviews(ctx, -time.Second)
	got, _ := r.s.GetApproval(ctx, a.ID)
	if got.Review.Status != store.ReviewEscalated || got.Review.Rule != policy.RuleNoReviewer || got.Review.BotID != r.bot.ID {
		t.Fatalf("%+v", got.Review)
	}
	if _, err := r.svc.BotDecide(ctx, r.bot, BotVerdict{ApprovalID: a.ID, Approve: true, Reasons: "late"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("a late verdict: %v", err)
	}
}

func TestReviewNeedsAReverser(t *testing.T) {
	r := setupReview(t)
	_, err := r.svc.RequestReview(context.Background(), ReviewRequest{Kind: policy.ConnectorDeploy, CrewID: r.crew, RequesterID: "carol", Agent: "a"})
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("a kind nothing can reverse: %v", err)
	}
}

// Review C1: while the reviewer bot looks, nobody decides, and nobody can
// be handed the request to decide past the bot, not even an org approver.
func TestNobodyDecidesPastTheReviewer(t *testing.T) {
	r := setupReview(t)
	ctx := context.Background()
	a := r.request(t, "carol", routineFacts)
	if a.Review.Status != store.ReviewReviewing {
		t.Fatalf("%+v", a.Review)
	}
	if _, err := r.svc.Reassign(ctx, carol, a.ID, "alice", ""); !errors.Is(err, ErrConflict) {
		t.Fatalf("the requester must not reassign past the bot: %v", err)
	}
	// Even with a name forced onto the row, nobody decides while it reviews.
	forced, err := r.s.Reassign(ctx, a.ID, "bob")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []identity.Caller{alice, {ID: "bob"}, {ID: "dave"}} {
		if ViewFor(c, forced).CallerMayDecide {
			t.Fatalf("%s may not decide while the bot reviews", c.ID)
		}
		if _, err := r.svc.Decide(ctx, c, Decision{ApprovalID: a.ID, Approved: true}); !errors.Is(err, ErrConflict) {
			t.Fatalf("%s decided past the bot: %v", c.ID, err)
		}
	}
	list, _ := r.s.ListPendingForDecider(ctx, "bob", nil, store.Page{})
	if len(list) != 0 {
		t.Fatal("a request the bot reviews is on nobody's list")
	}
	if len(r.effect.applied) != 0 {
		t.Fatal("nothing may be applied")
	}
	// Once the bot escalates, a maintainer decides as before.
	esc, err := r.svc.BotDecide(ctx, r.bot, BotVerdict{ApprovalID: a.ID, Reasons: "Not sure."})
	if err != nil {
		t.Fatal(err)
	}
	if !ViewFor(identity.Caller{ID: "dave"}, esc).CallerMayDecide {
		t.Fatal("a maintainer named by the escalation decides")
	}
	if _, err := r.svc.Decide(ctx, identity.Caller{ID: "dave"}, Decision{ApprovalID: a.ID, Approved: true}); err != nil {
		t.Fatal(err)
	}
}

// Review A9a: a reviewer that runs as the requester never reviews their
// request, whatever the Reviewers implementation checked.
func TestReviewerRunningAsRequesterEscalates(t *testing.T) {
	r := setupReview(t)
	ctx := context.Background()
	r.rev.bot.OwnerID = "carol"
	a := r.request(t, "carol", routineFacts)
	if a.Review.Status != store.ReviewEscalated || a.Review.BotID != "" {
		t.Fatalf("a reviewer that runs as the requester must not review: %+v", a.Review)
	}
	if _, err := r.svc.BotDecide(ctx, r.bot, BotVerdict{ApprovalID: a.ID, Approve: true, Reasons: "fine"}); err == nil {
		t.Fatal("the bot must not decide an escalated request")
	}
	if _, err := r.svc.Decide(ctx, identity.Caller{ID: "dave"}, Decision{ApprovalID: a.ID, Approved: true}); err != nil {
		t.Fatal(err)
	}
}

// Review A9a: a review whose reviewer's owner was never recorded (or is the
// requester) is never approved by the bot; it goes to a maintainer.
func TestBotWithUncheckedOwnerCannotApprove(t *testing.T) {
	r := setupReview(t)
	ctx := context.Background()
	r.approveFirstSource(t)
	r.rev.bot.OwnerID = ""
	a := r.request(t, "carol", routineFacts)
	if a.Review.Status != store.ReviewReviewing {
		t.Fatalf("%+v", a.Review)
	}
	got, err := r.svc.BotDecide(ctx, r.bot, BotVerdict{ApprovalID: a.ID, Approve: true, Reasons: "Routine."})
	if !errors.Is(err, ErrPermission) || got.Review.Status != store.ReviewEscalated || got.State != store.ApprovalPending {
		t.Fatalf("the bot must not approve; the request must go to a maintainer: %v %+v", err, got.Review)
	}
	if slices.Contains(r.effect.applied, a.ID) {
		t.Fatal("nothing may be applied")
	}
}

// Review M18: whoever steered the session never reverses the bot's approval.
func TestSteererCannotReverse(t *testing.T) {
	r := setupReview(t)
	ctx := context.Background()
	r.approveFirstSource(t)
	a, err := r.svc.RequestReview(ctx, ReviewRequest{Kind: policy.WorkflowPublish, CrewID: r.crew, RequesterID: "carol",
		ActorID: "carol", Agent: "workbench/concierge", SessionID: "sess-steered", Hint: "Publish",
		Call: hitl.Tool{Name: "workflow_publish"}, Facts: routineFacts})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.s.RecordSteer(ctx, "sess-steered", "dave"); err != nil {
		t.Fatal(err)
	}
	got, err := r.svc.BotDecide(ctx, r.bot, BotVerdict{ApprovalID: a.ID, Approve: true, Reasons: "Routine."})
	if err != nil {
		t.Fatal(err)
	}
	if r.svc.MayReverse(ctx, identity.Caller{ID: "dave"}, got) || !r.svc.MayReverse(ctx, identity.Caller{ID: "bob"}, got) {
		t.Fatal("dave steered, so only bob may reverse")
	}
	if _, err := r.svc.Reverse(ctx, identity.Caller{ID: "dave"}, a.ID, "no"); !errors.Is(err, ErrPermission) {
		t.Fatalf("a steerer reversed: %v", err)
	}
}
