package crew

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// EventEngineerAsked records Ask an engineer: a maker handed an app to a
// crew's Inbox (P5.4, requirement 35).
const EventEngineerAsked = "crew.engineer_asked"

// PersonalSlugPrefix starts the slug of a person's own "My work" crew
// (autocreate.MyWorkSlug). Those are one person's, so they are never the
// engineering crew an app is handed to.
const PersonalSlugPrefix = "my-work-"

// MaxHandoffNote bounds what a maker writes when asking.
const MaxHandoffNote = 2000

// maxHandoffGoals is how much goal history a hand-off carries.
const maxHandoffGoals = 20

// HandoffCrews lists the crews a maker can ask for help: every crew that
// is not archived and is not somebody's personal one. Any signed-in person
// may see their names, which is what lets a maker pick one.
func (s *Service) HandoffCrews(ctx context.Context) ([]store.Crew, error) {
	all, err := s.Store.ListCrews(ctx, store.CrewFilter{}, store.Page{Size: 200})
	if err != nil {
		return nil, err
	}
	out := make([]store.Crew, 0, len(all))
	for _, c := range all {
		if !strings.HasPrefix(c.Slug, PersonalSlugPrefix) {
			out = append(out, c)
		}
	}
	return out, nil
}

// Handoff is what AskEngineer made.
type Handoff struct {
	store.AppHandoff
	Crew store.Crew
	Item store.WorkItem
}

// AskEngineer hands an app to an engineering crew in one action: a work
// item lands in the crew's Inbox, waiting for a person, carrying the app,
// its repository and its goal history. Only the app's owner asks, and
// only about an app Workbench built: a linked project is a crew's already.
// Nothing else changes: the maker keeps the app, and the crew gets no new
// rights over it. Asking the same crew again is refused while the first
// ask is still waiting.
func (s *Service) AskEngineer(ctx context.Context, a Actor, appID, crewID, note string) (Handoff, error) {
	note = strings.TrimSpace(note)
	if len(note) > MaxHandoffNote {
		return Handoff{}, fmt.Errorf("%w: keep the note under %d characters", ErrInvalid, MaxHandoffNote)
	}
	app, err := s.Store.GetApp(ctx, appID)
	if err != nil {
		return Handoff{}, err
	}
	switch {
	case app.Linked():
		return Handoff{}, fmt.Errorf("%w: %s is a linked project, so it is a crew's already", ErrInvalid, app.Name)
	case app.OwnerID != a.ID:
		return Handoff{}, fmt.Errorf("%w: only the app's owner asks an engineer about it", ErrPermission)
	case app.Status == store.AppArchived:
		return Handoff{}, fmt.Errorf("%w: %s is archived", ErrInvalid, app.Name)
	}
	if crewID == "" {
		return Handoff{}, fmt.Errorf("%w: which crew?", ErrInvalid)
	}
	c, err := s.Store.GetCrew(ctx, crewID)
	if err != nil {
		return Handoff{}, err
	}
	if c.Archived {
		return Handoff{}, ErrArchived
	}
	if strings.HasPrefix(c.Slug, PersonalSlugPrefix) {
		return Handoff{}, fmt.Errorf("%w: %s is one person's own crew, not an engineering crew", ErrInvalid, c.Name)
	}
	asker := a.ID
	if p, err := s.Store.GetPerson(ctx, a.ID); err == nil && p.DisplayName != "" {
		asker = p.DisplayName
	}
	goals, err := s.Store.ListGoals(ctx, store.GoalFilter{AppID: app.ID}, store.Page{Size: maxHandoffGoals})
	if err != nil {
		return Handoff{}, err
	}
	item := store.WorkItem{Title: "Help with " + app.Name, Body: handoffBody(app, asker, note, goals), Reporter: asker,
		Project: app.Name, Labels: []string{"ask-an-engineer"}, Links: []string{}}
	if strings.HasPrefix(app.RepositoryURL, "https://") {
		item.Links = append(item.Links, app.RepositoryURL)
	}
	h, item, err := s.Store.CreateAppHandoff(ctx, store.AppHandoff{AppID: app.ID, CrewID: c.ID, AskedBy: a.ID, Note: note}, item)
	if errors.Is(err, store.ErrConflict) {
		return Handoff{AppHandoff: h, Crew: c}, fmt.Errorf("%w: %s already has this in its Inbox, waiting for someone to pick it up", store.ErrConflict, c.Name)
	}
	if err != nil {
		return Handoff{}, err
	}
	s.Audit.Record(ctx, store.AuditEvent{Type: EventEngineerAsked, ActorID: a.ID, Surface: a.Surface, AppID: app.ID,
		Summary: "Asked crew " + c.Name + " for help with " + app.Name,
		Detail:  map[string]any{"crewId": c.ID, "crewSlug": c.Slug, "workItemId": item.ID, "handoffId": h.ID}})
	return Handoff{AppHandoff: h, Crew: c, Item: item}, nil
}

// handoffBody is what the crew reads: who asked and why, the app, where
// its code and running versions are, and what has been asked of it so far.
func handoffBody(app store.App, asker, note string, goals []store.WorkGoal) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s asked for an engineer's help with the app **%s**.\n", asker, app.Name)
	if note != "" {
		b.WriteString("\n")
		for _, line := range strings.Split(note, "\n") {
			b.WriteString("> " + line + "\n")
		}
	}
	b.WriteString("\n**The app**\n\n")
	if app.Description != "" {
		fmt.Fprintf(&b, "- What it does: %s\n", app.Description)
	}
	fmt.Fprintf(&b, "- Status: %s\n- Workbench app ID: %s\n", app.Status, app.ID)
	if app.RepositoryURL != "" {
		fmt.Fprintf(&b, "- Repository: %s\n", app.RepositoryURL)
	}
	for _, e := range app.Environments {
		if e.URL != "" {
			fmt.Fprintf(&b, "- %s: %s (revision %s)\n", strings.ToUpper(e.Name[:1])+e.Name[1:], e.URL, e.Revision)
		}
	}
	if app.SessionID != "" {
		fmt.Fprintf(&b, "- Built in conversation %s\n", app.SessionID)
	}
	b.WriteString("\n**Goal history**\n\n")
	if len(goals) == 0 {
		b.WriteString("No goals have been set for this app.\n")
	}
	for _, g := range goals {
		fmt.Fprintf(&b, "- %s · %s · %s\n", g.UpdatedAt.UTC().Format("2006-01-02"), g.Status, g.Title)
	}
	if len(goals) == maxHandoffGoals {
		fmt.Fprintf(&b, "\nOnly the %d most recent goals are listed.\n", maxHandoffGoals)
	}
	b.WriteString("\nThe maker still owns the app and Workbench still deploys it. Reply to them, or plan the work as a goal.\n")
	return b.String()
}
