package autocreate

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/thehaymaker/kagent-porcelain/server/internal/bot"
	"github.com/thehaymaker/kagent-porcelain/server/internal/crew"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// EventFromTemplate records the bots a crew template made.
const EventFromTemplate = "crew.template_applied"

// FromTemplate is what CreateFromTemplate made.
type FromTemplate struct {
	Crew  store.Crew
	Bots  []store.Bot
	Steps []string
	// Skipped are bots not made, or made without some tools, each with why.
	Skipped []string
}

// CreateFromTemplate makes a crew as CreateCrew does, then the crew
// template's bots (P1.25): each from its bot template, at most at the
// template's autonomy and the crew's ceiling (draft for a new crew), turned
// on, owned by the person creating the crew. The crew is granted the tools
// its bots need. The Dependency maintainer is made report-only, as Create
// makes it. Only platform engineers create crews.
func (s *Service) CreateFromTemplate(ctx context.Context, a crew.Actor, n crew.NewCrew, template string) (FromTemplate, error) {
	d, err := LoadDefaults()
	if err != nil {
		return FromTemplate{}, err
	}
	t, ok := d.Template(strings.TrimSpace(template))
	if !ok {
		return FromTemplate{}, fmt.Errorf("%w: there is no crew template called %q", crew.ErrInvalid, template)
	}
	for _, b := range t.Bots {
		def, _ := s.definition(b.Name, bot.CrewDefaultAutonomy, b.Autonomy)
		for _, g := range def.Spec.ToolGrants {
			for _, tool := range g.Tools {
				if cg := (store.CrewToolGrant{Server: g.Server, Tool: tool}); !slices.Contains(n.Grants, cg) {
					n.Grants = append(n.Grants, cg)
				}
			}
		}
	}
	c, steps, err := s.Crews.Create(ctx, a, n)
	if err != nil {
		return FromTemplate{}, err
	}
	out := FromTemplate{Crew: c, Steps: steps}
	ceiling, err := s.Crews.MaxAutonomy(ctx, c.ID)
	if err != nil {
		return out, err
	}
	person := bot.Person{ID: a.ID, Surface: a.Surface, Platform: a.Platform}
	names := []string{}
	for _, b := range t.Bots {
		def, dropped := s.definition(b.Name, ceiling, b.Autonomy)
		made, err := s.Bots.Create(ctx, person, c.ID, def)
		if err == nil {
			made, err = s.Bots.SetStatus(ctx, person, made.ID, store.BotActive, "made from crew template "+t.Name)
		}
		if err != nil {
			out.Skipped = append(out.Skipped, b.Name+": "+err.Error())
			if made.ID == "" {
				continue
			}
		} else if len(dropped) > 0 {
			out.Skipped = append(out.Skipped, fmt.Sprintf("%s starts at %s without %s", b.Name, def.Spec.Autonomy, strings.Join(dropped, ", ")))
		}
		out.Bots, names = append(out.Bots, made), append(names, made.Name)
	}
	if s.Audit != nil {
		s.Audit.Record(ctx, store.AuditEvent{Type: EventFromTemplate, ActorID: a.ID, Surface: a.Surface,
			Summary: fmt.Sprintf("Made crew %s from the %s template", c.Slug, t.Title),
			Detail:  map[string]any{"crewId": c.ID, "crewSlug": c.Slug, "template": t.Name, "bots": names, "skipped": out.Skipped}})
	}
	return out, nil
}
