package ledger

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// storeBots resolves a crew's bots from the store, as bot.Service does.
type storeBots struct{ s *store.Store }

func (b storeBots) Agent(ctx context.Context, crewID, name string) (string, error) {
	bot, err := b.s.FindBot(ctx, crewID, name)
	if err != nil {
		return "", err
	}
	if bot.Status != store.BotActive {
		return "", errors.New(name + " is " + bot.Status)
	}
	return bot.AgentRef, nil
}

type posted struct {
	mu     sync.Mutex
	bodies []string
	items  []string
}

func (p *posted) post(_ context.Context, item store.WorkItem, bot, requester, body string) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.bodies, p.items = append(p.bodies, body), append(p.items, item.ID)
	return "note_1", nil
}

func (p *posted) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.bodies)
}

func panelSetup(t *testing.T, checker string) (*Conductor, *fakeSessions, *posted, store.Crew, store.WorkItem) {
	t.Helper()
	c, f, _ := newConductor(t)
	ctx := context.Background()
	crew, err := c.Store.CreateCrew(ctx, store.Crew{Slug: "apps", Name: "Apps", Namespace: "crew-apps", CreatedBy: "pat"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range []store.Bot{
		{Name: PanelBot, DisplayName: "Review panel (Gemini)", Model: "gemini-4-neon"},
		{Name: PanelBotOSS, DisplayName: "Review panel (gpt-oss)", Model: "gpt-oss-120b"},
		{Name: "review-panel-claude", DisplayName: "Review panel (Claude)", Model: "claude-sonnet-5-5"},
	} {
		b.CrewID, b.Goal, b.AgentRef, b.Status, b.OwnerID = crew.ID, "review", "crew-apps/"+b.Name, store.BotActive, "pat"
		if _, err := c.Store.CreateBot(ctx, b); err != nil {
			t.Fatal(err)
		}
	}
	mr, _, err := c.Store.ReceiveWorkItem(ctx, store.WorkItem{Source: "gitlab", Kind: "merge_request", State: "open", ExternalID: "g/s!3",
		DedupeKey: "gitlab:mr:7:3:open", ThreadKey: "gitlab:mr:7:3", Title: "Fix the date", Project: "g/s", CrewID: crew.ID,
		ReplyTo: map[string]string{"project": "7", "mergeRequest": "3"}, ReceivedAt: time.Now()}, nil)
	if err != nil {
		t.Fatal(err)
	}
	p := &posted{}
	c.Bots = storeBots{c.Store}
	c.Panel = &Panel{Checker: checker, DefaultModel: "gemini-3.8-flash", Post: p.post}
	return c, f, p, crew, mr
}

func panelTasks(t *testing.T, c *Conductor, goalID string) map[string]store.WorkTask {
	t.Helper()
	tasks, err := c.Store.ListTasks(context.Background(), goalID)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]store.WorkTask{}
	for _, task := range tasks {
		out[task.Assignee] = task
	}
	return out
}

func findings(fs ...map[string]any) map[string]any {
	list := make([]any, len(fs))
	for i, f := range fs {
		list[i] = f
	}
	return map[string]any{"findings": list}
}

// The panel's comment waits for both reviews, then lists what both raised
// and, as disagreements, what only one did, naming the reviewers.
func TestReviewPanelCommentWaitsForBothReviews(t *testing.T) {
	c, f, out, crew, mr := panelSetup(t, "")
	ctx := context.Background()
	offer, err := c.ReviewPanelOffer(ctx, crew.ID)
	if err != nil || offer.Unavailable != "" || len(offer.Seats) != 2 || offer.EstimateMicros != 2*DefaultPassCostMicros {
		t.Fatalf("offer %+v, %v", offer, err)
	}
	p, err := c.RequestReviewPanel(ctx, Actor{ID: "dana"}, PanelRequest{CrewID: crew.ID, RequesterID: "dana", Item: mr, Via: store.PanelViaWorkbench})
	if err != nil {
		t.Fatal(err)
	}
	if p.Status != store.PanelRunning || len(f.started) != 2 {
		t.Fatalf("panel %+v; %d sessions started", p, len(f.started))
	}
	if f.agents[0] == f.agents[1] || f.as[0] != "dana" {
		t.Fatalf("both reviews on %v as %v", f.agents, f.as)
	}
	if !strings.Contains(f.started[0].Parts[0].Text, "g/s!3") || !strings.Contains(f.started[0].Parts[0].Text, "Do not comment") {
		t.Fatalf("brief: %s", f.started[0].Parts[0].Text)
	}
	// Asking again while it runs is refused.
	if _, err := c.RequestReviewPanel(ctx, Actor{ID: "dana"}, PanelRequest{CrewID: crew.ID, RequesterID: "dana", Item: mr}); !errors.Is(err, ErrPanelRunning) {
		t.Fatalf("second request: %v", err)
	}

	tasks := panelTasks(t, c, p.GoalID)
	a, b := tasks[PanelBot], tasks[PanelBotOSS]
	if _, err := c.Report(ctx, session(a), Report{TaskID: a.ID, Outcome: "done", Summary: "1 must-fix", Details: findings(
		map[string]any{"severity": "must-fix", "file": "api/users.go", "line": 42, "title": "Trusts the user ID from the body", "fix": "use the caller"},
		map[string]any{"severity": "suggestion", "file": "README.md", "line": 1, "title": "Typo"},
	)}); err != nil {
		t.Fatal(err)
	}
	if got := panelTasks(t, c, p.GoalID)[PanelBot]; got.Status != store.TaskDone {
		t.Fatalf("a reported review is done without a sign-off: %s", got.Status)
	}
	if out.count() != 0 {
		t.Fatal("the comment was posted before the second review")
	}
	if g, _ := c.Store.GetGoal(ctx, p.GoalID); g.Status != store.GoalOpen {
		t.Fatalf("goal %s with a review outstanding", g.Status)
	}
	if _, err := c.Report(ctx, session(b), Report{TaskID: b.ID, Outcome: "done", Summary: "1 must-fix", Details: findings(
		map[string]any{"severity": "must-fix", "file": "./api/users.go", "line": 44, "title": "User ID not checked"},
	)}); err != nil {
		t.Fatal(err)
	}
	if out.count() != 1 || out.items[0] != mr.ID {
		t.Fatalf("%d comments on %v", out.count(), out.items)
	}
	body := out.bodies[0]
	for _, want := range []string{"**Review panel** on g/s!3", "1 findings every reviewer raised, 1 raised by one",
		"Review panel (Gemini) on gemini-4-neon", "Review panel (gpt-oss) on gpt-oss-120b",
		"### Raised by every reviewer", "`api/users.go:42`: Trusts the user ID from the body → use the caller (Review panel (Gemini), Review panel (gpt-oss))",
		"### Disagreements: raised by one reviewer", "`README.md:1`: Typo (Review panel (Gemini) only)", "never approves or merges"} {
		if !strings.Contains(body, want) {
			t.Errorf("comment lacks %q:\n%s", want, body)
		}
	}
	done, err := c.Store.ReviewPanelForGoal(ctx, p.GoalID)
	if err != nil || done.Status != store.PanelPosted || done.CommentRef != "note_1" || done.Comment != body {
		t.Fatalf("panel after posting: %+v, %v", done, err)
	}
	// It is over; a new request may start another.
	if _, err := c.RequestReviewPanel(ctx, Actor{ID: "dana"}, PanelRequest{CrewID: crew.ID, RequesterID: "dana", Item: mr}); err != nil {
		t.Fatalf("a request after the panel finished: %v", err)
	}
}

// A review that ends without reporting is tried again, not taken as
// "no findings"; a comment that asked twice gets one panel.
func TestReviewPanelRetriesASilentReviewAndAsksOncePerComment(t *testing.T) {
	c, f, out, crew, mr := panelSetup(t, "")
	ctx := context.Background()
	req := PanelRequest{CrewID: crew.ID, RequesterID: "dana", Item: mr, RequestItemID: "wi_comment", Via: store.PanelViaComment}
	p, err := c.RequestReviewPanel(ctx, Actor{ID: "system:ingest"}, req)
	if err != nil {
		t.Fatal(err)
	}
	again, err := c.RequestReviewPanel(ctx, Actor{ID: "system:ingest"}, req)
	if err != nil || again.ID != p.ID || len(f.started) != 2 {
		t.Fatalf("the same comment again: %+v, %v, %d sessions", again, err, len(f.started))
	}
	a := panelTasks(t, c, p.GoalID)[PanelBot]
	if _, err := c.sessionEnded(ctx, a, "TASK_STATE_COMPLETED"); err != nil {
		t.Fatal(err)
	}
	a = panelTasks(t, c, p.GoalID)[PanelBot]
	if a.Status != store.TaskRunning || a.Attempts != 2 || !strings.Contains(a.LastError, "without reporting") {
		t.Fatalf("silent review: %s, attempt %d, %q", a.Status, a.Attempts, a.LastError)
	}
	if out.count() != 0 {
		t.Fatal("posted after a silent review")
	}
}

// With a third family, its checker runs after both reviews, sees their
// findings, and decides what the comment confirms.
func TestReviewPanelCheckerConfirmsFindings(t *testing.T) {
	c, f, out, crew, mr := panelSetup(t, "review-panel-claude")
	ctx := context.Background()
	p, err := c.RequestReviewPanel(ctx, Actor{ID: "dana"}, PanelRequest{CrewID: crew.ID, RequesterID: "dana", Item: mr})
	if err != nil {
		t.Fatal(err)
	}
	tasks := panelTasks(t, c, p.GoalID)
	if tasks["review-panel-claude"].Status != store.TaskPending || len(f.started) != 2 {
		t.Fatalf("checker %s before the reviews; %d sessions", tasks["review-panel-claude"].Status, len(f.started))
	}
	for _, bot := range []string{PanelBot, PanelBotOSS} {
		task := tasks[bot]
		if _, err := c.Report(ctx, session(task), Report{TaskID: task.ID, Outcome: "done", Details: findings(
			map[string]any{"severity": "must-fix", "file": bot + ".go", "line": 1, "title": "Problem seen by " + bot},
		)}); err != nil {
			t.Fatal(err)
		}
	}
	if out.count() != 0 || len(f.started) != 3 {
		t.Fatalf("%d comments, %d sessions before the check", out.count(), len(f.started))
	}
	if msg := f.started[2].Parts[0].Text; !strings.Contains(msg, `"id": "A1"`) || !strings.Contains(msg, `"id": "B1"`) {
		t.Fatalf("the checker was not given the findings:\n%s", msg)
	}
	check := panelTasks(t, c, p.GoalID)["review-panel-claude"]
	if _, err := c.Report(ctx, session(check), Report{TaskID: check.ID, Outcome: "done", Details: map[string]any{
		"confirmed": []any{"A1"}, "dropped": []any{map[string]any{"id": "B1", "why": "the diff does not touch it"}}}}); err != nil {
		t.Fatal(err)
	}
	if out.count() != 1 {
		t.Fatalf("%d comments", out.count())
	}
	for _, want := range []string{"1 confirmed findings, 1 dropped by the checker", "### Confirmed by the checker", "Problem seen by review-panel (Review panel (Gemini))",
		"### Disagreements: dropped by the checker", "Review panel (gpt-oss); the diff does not touch it", "Review panel (Claude) on claude-sonnet-5-5"} {
		if !strings.Contains(out.bodies[0], want) {
			t.Errorf("comment lacks %q:\n%s", want, out.bodies[0])
		}
	}
}

// A crew without both panel bots, or with both on one family, cannot run it.
func TestReviewPanelOfferNeedsTwoFamilies(t *testing.T) {
	c, _, _, crew, mr := panelSetup(t, "")
	ctx := context.Background()
	oss, _ := c.Store.FindBot(ctx, crew.ID, PanelBotOSS)
	oss.Model = "gemini-4-hydrogen"
	if _, err := c.Store.UpdateBotDefinition(ctx, oss); err != nil {
		t.Fatal(err)
	}
	offer, err := c.ReviewPanelOffer(ctx, crew.ID)
	if err != nil || !strings.Contains(offer.Unavailable, "different model family") {
		t.Fatalf("same family: %+v, %v", offer, err)
	}
	if _, err := c.RequestReviewPanel(ctx, Actor{ID: "dana"}, PanelRequest{CrewID: crew.ID, RequesterID: "dana", Item: mr}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("request: %v", err)
	}
	other, _ := c.Store.CreateCrew(ctx, store.Crew{Slug: "other", Name: "Other", Namespace: "crew-other", CreatedBy: "pat"}, nil)
	if offer, _ := c.ReviewPanelOffer(ctx, other.ID); !strings.Contains(offer.Unavailable, "no review-panel or review-panel-oss bot") {
		t.Fatalf("no bots: %+v", offer)
	}
	if ModelFamily("gpt-oss-120b") != "gpt-oss" || ModelFamily("gemini-4-neon") != "gemini" || ModelFamily("claude-haiku-5-5") != "claude" {
		t.Fatal("families")
	}
}
