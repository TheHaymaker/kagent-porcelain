// Package schedule changes kagent scheduled runs on a person's behalf and
// records each change in the audit trail, so the Activity page shows who
// created, changed, paused, resumed or deleted a schedule.
//
// The calls go to kagent's own ScheduledRunService on loopback as the
// person, so kagent's authorization applies exactly as before; reads stay
// on kagent's API. A schedule a bot owns is the bot's (ADR 0010): it is
// changed through the bot, which keeps the two in step and audits it.
package schedule

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/kagent"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// Errors the API maps to status codes.
var (
	ErrInvalid = errors.New("invalid")
	// ErrBotOwned means the schedule is a bot's and is changed on the bot.
	ErrBotOwned = errors.New("owned by a bot")
)

// Audit event types. The Activity page filters on the "schedule." prefix.
const (
	EventCreated = "schedule.created"
	EventUpdated = "schedule.updated"
	EventPaused  = "schedule.paused"
	EventResumed = "schedule.resumed"
	EventDeleted = "schedule.deleted"
)

// Client is the part of kagent's ScheduledRunService schedules use;
// kagent.Loopback implements it.
type Client interface {
	CreateSchedule(ctx context.Context, as, agent string, c kagent.ScheduleConfig) (kagent.Schedule, error)
	GetSchedule(ctx context.Context, as, id string) (kagent.Schedule, error)
	UpdateSchedule(ctx context.Context, as, id, etag string, c kagent.ScheduleConfig) (kagent.Schedule, error)
	DeleteSchedule(ctx context.Context, as, id string) error
}

// BotFinder says which bot owns a scheduled run; store.Store implements it.
type BotFinder interface {
	BotForSchedule(ctx context.Context, scheduledRunID string) (store.Bot, error)
}

// Person is the signed-in person acting.
type Person struct {
	ID      string
	Surface string
}

// Service changes schedules and audits each change.
type Service struct {
	Kagent Client
	Bots   BotFinder
	Audit  audit.Recorder
	// Reports, when set, turns on scheduled reports (reports.go).
	Reports ReportStore
	// ReportAgent (namespace/name) runs scheduled reports; empty takes the
	// agent each report names.
	ReportAgent string
}

func invalid(f string, a ...any) error { return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(f, a...)) }

func (s *Service) record(ctx context.Context, p Person, typ, summary string, sch kagent.Schedule, extra map[string]any) {
	if s.Audit == nil {
		return
	}
	d := map[string]any{"scheduleId": sch.ID, "agent": sch.Agent, "name": sch.Config.Name, "cron": sch.Config.Cron,
		"timeZone": sch.Config.TimeZone, "paused": sch.Config.Paused}
	for k, v := range extra {
		d[k] = v
	}
	s.Audit.Record(ctx, store.AuditEvent{Type: typ, ActorID: p.ID, Surface: p.Surface, Summary: summary, Detail: d})
}

func checkConfig(c kagent.ScheduleConfig) error {
	switch {
	case strings.TrimSpace(c.Prompt) == "":
		return invalid("say what the schedule should do each time (prompt)")
	case len(strings.Fields(c.Cron)) != 5:
		return invalid("the schedule must be a five-field cron expression")
	case len([]rune(c.Name)) > 200:
		return invalid("the name is too long")
	}
	return nil
}

// Create creates a schedule for an agent as the person.
func (s *Service) Create(ctx context.Context, p Person, agent string, c kagent.ScheduleConfig) (kagent.Schedule, error) {
	c.Name, c.Prompt = strings.TrimSpace(c.Name), strings.TrimSpace(c.Prompt)
	if err := checkConfig(c); err != nil {
		return kagent.Schedule{}, err
	}
	if ns, name, ok := strings.Cut(agent, "/"); !ok || ns == "" || name == "" {
		return kagent.Schedule{}, invalid("agent must be namespace/name")
	}
	sch, err := s.Kagent.CreateSchedule(ctx, p.ID, agent, c)
	if err != nil {
		return sch, err
	}
	state := "active"
	if sch.Config.Paused {
		state = "paused"
	}
	s.record(ctx, p, EventCreated, fmt.Sprintf("Created schedule %q for %s (%s, %s)", sch.Config.Name, sch.Agent, sch.Config.Cron, state), sch,
		map[string]any{"prompt": sch.Config.Prompt})
	return sch, nil
}

// load reads a schedule as the person and refuses one a bot owns.
func (s *Service) load(ctx context.Context, p Person, id string) (kagent.Schedule, error) {
	if id == "" {
		return kagent.Schedule{}, invalid("schedule_id is required")
	}
	sch, err := s.Kagent.GetSchedule(ctx, p.ID, id)
	if err != nil {
		return sch, err
	}
	if s.Bots != nil {
		b, err := s.Bots.BotForSchedule(ctx, id)
		switch {
		case err == nil:
			return sch, fmt.Errorf("%w: schedule %q belongs to bot %s; pause, change or retire it on the bot's page, which keeps the two in step", ErrBotOwned, sch.Config.Name, b.Name)
		case !errors.Is(err, store.ErrNotFound):
			return sch, err
		}
	}
	return sch, nil
}

// reportFor says whether a scheduled run sends a report, and which.
func (s *Service) reportFor(ctx context.Context, id string) (store.ReportSchedule, bool, error) {
	if s.Reports == nil {
		return store.ReportSchedule{}, false, nil
	}
	r, err := s.Reports.ReportForSchedule(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return r, false, nil
	}
	return r, err == nil, err
}

// Update is a change to a schedule; only the fields in the mask change.
type Update struct {
	Name     string
	Cron     string
	TimeZone string
	Prompt   string
	Paused   bool
}

// Update changes the fields in mask ("name", "cron", "time_zone", "prompt",
// "paused"). Pausing or resuming alone is recorded as schedule.paused or
// schedule.resumed; anything else as schedule.updated with what changed.
func (s *Service) Update(ctx context.Context, p Person, id string, mask []string, u Update) (kagent.Schedule, error) {
	if len(mask) == 0 {
		return kagent.Schedule{}, invalid("say which fields to change (update_mask)")
	}
	sch, err := s.load(ctx, p, id)
	if err != nil {
		return sch, err
	}
	report, isReport, err := s.reportFor(ctx, id)
	if err != nil {
		return sch, err
	}
	before := sch.Config
	c := sch.Config
	for _, f := range mask {
		if f == "prompt" && isReport {
			return sch, invalid("%q is a scheduled report: its query is saved with it, so ask for the report again to change what it shows", report.Title)
		}
		switch f {
		case "name":
			c.Name = strings.TrimSpace(u.Name)
		case "cron":
			c.Cron = strings.TrimSpace(u.Cron)
		case "time_zone":
			c.TimeZone = strings.TrimSpace(u.TimeZone)
		case "prompt":
			c.Prompt = strings.TrimSpace(u.Prompt)
		case "paused":
			c.Paused = u.Paused
		default:
			return sch, invalid("%s cannot be changed", f)
		}
	}
	if err := checkConfig(c); err != nil {
		return sch, err
	}
	var changed []string
	for _, f := range []struct {
		name    string
		was, is any
	}{{"name", before.Name, c.Name}, {"cron", before.Cron, c.Cron}, {"time_zone", before.TimeZone, c.TimeZone},
		{"prompt", before.Prompt, c.Prompt}, {"paused", before.Paused, c.Paused}} {
		if f.was != f.is {
			changed = append(changed, f.name)
		}
	}
	if len(changed) == 0 {
		return sch, nil
	}
	updated, err := s.Kagent.UpdateSchedule(ctx, p.ID, id, sch.Etag, c)
	if err != nil {
		return updated, err
	}
	if updated.ID == "" {
		updated = sch
		updated.Config = c
	}
	if isReport {
		if err := s.Reports.SetReportScheduleTiming(ctx, id, c.Name, c.Cron, c.TimeZone); err != nil {
			return updated, err
		}
	}
	typ, summary := EventUpdated, fmt.Sprintf("Changed schedule %q: %s", c.Name, strings.Join(changed, ", "))
	if len(changed) == 1 && changed[0] == "paused" {
		typ, summary = EventResumed, fmt.Sprintf("Resumed schedule %q", c.Name)
		if c.Paused {
			typ, summary = EventPaused, fmt.Sprintf("Paused schedule %q", c.Name)
		}
	}
	s.record(ctx, p, typ, summary, updated, map[string]any{"fields": changed,
		"before": map[string]any{"name": before.Name, "cron": before.Cron, "timeZone": before.TimeZone, "prompt": before.Prompt, "paused": before.Paused},
		"after":  map[string]any{"name": c.Name, "cron": c.Cron, "timeZone": c.TimeZone, "prompt": c.Prompt, "paused": c.Paused}})
	return updated, nil
}

// Delete deletes a schedule as the person. It will not run again.
func (s *Service) Delete(ctx context.Context, p Person, id string) error {
	sch, err := s.load(ctx, p, id)
	if err != nil {
		return err
	}
	if err := s.Kagent.DeleteSchedule(ctx, p.ID, id); err != nil {
		return err
	}
	if s.Reports != nil {
		if err := s.Reports.DeleteReportForSchedule(ctx, id); err != nil {
			return err
		}
	}
	s.record(ctx, p, EventDeleted, fmt.Sprintf("Deleted schedule %q", sch.Config.Name), sch, nil)
	return nil
}
