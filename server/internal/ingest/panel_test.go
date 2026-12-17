package ingest

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/thehaymaker/kagent-porcelain/server/internal/ledger"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

type fakePanel struct {
	mu       sync.Mutex
	requests []ledger.PanelRequest
	offer    ledger.PanelOffer
}

func (p *fakePanel) ReviewPanelOffer(context.Context, string) (ledger.PanelOffer, error) {
	return p.offer, nil
}

func (p *fakePanel) RequestReviewPanel(_ context.Context, _ ledger.Actor, req ledger.PanelRequest) (store.ReviewPanel, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.requests = append(p.requests, req)
	return store.ReviewPanel{ID: "panel_1", GoalID: "goal_1", Status: store.PanelRunning}, nil
}

type fakeMembers map[string]bool

func (m fakeMembers) IsMember(_ context.Context, _, personID string) bool { return m[personID] }

// fakeAuthors answers who GitLab says wrote a comment: writers maps a note
// ID to its real author, emails a username to its public email. With
// noToken, the integration has no GitLab token to ask with.
type fakeAuthors struct {
	writers map[string]string
	emails  map[string]string
	noToken bool
	err     error
}

func (a *fakeAuthors) GitLabCommentAuthor(_ context.Context, _, mergeRequest, note string) (CommentAuthor, bool, error) {
	if a.err != nil || a.noToken {
		return CommentAuthor{}, !a.noToken, a.err
	}
	if mergeRequest != "1" {
		return CommentAuthor{}, true, errors.New("no such merge request")
	}
	u := a.writers[note]
	return CommentAuthor{Username: u, PublicEmail: a.emails[u]}, true, nil
}

// ask delivers a comment that writer really wrote on GitLab while the
// webhook body says user did (the same person unless forged).
func ask(f *reviewFixture, authors *fakeAuthors, user, writer, note string) store.WorkItem {
	f.t.Helper()
	authors.writers[strconv.Itoa(100+f.n+1)] = writer
	return f.comment(user, botBranchName, note)
}

func panelFixture(t *testing.T) (*reviewFixture, *fakePanel, *fakeAuthors) {
	f := newReviewFixture(t)
	ctx := context.Background()
	for _, p := range []store.Person{{ID: "p-dana", Email: "dana@example.com", DisplayName: "Dana"}, {ID: "p-eve", Email: "eve@example.com"}} {
		if err := f.s.UpsertPerson(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	panel := &fakePanel{offer: ledger.PanelOffer{Seats: []ledger.PanelSeat{{Bot: ledger.PanelBot}, {Bot: ledger.PanelBotOSS}}, EstimateMicros: 300_000}}
	authors := &fakeAuthors{writers: map[string]string{}, emails: map[string]string{"dana": "dana@example.com", "eve": "eve@example.com"}}
	f.c.Panel, f.c.Members, f.c.Authors = panel, fakeMembers{"p-dana": true}, authors
	return f, panel, authors
}

func TestIsReviewPanelCommand(t *testing.T) {
	for note, want := range map[string]bool{"/review-panel": true, "  /Review-Panel please\nthanks": true, "please /review-panel": false,
		"/review-panelist": false, "": false} {
		if IsReviewPanelCommand(note) != want {
			t.Errorf("%q: want %v", note, want)
		}
	}
}

// An opened or updated merge request never starts the Review panel: only a
// crew member's /review-panel comment does, on the merge request's item.
func TestReviewPanelOnlyOnAMembersRequest(t *testing.T) {
	f, panel, authors := panelFixture(t)
	f.mrEvent("update", botBranchName)
	if len(panel.requests) != 0 {
		t.Fatalf("a merge request event asked the panel: %+v", panel.requests)
	}
	asked := ask(f, authors, "dana", "dana", "/review-panel")
	d := lastDecision(t, f.s, asked.ID)
	if asked.Status != store.WorkStarted || d.Code != CodePanelRequest || d.Rule != RulePanel || asked.CrewID != f.crew || asked.Bot != ledger.PanelBot {
		t.Fatalf("a member's request: %+v, decision %+v", asked, d)
	}
	if len(panel.requests) != 1 {
		t.Fatalf("%d requests", len(panel.requests))
	}
	r := panel.requests[0]
	if r.RequesterID != "p-dana" || r.CrewID != f.crew || r.RequestItemID != asked.ID || r.Via != store.PanelViaComment ||
		r.Item.Kind != KindMergeRequest || r.Item.ThreadKey != asked.ThreadKey {
		t.Fatalf("request %+v", r)
	}
	// A plain comment still goes to the branch's bot, not the panel.
	plain := f.comment("dana", botBranchName, "Please handle the year boundary.")
	if plain.Bot != "implementer" || len(panel.requests) != 1 {
		t.Fatalf("a plain comment: %+v, %d requests", plain, len(panel.requests))
	}
}

// Someone outside the crew, or a GitLab user Workbench cannot place, is
// ignored with the reason, and nothing is spent.
func TestReviewPanelIgnoresNonMembers(t *testing.T) {
	f, panel, authors := panelFixture(t)
	for _, user := range []string{"eve", "stranger"} {
		got := ask(f, authors, user, user, "/review-panel")
		d := lastDecision(t, f.s, got.ID)
		if got.Status != store.WorkIgnored || d.Code != CodePanelNotMember || d.Reason == "" {
			t.Fatalf("%s: %+v, decision %+v", user, got, d)
		}
	}
	if len(panel.requests) != 0 {
		t.Fatalf("non-members asked the panel: %+v", panel.requests)
	}
	// A member's request the crew cannot run waits for a person, saying why.
	panel.offer.Unavailable = "this crew has no review-panel-oss bot"
	got := ask(f, authors, "dana", "dana", "/review-panel")
	if d := lastDecision(t, f.s, got.ID); got.Status != store.WorkUnrouted || d.Code != CodePanelUnavailable || len(panel.requests) != 0 {
		t.Fatalf("unavailable: %+v, %+v", got, d)
	}
}

// A /review-panel comment that came through an integration counts only for
// whoever GitLab itself says wrote it, matched by exact public email: a
// webhook body naming a member, or a GitLab username that looks like a
// member's email, is not enough (review N1).
func TestReviewPanelAskerIsWhoGitLabSays(t *testing.T) {
	f, panel, authors := panelFixture(t)
	notMember := func(got store.WorkItem, want string) {
		t.Helper()
		d := lastDecision(t, f.s, got.ID)
		if got.Status != store.WorkIgnored || d.Code != CodePanelNotMember || !strings.Contains(d.Reason, want) {
			t.Fatalf("%+v, decision %+v", got, d)
		}
	}
	// The body says dana; GitLab says eve wrote it.
	notMember(ask(f, authors, "dana", "eve", "/review-panel"), "GitLab says @eve wrote that comment, not @dana")
	// A GitLab user named dana whose public email is not Dana's.
	authors.emails["dana"] = "dana@elsewhere.example"
	notMember(ask(f, authors, "dana", "dana", "/review-panel"), "knows no person")
	authors.emails["dana"] = ""
	notMember(ask(f, authors, "dana", "dana", "/review-panel"), "knows no person")
	authors.emails["dana"] = "dana@example.com"
	// No token to ask with, or GitLab cannot be asked: nobody is trusted.
	authors.noToken = true
	notMember(ask(f, authors, "dana", "dana", "/review-panel"), "no GitLab token")
	authors.noToken, authors.err = false, errors.New("gitlab down")
	notMember(ask(f, authors, "dana", "dana", "/review-panel"), "could not ask GitLab")
	authors.err = nil
	f.c.Authors = nil
	notMember(ask(f, authors, "dana", "dana", "/review-panel"), "cannot ask GitLab")
	if len(panel.requests) != 0 {
		t.Fatalf("the panel was asked: %+v", panel.requests)
	}
	// With GitLab's word, Dana's request starts the panel.
	f.c.Authors = authors
	if got := ask(f, authors, "dana", "dana", "/review-panel"); got.Status != store.WorkStarted || len(panel.requests) != 1 {
		t.Fatalf("dana's own request: %+v", got)
	}
}
