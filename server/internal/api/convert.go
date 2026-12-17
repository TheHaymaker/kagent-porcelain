package api

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	wb "github.com/thehaymaker/kagent-porcelain/server/gen/workbench/v1"
	"github.com/thehaymaker/kagent-porcelain/server/internal/approval"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/policy"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

func tsp(t time.Time) *timestamppb.Timestamp {
	if t.IsZero() {
		return nil
	}
	return timestamppb.New(t)
}

// people resolves principal IDs to Person messages: people by their name
// and email, agent runtimes by the name of their agent.
type people map[string]store.Person

func (s *Server) people(ctx context.Context, ids ...string) people {
	m, err := s.Store.People(ctx, ids)
	if err != nil {
		return people{}
	}
	var actors []string
	for _, id := range ids {
		if _, ok := m[id]; !ok && identity.IsRuntimeActor(id) && !slices.Contains(actors, id) {
			actors = append(actors, id)
		}
	}
	if len(actors) > 0 {
		if agents, err := s.Store.ActorAgents(ctx, actors); err == nil {
			for id, agent := range agents {
				m[id] = store.Person{ID: id, DisplayName: identity.AgentName(agent)}
			}
		}
	}
	return m
}

// person is the Person for a principal ID. One Workbench has no record of
// (a bot, an agent, someone who never signed in) gets a readable name, never
// the encoded ID, so every page can show who acted.
func (p people) person(id string) *wb.Person {
	if id == "" {
		return nil
	}
	if x, ok := p[id]; ok {
		if x.DisplayName == "" && x.Email == "" {
			x.DisplayName = identity.ReadableID(id)
		}
		return &wb.Person{Id: x.ID, Email: x.Email, DisplayName: x.DisplayName}
	}
	return &wb.Person{Id: id, DisplayName: identity.ReadableID(id)}
}

var kindToProto = map[policy.Kind]wb.ActionKind{
	policy.Ordinary: wb.ActionKind_ACTION_KIND_ORDINARY, policy.ProductionDeploy: wb.ActionKind_ACTION_KIND_PRODUCTION_DEPLOY,
	policy.IAMChange: wb.ActionKind_ACTION_KIND_IAM_CHANGE, policy.DataDeletion: wb.ActionKind_ACTION_KIND_DATA_DELETION,
	policy.NewSpend: wb.ActionKind_ACTION_KIND_NEW_SPEND, policy.LibraryPublish: wb.ActionKind_ACTION_KIND_LIBRARY_PUBLISH,
	policy.BotChange: wb.ActionKind_ACTION_KIND_BOT_CHANGE, policy.WorkflowChange: wb.ActionKind_ACTION_KIND_WORKFLOW_CHANGE,
	policy.DataSharing: wb.ActionKind_ACTION_KIND_DATA_SHARING, policy.ConnectorDeploy: wb.ActionKind_ACTION_KIND_CONNECTOR_DEPLOY,
	policy.WorkflowPublish: wb.ActionKind_ACTION_KIND_WORKFLOW_PUBLISH,
}

var reviewStatusToProto = map[string]wb.ReviewStatus{
	store.ReviewReviewing: wb.ReviewStatus_REVIEW_STATUS_REVIEWING, store.ReviewApproved: wb.ReviewStatus_REVIEW_STATUS_APPROVED,
	store.ReviewEscalated: wb.ReviewStatus_REVIEW_STATUS_ESCALATED,
}

var stateToProto = map[string]wb.ApprovalState{
	store.ApprovalPending: wb.ApprovalState_APPROVAL_STATE_PENDING, store.ApprovalApproved: wb.ApprovalState_APPROVAL_STATE_APPROVED,
	store.ApprovalRejected: wb.ApprovalState_APPROVAL_STATE_REJECTED, store.ApprovalSuperseded: wb.ApprovalState_APPROVAL_STATE_SUPERSEDED,
}

func approvalIDs(list []store.Approval) []string {
	var ids []string
	for _, a := range list {
		ids = append(ids, a.RequesterID, a.DecidedByID)
		ids = append(ids, a.ApproverIDs...)
		if a.Reversal != nil {
			ids = append(ids, a.Reversal.ByID)
		}
	}
	return ids
}

func (p people) approval(v approval.View) *wb.Approval {
	a := v.Approval
	out := &wb.Approval{
		Id: a.ID, State: stateToProto[a.State], SessionId: a.SessionID, TaskId: a.TaskID, Agent: a.Agent,
		Requester: p.person(a.RequesterID), Kind: kindToProto[a.Kind], Hint: a.Hint, ApproverGroups: a.ApproverGroups,
		RequesterMayDecide: a.RequesterMayDecide, DecidedBy: p.person(a.DecidedByID), Reason: a.Reason,
		CreatedAt: tsp(a.CreatedAt), CallerMayDecide: v.CallerMayDecide, AppId: a.AppID, CallerMayReverse: v.CallerMayReverse,
	}
	if a.DecidedAt != nil {
		out.DecidedAt = tsp(*a.DecidedAt)
	}
	if r := a.Review; r.Status != "" {
		out.Review = &wb.ApprovalReview{Status: reviewStatusToProto[r.Status], CrewId: r.CrewID, BotName: r.BotName, Rule: r.Rule, Reasons: r.Reasons}
		for _, k := range r.Risks {
			out.Review.Risks = append(out.Review.Risks, &wb.ReviewRisk{Rule: k.Rule, Reason: k.Reason})
		}
		if r.ReviewedAt != nil {
			out.Review.ReviewedAt = tsp(*r.ReviewedAt)
		}
		// The bot decided: show it by its name, not its principal.
		if a.DecidedByID == "bot:"+r.BotID && r.BotName != "" && out.DecidedBy != nil {
			out.DecidedBy.DisplayName = r.BotName
		}
	}
	if x := a.Reversal; x != nil {
		out.Reversal = &wb.ApprovalReversal{ReversedBy: p.person(x.ByID), ReversedAt: tsp(x.At), Reason: x.Reason}
	}
	for _, id := range a.ApproverIDs {
		out.Approvers = append(out.Approvers, p.person(id))
	}
	for _, c := range a.Calls {
		out.Calls = append(out.Calls, &wb.ToolCall{Id: c.ID, CallId: c.CallID, Name: c.Name, Args: toStruct(c.Args), Kind: kindToProto[c.Kind]})
	}
	return out
}

var appStatusToProto = map[string]wb.AppStatus{
	store.AppBuilding: wb.AppStatus_APP_STATUS_BUILDING, store.AppPreview: wb.AppStatus_APP_STATUS_PREVIEW,
	store.AppLive: wb.AppStatus_APP_STATUS_LIVE, store.AppFailed: wb.AppStatus_APP_STATUS_FAILED, store.AppArchived: wb.AppStatus_APP_STATUS_ARCHIVED,
}

var envToProto = map[string]wb.EnvironmentName{
	store.EnvPreview: wb.EnvironmentName_ENVIRONMENT_NAME_PREVIEW, store.EnvProduction: wb.EnvironmentName_ENVIRONMENT_NAME_PRODUCTION,
}

func (p people) app(a store.App, costMicros int64, pendingApproval string) *wb.App {
	out := &wb.App{Id: a.ID, Name: a.Name, Description: a.Description, Owner: p.person(a.OwnerID), Status: appStatusToProto[a.Status],
		Scaffold: a.Scaffold, RepositoryUrl: a.RepositoryURL, SessionId: a.SessionID, Agent: a.Agent, CostCentsMtd: costMicros / 10_000,
		CreatedAt: tsp(a.CreatedAt), UpdatedAt: tsp(a.UpdatedAt), PendingApprovalId: pendingApproval,
		Origin: appOriginToProto[a.Origin], CrewId: a.CrewID}
	for _, e := range a.Environments {
		out.Environments = append(out.Environments, &wb.Environment{Name: envToProto[e.Name], Url: e.URL, Revision: e.Revision, Image: e.Image, UpdatedAt: tsp(e.UpdatedAt)})
	}
	return out
}

func (p people) auditEvent(e store.AuditEvent) *wb.AuditEvent {
	actor := p.person(e.ActorID)
	if actor != nil && strings.HasPrefix(e.ActorID, "agent:") {
		actor = &wb.Person{Id: e.ActorID, DisplayName: "Agent " + strings.TrimPrefix(e.ActorID, "agent:")}
	}
	return &wb.AuditEvent{Id: e.ID, Time: tsp(e.Time), Type: e.Type, Actor: actor, OnBehalfOf: p.person(e.OnBehalfOfID),
		SessionId: e.SessionID, TaskId: e.TaskID, AppId: e.AppID, ApprovalId: e.ApprovalID, Summary: e.Summary,
		Detail: toStruct(e.Detail), Surface: cmp.Or(e.Shown, store.CanonicalSurface(e, nil))}
}

// Enum names on the wire are SCREAMING_CASE with a type prefix; the store
// uses the lower-case suffix.
func enumSuffix(name, prefix string) string { return strings.ToLower(strings.TrimPrefix(name, prefix)) }
