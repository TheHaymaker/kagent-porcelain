package api

import (
	"context"
	"errors"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	wb "github.com/thehaymaker/kagent-porcelain/server/gen/workbench/v1"
	"github.com/thehaymaker/kagent-porcelain/server/internal/kagent"
	"github.com/thehaymaker/kagent-porcelain/server/internal/schedule"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

func (s *Server) schedulePerson(ctx context.Context) (schedule.Person, error) {
	c, err := s.caller(ctx)
	if err != nil {
		return schedule.Person{}, err
	}
	if s.Schedules == nil {
		return schedule.Person{}, status.Error(codes.Unimplemented, "schedules are not set up on this deployment")
	}
	return schedule.Person{ID: c.ID, Surface: c.Surface}, nil
}

func scheduleStatus(err error) error {
	switch {
	case errors.Is(err, schedule.ErrInvalid):
		return status.Error(codes.InvalidArgument, err.Error())
	case errors.Is(err, schedule.ErrBotOwned):
		return status.Error(codes.FailedPrecondition, err.Error())
	}
	return toStatus(err)
}

func scheduleOut(sch kagent.Schedule) *wb.Schedule {
	c := sch.Config
	return &wb.Schedule{Id: sch.ID, Agent: sch.Agent,
		Config: &wb.ScheduleConfig{Name: c.Name, Cron: c.Cron, TimeZone: c.TimeZone, Prompt: c.Prompt, Paused: c.Paused}}
}

// CreateSchedule implements ScheduleService.
func (s *Server) CreateSchedule(ctx context.Context, req *wb.CreateScheduleRequest) (*wb.CreateScheduleResponse, error) {
	p, err := s.schedulePerson(ctx)
	if err != nil {
		return nil, err
	}
	c := req.GetConfig()
	sch, err := s.Schedules.Create(ctx, p, req.GetAgent(), kagent.ScheduleConfig{Name: c.GetName(), Cron: c.GetCron(), TimeZone: c.GetTimeZone(),
		Prompt: c.GetPrompt(), Paused: c.GetPaused()})
	if err != nil {
		return nil, scheduleStatus(err)
	}
	return &wb.CreateScheduleResponse{Schedule: scheduleOut(sch)}, nil
}

// UpdateSchedule implements ScheduleService.
func (s *Server) UpdateSchedule(ctx context.Context, req *wb.UpdateScheduleRequest) (*wb.UpdateScheduleResponse, error) {
	p, err := s.schedulePerson(ctx)
	if err != nil {
		return nil, err
	}
	c := req.GetConfig()
	sch, err := s.Schedules.Update(ctx, p, req.GetScheduleId(), req.GetUpdateMask(), schedule.Update{Name: c.GetName(), Cron: c.GetCron(),
		TimeZone: c.GetTimeZone(), Prompt: c.GetPrompt(), Paused: c.GetPaused()})
	if err != nil {
		return nil, scheduleStatus(err)
	}
	return &wb.UpdateScheduleResponse{Schedule: scheduleOut(sch)}, nil
}

// DeleteSchedule implements ScheduleService.
func (s *Server) DeleteSchedule(ctx context.Context, req *wb.DeleteScheduleRequest) (*wb.DeleteScheduleResponse, error) {
	p, err := s.schedulePerson(ctx)
	if err != nil {
		return nil, err
	}
	if err := s.Schedules.Delete(ctx, p, req.GetScheduleId()); err != nil {
		return nil, scheduleStatus(err)
	}
	return &wb.DeleteScheduleResponse{}, nil
}

var reportCardKinds = map[string]wb.ReportCardKind{"table": wb.ReportCardKind_REPORT_CARD_KIND_TABLE, "bar": wb.ReportCardKind_REPORT_CARD_KIND_BAR,
	"line": wb.ReportCardKind_REPORT_CARD_KIND_LINE}

func reportScheduleOut(r store.ReportSchedule) *wb.ReportSchedule {
	return &wb.ReportSchedule{Id: r.ID, OwnerId: r.OwnerID, Title: r.Title, Question: r.Question, Query: r.Query, Source: r.Source,
		CardKind: reportCardKinds[r.CardKind], CardFormat: r.CardFormat, Agent: r.Agent, ScheduleId: r.ScheduledRunID, Cron: r.Cron,
		TimeZone: r.TimeZone, SessionId: r.SessionID, HoldReason: r.HoldReason, CreatedAt: timestamppb.New(r.CreatedAt)}
}

// ListReportSchedules implements ScheduleService.
func (s *Server) ListReportSchedules(ctx context.Context, _ *wb.ListReportSchedulesRequest) (*wb.ListReportSchedulesResponse, error) {
	p, err := s.schedulePerson(ctx)
	if err != nil {
		return nil, err
	}
	list, err := s.Schedules.ListReports(ctx, p)
	if err != nil {
		return nil, scheduleStatus(err)
	}
	out := &wb.ListReportSchedulesResponse{}
	for _, r := range list {
		out.ReportSchedules = append(out.ReportSchedules, reportScheduleOut(r))
	}
	return out, nil
}

var _ wb.ScheduleServiceServer = (*Server)(nil)
