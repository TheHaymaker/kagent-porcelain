package kagent

import (
	"context"
	"fmt"
	"strings"

	kagentv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
	"google.golang.org/grpc"

	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// ScheduleConfig is what a kagent scheduled run does and when.
type ScheduleConfig struct {
	Name     string
	Cron     string
	TimeZone string
	Prompt   string
	Paused   bool
}

// Schedule is a kagent scheduled run.
type Schedule struct {
	ID      string
	Agent   string // namespace/name
	Creator string
	Etag    string
	Config  ScheduleConfig
}

func scheduleOut(r *kagentv1.ScheduledRun) Schedule {
	c := r.GetConfig()
	s := Schedule{ID: r.GetId(), Creator: r.GetCreator(), Etag: r.GetEtag(),
		Config: ScheduleConfig{Name: c.GetName(), Cron: c.GetSchedule(), TimeZone: c.GetTimeZone(), Prompt: c.GetPrompt(), Paused: c.GetPaused()}}
	if a := r.GetAgent(); a != nil {
		s.Agent = a.GetNamespace() + "/" + a.GetName()
	}
	return s
}

func scheduleConfig(c ScheduleConfig) *kagentv1.ScheduledRunConfig {
	return &kagentv1.ScheduledRunConfig{Name: c.Name, Schedule: c.Cron, TimeZone: c.TimeZone, Prompt: c.Prompt, Paused: c.Paused}
}

func (l *Loopback) scheduleCreds(as string) grpc.CallOption {
	return grpc.PerRPCCredentials(bearer{l.minter.Mint(as, "", "schedule")})
}

// CreateSchedule creates a scheduled run as asPrincipal, so kagent's own
// authorization applies exactly as it would to the person.
func (l *Loopback) CreateSchedule(ctx context.Context, as, agent string, c ScheduleConfig) (Schedule, error) {
	ns, name, ok := strings.Cut(agent, "/")
	if !ok || ns == "" || name == "" {
		return Schedule{}, fmt.Errorf("agent %q is not namespace/name", agent)
	}
	resp, err := kagentv1.NewScheduledRunServiceClient(l.conn).CreateScheduledRun(ctx, &kagentv1.CreateScheduledRunRequest{
		Agent: &kagentv1.ResourceReference{Namespace: ns, Name: name}, RequestId: store.NewID("req"), Config: scheduleConfig(c)}, l.scheduleCreds(as))
	if err != nil {
		return Schedule{}, err
	}
	return scheduleOut(resp.GetScheduledRun()), nil
}

// GetSchedule reads a scheduled run as asPrincipal.
func (l *Loopback) GetSchedule(ctx context.Context, as, id string) (Schedule, error) {
	resp, err := kagentv1.NewScheduledRunServiceClient(l.conn).GetScheduledRun(ctx, &kagentv1.GetScheduledRunRequest{ScheduledRunId: id}, l.scheduleCreds(as))
	if err != nil {
		return Schedule{}, err
	}
	return scheduleOut(resp.GetScheduledRun()), nil
}

// UpdateSchedule replaces a scheduled run's configuration as asPrincipal;
// etag is the version read.
func (l *Loopback) UpdateSchedule(ctx context.Context, as, id, etag string, c ScheduleConfig) (Schedule, error) {
	resp, err := kagentv1.NewScheduledRunServiceClient(l.conn).UpdateScheduledRun(ctx, &kagentv1.UpdateScheduledRunRequest{
		ScheduledRunId: id, Etag: etag, Config: scheduleConfig(c)}, l.scheduleCreds(as))
	if err != nil {
		return Schedule{}, err
	}
	return scheduleOut(resp.GetScheduledRun()), nil
}

// DeleteSchedule deletes a scheduled run as asPrincipal.
func (l *Loopback) DeleteSchedule(ctx context.Context, as, id string) error {
	_, err := kagentv1.NewScheduledRunServiceClient(l.conn).DeleteScheduledRun(ctx, &kagentv1.DeleteScheduledRunRequest{ScheduledRunId: id}, l.scheduleCreds(as))
	return err
}
