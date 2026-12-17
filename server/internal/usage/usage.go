// Package usage meters spend and enforces limits. Usage arrives from the
// model gateway, which sees every model call whatever the agent runtime, so
// Claude Code and Codex are metered as accurately as kagent's own runtimes.
package usage

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/thehaymaker/kagent-porcelain/server/internal/notify"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// Notifier is notify.Notifier's sending half.
type Notifier interface {
	Notify(ctx context.Context, personIDs []string, n notify.Notice)
}

// ErrInvalid marks a report that can never be recorded: no one to bill, no
// model, or negative amounts. Sending it again changes nothing.
var ErrInvalid = errors.New("invalid usage report")

// Meter records usage and checks limits.
type Meter struct {
	Store  *store.Store
	Notify Notifier
	Now    func() time.Time
}

func (m *Meter) now() time.Time {
	if m.Now != nil {
		return m.Now()
	}
	return time.Now()
}

// MonthStart is the start of the current calendar month in UTC.
func MonthStart(t time.Time) time.Time {
	t = t.UTC()
	return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC)
}

// Record stores one call's usage and warns the person if it took them over
// a limit. A crew's bot may spend with no person behind the call; that usage
// is the crew's, and person limits do not apply to it.
func (m *Meter) Record(ctx context.Context, u store.UsageRecord) error {
	if (u.PersonID == "" && u.CrewID == "") || u.Model == "" {
		return fmt.Errorf("%w: usage needs a person or a crew, and a model", ErrInvalid)
	}
	if u.InputTokens < 0 || u.OutputTokens < 0 || u.CostMicros < 0 {
		return fmt.Errorf("%w: usage cannot be negative", ErrInvalid)
	}
	if err := m.Store.RecordUsage(ctx, u); err != nil {
		return err
	}
	if u.BotID != "" {
		m.warnBot(ctx, u.BotID)
	}
	if u.PersonID == "" {
		return nil
	}
	status, err := m.Check(ctx, u.PersonID, nil)
	if err == nil && status.Over && m.Notify != nil {
		m.Notify.Notify(ctx, []string{u.PersonID}, notify.Notice{Kind: notify.LimitReached, Title: "You have reached your spend limit",
			Body: fmt.Sprintf("You have spent $%.2f of $%.2f this month.", float64(status.SpentCents)/100, float64(status.LimitCents)/100),
			Link: "/usage", DedupeKey: "limit:" + MonthStart(m.now()).Format("2006-01")})
	}
	if u.CrewID != "" {
		m.warnCrew(ctx, u.CrewID)
	}
	return nil
}

// CheckCrew returns where a crew stands against its own budget. A crew
// without a budget is never over. A crew's budget is separate from its
// members' personal and team limits: bots spend through the crew's key.
func (m *Meter) CheckCrew(ctx context.Context, crewID string) (Status, error) {
	limits, err := m.Store.Limits(ctx)
	if err != nil {
		return Status{}, err
	}
	for _, l := range limits {
		if l.Subject != "crew" || l.SubjectID != crewID {
			continue
		}
		spent, err := m.Store.CrewSpentMicros(ctx, crewID, MonthStart(m.now()))
		if err != nil {
			return Status{}, err
		}
		s := Status{SpentCents: spent / 10_000, LimitCents: l.MonthlyCents, Subject: "crew:" + crewID}
		s.Over = s.SpentCents >= s.LimitCents
		return s, nil
	}
	return Status{}, nil
}

// ErrBudgetSpent is why a start was refused: whoever pays for it has spent
// this month's budget. It is a refusal, not trouble that may pass: the work
// waits until a maintainer raises the budget or the month turns.
var ErrBudgetSpent = errors.New("budget spent")

// ErrBotCap is why a bot's start was refused: the bot is at its own monthly
// cap (P0.13). It also matches ErrBudgetSpent; the rest of the crew still
// runs.
var ErrBotCap = errors.New("bot cap reached")

// spent is a refusal whose text is the reason as people read it, e.g.
// "crew budget spent: ...", and which matches ErrBudgetSpent (and ErrBotCap
// for a bot's cap).
type spent struct {
	msg string
	bot bool
}

func (e spent) Error() string { return e.msg }
func (e spent) Is(target error) bool {
	return target == ErrBudgetSpent || (e.bot && target == ErrBotCap)
}

// AllowCrew refuses, with an error wrapping ErrBudgetSpent and saying "crew
// budget spent", a start a crew would pay for once it is at its budget. A
// crew without a budget is always allowed.
func (m *Meter) AllowCrew(ctx context.Context, crewID string) error {
	if crewID == "" {
		return nil
	}
	st, err := m.CheckCrew(ctx, crewID)
	if err != nil {
		return err
	}
	if st.Over {
		return spent{msg: fmt.Sprintf("crew budget spent: the crew has spent %s of its %s budget this month", dollars(st.SpentCents), dollars(st.LimitCents))}
	}
	return nil
}

// AllowPerson refuses a start a person would pay for (a personal goal) once
// they are at any limit that applies to them, their own or their team's.
func (m *Meter) AllowPerson(ctx context.Context, personID string) error {
	if personID == "" {
		return nil
	}
	st, err := m.Check(ctx, personID, nil)
	if err != nil {
		return err
	}
	if !st.Over {
		return nil
	}
	whose := "your"
	if subject, id, _ := strings.Cut(st.Subject, ":"); subject == "team" {
		whose = "team " + id + "'s"
	}
	return spent{msg: fmt.Sprintf("personal budget spent: %s spend this month is %s of %s", whose, dollars(st.SpentCents), dollars(st.LimitCents))}
}

// CheckBot returns where a bot stands against its own cap. A bot without a
// cap is never over.
func (m *Meter) CheckBot(ctx context.Context, botID string) (Status, error) {
	limits, err := m.Store.Limits(ctx)
	if err != nil {
		return Status{}, err
	}
	for _, l := range limits {
		if l.Subject != "bot" || l.SubjectID != botID {
			continue
		}
		spentBy, err := m.Store.BotSpentMicros(ctx, []string{botID}, MonthStart(m.now()))
		if err != nil {
			return Status{}, err
		}
		s := Status{SpentCents: spentBy[botID] / 10_000, LimitCents: l.MonthlyCents, Subject: "bot:" + botID}
		s.Over = s.SpentCents >= s.LimitCents
		return s, nil
	}
	return Status{}, nil
}

// AllowBot refuses, with an error matching ErrBotCap and ErrBudgetSpent and
// saying "bot cap reached", a start by a bot at its own monthly cap.
func (m *Meter) AllowBot(ctx context.Context, botID string) error {
	if botID == "" {
		return nil
	}
	st, err := m.CheckBot(ctx, botID)
	if err != nil {
		return err
	}
	if st.Over {
		return spent{bot: true, msg: fmt.Sprintf("bot cap reached: the bot has spent %s of its %s cap this month", dollars(st.SpentCents), dollars(st.LimitCents))}
	}
	return nil
}

func dollars(cents int64) string { return fmt.Sprintf("$%.2f", float64(cents)/100) }

// warnCrew tells a crew's maintainers when it reaches its budget.
func (m *Meter) warnCrew(ctx context.Context, crewID string) {
	st, err := m.CheckCrew(ctx, crewID)
	if err != nil || !st.Over || m.Notify == nil {
		return
	}
	to := m.maintainers(ctx, crewID)
	if len(to) == 0 {
		return
	}
	m.Notify.Notify(ctx, to, notify.Notice{Kind: notify.LimitReached, Title: "Your crew has reached its budget",
		Body: fmt.Sprintf("The crew has spent $%.2f of $%.2f this month.", float64(st.SpentCents)/100, float64(st.LimitCents)/100),
		Link: "/crews/" + crewID, DedupeKey: "crew-limit:" + crewID + ":" + MonthStart(m.now()).Format("2006-01")})
}

// warnBot tells a bot's crew maintainers when it reaches its own cap, once a
// month: it starts nothing more until they raise the cap.
func (m *Meter) warnBot(ctx context.Context, botID string) {
	if m.Notify == nil {
		return
	}
	st, err := m.CheckBot(ctx, botID)
	if err != nil || !st.Over {
		return
	}
	b, err := m.Store.GetBot(ctx, botID)
	if err != nil {
		return
	}
	to := m.maintainers(ctx, b.CrewID)
	if len(to) == 0 {
		return
	}
	m.Notify.Notify(ctx, to, notify.Notice{Kind: notify.LimitReached, Title: b.Name + " has reached its cap",
		Body: fmt.Sprintf("%s has spent %s of its %s cap this month. It starts nothing more until its cap is raised; its items wait with the reason.",
			b.Name, dollars(st.SpentCents), dollars(st.LimitCents)),
		Link: "/bots/" + botID, DedupeKey: "bot-limit:" + botID + ":" + MonthStart(m.now()).Format("2006-01")})
}

// maintainers lists the people who maintain a crew, directly or through a
// group.
func (m *Meter) maintainers(ctx context.Context, crewID string) []string {
	members, err := m.Store.CrewMembers(ctx, crewID)
	if err != nil {
		return nil
	}
	var to []string
	for _, mb := range members {
		if mb.Role != store.CrewRoleMaint {
			continue
		}
		if mb.Kind == store.CrewMemberPerson {
			to = append(to, mb.Subject)
			continue
		}
		people, _ := m.Store.PeopleInGroup(ctx, mb.Subject)
		for _, p := range people {
			to = append(to, p.ID)
		}
	}
	slices.Sort(to)
	return slices.Compact(to)
}

// Status is where a person stands against their tightest limit.
type Status struct {
	Over       bool
	SpentCents int64
	LimitCents int64
	Subject    string
}

// Check returns whether a person is over any limit that applies to them:
// their own, or one for a team (directory group) they belong to, measured
// across everyone in that team.
func (m *Meter) Check(ctx context.Context, personID string, groups []string) (Status, error) {
	limits, err := m.Store.Limits(ctx)
	if err != nil {
		return Status{}, err
	}
	if groups == nil {
		if p, err := m.Store.GetPerson(ctx, personID); err == nil {
			groups = p.Groups
		}
	}
	since := MonthStart(m.now())
	var worst Status
	for _, l := range limits {
		var members []string
		switch {
		case l.Subject == "person" && l.SubjectID == personID:
			members = []string{personID}
		case l.Subject == "team" && slices.Contains(groups, l.SubjectID):
			people, err := m.Store.PeopleInGroup(ctx, l.SubjectID)
			if err != nil {
				return Status{}, err
			}
			for _, p := range people {
				members = append(members, p.ID)
			}
		default:
			continue
		}
		spent, err := m.Store.SpentMicros(ctx, members, since)
		if err != nil {
			return Status{}, err
		}
		s := Status{SpentCents: spent / 10_000, LimitCents: l.MonthlyCents, Subject: l.Subject + ":" + l.SubjectID}
		s.Over = s.SpentCents >= s.LimitCents
		// Report the limit with the least headroom left.
		if worst.Subject == "" || s.LimitCents-s.SpentCents < worst.LimitCents-worst.SpentCents {
			worst = s
		}
	}
	return worst, nil
}
