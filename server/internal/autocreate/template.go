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

// EventFromTemplate records what a crew template (or preset) made.
const EventFromTemplate = "crew.template_applied"

// FromTemplate is what a crew template made.
type FromTemplate struct {
	Crew  store.Crew
	Bots  []store.Bot
	Steps []string
	// Integrations are the integrations whose default bot it set, by name.
	Integrations []string
	// Skipped are bots not made, or made without some tools, each with why.
	Skipped []string
}

// template looks a crew template up by name.
func template(name string) (CrewTemplate, error) {
	d, err := LoadDefaults()
	if err != nil {
		return CrewTemplate{}, err
	}
	t, ok := d.Template(strings.TrimSpace(name))
	if !ok {
		return CrewTemplate{}, fmt.Errorf("%w: there is no crew template called %q", crew.ErrInvalid, name)
	}
	return t, nil
}

// CreateFromTemplate makes a crew as CreateCrew does, then applies a crew
// template to it (P1.25), as ApplyTemplate does. Only platform engineers
// create crews.
func (s *Service) CreateFromTemplate(ctx context.Context, a crew.Actor, n crew.NewCrew, name string) (FromTemplate, error) {
	t, err := template(name)
	if err != nil {
		return FromTemplate{}, err
	}
	// The grants come with the crew, so a crew that cannot be provisioned
	// still holds them.
	for _, cg := range s.templateGrants(t, false) {
		if !slices.Contains(n.Grants, cg) {
			n.Grants = append(n.Grants, cg)
		}
	}
	c, steps, err := s.Crews.Create(ctx, a, n)
	if err != nil {
		return FromTemplate{}, err
	}
	out, err := s.apply(ctx, a, c, t)
	out.Steps = steps
	return out, err
}

// ApplyTemplate applies a crew template, or preset such as the Software
// factory (P5.6), to a crew that exists: the crew is granted the tools the
// template's bots need, each bot it does not have is made from its
// template at most at the template's level and the crew's ceiling, turned
// on, and the template's default bot becomes the default of the crew's
// GitLab and Jira integrations that have none. Bots it has, and
// integrations with a default bot, are left as they are, so applying it
// twice changes nothing. Granting tools is for platform engineers, so only
// they apply templates.
func (s *Service) ApplyTemplate(ctx context.Context, a crew.Actor, crewID, name string) (FromTemplate, error) {
	if !a.Platform {
		return FromTemplate{}, fmt.Errorf("%w: only platform engineers apply crew templates", crew.ErrPermission)
	}
	t, err := template(name)
	if err != nil {
		return FromTemplate{}, err
	}
	v, err := s.Crews.Get(ctx, a, crewID)
	if err != nil {
		return FromTemplate{}, err
	}
	if v.Crew.Archived {
		return FromTemplate{Crew: v.Crew}, crew.ErrArchived
	}
	return s.apply(ctx, a, v.Crew, t)
}

// templateGrants are the tools a template's bots need.
func (s *Service) templateGrants(t CrewTemplate, alerts bool) []store.CrewToolGrant {
	var out []store.CrewToolGrant
	for _, b := range t.Bots {
		if b.IfAlertSource && !alerts {
			continue
		}
		def, _ := s.definition(b.Name, bot.CrewDefaultAutonomy, b.Autonomy)
		for _, g := range def.Spec.ToolGrants {
			for _, tool := range g.Tools {
				if cg := (store.CrewToolGrant{Server: g.Server, Tool: tool}); !slices.Contains(out, cg) {
					out = append(out, cg)
				}
			}
		}
	}
	return out
}

func (s *Service) apply(ctx context.Context, a crew.Actor, c store.Crew, t CrewTemplate) (FromTemplate, error) {
	out := FromTemplate{Crew: c}
	integrations, err := s.Store.ListIntegrations(ctx, store.IntegrationFilter{CrewID: c.ID}, store.Page{Size: 500})
	if err != nil {
		return out, err
	}
	alerts := slices.ContainsFunc(integrations, func(i store.Integration) bool {
		return i.Kind == store.IntegrationCloudMonitoring || i.Kind == store.IntegrationGrafana
	})

	have, err := s.Store.CrewToolGrants(ctx, c.ID)
	if err != nil {
		return out, err
	}
	grants, added := slices.Clone(have), false
	for _, cg := range s.templateGrants(t, alerts) {
		covered := slices.ContainsFunc(grants, func(g store.CrewToolGrant) bool { return g.Server == cg.Server && (g.Tool == "*" || g.Tool == cg.Tool) })
		if !covered {
			grants, added = append(grants, cg), true
		}
	}
	if added {
		if _, err := s.Crews.SetGrants(ctx, a, c.ID, grants); err != nil {
			return out, err
		}
	}

	ceiling, err := s.Crews.MaxAutonomy(ctx, c.ID)
	if err != nil {
		return out, err
	}
	person := bot.Person{ID: a.ID, Surface: a.Surface, Platform: a.Platform}
	names := []string{}
	for _, b := range t.Bots {
		if b.IfAlertSource && !alerts {
			continue
		}
		if _, err := s.Store.FindBot(ctx, c.ID, b.Name); err == nil {
			continue
		}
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

	if t.DefaultBot != "" {
		for _, ig := range integrations {
			if ig.DefaultBot != "" || (ig.Kind != store.IntegrationGitLab && ig.Kind != store.IntegrationJira) {
				continue
			}
			ig.DefaultBot = t.DefaultBot
			if _, err := s.Store.UpdateIntegration(ctx, ig); err != nil {
				out.Skipped = append(out.Skipped, fmt.Sprintf("integration %s: default bot: %v", ig.Name, err))
				continue
			}
			out.Integrations = append(out.Integrations, ig.Name)
		}
	}

	if s.Audit != nil && (added || len(names) > 0 || len(out.Integrations) > 0) {
		s.Audit.Record(ctx, store.AuditEvent{Type: EventFromTemplate, ActorID: a.ID, Surface: a.Surface,
			Summary: fmt.Sprintf("Applied the %s template to crew %s", t.Title, c.Slug),
			Detail: map[string]any{"crewId": c.ID, "crewSlug": c.Slug, "template": t.Name, "bots": names,
				"integrations": out.Integrations, "grantsAdded": added, "skipped": out.Skipped}})
	}
	return out, nil
}
