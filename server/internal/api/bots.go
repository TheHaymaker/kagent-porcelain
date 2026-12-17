package api

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	wb "github.com/thehaymaker/kagent-porcelain/server/gen/workbench/v1"
	"github.com/thehaymaker/kagent-porcelain/server/internal/authz"
	"github.com/thehaymaker/kagent-porcelain/server/internal/bot"
	"github.com/thehaymaker/kagent-porcelain/server/internal/crew"
	"github.com/thehaymaker/kagent-porcelain/server/internal/duration"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

var botStatusNames = map[wb.BotStatus]string{
	wb.BotStatus_BOT_STATUS_DRAFT: store.BotDraft, wb.BotStatus_BOT_STATUS_ACTIVE: store.BotActive,
	wb.BotStatus_BOT_STATUS_PAUSED: store.BotPaused, wb.BotStatus_BOT_STATUS_RETIRED: store.BotRetired,
}

var runTriggers = map[string]wb.BotRunTrigger{
	store.RunWorkItem: wb.BotRunTrigger_BOT_RUN_TRIGGER_WORK_ITEM, store.RunSchedule: wb.BotRunTrigger_BOT_RUN_TRIGGER_SCHEDULE,
	store.RunHeartbeat: wb.BotRunTrigger_BOT_RUN_TRIGGER_HEARTBEAT, store.RunManual: wb.BotRunTrigger_BOT_RUN_TRIGGER_MANUAL,
	store.RunApproval: wb.BotRunTrigger_BOT_RUN_TRIGGER_APPROVAL,
}

var runOutcomes = map[string]wb.BotRunOutcome{
	store.RunRunning: wb.BotRunOutcome_BOT_RUN_OUTCOME_RUNNING, store.RunSucceeded: wb.BotRunOutcome_BOT_RUN_OUTCOME_SUCCEEDED,
	store.RunFailed: wb.BotRunOutcome_BOT_RUN_OUTCOME_FAILED, store.RunTimedOut: wb.BotRunOutcome_BOT_RUN_OUTCOME_TIMED_OUT,
}

func botStatusFor(s string) wb.BotStatus {
	for k, v := range botStatusNames {
		if v == s {
			return k
		}
	}
	return wb.BotStatus_BOT_STATUS_UNSPECIFIED
}

// botErr maps the bot service's errors, then the common ones.
func botErr(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, bot.ErrInvalid):
		return status.Error(codes.InvalidArgument, err.Error())
	case errors.Is(err, bot.ErrPermission):
		return status.Error(codes.PermissionDenied, err.Error())
	case errors.Is(err, bot.ErrNotActive), errors.Is(err, store.ErrConflict):
		return status.Error(codes.FailedPrecondition, err.Error())
	}
	return toStatus(err)
}

func (s *Server) botPerson(ctx context.Context) (bot.Person, identity.Caller, error) {
	c, err := s.caller(ctx)
	if err != nil {
		return bot.Person{}, c, err
	}
	if s.Bots == nil {
		return bot.Person{}, c, status.Error(codes.Unavailable, "bots are not enabled on this server")
	}
	return bot.Person{ID: c.ID, Surface: c.Surface, Platform: s.has(c, authz.PlatformEngineer)}, c, nil
}

func (s *Server) botsOut(ctx context.Context, bots []store.Bot) []*wb.Bot {
	ids := make([]string, 0, len(bots))
	for _, b := range bots {
		ids = append(ids, b.OwnerID)
	}
	p := s.people(ctx, ids...)
	out := make([]*wb.Bot, 0, len(bots))
	for _, b := range bots {
		out = append(out, &wb.Bot{Id: b.ID, Name: b.Name, CrewId: b.CrewID, Spec: specOut(b), Status: botStatusFor(b.Status),
			Owner: p.person(b.OwnerID), Version: int32(b.Version), LastHeartbeatAt: tsPtr(b.LastHeartbeatAt), LastRunAt: tsPtr(b.LastRunAt),
			LastChangeAt: tsPtr(b.LastChangeAt), CreatedAt: tsp(b.CreatedAt), UpdatedAt: tsp(b.UpdatedAt)})
	}
	return out
}

func tsPtr(t *time.Time) *timestamppb.Timestamp {
	if t == nil {
		return nil
	}
	return tsp(*t)
}

func specOut(b store.Bot) *wb.BotSpec {
	sp := &wb.BotSpec{DisplayName: b.DisplayName, Goal: b.Goal, Agent: b.AgentRef, Model: b.Model, Triggers: b.Triggers,
		MemoryScope: b.MemoryScope, Lessons: b.LessonRefs, Autonomy: b.Autonomy, Handoff: b.Handoff,
		MaxRunsPerMergeRequest: int32(b.MaxRunsPerMergeRequest)}
	for _, x := range b.Schedules {
		sp.Schedules = append(sp.Schedules, &wb.BotSchedule{Name: x.Name, Cron: x.Cron, TimeZone: x.TimeZone, Prompt: x.Prompt, ScheduledRunId: x.ScheduledRunID})
	}
	if h := b.Heartbeat; h != nil {
		sp.Heartbeat = &wb.BotHeartbeat{Interval: durationpb.New(h.Interval.D()), Watcher: h.Watcher, Config: toStruct(h.Config)}
	}
	for _, m := range b.Milestones {
		sp.Milestones = append(sp.Milestones, &wb.BotMilestone{Id: m.ID, Title: m.Title, Status: m.Status, Note: m.Note, UpdatedAt: tsPtr(m.UpdatedAt)})
	}
	for _, g := range b.ToolGrants {
		sp.ToolGrants = append(sp.ToolGrants, &wb.ToolGrant{Server: g.Server, Tools: g.Tools})
	}
	for _, p := range b.Skills {
		sp.Skills = append(sp.Skills, &wb.SkillPin{Entry: p.Entry, Name: p.Name, Version: p.Version, Digest: p.Digest})
	}
	return sp
}

func skillsIn(in []*wb.SkillPin) []store.SkillPin {
	out := []store.SkillPin{}
	for _, p := range in {
		out = append(out, store.SkillPin{Entry: p.GetEntry(), Version: p.GetVersion(), Digest: p.GetDigest()})
	}
	return out
}

func schedulesIn(in []*wb.BotSchedule) []store.BotSchedule {
	out := []store.BotSchedule{}
	for _, x := range in {
		out = append(out, store.BotSchedule{Name: x.GetName(), Cron: x.GetCron(), TimeZone: x.GetTimeZone(), Prompt: x.GetPrompt()})
	}
	return out
}

func heartbeatIn(h *wb.BotHeartbeat) *store.BotHeartbeat {
	if h == nil {
		return nil
	}
	return &store.BotHeartbeat{Interval: duration.Duration(h.GetInterval().AsDuration()), Watcher: h.GetWatcher(), Config: h.GetConfig().AsMap()}
}

func grantsIn(in []*wb.ToolGrant) []store.ToolGrant {
	out := []store.ToolGrant{}
	for _, g := range in {
		out = append(out, store.ToolGrant{Server: g.GetServer(), Tools: g.GetTools()})
	}
	return out
}

func milestonesIn(in []*wb.BotMilestone) []store.BotMilestone {
	out := []store.BotMilestone{}
	for _, m := range in {
		out = append(out, store.BotMilestone{ID: m.GetId(), Title: m.GetTitle(), Status: m.GetStatus(), Note: m.GetNote()})
	}
	return out
}

func definitionIn(name string, sp *wb.BotSpec) bot.Definition {
	d := bot.Definition{APIVersion: bot.APIVersion, Kind: bot.KindBot, Metadata: bot.Metadata{Name: name, DisplayName: sp.GetDisplayName()},
		Spec: bot.Spec{Goal: sp.GetGoal(), Agent: sp.GetAgent(), Model: sp.GetModel(), Triggers: sp.GetTriggers(), MemoryScope: sp.GetMemoryScope(),
			ToolGrants: grantsIn(sp.GetToolGrants()), Lessons: sp.GetLessons(), Skills: skillsIn(sp.GetSkills()), Autonomy: sp.GetAutonomy(), Handoff: sp.GetHandoff(),
			MaxRunsPerMergeRequest: int(sp.GetMaxRunsPerMergeRequest())}}
	for _, x := range schedulesIn(sp.GetSchedules()) {
		d.Spec.Schedules = append(d.Spec.Schedules, bot.Schedule{Name: x.Name, Cron: x.Cron, TimeZone: x.TimeZone, Prompt: x.Prompt})
	}
	if h := heartbeatIn(sp.GetHeartbeat()); h != nil {
		d.Spec.Heartbeat = &bot.Heartbeat{Interval: h.Interval, Watcher: h.Watcher, Config: h.Config}
	}
	for _, m := range sp.GetMilestones() {
		d.Spec.Milestones = append(d.Spec.Milestones, bot.Milestone{ID: m.GetId(), Title: m.GetTitle()})
	}
	return d
}

// changeIn builds a change from the fields an update mask names.
func changeIn(sp *wb.BotSpec, paths []string) (bot.Change, error) {
	var c bot.Change
	if len(paths) == 0 {
		return c, status.Error(codes.InvalidArgument, "name the fields to change in update_mask")
	}
	str := func(v string) *string { return &v }
	for _, p := range paths {
		switch strings.TrimPrefix(p, "spec.") {
		case "goal":
			c.Goal = str(sp.GetGoal())
		case "model":
			c.Model = str(sp.GetModel())
		case "agent":
			c.Agent = str(sp.GetAgent())
		case "display_name":
			c.DisplayName = str(sp.GetDisplayName())
		case "memory_scope":
			c.MemoryScope = str(sp.GetMemoryScope())
		case "triggers":
			t := append([]string{}, sp.GetTriggers()...)
			c.Triggers = &t
		case "lessons":
			l := append([]string{}, sp.GetLessons()...)
			c.Lessons = &l
		case "skills":
			k := skillsIn(sp.GetSkills())
			c.Skills = &k
		case "schedules":
			x := schedulesIn(sp.GetSchedules())
			c.Schedules = &x
		case "tool_grants":
			g := grantsIn(sp.GetToolGrants())
			c.ToolGrants = &g
		case "milestones":
			m := milestonesIn(sp.GetMilestones())
			c.Milestones = &m
		case "autonomy":
			c.Autonomy = str(sp.GetAutonomy())
		case "handoff":
			h := sp.GetHandoff()
			c.Handoff = &h
		case "max_runs_per_merge_request":
			n := int(sp.GetMaxRunsPerMergeRequest())
			c.MaxRunsPerMergeRequest = &n
		case "heartbeat":
			if h := heartbeatIn(sp.GetHeartbeat()); h != nil {
				c.Heartbeat = h
			} else {
				c.ClearHeartbeat = true
			}
		default:
			return c, status.Errorf(codes.InvalidArgument, "%q is not a bot field that can be changed", p)
		}
	}
	return c, nil
}

// mayAddBot: a person adds a bot to a crew, by creating or importing one,
// only when they belong to it, as a member or a maintainer; platform
// engineers may add a bot to any crew. Crews are a security boundary: the
// bot runs as the crew's Agent, with its key, budget and tools, and its
// creator owns it and may turn it on. Without crews nobody belongs, so only
// platform engineers add bots. A crew the person is not in reads the same
// as one that does not exist.
func (s *Server) mayAddBot(ctx context.Context, p bot.Person, c identity.Caller, crewID string) error {
	if crewID == "" {
		return status.Error(codes.InvalidArgument, "crew_id is required")
	}
	if p.Platform {
		return nil
	}
	if s.Crews == nil {
		return status.Error(codes.PermissionDenied, "only platform engineers add bots while crews are off")
	}
	role, err := s.Crews.RoleOf(ctx, c.ID, c.Groups, crewID)
	if err != nil {
		return toStatus(err)
	}
	if role == crew.None {
		return status.Error(codes.PermissionDenied, "you can add bots only to a crew you belong to")
	}
	return nil
}

// CreateBot implements BotService. A member of a crew who may use agents
// may draft a bot in it; it does nothing until resumed.
func (s *Server) CreateBot(ctx context.Context, req *wb.CreateBotRequest) (*wb.CreateBotResponse, error) {
	p, c, err := s.botPerson(ctx)
	if err != nil {
		return nil, err
	}
	if !s.has(c, authz.Requester) {
		return nil, status.Error(codes.PermissionDenied, "you may not create bots")
	}
	if err := s.mayAddBot(ctx, p, c, req.GetCrewId()); err != nil {
		return nil, err
	}
	b, err := s.Bots.Create(ctx, p, req.GetCrewId(), definitionIn(req.GetName(), req.GetSpec()))
	if err != nil {
		return nil, botErr(err)
	}
	return &wb.CreateBotResponse{Bot: s.botsOut(ctx, []store.Bot{b})[0]}, nil
}

// GetBot implements BotService. Bots are visible to everyone signed in, as
// the app catalogue is: knowing what acts in the organisation is the point.
func (s *Server) GetBot(ctx context.Context, req *wb.GetBotRequest) (*wb.GetBotResponse, error) {
	if _, _, err := s.botPerson(ctx); err != nil {
		return nil, err
	}
	b, err := s.Bots.Get(ctx, req.GetId())
	if err != nil {
		return nil, botErr(err)
	}
	sources, err := s.Bots.WorkSources(ctx, b)
	if err != nil {
		return nil, botErr(err)
	}
	out := &wb.GetBotResponse{Bot: s.botsOut(ctx, []store.Bot{b})[0]}
	for _, w := range sources {
		out.TakesWorkFrom = append(out.TakesWorkFrom, &wb.BotWorkSource{Kind: w.Kind, Id: w.ID, Name: w.Name})
	}
	if len(b.Skills) > 0 && s.Library != nil {
		skills, err := s.Library.SkillStatuses(ctx, b.CrewID, b.Skills)
		if err != nil {
			return nil, botErr(err)
		}
		for _, k := range skills {
			out.Skills = append(out.Skills, &wb.BotSkillStatus{Entry: k.Entry, Name: k.Name, Version: k.Version, NewerVersion: k.NewerVersion, Problem: k.Problem})
		}
	}
	return out, nil
}

// ListBotTemplates implements BotService: the seeds built into the server.
func (s *Server) ListBotTemplates(ctx context.Context, _ *wb.ListBotTemplatesRequest) (*wb.ListBotTemplatesResponse, error) {
	if _, _, err := s.botPerson(ctx); err != nil {
		return nil, err
	}
	defs, err := bot.Templates()
	if err != nil {
		return nil, status.Error(codes.Internal, "internal error")
	}
	out := &wb.ListBotTemplatesResponse{ToolAutonomy: bot.ToolAutonomy()}
	for _, d := range defs {
		sp := specOut(d.Record())
		// Which work a bot takes is computed now (decision 16): a new bot
		// gets no triggers.
		sp.Triggers = nil
		out.Templates = append(out.Templates, &wb.BotTemplate{Name: d.Metadata.Name, Spec: sp})
	}
	return out, nil
}

// ListBotModels implements BotService: the gateway's chat models, read by
// the server with the gateway's master key, narrowed to the organisation's
// model list (and the default) when there is one, and to what the crew
// allows when the request names a crew. A gateway that is not
// configured or does not answer is reported, not an error, so the web app
// can fall back to a text field.
func (s *Server) ListBotModels(ctx context.Context, req *wb.ListBotModelsRequest) (*wb.ListBotModelsResponse, error) {
	if _, _, err := s.botPerson(ctx); err != nil {
		return nil, err
	}
	out := &wb.ListBotModelsResponse{DefaultModel: s.DefaultBotModel}
	if s.Models == nil {
		out.UnavailableReason = "no model gateway is configured"
		return out, nil
	}
	names, err := s.Models.ChatModels(ctx)
	if err != nil {
		slog.WarnContext(ctx, "list gateway models", "error", err)
		out.UnavailableReason = "the model gateway did not answer"
		return out, nil
	}
	// A crew's bots are offered only what the crew allows (P0.11). A crew
	// the caller cannot see, or that does not exist, narrows nothing: the
	// names are no secret, and saving the bot is refused anyway.
	var crewAllows []string
	if id := req.GetCrewId(); id != "" && s.Crews != nil {
		if crewAllows, err = s.Crews.AllowedModels(ctx, id); err != nil {
			crewAllows = nil
		}
	}
	for _, n := range names {
		if crewAllows != nil && !slices.Contains(crewAllows, n) {
			continue
		}
		if slices.Contains(s.HiddenBotModels, n) {
			continue
		}
		if len(s.BotModelList) > 0 && n != s.DefaultBotModel && !slices.Contains(s.BotModelList, n) {
			continue
		}
		out.Models = append(out.Models, &wb.BotModel{Name: n, Family: crew.ModelFamily(n)})
	}
	if len(out.Models) == 0 {
		out.UnavailableReason = "the model gateway serves no chat models"
	}
	return out, nil
}

// ListBots implements BotService.
func (s *Server) ListBots(ctx context.Context, req *wb.ListBotsRequest) (*wb.ListBotsResponse, error) {
	p, _, err := s.botPerson(ctx)
	if err != nil {
		return nil, err
	}
	f := store.BotFilter{CrewID: req.GetCrewId(), Status: botStatusNames[req.GetStatus()]}
	if req.GetMine() {
		f.OwnerID = p.ID
	}
	pg := page(req.GetPage())
	bots, err := s.Bots.List(ctx, f, pg)
	if err != nil {
		return nil, botErr(err)
	}
	return &wb.ListBotsResponse{Bots: s.botsOut(ctx, bots), Page: nextPage(pg, len(bots))}, nil
}

// UpdateBot implements BotService: a direct, audited change by the owner
// or a platform engineer.
func (s *Server) UpdateBot(ctx context.Context, req *wb.UpdateBotRequest) (*wb.UpdateBotResponse, error) {
	p, _, err := s.botPerson(ctx)
	if err != nil {
		return nil, err
	}
	c, err := changeIn(req.GetSpec(), req.GetUpdateMask().GetPaths())
	if err != nil {
		return nil, err
	}
	b, err := s.Bots.Update(ctx, p, req.GetId(), int(req.GetVersion()), c)
	if err != nil {
		return nil, botErr(err)
	}
	return &wb.UpdateBotResponse{Bot: s.botsOut(ctx, []store.Bot{b})[0]}, nil
}

func (s *Server) setBotStatus(ctx context.Context, id, to, reason string) (*wb.Bot, error) {
	p, _, err := s.botPerson(ctx)
	if err != nil {
		return nil, err
	}
	b, err := s.Bots.SetStatus(ctx, p, id, to, reason)
	if err != nil {
		return nil, botErr(err)
	}
	return s.botsOut(ctx, []store.Bot{b})[0], nil
}

// PauseBot implements BotService.
func (s *Server) PauseBot(ctx context.Context, req *wb.PauseBotRequest) (*wb.PauseBotResponse, error) {
	b, err := s.setBotStatus(ctx, req.GetId(), store.BotPaused, req.GetReason())
	if err != nil {
		return nil, err
	}
	return &wb.PauseBotResponse{Bot: b}, nil
}

// ResumeBot implements BotService.
func (s *Server) ResumeBot(ctx context.Context, req *wb.ResumeBotRequest) (*wb.ResumeBotResponse, error) {
	b, err := s.setBotStatus(ctx, req.GetId(), store.BotActive, req.GetReason())
	if err != nil {
		return nil, err
	}
	return &wb.ResumeBotResponse{Bot: b}, nil
}

// RetireBot implements BotService.
func (s *Server) RetireBot(ctx context.Context, req *wb.RetireBotRequest) (*wb.RetireBotResponse, error) {
	b, err := s.setBotStatus(ctx, req.GetId(), store.BotRetired, req.GetReason())
	if err != nil {
		return nil, err
	}
	return &wb.RetireBotResponse{Bot: b}, nil
}

// ListBotRuns implements BotService.
func (s *Server) ListBotRuns(ctx context.Context, req *wb.ListBotRunsRequest) (*wb.ListBotRunsResponse, error) {
	if _, _, err := s.botPerson(ctx); err != nil {
		return nil, err
	}
	pg := page(req.GetPage())
	runs, err := s.Bots.ListRuns(ctx, req.GetBotId(), pg)
	if err != nil {
		return nil, botErr(err)
	}
	out := make([]*wb.BotRun, 0, len(runs))
	for _, r := range runs {
		out = append(out, &wb.BotRun{Id: r.ID, BotId: r.BotID, Trigger: runTriggers[r.Trigger], TriggerRef: r.TriggerRef, Summary: r.Summary,
			SessionId: r.SessionID, StartedAt: tsp(r.StartedAt), FinishedAt: tsPtr(r.FinishedAt), Outcome: runOutcomes[r.Outcome],
			CostCents: r.CostMicros / 10_000})
	}
	return &wb.ListBotRunsResponse{Runs: out, Page: nextPage(pg, len(runs))}, nil
}

// ExportBot implements BotService.
func (s *Server) ExportBot(ctx context.Context, req *wb.ExportBotRequest) (*wb.ExportBotResponse, error) {
	p, _, err := s.botPerson(ctx)
	if err != nil {
		return nil, err
	}
	d, err := s.Bots.Export(ctx, p, req.GetId())
	if err != nil {
		return nil, botErr(err)
	}
	doc, err := d.Marshal()
	if err != nil {
		return nil, status.Error(codes.Internal, "internal error")
	}
	return &wb.ExportBotResponse{Document: string(doc)}, nil
}

// ImportBot implements BotService. As with CreateBot, only a member of the
// crew (or a platform engineer) imports a bot into it.
func (s *Server) ImportBot(ctx context.Context, req *wb.ImportBotRequest) (*wb.ImportBotResponse, error) {
	p, c, err := s.botPerson(ctx)
	if err != nil {
		return nil, err
	}
	if !s.has(c, authz.Requester) {
		return nil, status.Error(codes.PermissionDenied, "you may not create bots")
	}
	if err := s.mayAddBot(ctx, p, c, req.GetCrewId()); err != nil {
		return nil, err
	}
	if len(req.GetDocument()) > 256<<10 {
		return nil, status.Error(codes.InvalidArgument, "document is too large")
	}
	b, err := s.Bots.Import(ctx, p, req.GetCrewId(), []byte(req.GetDocument()))
	if err != nil {
		return nil, botErr(err)
	}
	return &wb.ImportBotResponse{Bot: s.botsOut(ctx, []store.Bot{b})[0]}, nil
}
