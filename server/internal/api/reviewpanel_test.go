package api

import (
	"context"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"

	wb "github.com/thehaymaker/kagent-porcelain/server/gen/workbench/v1"
	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/bot"
	"github.com/thehaymaker/kagent-porcelain/server/internal/crew"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/ledger"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// A crew member sees the Review panel's offer on a merge request, with its
// two reviewers and rough cost, and asks; an outsider of the crew cannot
// see the item, and a member of a crew without the panel's bots is told why.
func TestReviewPanelOnTheItemPage(t *testing.T) {
	srv, s, as := newServer(t)
	ctx := context.Background()
	crews := &crew.Service{Store: s, Audit: srv.Audit, Org: srv.Policy}
	srv.Crews, srv.WorkCrews = crews, crews
	cr, err := s.CreateCrew(ctx, store.Crew{Slug: "apps", Name: "Apps", Namespace: "crew-apps", CreatedBy: "pat"},
		[]store.CrewMember{{Kind: store.CrewMemberPerson, Subject: "alice", Role: store.CrewRoleMember}})
	if err != nil {
		t.Fatal(err)
	}
	bots := &bot.Service{Store: s, Audit: &audit.Memory{}}
	srv.Work = &ledger.Conductor{Store: s, Sessions: &workSessions{}, Bots: bots, Audit: &audit.Memory{}, Panel: &ledger.Panel{DefaultModel: "gemini-3.8-flash"}}
	mr, _, err := s.ReceiveWorkItem(ctx, store.WorkItem{Source: "gitlab", Kind: "merge_request", State: "open", ExternalID: "g/s!3", DedupeKey: "m3",
		ThreadKey: "gitlab:mr:7:3", CrewID: cr.ID, Title: "Fix it", Project: "g/s", ReceivedAt: time.Now(),
		ReplyTo: map[string]string{"project": "7", "mergeRequest": "3"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	issue, _, _ := s.ReceiveWorkItem(ctx, store.WorkItem{Source: "gitlab", Kind: "issue", ExternalID: "g/s#4", DedupeKey: "i4",
		ThreadKey: "gitlab:issue:7:4", CrewID: cr.ID, ReceivedAt: time.Now(), ReplyTo: map[string]string{"project": "7", "issue": "4"}}, nil)

	*as = identity.Caller{ID: "alice", Groups: []string{"requesters"}}
	got, err := srv.GetReviewPanel(ctx, &wb.GetReviewPanelRequest{WorkItemId: mr.ID})
	if err != nil || !got.Offer.Applies || got.Offer.CanAsk || !strings.Contains(got.Offer.Unavailable, "no review-panel or review-panel-oss bot") {
		t.Fatalf("without bots: %+v, %v", got, err)
	}
	if _, err := srv.AskReviewPanel(ctx, &wb.AskReviewPanelRequest{WorkItemId: mr.ID}); code(err) != codes.FailedPrecondition {
		t.Fatalf("ask without bots: %v", err)
	}
	if got, _ := srv.GetReviewPanel(ctx, &wb.GetReviewPanelRequest{WorkItemId: issue.ID}); got.Offer.Applies {
		t.Fatal("offered on an issue")
	}
	for _, b := range []store.Bot{{Name: ledger.PanelBot, DisplayName: "Review panel (Gemini)", Model: "gemini-4-neon"},
		{Name: ledger.PanelBotOSS, DisplayName: "Review panel (gpt-oss)", Model: "gpt-oss-120b"}} {
		b.CrewID, b.Goal, b.AgentRef, b.Status, b.OwnerID = cr.ID, "review", "crew-apps/"+b.Name, store.BotActive, "alice"
		if _, err := s.CreateBot(ctx, b); err != nil {
			t.Fatal(err)
		}
	}
	got, err = srv.GetReviewPanel(ctx, &wb.GetReviewPanelRequest{WorkItemId: mr.ID})
	if err != nil || !got.Offer.CanAsk || len(got.Offer.Seats) != 2 || got.Offer.Seats[1].Model != "gpt-oss-120b" ||
		got.Offer.EstimateMicros != 2*ledger.DefaultPassCostMicros || len(got.Runs) != 0 {
		t.Fatalf("offer: %+v, %v", got, err)
	}
	asked, err := srv.AskReviewPanel(ctx, &wb.AskReviewPanelRequest{WorkItemId: mr.ID})
	if err != nil || asked.Run.Status != store.PanelRunning || asked.Run.Via != store.PanelViaWorkbench || asked.Run.RequestedBy != "alice" {
		t.Fatalf("ask: %+v, %v", asked, err)
	}
	if _, err := srv.AskReviewPanel(ctx, &wb.AskReviewPanelRequest{WorkItemId: mr.ID}); code(err) != codes.FailedPrecondition {
		t.Fatalf("ask twice: %v", err)
	}
	got, _ = srv.GetReviewPanel(ctx, &wb.GetReviewPanelRequest{WorkItemId: mr.ID})
	if len(got.Runs) != 1 || got.Runs[0].Id != asked.Run.Id || len(got.Runs[0].Reviewers) != 2 {
		t.Fatalf("runs: %+v", got.Runs)
	}

	// Outside the crew: no item at all.
	*as = identity.Caller{ID: "carol", Groups: []string{"requesters"}}
	if _, err := srv.AskReviewPanel(ctx, &wb.AskReviewPanelRequest{WorkItemId: mr.ID}); code(err) != codes.NotFound && code(err) != codes.PermissionDenied {
		t.Fatalf("outsider: %v", err)
	}
}
