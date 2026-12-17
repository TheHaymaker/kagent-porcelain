package ingest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

const reviewRules = `
rules:
  - name: merge-request-review
    match: {source: gitlab, kind: merge_request, state: [open, reopen, update]}
    bot: mr-reviewer
    crew: platform
`

const botBranchName = "bot/implementer/21-next-meeting-date"

// reviewFixture is the live run of P1.28: Triage handed issue #21 to the
// Implementer, which opened a draft merge request from its own branch.
type reviewFixture struct {
	handoffFixture
	issueItem store.WorkItem // issue #21, held by the Implementer
	mr        store.WorkItem // the merge request's opening, with the MR reviewer
	t         *testing.T
	n         int
}

func newReviewFixture(t *testing.T) *reviewFixture {
	t.Helper()
	f := newHandoffFixture(t)
	ctx := context.Background()
	rv, err := f.s.CreateBot(ctx, store.Bot{Name: "mr-reviewer", DisplayName: "MR reviewer", CrewID: f.crew, Goal: "review",
		AgentRef: "crew-apps/mr-reviewer", Status: store.BotActive, OwnerID: "mallory", Handoff: true})
	if err != nil {
		t.Fatal(err)
	}
	f.bots["mr-reviewer"] = rv
	r, err := ParseRules([]byte(reviewRules))
	if err != nil {
		t.Fatal(err)
	}
	f.c.SetRules(r)
	issue := f.issue(t, 21, "open")
	held, err := f.c.Direct(ctx, f.as("triage", issue), issue.ID, Action{Kind: DirectHandoff, Bot: "implementer", Reason: "a small fix"})
	if err != nil {
		t.Fatal(err)
	}
	rf := &reviewFixture{handoffFixture: f, issueItem: held, t: t}
	rf.mr = rf.mrEvent("open", botBranchName)
	if rf.mr.Bot != "mr-reviewer" || rf.mr.CrewID != f.crew || rf.mr.Status != store.WorkStarted {
		t.Fatalf("the MR reviewer of the issue's crew reviews the bot's merge request: %+v", rf.mr)
	}
	return rf
}

// deliver parses a GitLab webhook body and handles it through the
// integration, returning the item it made.
func (f *reviewFixture) deliver(body string) store.WorkItem {
	f.t.Helper()
	ctx := context.Background()
	items, err := parseGitLab([]byte(body), time.Now())
	if err != nil || len(items) != 1 {
		f.t.Fatalf("parse: %v %v", items, err)
	}
	w := items[0]
	w.IntegrationID, w.IntegrationGeneration, w.Raw = f.ig.ID, 1, []byte(body)
	if err := f.c.Handle(ctx, w); err != nil {
		f.t.Fatal(err)
	}
	it, err := f.s.ListWorkItems(ctx, store.WorkItemFilter{IntegrationID: f.ig.ID}, store.Page{Size: 1})
	if err != nil || len(it) != 1 || it[0].DedupeKey != w.DedupeKey {
		f.t.Fatalf("%v %v", it, err)
	}
	return it[0]
}

func (f *reviewFixture) mrEvent(action, branch string) store.WorkItem {
	f.t.Helper()
	f.n++
	return f.deliver(fmt.Sprintf(`{"object_kind":"merge_request","user":{"username":"workbench-bot"},
"project":{"id":7,"path_with_namespace":"g/sample"},
"object_attributes":{"iid":1,"title":"Draft: next meeting date","action":%q,"source_branch":%q,"target_branch":"main",
"updated_at":"2026-12-12 10:00:%02d UTC","last_commit":{"id":"c%d"}}}`, action, branch, f.n, f.n))
}

func (f *reviewFixture) comment(user, branch, note string) store.WorkItem {
	f.t.Helper()
	f.n++
	return f.deliver(noteEvent(int64(100+f.n), user, branch, note))
}

func noteEvent(id int64, user, branch, note string) string {
	return fmt.Sprintf(`{"object_kind":"note","event_type":"note","user":{"username":%q,"name":"Someone"},
"project":{"id":7,"path_with_namespace":"g/sample"},
"object_attributes":{"id":%d,"note":%q,"noteable_type":"MergeRequest","system":false,
"url":"https://gitlab.example/g/sample/-/merge_requests/1#note_%d"},
"merge_request":{"iid":1,"title":"Draft: next meeting date","url":"https://gitlab.example/g/sample/-/merge_requests/1",
"source_branch":%q,"target_branch":"main"}}`, user, id, note, id, branch)
}

func (f *reviewFixture) reviewer(rec store.WorkItem) Actor { return f.as("mr-reviewer", rec) }

func TestParseGitLabNote(t *testing.T) {
	now := time.Now()
	items, err := parseGitLab([]byte(noteEvent(55, "brett", botBranchName, "Please handle the year boundary.")), now)
	if err != nil || len(items) != 1 {
		t.Fatalf("%v %v", items, err)
	}
	w := items[0]
	if w.Kind != KindComment || w.State != StateComment || w.DedupeKey != "gitlab:note:7:55" || w.ThreadKey != "gitlab:mr:7:1" ||
		w.ExternalID != "g/sample!1#note_55" || w.Reporter != "brett" || w.Project != "g/sample" || !w.ReceivedAt.Equal(now) ||
		w.ReplyTo["project"] != "7" || w.ReplyTo["mergeRequest"] != "1" || w.ReplyTo[ReplyOriginIssue] != "21" ||
		w.ReplyTo[ReplyBranchBot] != "implementer" || len(w.Links) != 2 ||
		!strings.HasPrefix(w.Body, botBranchName+" → main") || !strings.Contains(w.Body, "Please handle the year boundary.") ||
		!strings.Contains(w.Title, "!1") {
		t.Fatalf("%+v", w)
	}
	// A stored comment still names its branch in its text.
	rec := w.record()
	delete(rec.ReplyTo, ReplyOriginIssue)
	delete(rec.ReplyTo, ReplyBranchBot)
	if bot, iid := botBranchOf(rec); bot != "implementer" || iid != 21 {
		t.Fatalf("from the text: %s %d", bot, iid)
	}

	// Workbench's own comments, by either footer.
	for _, note := range []string{
		"**MR reviewer:** changes requested\n\n<sub>Posted via Workbench for bot:mr-reviewer.</sub>",
		"**MR reviewer:** changes requested\r\n\r\n<sub>Posted via Workbench for alice.</sub>\r\n",
		"Handed back.\n\n---\n_Posted by Workbench bot mr-reviewer (crew apps), acting on its own. No person directed this._",
		// P1.30's footers: gitlab-mcp's and write-back's name the bot and crew.
		"**MR reviewer:** no blocking findings\n\n<sub>Posted via Workbench by mr-reviewer for crew e2e, directed by brett.</sub>",
		"Fixed.\n\n<sub>Posted via Workbench for crew e2e.</sub>",
		"Fixed.\n\n<sub>Posted via Workbench.</sub>",
		"Handed back.\n\n---\n_Posted via Workbench by mr-reviewer for crew apps, acting on its own. No person directed this._",
	} {
		items, err := parseGitLab([]byte(noteEvent(56, "workbench-bot", botBranchName, note)), now)
		if err != nil || len(items) != 1 || items[0].State != StateWorkbenchComment {
			t.Errorf("%q: %+v %v", note, items, err)
		}
	}
	// A person quoting a bot, or writing after its footer, is a person.
	for _, note := range []string{
		"> <sub>Posted via Workbench for bot:mr-reviewer.</sub>",
		"<sub>Posted via Workbench for bot:x.</sub>\n\nI disagree with this.",
		"Was this posted via Workbench?",
	} {
		if PostedByWorkbench(note) {
			t.Errorf("%q is a person's", note)
		}
	}

	// Not work: comments elsewhere, system notes.
	for name, body := range map[string]string{
		"issue comment":  `{"object_kind":"note","object_attributes":{"id":1,"note":"x","noteable_type":"Issue"},"issue":{"iid":3},"project":{"id":7}}`,
		"commit comment": `{"object_kind":"note","object_attributes":{"id":1,"note":"x","noteable_type":"Commit"},"project":{"id":7}}`,
		"system note":    `{"object_kind":"note","object_attributes":{"id":1,"note":"added 1 commit","noteable_type":"MergeRequest","system":true},"merge_request":{"iid":1},"project":{"id":7}}`,
	} {
		if _, err := parseGitLab([]byte(body), now); !errors.Is(err, errIgnored) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := parseGitLab([]byte(`{"object_kind":"note","object_attributes":{"id":1,"noteable_type":"MergeRequest"},"project":{"id":7}}`), now); err == nil ||
		errors.Is(err, errIgnored) {
		t.Errorf("a merge request comment without its merge request is malformed: %v", err)
	}
}

// A person's comment on a bot's own merge request wakes that bot in the
// crew holding the issue, continuing its session on the issue.
func TestCommentOnBotBranchWakesTheBranchBot(t *testing.T) {
	f := newReviewFixture(t)
	got := f.comment("brett", botBranchName, "The date is off by one in December.")
	d := lastDecision(t, f.s, got.ID)
	if got.Bot != "implementer" || got.CrewID != f.crew || got.Status != store.WorkStarted || d.Code != CodeReviewComment ||
		d.Rule != store.RuleReviewRound+"1:"+store.ReviewComment || !strings.Contains(d.Reason, "brett commented") {
		t.Fatalf("the Implementer takes the comment: %+v %+v", got, d)
	}
	if r := f.st.last(); r.Bot != "implementer" || r.ResumeSessionID != f.issueItem.SessionID || got.SessionID != f.issueItem.SessionID {
		t.Fatalf("it continues its issue session %s: %+v %+v", f.issueItem.SessionID, r, got)
	}
	// A second comment before the branch changes is the same round, in the
	// same session.
	again := f.comment("brett", botBranchName, "And in the tests too.")
	if d := lastDecision(t, f.s, again.ID); again.SessionID != f.issueItem.SessionID || d.Rule != store.RuleReviewRound+"1:"+store.ReviewComment {
		t.Fatalf("same round: %+v %+v", again, d)
	}
	// The comment holds nothing: the Implementer's push goes to the
	// reviewer.
	if next := f.mrEvent("update", botBranchName); next.Bot != "mr-reviewer" || lastDecision(t, f.s, next.ID).Code != CodeBotBranch {
		t.Fatalf("the update goes to the MR reviewer: %+v", next)
	}

	// The branch's bot paused: the comment waits for a person in the crew.
	if _, err := f.s.SetBotStatus(context.Background(), f.bots["implementer"].ID, []string{store.BotActive}, store.BotPaused); err != nil {
		t.Fatal(err)
	}
	calls := len(f.st.calls)
	paused := f.comment("brett", botBranchName, "Ping.")
	if d := lastDecision(t, f.s, paused.ID); paused.Status != store.WorkUnrouted || paused.CrewID != f.crew || d.Code != CodeCommentNoBot ||
		!strings.Contains(d.Reason, "implementer is paused") || len(f.st.calls) != calls {
		t.Fatalf("waits for a person: %+v %+v", paused, d)
	}
}

// Comments Workbench or its bots posted wake no one, and comments on other
// branches never reach the MR reviewer.
func TestCommentsThatWakeNoOne(t *testing.T) {
	f := newReviewFixture(t)
	calls := len(f.st.calls)
	own := f.comment("workbench-bot", botBranchName, "**MR reviewer:** changes requested\n\n<sub>Posted via Workbench for bot:mr-reviewer.</sub>")
	d := lastDecision(t, f.s, own.ID)
	if own.Status != store.WorkIgnored || own.Bot != "" || d.Code != CodeCommentFromWorkbench || !strings.Contains(d.Reason, "Workbench's footer") {
		t.Fatalf("ignored with a reason: %+v %+v", own, d)
	}
	other := f.comment("brett", "feature/next-meeting", "Looks good.")
	d = lastDecision(t, f.s, other.ID)
	if other.Status != store.WorkIgnored || other.Bot != "" || d.Code != CodeCommentNotBotBranch || !strings.Contains(d.Reason, "not on a bot's own branch") {
		t.Fatalf("a comment on a person's branch goes to no one: %+v %+v", other, d)
	}
	// The thread was not handed to anyone: no Triage, no reviewer, no
	// default bot.
	if len(f.st.calls) != calls {
		t.Fatalf("nothing started: %+v", f.st.calls[calls:])
	}
	// A rule that routes every gitlab event does not catch comments either.
	r, err := ParseRules([]byte("rules:\n  - name: all\n    match: {source: gitlab}\n    bot: mr-reviewer\n    crew: apps\n"))
	if err != nil {
		t.Fatal(err)
	}
	f.c.SetRules(r)
	if again := f.comment("brett", "feature/next-meeting", "Another."); again.Bot != "" || again.Status != store.WorkIgnored {
		t.Fatalf("%+v", again)
	}
}

// The MR reviewer hands its review back to the Implementer, which resumes
// its issue session; the hand-back holds nothing, so the next update goes
// to the reviewer again. Two rounds, then a person.
func TestReviewerHandsBackTwiceThenAPerson(t *testing.T) {
	f := newReviewFixture(t)
	ctx := context.Background()
	mr := f.mr
	for round := 1; round <= 2; round++ {
		got, err := f.c.Direct(ctx, f.reviewer(mr), mr.ID, Action{Kind: DirectHandoff, Bot: "implementer", Reason: "two must-change points"})
		if err != nil {
			t.Fatalf("round %d: %v", round, err)
		}
		d := lastDecision(t, f.s, mr.ID)
		if got.Bot != "implementer" || got.Status != store.WorkStarted || got.SessionID != f.issueItem.SessionID || d.Code != CodeHandBack ||
			d.Rule != fmt.Sprintf("%s%d:%smr-reviewer", store.RuleReviewRound, round, store.ReviewHandBack) || d.Reason != "two must-change points" {
			t.Fatalf("round %d: the Implementer resumes its issue session: %+v %+v", round, got, d)
		}
		if r := f.st.last(); r.Bot != "implementer" || r.ResumeSessionID != f.issueItem.SessionID {
			t.Fatalf("round %d: %+v", round, r)
		}
		// One hop: the reviewer's item is the Implementer's now, and the
		// same item cannot be handed back again.
		if handed, err := f.s.WorkItemHandedOff(ctx, mr.ID); err != nil || !handed {
			t.Fatalf("round %d: the hand-back counts as the item's hop: %v %v", round, handed, err)
		}
		// The Implementer pushes its fix: the MR reviewer reviews it.
		mr = f.mrEvent("update", botBranchName)
		if mr.Bot != "mr-reviewer" || mr.Status != store.WorkStarted || lastDecision(t, f.s, mr.ID).Code != CodeBotBranch {
			t.Fatalf("round %d: the update goes back to the reviewer: %+v %+v", round, mr, lastDecision(t, f.s, mr.ID))
		}
	}
	if len(f.posts.Posts) != 1 {
		t.Fatalf("a hand-back posts nothing (only Triage's handoff did): %+v", f.posts.Posts)
	}

	// The third round is left for a person.
	notes := len(f.note.n)
	_, err := f.c.Direct(ctx, f.reviewer(mr), mr.ID, Action{Kind: DirectHandoff, Bot: "implementer", Reason: "still wrong"})
	if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), ReviewLimitReason) {
		t.Fatalf("the third round is refused: %v", err)
	}
	got, _ := f.s.GetWorkItem(ctx, mr.ID)
	d := lastDecision(t, f.s, mr.ID)
	if got.Status != store.WorkUnrouted || got.Bot != "" || got.CrewID != f.crew || d.Code != CodeReviewLimit ||
		!strings.HasPrefix(d.Reason, ReviewLimitReason) || len(f.note.n) != notes+1 || !slices.Contains(f.note.to, "mallory") ||
		!slices.Contains(f.rec.Types(), ItemLeftForPerson) {
		t.Fatalf("left for a person: %+v %+v", got, d)
	}

	// A person's comment now would be a third round as well.
	late := f.comment("brett", botBranchName, "Fix it please.")
	if d := lastDecision(t, f.s, late.ID); late.Status != store.WorkUnrouted || late.Bot != "" || d.Code != CodeReviewLimit {
		t.Fatalf("a comment past the limit waits too: %+v %+v", late, d)
	}
}

// Rounds count whichever way they start: comments and hand-backs share the
// limit.
func TestCommentRoundsShareTheLimit(t *testing.T) {
	f := newReviewFixture(t)
	ctx := context.Background()
	// Round 1: a person's comment.
	if c := f.comment("brett", botBranchName, "Off by one."); c.Bot != "implementer" {
		t.Fatalf("%+v", c)
	}
	// Round 2: the push, reviewed and handed back.
	mr := f.mrEvent("update", botBranchName)
	if _, err := f.c.Direct(ctx, f.reviewer(mr), mr.ID, Action{Kind: DirectHandoff, Bot: "implementer", Reason: "a test is missing"}); err != nil {
		t.Fatal(err)
	}
	if d := lastDecision(t, f.s, mr.ID); d.Rule != store.RuleReviewRound+"2:"+store.ReviewHandBack+"mr-reviewer" {
		t.Fatalf("%+v", d)
	}
	// A comment in the same round still reaches the Implementer.
	if c := f.comment("brett", botBranchName, "And mind the time zone."); c.Bot != "implementer" || c.SessionID != f.issueItem.SessionID {
		t.Fatalf("%+v", c)
	}
	// Round 3, after the next push: a person.
	f.mrEvent("update", botBranchName)
	c := f.comment("brett", botBranchName, "Still broken.")
	d := lastDecision(t, f.s, c.ID)
	if c.Status != store.WorkUnrouted || c.CrewID != f.crew || d.Code != CodeReviewLimit || d.Rule != RuleReviewLimit+"implementer" ||
		!strings.HasPrefix(d.Reason, ReviewLimitReason) {
		t.Fatalf("the third round is left for a person: %+v %+v", c, d)
	}
	ev := f.rec.Events[slices.Index(f.rec.Types(), ItemLeftForPerson)]
	if ev.Detail["code"] != CodeReviewLimit || len(f.note.n) == 0 {
		t.Fatalf("audited and maintainers told: %+v", ev)
	}
}

// A reviewer's run that ends without a hand-back (no blocking findings)
// leaves the merge request alone.
func TestReviewerRunEndsWithoutHandBack(t *testing.T) {
	f := newReviewFixture(t)
	ctx := context.Background()
	rv := f.bots["mr-reviewer"]
	if err := f.c.RunFinished(ctx, ActingBot{ID: rv.ID, Name: rv.Name, CrewID: rv.CrewID, OwnerID: rv.OwnerID, Handoff: true},
		f.mr.SessionID, store.RunSucceeded); err != nil {
		t.Fatal(err)
	}
	if got, _ := f.s.GetWorkItem(ctx, f.mr.ID); got.Status != store.WorkStarted || got.Bot != "mr-reviewer" {
		t.Fatalf("no blocking findings: the merge request stays as it is: %+v", got)
	}
}

func (f *reviewFixture) mrEventAt(action, sha string) store.WorkItem {
	f.t.Helper()
	f.n++
	return f.deliver(fmt.Sprintf(`{"object_kind":"merge_request","user":{"username":"workbench-bot"},
"project":{"id":7,"path_with_namespace":"g/sample"},
"object_attributes":{"iid":1,"title":"Draft: next meeting date","action":%q,"source_branch":%q,"target_branch":"main",
"updated_at":"2026-12-12 17:52:%02d UTC","last_commit":{"id":%q}}}`, action, botBranchName, f.n, sha))
}

// The live run of P1.30: an update to MR !1 with no new commit started a
// pointless re-review. Now the event is ignored, saying why, and no run
// starts; an opening, a reopening or a new commit is still reviewed, and
// a skipped event is no review/fix round.
func TestNoReReviewWithoutNewCommits(t *testing.T) {
	f := newReviewFixture(t)
	ctx := context.Background()
	head := f.mr.ReplyTo[store.ReplyHeadSHA]
	if head != "c1" {
		t.Fatalf("the head commit is kept on the item: %+v", f.mr.ReplyTo)
	}
	calls := len(f.st.calls)

	same := f.mrEventAt("update", head)
	d := lastDecision(t, f.s, same.ID)
	if same.Status != store.WorkIgnored || same.Bot != "" || same.CrewID != f.crew || d.Code != CodeNoNewCommits ||
		d.Reason != "no new commits since the last review (c1)" || d.Rule != RuleNoNewCommits+"bot-branch:merge-request-review" ||
		len(f.st.calls) != calls {
		t.Fatalf("ignored, nothing started: %+v %+v %d", same, d, len(f.st.calls)-calls)
	}

	// A long SHA is shown short.
	long := "2c3a18e8aa11bb22cc33dd44ee55ff6677889900"
	if pushed := f.mrEventAt("update", long); pushed.Status != store.WorkStarted || pushed.Bot != "mr-reviewer" {
		t.Fatalf("a new commit is reviewed: %+v", pushed)
	}
	if again := f.mrEventAt("update", long); lastDecision(t, f.s, again.ID).Reason != "no new commits since the last review (2c3a18e8)" {
		t.Fatalf("%+v", lastDecision(t, f.s, again.ID))
	}

	// Reopening is always reviewed, whatever the commit.
	if re := f.mrEventAt("reopen", long); re.Status != store.WorkStarted || re.Bot != "mr-reviewer" {
		t.Fatalf("a reopen is reviewed: %+v", re)
	}

	// A skipped update is not a change: a person's two comments around it
	// are one review/fix round.
	if c := f.comment("brett", botBranchName, "Off by one in December."); c.Bot != "implementer" ||
		lastDecision(t, f.s, c.ID).Rule != store.RuleReviewRound+"1:"+store.ReviewComment {
		t.Fatalf("round 1: %+v %+v", c, lastDecision(t, f.s, c.ID))
	}
	if s := f.mrEventAt("update", long); s.Status != store.WorkIgnored {
		t.Fatalf("%+v", s)
	}
	if c := f.comment("brett", botBranchName, "And in the tests."); lastDecision(t, f.s, c.ID).Rule != store.RuleReviewRound+"1:"+store.ReviewComment {
		t.Fatalf("still round 1: %+v", lastDecision(t, f.s, c.ID))
	}

	// The last review of that commit failed: it is reviewed again.
	rv := f.bots["mr-reviewer"]
	run, err := f.s.StartBotRun(ctx, store.BotRun{BotID: rv.ID, Trigger: store.RunWorkItem, TriggerRef: f.mr.ThreadKey, SessionID: f.mr.SessionID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.FinishBotRun(ctx, run.ID, store.RunFailed, "model error", time.Now()); err != nil {
		t.Fatal(err)
	}
	if retry := f.mrEventAt("update", long); retry.Status != store.WorkStarted || retry.Bot != "mr-reviewer" {
		t.Fatalf("a failed review is not a review: %+v %+v", retry, lastDecision(t, f.s, retry.ID))
	}
}
