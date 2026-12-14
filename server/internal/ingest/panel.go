package ingest

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/ledger"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// The Review panel (P1.19) runs only when someone in the crew asks: a
// /review-panel comment on the merge request (here), or "Ask the Review
// panel" in Workbench. No routing rule sends work to it, and an opened or
// updated merge request never starts it.

// CommandReviewPanel is the comment that asks for the Review panel.
const CommandReviewPanel = "review-panel"

// ReplyCommand marks a comment that is a command to Workbench, such as
// CommandReviewPanel; ReplyAuthorEmail is its author's public email, when
// GitLab sent one, to tell who asked.
const (
	ReplyCommand     = "command"
	ReplyAuthorEmail = "authorEmail"
	// ReplyCommandNote is the ID of the comment a command came in, so
	// Workbench can ask GitLab who wrote it (N1).
	ReplyCommandNote = "commandNote"
)

// CommentAuthor is who GitLab says wrote a comment.
type CommentAuthor struct {
	Username string
	// PublicEmail is the address the user chose to show, one GitLab has
	// confirmed is theirs; "" when they show none.
	PublicEmail string
}

// CommentAuthors asks GitLab who wrote a merge request comment, with an
// integration's own credential. ok is false when the integration has none
// (or is not GitLab's). *integration.Service implements it.
type CommentAuthors interface {
	GitLabCommentAuthor(ctx context.Context, integrationID, mergeRequest, note string) (a CommentAuthor, ok bool, err error)
}

// RulePanel is the built-in decision for a /review-panel comment.
const RulePanel = "comment:review-panel"

// Decision codes for a /review-panel comment.
const (
	// CodePanelRequest: a crew member asked; the panel starts.
	CodePanelRequest = "panel.request"
	// CodePanelNotMember: whoever asked is not in the crew (or Workbench
	// cannot tell who they are); it is ignored with this reason.
	CodePanelNotMember = "panel.not_member"
	// CodePanelUnavailable: a member asked, but the crew cannot run the
	// panel (its bots are missing or paused, no crew holds the merge
	// request, or the server has no panel); a person picks it up.
	CodePanelUnavailable = "panel.unavailable"
)

// IsReviewPanelCommand says whether a comment asks for the Review panel:
// its first line is /review-panel, alone or followed by words.
func IsReviewPanelCommand(note string) bool {
	first, _, _ := strings.Cut(strings.TrimSpace(note), "\n")
	f := strings.Fields(first)
	return len(f) > 0 && strings.EqualFold(f[0], "/"+CommandReviewPanel)
}

// ReviewPanel starts the Review panel. *ledger.Conductor implements it.
type ReviewPanel interface {
	ReviewPanelOffer(ctx context.Context, crewID string) (ledger.PanelOffer, error)
	RequestReviewPanel(ctx context.Context, a ledger.Actor, req ledger.PanelRequest) (store.ReviewPanel, error)
}

// Members says whether a person is in a crew. crew.Service implements it.
type Members interface {
	IsMember(ctx context.Context, crewRef, personID string) bool
}

// ClosedMergeRequest says "closed" or "merged" for a merge request's
// event in that state, else "".
func ClosedMergeRequest(rec store.WorkItem) string { return closedMergeRequest(rec) }

// panelCrew is the crew a merge request belongs to: the one holding the
// issue its bot branch was made for, else the one its thread was routed
// to, else its integration's.
func (c *Consumer) panelCrew(ctx context.Context, rec store.WorkItem) (string, error) {
	if iid := originIssue(rec); iid > 0 {
		if pid, err := strconv.ParseInt(rec.ReplyTo["project"], 10, 64); err == nil && pid > 0 {
			crew, err := c.Store.ThreadCrew(ctx, GitLabIssueThread(pid, iid))
			if err == nil && crew != "" {
				return crew, nil
			}
			if err != nil && !errors.Is(err, store.ErrNotFound) {
				return "", err
			}
		}
	}
	crew, err := c.Store.ThreadCrew(ctx, rec.ThreadKey)
	if err == nil && crew != "" {
		return crew, nil
	}
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return "", err
	}
	if rec.IntegrationID != "" {
		ig, err := c.Store.GetIntegration(ctx, rec.IntegrationID)
		if err == nil {
			return ig.CrewID, nil
		}
		if !errors.Is(err, store.ErrNotFound) {
			return "", err
		}
	}
	return "", nil
}

// panelAsker is the crew member who asked, or why it is not one. For a
// comment that came through an integration, who wrote it comes from GitLab
// itself, asked with the integration's credential: the webhook body is only
// the sender's word (N1). A comment from the deploy-wide GitLab webhook,
// whose secret is the platform's, keeps the public email its body carries.
func (c *Consumer) panelAsker(ctx context.Context, rec store.WorkItem, crew string) (store.Person, string, error) {
	who := "@" + cmp.Or(rec.Reporter, "someone")
	email := rec.ReplyTo[ReplyAuthorEmail]
	if rec.IntegrationID != "" {
		var why string
		email, why = c.commentAuthorEmail(ctx, rec)
		if why != "" {
			return store.Person{}, fmt.Sprintf("%s asked for the Review panel, but %s; a crew member can ask from Workbench instead", who, why), nil
		}
	}
	p, err := c.Store.PersonForGitLab(ctx, email)
	if errors.Is(err, store.ErrNotFound) {
		return p, fmt.Sprintf("%s asked for the Review panel, but Workbench knows no person whose email is that GitLab user's public email, "+
			"so cannot tell they are in the crew; a crew member can ask from Workbench instead", who), nil
	}
	if err != nil {
		return p, "", err
	}
	if c.Members == nil || !c.Members.IsMember(ctx, crew, p.ID) {
		return p, fmt.Sprintf("%s asked for the Review panel, but is not in the crew that holds this merge request; only its members can ask", who), nil
	}
	return p, "", nil
}

// commentAuthorEmail is the public email of whoever GitLab says wrote a
// command comment that came through an integration, or why Workbench cannot
// tell.
func (c *Consumer) commentAuthorEmail(ctx context.Context, rec store.WorkItem) (string, string) {
	if c.Authors == nil {
		return "", "Workbench cannot ask GitLab who wrote the comment on this server"
	}
	note := rec.ReplyTo[ReplyCommandNote]
	if note == "" || rec.ReplyTo["mergeRequest"] == "" {
		return "", "the delivery does not say which comment it was, so Workbench cannot ask GitLab who wrote it"
	}
	a, ok, err := c.Authors.GitLabCommentAuthor(ctx, rec.IntegrationID, rec.ReplyTo["mergeRequest"], note)
	switch {
	case err != nil:
		c.log().WarnContext(ctx, "asking GitLab who wrote a comment failed", "item", rec.ID, "integration", rec.IntegrationID, "error", err)
		return "", fmt.Sprintf("Workbench could not ask GitLab who wrote the comment (%v)", err)
	case !ok:
		return "", "its integration has no GitLab token, so Workbench cannot ask GitLab who wrote the comment"
	case !strings.EqualFold(a.Username, rec.Reporter):
		return "", fmt.Sprintf("GitLab says @%s wrote that comment, not @%s", a.Username, rec.Reporter)
	}
	return a.PublicEmail, ""
}

// panelRoute decides a /review-panel comment: a crew member's request
// starts the panel; anyone else's is ignored with the reason.
func (c *Consumer) panelRoute(ctx context.Context, rec store.WorkItem, d Decision) (Decision, error) {
	unavailable := func(crew, why string) (Decision, error) {
		return Decision{Outcome: store.RouteUnrouted, Rule: RulePanel, Crew: crew, Version: d.Version, Code: CodePanelUnavailable,
			Reason: "a crew member asked for the Review panel, but " + why}, nil
	}
	if mr, err := c.Store.LatestThreadItem(ctx, rec.ThreadKey, KindMergeRequest); err == nil {
		if st := closedMergeRequest(mr); st != "" {
			return Decision{Outcome: store.RouteIgnored, Rule: RulePanel, Version: d.Version, Code: CodePanelUnavailable,
				Reason: fmt.Sprintf("someone asked for the Review panel, but merge request !%s is %s", rec.ReplyTo["mergeRequest"], st)}, nil
		}
	} else if !errors.Is(err, store.ErrNotFound) {
		return d, err
	}
	crew, err := c.panelCrew(ctx, rec)
	if err != nil {
		return d, err
	}
	if crew == "" {
		return Decision{Outcome: store.RouteIgnored, Rule: RulePanel, Version: d.Version, Code: CodePanelNotMember,
			Reason: "someone asked for the Review panel, but no crew holds this merge request, so no one can be a member who may ask"}, nil
	}
	if c.Crews != nil {
		if id, err := c.Crews.CrewID(ctx, crew); err == nil {
			crew = id
		}
	}
	p, notMember, err := c.panelAsker(ctx, rec, crew)
	if err != nil {
		return d, err
	}
	if notMember != "" {
		return Decision{Outcome: store.RouteIgnored, Rule: RulePanel, Version: d.Version, Code: CodePanelNotMember, Reason: notMember}, nil
	}
	if c.Panel == nil {
		return unavailable(crew, "the Review panel is not set up on this server")
	}
	offer, err := c.Panel.ReviewPanelOffer(ctx, crew)
	if err != nil {
		return d, err
	}
	if offer.Unavailable != "" {
		return unavailable(crew, offer.Unavailable)
	}
	return Decision{Outcome: store.RouteRouted, Rule: RulePanel, Bot: ledger.PanelBot, Crew: crew, Version: d.Version, Code: CodePanelRequest,
		Reason: fmt.Sprintf("%s, a crew member, asked for the Review panel: %d reviews, about $%.2f, paid by the crew",
			cmp.Or(p.DisplayName, p.Email, p.ID), len(offer.Seats), float64(offer.EstimateMicros)/1e6)}, nil
}

// askPanel starts the panel a routed /review-panel comment asked for, on
// the merge request's own work item. A replay of the comment finds the
// panel it started instead of asking again.
func (c *Consumer) askPanel(ctx context.Context, rec store.WorkItem) (store.WorkItem, error) {
	fail := func(why string) (store.WorkItem, error) {
		return c.Store.UpdateWorkItem(ctx, rec.ID, store.WorkItemUpdate{Status: store.WorkFailed, CrewID: rec.CrewID, Bot: rec.Bot, LastError: why})
	}
	if c.Panel == nil {
		return fail("the Review panel is not set up on this server")
	}
	p, why, err := c.panelAsker(ctx, rec, rec.CrewID)
	if err != nil {
		return rec, err
	}
	if why != "" {
		return fail(why)
	}
	mr, err := c.Store.LatestThreadItem(ctx, rec.ThreadKey, KindMergeRequest)
	if errors.Is(err, store.ErrNotFound) {
		mr, err = rec, nil
	}
	if err != nil {
		return rec, err
	}
	panel, err := c.Panel.RequestReviewPanel(ctx, ledger.Actor{ID: identity.SystemPrincipal}, ledger.PanelRequest{CrewID: rec.CrewID,
		RequesterID: p.ID, Item: mr, RequestItemID: rec.ID, Via: store.PanelViaComment})
	if errors.Is(err, ledger.ErrPanelRunning) || errors.Is(err, ledger.ErrInvalid) {
		return fail(err.Error())
	}
	if err != nil {
		return rec, err
	}
	c.record(ctx, store.AuditEvent{Type: ItemStarted, ActorID: identity.SystemPrincipal, OnBehalfOfID: p.ID, Surface: rec.Source,
		Summary: fmt.Sprintf("%s %s started the Review panel on %s", rec.Source, rec.ExternalID, mr.ExternalID),
		Detail:  c.detail(rec, map[string]any{"panelId": panel.ID, "goalId": panel.GoalID})})
	return c.Store.UpdateWorkItem(ctx, rec.ID, store.WorkItemUpdate{Status: store.WorkStarted, CrewID: rec.CrewID, Bot: rec.Bot})
}
