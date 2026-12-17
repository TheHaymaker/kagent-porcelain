package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	wb "github.com/thehaymaker/kagent-porcelain/server/gen/workbench/v1"
	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/authz"
	"github.com/thehaymaker/kagent-porcelain/server/internal/crew"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
	"github.com/thehaymaker/kagent-porcelain/server/internal/usage"
)

// GetUsageSummary implements UsageService.
func (s *Server) GetUsageSummary(ctx context.Context, req *wb.GetUsageSummaryRequest) (*wb.GetUsageSummaryResponse, error) {
	c, err := s.caller(ctx)
	if err != nil {
		return nil, err
	}
	since, until := usage.MonthStart(timeNow()), timeNow().Add(time.Minute)
	if req.GetSince() != nil {
		since = req.GetSince().AsTime()
	}
	if req.GetUntil() != nil {
		until = req.GetUntil().AsTime()
	}
	person := ""
	if req.GetMine() || !s.has(c, authz.PlatformEngineer) {
		person = c.ID
	}
	group := map[wb.UsageGroupBy]store.UsageGroup{wb.UsageGroupBy_USAGE_GROUP_BY_PERSON: store.ByPerson,
		wb.UsageGroupBy_USAGE_GROUP_BY_APP: store.ByApp, wb.UsageGroupBy_USAGE_GROUP_BY_MODEL: store.ByModel}[req.GetGroupBy()]
	if group == "" {
		group = store.ByDay
	}
	lines, err := s.Store.SummariseUsage(ctx, since, until, group, person)
	if err != nil {
		return nil, toStatus(err)
	}
	out := &wb.GetUsageSummaryResponse{}
	for _, l := range lines {
		out.Lines = append(out.Lines, &wb.UsageLine{Key: l.Key, InputTokens: l.InputTokens, OutputTokens: l.OutputTokens, CostCents: l.CostMicros / 10_000})
		out.TotalCostCents += l.CostMicros / 10_000
	}
	return out, nil
}

// ListLimits implements UsageService. People see the limits that apply to
// them; platform engineers see all.
func (s *Server) ListLimits(ctx context.Context, _ *wb.ListLimitsRequest) (*wb.ListLimitsResponse, error) {
	c, err := s.caller(ctx)
	if err != nil {
		return nil, err
	}
	limits, err := s.Store.Limits(ctx)
	if err != nil {
		return nil, toStatus(err)
	}
	platform := s.has(c, authz.PlatformEngineer)
	since := usage.MonthStart(timeNow())
	out := &wb.ListLimitsResponse{}
	for _, l := range limits {
		mine := (l.Subject == "person" && l.SubjectID == c.ID) || (l.Subject == "team" && contains(c.Groups, l.SubjectID)) ||
			(l.Subject == "crew" && s.inCrew(ctx, c.ID, c.Groups, l.SubjectID)) ||
			(l.Subject == "bot" && s.inCrew(ctx, c.ID, c.Groups, s.botCrew(ctx, l.SubjectID)))
		if !platform && !mine {
			continue
		}
		var spent int64
		switch l.Subject {
		case "bot":
			// A bot's cap counts the spend attributed to it.
			byBot, _ := s.Store.BotSpentMicros(ctx, []string{l.SubjectID}, since)
			spent = byBot[l.SubjectID]
		case "crew":
			// A crew's budget counts its gateway key's spend, not its members'.
			spent, _ = s.Store.CrewSpentMicros(ctx, l.SubjectID, since)
		case "team":
			people, _ := s.Store.PeopleInGroup(ctx, l.SubjectID)
			members := make([]string, 0, len(people))
			for _, p := range people {
				members = append(members, p.ID)
			}
			spent, _ = s.Store.SpentMicros(ctx, members, since)
		default:
			spent, _ = s.Store.SpentMicros(ctx, []string{l.SubjectID}, since)
		}
		subject := limitSubjectToProto[l.Subject]
		out.Limits = append(out.Limits, &wb.Limit{Subject: subject, SubjectId: l.SubjectID, MonthlyCents: l.MonthlyCents, SpentCentsMtd: spent / 10_000,
			SubjectName: s.limitSubjectName(ctx, l)})
	}
	return out, nil
}

// limitSubjectName is what people call a limit's subject: a crew's or a
// bot's name rather than its ID (a maker budget is keyed by its crew), a
// person's display name, a group's name. Empty when the lookup fails, so
// the screen falls back to what it has.
func (s *Server) limitSubjectName(ctx context.Context, l store.Limit) string {
	switch l.Subject {
	case "crew", "maker":
		if cr, err := s.Store.GetCrew(ctx, l.SubjectID); err == nil {
			return cr.Name
		}
	case "bot":
		if b, err := s.Store.GetBot(ctx, l.SubjectID); err == nil {
			return b.Name
		}
	case "person":
		if p, err := s.Store.GetPerson(ctx, l.SubjectID); err == nil {
			return p.DisplayName
		}
	case "team":
		return l.SubjectID
	}
	return ""
}

// SetLimit implements UsageService. Only platform engineers set limits.
func (s *Server) SetLimit(ctx context.Context, req *wb.SetLimitRequest) (*wb.SetLimitResponse, error) {
	c, err := s.caller(ctx)
	if err != nil {
		return nil, err
	}
	l := req.GetLimit()
	subject := map[wb.LimitSubject]string{wb.LimitSubject_LIMIT_SUBJECT_PERSON: "person", wb.LimitSubject_LIMIT_SUBJECT_TEAM: "team",
		wb.LimitSubject_LIMIT_SUBJECT_CREW: "crew", wb.LimitSubject_LIMIT_SUBJECT_BOT: "bot"}[l.GetSubject()]
	if subject == "" || l.GetSubjectId() == "" || l.GetMonthlyCents() < 0 {
		return nil, status.Error(codes.InvalidArgument, "a limit needs a subject, an id and a non-negative amount")
	}
	if subject == "bot" {
		return s.setBotCap(ctx, c, l)
	}
	if !s.has(c, authz.PlatformEngineer) {
		return nil, status.Error(codes.PermissionDenied, "only platform engineers set limits")
	}
	if subject == "crew" {
		if _, err := s.Store.GetCrew(ctx, l.GetSubjectId()); err != nil {
			return nil, toStatus(err)
		}
	}
	if err := s.Store.SetLimit(ctx, store.Limit{Subject: subject, SubjectID: l.GetSubjectId(), MonthlyCents: l.GetMonthlyCents()}); err != nil {
		return nil, toStatus(err)
	}
	s.Audit.Record(ctx, store.AuditEvent{Type: audit.LimitSet, ActorID: c.ID, Surface: c.Surface, Summary: "Set a monthly limit for " + subject + " " + l.GetSubjectId(),
		Detail: map[string]any{"monthlyCents": l.GetMonthlyCents()}})
	if subject == "crew" && s.Crews != nil {
		// A crew's budget is its gateway key's budget (ADR 0019, phase 0).
		s.Crews.SyncKey(ctx, l.GetSubjectId())
	}
	return &wb.SetLimitResponse{Limit: l}, nil
}

var limitSubjectToProto = map[string]wb.LimitSubject{"person": wb.LimitSubject_LIMIT_SUBJECT_PERSON,
	"team": wb.LimitSubject_LIMIT_SUBJECT_TEAM, "crew": wb.LimitSubject_LIMIT_SUBJECT_CREW, "bot": wb.LimitSubject_LIMIT_SUBJECT_BOT,
	"maker": wb.LimitSubject_LIMIT_SUBJECT_MAKER}

// setBotCap sets or (with zero) removes a bot's monthly cap (P0.13). The
// bot's crew maintainers set it, as do platform engineers.
func (s *Server) setBotCap(ctx context.Context, c identity.Caller, l *wb.Limit) (*wb.SetLimitResponse, error) {
	b, err := s.Store.GetBot(ctx, l.GetSubjectId())
	if err != nil {
		return nil, toStatus(err)
	}
	if !s.has(c, authz.PlatformEngineer) && !s.maintains(ctx, c, b.CrewID) {
		return nil, status.Error(codes.PermissionDenied, "only the bot's crew maintainers set its cap")
	}
	summary := fmt.Sprintf("Set %s's monthly cap to $%.2f", b.Name, float64(l.GetMonthlyCents())/100)
	if l.GetMonthlyCents() == 0 {
		summary = "Removed " + b.Name + "'s monthly cap"
		if err := s.Store.DeleteLimit(ctx, "bot", b.ID); err != nil && !errors.Is(err, store.ErrNotFound) {
			return nil, toStatus(err)
		}
	} else if err := s.Store.SetLimit(ctx, store.Limit{Subject: "bot", SubjectID: b.ID, MonthlyCents: l.GetMonthlyCents()}); err != nil {
		return nil, toStatus(err)
	}
	s.Audit.Record(ctx, store.AuditEvent{Type: audit.LimitSet, ActorID: c.ID, Surface: c.Surface, Summary: summary,
		Detail: map[string]any{"bot": b.ID, "crew": b.CrewID, "monthlyCents": l.GetMonthlyCents()}})
	return &wb.SetLimitResponse{Limit: l}, nil
}

// maintains reports whether a person maintains a crew, false when crews are
// off.
func (s *Server) maintains(ctx context.Context, c identity.Caller, crewID string) bool {
	if s.Crews == nil || crewID == "" {
		return false
	}
	role, err := s.Crews.RoleOf(ctx, c.ID, c.Groups, crewID)
	return err == nil && role == crew.Maintainer
}

// botCrew is a bot's crew, or "" when the bot is gone.
func (s *Server) botCrew(ctx context.Context, botID string) string {
	b, err := s.Store.GetBot(ctx, botID)
	if err != nil {
		return ""
	}
	return b.CrewID
}

// inCrew reports whether a person belongs to a crew, false when crews are off.
func (s *Server) inCrew(ctx context.Context, personID string, groups []string, crewID string) bool {
	if s.Crews == nil {
		return false
	}
	role, err := s.Crews.RoleOf(ctx, personID, groups, crewID)
	return err == nil && role != crew.None
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// ListBotSpend implements UsageService: each of a crew's bots with its
// spend this month and its cap (P0.7). Members of the crew and platform
// engineers see it; to anyone else the crew does not exist.
func (s *Server) ListBotSpend(ctx context.Context, req *wb.ListBotSpendRequest) (*wb.ListBotSpendResponse, error) {
	c, err := s.caller(ctx)
	if err != nil {
		return nil, err
	}
	crewID := req.GetCrewId()
	if crewID == "" {
		return nil, status.Error(codes.InvalidArgument, "name the crew")
	}
	if !s.has(c, authz.PlatformEngineer) && !s.inCrew(ctx, c.ID, c.Groups, crewID) {
		return nil, status.Error(codes.NotFound, "crew not found")
	}
	if _, err := s.Store.GetCrew(ctx, crewID); err != nil {
		return nil, toStatus(err)
	}
	limit, spent, err := s.crewBudget(ctx, crewID)
	if err != nil {
		return nil, err
	}
	bots, err := s.botSpend(ctx, crewID, limit > 0 && spent >= limit)
	if err != nil {
		return nil, err
	}
	return &wb.ListBotSpendResponse{Bots: bots}, nil
}

// botSpend is each of a crew's bots with its spend this month and its cap,
// highest spend first; with crewUsedUp every bot is paused.
func (s *Server) botSpend(ctx context.Context, crewID string, crewUsedUp bool) ([]*wb.BotSpend, error) {
	bots, err := s.Store.ListBots(ctx, store.BotFilter{CrewID: crewID}, store.Page{Size: 500})
	if err != nil {
		return nil, toStatus(err)
	}
	ids := make([]string, 0, len(bots))
	for _, b := range bots {
		ids = append(ids, b.ID)
	}
	spent, err := s.Store.BotSpentMicros(ctx, ids, usage.MonthStart(timeNow()))
	if err != nil {
		return nil, toStatus(err)
	}
	limits, err := s.Store.Limits(ctx)
	if err != nil {
		return nil, toStatus(err)
	}
	caps := map[string]int64{}
	for _, l := range limits {
		if l.Subject == "bot" {
			caps[l.SubjectID] = l.MonthlyCents
		}
	}
	var out []*wb.BotSpend
	for _, b := range bots {
		cents := spent[b.ID] / 10_000
		if b.Status == store.BotRetired && spent[b.ID] == 0 {
			continue
		}
		capCents, capped := caps[b.ID]
		atCap := capped && cents >= capCents
		out = append(out, &wb.BotSpend{BotId: b.ID, BotName: b.Name, SpentCentsMtd: cents, CapCents: capCents, AtCap: atCap,
			Paused: b.Status == store.BotActive && (atCap || crewUsedUp)})
	}
	slices.SortStableFunc(out, func(a, b *wb.BotSpend) int { return cmp.Compare(b.SpentCentsMtd, a.SpentCentsMtd) })
	return out, nil
}
