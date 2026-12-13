package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	wb "github.com/thehaymaker/kagent-porcelain/server/gen/workbench/v1"
	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/authz"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
	"github.com/thehaymaker/kagent-porcelain/server/internal/usage"
)

// undoRaiseWithin is how long after a budget change its maker may undo it. The
// screen offers Undo for 10 seconds; the server allows a little more.
const undoRaiseWithin = 2 * time.Minute

// crewBudget is a crew's budget and its spend this month, in cents; a
// limit of 0 is no budget.
func (s *Server) crewBudget(ctx context.Context, crewID string) (limit, spent int64, err error) {
	limits, err := s.Store.Limits(ctx)
	if err != nil {
		return 0, 0, toStatus(err)
	}
	for _, l := range limits {
		if l.Subject == "crew" && l.SubjectID == crewID {
			limit = l.MonthlyCents
		}
	}
	micros, err := s.Store.CrewSpentMicros(ctx, crewID, usage.MonthStart(timeNow()))
	if err != nil {
		return 0, 0, toStatus(err)
	}
	return limit, micros / 10_000, nil
}

// budgetCrew is the crew a caller may see the budget of: a member's, or
// any for a platform engineer. To anyone else it does not exist.
func (s *Server) budgetCrew(ctx context.Context, c identity.Caller, crewID string) (store.Crew, error) {
	if crewID == "" {
		return store.Crew{}, status.Error(codes.InvalidArgument, "name the crew")
	}
	if !s.has(c, authz.PlatformEngineer) && !s.inCrew(ctx, c.ID, c.Groups, crewID) {
		return store.Crew{}, status.Error(codes.NotFound, "crew not found")
	}
	cr, err := s.Store.GetCrew(ctx, crewID)
	if err != nil {
		return cr, toStatus(err)
	}
	return cr, nil
}

// crewBudgetOut is a crew's budget as the Usage screen shows it.
func (s *Server) crewBudgetOut(ctx context.Context, c identity.Caller, cr store.Crew) (*wb.CrewBudget, error) {
	limit, spent, err := s.crewBudget(ctx, cr.ID)
	if err != nil {
		return nil, err
	}
	month := usage.MonthStart(timeNow())
	out := &wb.CrewBudget{CrewId: cr.ID, CrewName: cr.Name, MonthlyCents: limit, SpentCentsMtd: spent,
		ResetsAt: timestamppb.New(month.AddDate(0, 1, 0)), UsedUp: limit > 0 && spent >= limit,
		CanChange: s.has(c, authz.PlatformEngineer) || s.maintains(ctx, c, cr.ID)}
	if out.Bots, err = s.botSpend(ctx, cr.ID, out.UsedUp); err != nil {
		return nil, err
	}
	members, err := s.Store.CrewMembers(ctx, cr.ID)
	if err != nil {
		return nil, toStatus(err)
	}
	for _, m := range members {
		if m.Role != store.CrewRoleMaint {
			continue
		}
		if m.Kind == store.CrewMemberPerson {
			out.Maintainers = append(out.Maintainers, m.Subject)
		} else {
			out.Maintainers = append(out.Maintainers, "group:"+m.Subject)
		}
	}
	waiting, err := s.Store.BudgetWaiting(ctx, cr.ID)
	if err != nil {
		return nil, toStatus(err)
	}
	for _, w := range waiting {
		out.Waiting = append(out.Waiting, &wb.WaitingWork{Kind: w.Kind, Id: w.ID, Title: w.Title, Reason: strings.TrimPrefix(w.Reason, "Not started: "),
			GoalId: w.GoalID, GoalTitle: w.GoalTitle})
	}
	limits, err := s.Store.Limits(ctx)
	if err != nil {
		return nil, toStatus(err)
	}
	for _, l := range limits {
		if l.Subject == "maker" && l.SubjectID == cr.ID {
			out.MakerBudgetCents = l.MonthlyCents
		}
	}
	mine, err := s.Store.PersonalSpentMicros(ctx, c.ID, month)
	if err != nil {
		return nil, toStatus(err)
	}
	out.MySpentCentsMtd = mine / 10_000
	return out, nil
}

// GetCrewBudget implements UsageService (P0.12).
func (s *Server) GetCrewBudget(ctx context.Context, req *wb.GetCrewBudgetRequest) (*wb.GetCrewBudgetResponse, error) {
	c, err := s.caller(ctx)
	if err != nil {
		return nil, err
	}
	cr, err := s.budgetCrew(ctx, c, req.GetCrewId())
	if err != nil {
		return nil, err
	}
	b, err := s.crewBudgetOut(ctx, c, cr)
	if err != nil {
		return nil, err
	}
	return &wb.GetCrewBudgetResponse{Budget: b}, nil
}

// ChangeCrewBudget implements UsageService: a crew maintainer (or a platform
// engineer) raises or lowers the crew's budget, with a reason. After a raise
// the work its spent budget held starts again; a cut below this month's
// spend pauses the crew at once, since every start checks the budget. Runs
// already going are not stopped.
func (s *Server) ChangeCrewBudget(ctx context.Context, req *wb.ChangeCrewBudgetRequest) (*wb.ChangeCrewBudgetResponse, error) {
	c, err := s.caller(ctx)
	if err != nil {
		return nil, err
	}
	cr, err := s.budgetCrew(ctx, c, req.GetCrewId())
	if err != nil {
		return nil, err
	}
	if !s.has(c, authz.PlatformEngineer) && !s.maintains(ctx, c, cr.ID) {
		return nil, status.Error(codes.PermissionDenied, "only the crew's maintainers change its budget")
	}
	if cr.Archived {
		return nil, status.Error(codes.FailedPrecondition, "the crew is archived")
	}
	reason := strings.TrimSpace(req.GetReason())
	if reason == "" {
		return nil, status.Error(codes.InvalidArgument, "say why the budget changes")
	}
	now, _, err := s.crewBudget(ctx, cr.ID)
	if err != nil {
		return nil, err
	}
	to := req.GetMonthlyCents()
	if to <= 0 {
		return nil, status.Error(codes.InvalidArgument, "the new budget must be above $0")
	}
	if to == now {
		return nil, status.Errorf(codes.InvalidArgument, "the budget is already $%.2f", float64(now)/100)
	}
	verb := "Raised"
	switch {
	case now == 0:
		verb = "Set"
	case to < now:
		verb = "Lowered"
	}
	if err := s.Store.SetLimit(ctx, store.Limit{Subject: "crew", SubjectID: cr.ID, MonthlyCents: req.GetMonthlyCents()}); err != nil {
		return nil, toStatus(err)
	}
	raise, err := s.Store.RecordBudgetRaise(ctx, store.BudgetRaise{CrewID: cr.ID, RaisedBy: c.ID, FromCents: now, ToCents: req.GetMonthlyCents(), Reason: reason})
	if err != nil {
		return nil, toStatus(err)
	}
	s.Audit.Record(ctx, store.AuditEvent{Type: audit.LimitSet, ActorID: c.ID, Surface: c.Surface,
		Summary: fmt.Sprintf("%s crew %s's monthly budget from $%.2f to $%.2f: %s", verb, cr.Name, float64(now)/100, float64(req.GetMonthlyCents())/100, reason),
		Detail:  map[string]any{"crew": cr.ID, "fromCents": now, "toCents": req.GetMonthlyCents(), "reason": reason, "raise": raise.ID}})
	if s.Crews != nil {
		// The crew's gateway key carries the budget too (ADR 0019).
		s.Crews.SyncKey(ctx, cr.ID)
	}
	resumed := 0
	if verb == "Raised" {
		resumed = s.resumeHeld(ctx, c, cr.ID)
	}
	b, err := s.crewBudgetOut(ctx, c, cr)
	if err != nil {
		return nil, err
	}
	return &wb.ChangeCrewBudgetResponse{Budget: b, ChangeId: raise.ID, Resumed: int32(resumed)}, nil
}

// resumeHeld starts again what the crew's spent budget held: refused work
// items are replayed, and goals' waiting tasks advance. Work a bot's own cap
// holds stays: the crew's budget does not lift it. Each start is checked
// against the budget again. Failures are logged; the work stays waiting.
func (s *Server) resumeHeld(ctx context.Context, c identity.Caller, crewID string) int {
	waiting, err := s.Store.BudgetWaiting(ctx, crewID)
	if err != nil {
		slog.WarnContext(ctx, "list work held by a crew budget", "crew", crewID, "error", err)
		return 0
	}
	n := 0
	goals := map[string]bool{}
	for _, w := range waiting {
		if !strings.Contains(w.Reason, "crew budget spent") {
			continue
		}
		switch w.Kind {
		case "work_item":
			if s.Ingest == nil {
				continue
			}
			it, err := s.Ingest.Replay(ctx, c, w.ID)
			if err != nil || it.Status != store.WorkStarted {
				slog.WarnContext(ctx, "resume a work item after a budget raise", "item", w.ID, "status", it.Status, "error", err)
				continue
			}
			n++
		case "task":
			if s.Work == nil || goals[w.GoalID] {
				continue
			}
			goals[w.GoalID] = true
			started, err := s.Work.Resume(ctx, w.GoalID)
			if err != nil {
				slog.WarnContext(ctx, "resume a goal after a budget raise", "goal", w.GoalID, "error", err)
			}
			n += started
		}
	}
	return n
}

// UndoCrewBudgetChange implements UsageService: whoever changed the budget
// puts back the one it replaced, shortly after, while nobody changed it
// since. Work that already started again goes on; undoing a cut starts
// again what the cut held.
func (s *Server) UndoCrewBudgetChange(ctx context.Context, req *wb.UndoCrewBudgetChangeRequest) (*wb.UndoCrewBudgetChangeResponse, error) {
	c, err := s.caller(ctx)
	if err != nil {
		return nil, err
	}
	cr, err := s.budgetCrew(ctx, c, req.GetCrewId())
	if err != nil {
		return nil, err
	}
	r, err := s.Store.LatestBudgetRaise(ctx, cr.ID)
	if errors.Is(err, store.ErrNotFound) || (err == nil && r.ID != req.GetChangeId()) {
		return nil, status.Error(codes.FailedPrecondition, "that is no longer the crew's latest budget change")
	}
	if err != nil {
		return nil, toStatus(err)
	}
	if r.RaisedBy != c.ID {
		return nil, status.Error(codes.PermissionDenied, "only the person who changed the budget can undo it")
	}
	if r.UndoneAt != nil || timeNow().Sub(r.RaisedAt) > undoRaiseWithin {
		return nil, status.Error(codes.FailedPrecondition, "it is too late to undo this change")
	}
	if now, _, err := s.crewBudget(ctx, cr.ID); err != nil {
		return nil, err
	} else if now != r.ToCents {
		return nil, status.Error(codes.FailedPrecondition, "the budget has changed since")
	}
	if err := s.Store.MarkBudgetRaiseUndone(ctx, r.ID); err != nil {
		return nil, toStatus(err)
	}
	if r.FromCents == 0 {
		err = s.Store.DeleteLimit(ctx, "crew", cr.ID)
	} else {
		err = s.Store.SetLimit(ctx, store.Limit{Subject: "crew", SubjectID: cr.ID, MonthlyCents: r.FromCents})
	}
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return nil, toStatus(err)
	}
	s.Audit.Record(ctx, store.AuditEvent{Type: audit.LimitSet, ActorID: c.ID, Surface: c.Surface,
		Summary: fmt.Sprintf("Undid the change to crew %s's budget: back to $%.2f", cr.Name, float64(r.FromCents)/100),
		Detail:  map[string]any{"crew": cr.ID, "fromCents": r.ToCents, "toCents": r.FromCents, "raise": r.ID, "undo": true}})
	if s.Crews != nil {
		s.Crews.SyncKey(ctx, cr.ID)
	}
	if r.FromCents == 0 || r.FromCents > r.ToCents {
		s.resumeHeld(ctx, c, cr.ID)
	}
	b, err := s.crewBudgetOut(ctx, c, cr)
	if err != nil {
		return nil, err
	}
	return &wb.UndoCrewBudgetChangeResponse{Budget: b}, nil
}

// ListUsageSessions implements UsageService: the gateway sessions that spent
// this month, with their surface. A crew's are for its members and platform
// engineers; without a crew, the caller's own.
func (s *Server) ListUsageSessions(ctx context.Context, req *wb.ListUsageSessionsRequest) (*wb.ListUsageSessionsResponse, error) {
	c, err := s.caller(ctx)
	if err != nil {
		return nil, err
	}
	person := c.ID
	if req.GetCrewId() != "" {
		if _, err := s.budgetCrew(ctx, c, req.GetCrewId()); err != nil {
			return nil, err
		}
		person = ""
	}
	rows, err := s.Store.UsageSessions(ctx, req.GetCrewId(), person, usage.MonthStart(timeNow()), 50)
	if err != nil {
		return nil, toStatus(err)
	}
	names := map[string]string{}
	out := &wb.ListUsageSessionsResponse{}
	for _, r := range rows {
		us := &wb.UsageSession{SessionId: r.SessionID, Surface: r.Surface, AppId: r.AppID, CostCents: r.CostMicros / 10_000,
			LastAt: timestamppb.New(r.LastAt), ActorKind: "person", ActorId: r.PersonID, ActorName: r.PersonID}
		if r.BotID != "" {
			us.ActorKind, us.ActorId = "bot", r.BotID
			if _, ok := names[r.BotID]; !ok {
				names[r.BotID] = r.BotID
				if b, err := s.Store.GetBot(ctx, r.BotID); err == nil {
					names[r.BotID] = b.Name
				}
			}
			us.ActorName = names[r.BotID]
		}
		out.Sessions = append(out.Sessions, us)
	}
	return out, nil
}
