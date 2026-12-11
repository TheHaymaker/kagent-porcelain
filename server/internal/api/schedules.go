package api

import (
	"context"
	"errors"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	wb "github.com/thehaymaker/kagent-porcelain/server/gen/workbench/v1"
	"github.com/thehaymaker/kagent-porcelain/server/internal/kagent"
	"github.com/thehaymaker/kagent-porcelain/server/internal/schedule"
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

var _ wb.ScheduleServiceServer = (*Server)(nil)
