package ingest

import (
	"context"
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

func panelFixture(t *testing.T) (*reviewFixture, *fakePanel) {
	f := newReviewFixture(t)
	ctx := context.Background()
	for _, p := range []store.Person{{ID: "p-dana", Email: "dana@example.com", DisplayName: "Dana"}, {ID: "p-eve", Email: "eve@example.com"}} {
		if err := f.s.UpsertPerson(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	panel := &fakePanel{offer: ledger.PanelOffer{Seats: []ledger.PanelSeat{{Bot: ledger.PanelBot}, {Bot: ledger.PanelBotOSS}}, EstimateMicros: 300_000}}
	f.c.Panel, f.c.Members = panel, fakeMembers{"p-dana": true}
	return f, panel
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
	f, panel := panelFixture(t)
	f.mrEvent("update", botBranchName)
	if len(panel.requests) != 0 {
		t.Fatalf("a merge request event asked the panel: %+v", panel.requests)
	}
	asked := f.comment("dana", botBranchName, "/review-panel")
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
	f, panel := panelFixture(t)
	for _, user := range []string{"eve", "stranger"} {
		got := f.comment(user, botBranchName, "/review-panel")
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
	got := f.comment("dana", botBranchName, "/review-panel")
	if d := lastDecision(t, f.s, got.ID); got.Status != store.WorkUnrouted || d.Code != CodePanelUnavailable || len(panel.requests) != 0 {
		t.Fatalf("unavailable: %+v, %+v", got, d)
	}
}
