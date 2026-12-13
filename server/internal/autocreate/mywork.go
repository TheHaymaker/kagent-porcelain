package autocreate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/thehaymaker/kagent-porcelain/server/internal/bot"
	"github.com/thehaymaker/kagent-porcelain/server/internal/crew"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// EventMyWork records what MyWork made: a person's "My work" crew, or bots
// the defaults added to it.
const EventMyWork = "crew.my_work_seeded"

// MyWorkRule is what a "My work" crew or bot was created for, in the audit
// trail.
const MyWorkRule = "the default crews' My work crew (agents/crews/defaults.yaml)"

// MyWorkSlug is the slug of a person's "My work" crew: my-work- and the
// first 12 hex digits of a SHA-256 of their principal ID, so it is the same
// at every sign-in and says nothing about who they are.
func MyWorkSlug(personID string) string {
	sum := sha256.Sum256([]byte(personID))
	return "my-work-" + hex.EncodeToString(sum[:])[:12]
}

// MyWork gives a person their "My work" crew (P1.25), with the Maker
// workspace preset's bots (P5.6), at sign-in, as the
// server's own platform actor: when they have none, it is made with them
// as its only maintainer, the crew's grants for its bots, and its bots from
// the templates, owned by the person and turned on; when it exists, each
// default bot it has never had is added, owned by them and paused for them
// to turn on. Bots it has are never changed and a retired one stays
// retired, an archived crew is left alone, and a crew of that slug that
// the person does not maintain is refused, so signing in again changes
// nothing. With no myWork in the defaults it does nothing.
func (s *Service) MyWork(ctx context.Context, p store.Person) (Seeded, error) {
	if p.ID == "" || p.ID == identity.SystemPrincipal {
		return Seeded{}, fmt.Errorf("%w: My work is for a person", crew.ErrInvalid)
	}
	d, err := LoadDefaults()
	if err != nil || d.MyWork == nil {
		return Seeded{}, err
	}
	m := *d.MyWork
	m.Bots = d.MyWorkBots()
	a := crew.Actor{ID: identity.SystemPrincipal, Surface: "system", Platform: true}
	owner := bot.Person{ID: p.ID, Surface: "system"}
	slug := MyWorkSlug(p.ID)

	c, err := s.Crews.Lookup(ctx, slug)
	if errors.Is(err, store.ErrNotFound) {
		c, err = s.newMyWork(ctx, a, p, m, slug)
		if err == nil {
			return s.myWorkBots(ctx, a, owner, c, m, true)
		}
		if !errors.Is(err, store.ErrConflict) {
			return Seeded{}, err
		}
		// Another replica made it first.
		c, err = s.Crews.Lookup(ctx, slug)
	}
	if err != nil {
		return Seeded{}, err
	}
	if c.Archived {
		return Seeded{Crew: c}, nil
	}
	members, err := s.Store.CrewMembers(ctx, c.ID)
	if err != nil {
		return Seeded{Crew: c}, err
	}
	if !slices.ContainsFunc(members, func(cm store.CrewMember) bool {
		return cm.Kind == store.CrewMemberPerson && cm.Subject == p.ID && cm.Role == store.CrewRoleMaint
	}) {
		return Seeded{Crew: c}, fmt.Errorf("%w: crew %s is not %s's My work crew", crew.ErrPermission, c.Slug, p.ID)
	}
	return s.myWorkBots(ctx, a, owner, c, m, false)
}

func (s *Service) newMyWork(ctx context.Context, a crew.Actor, p store.Person, m PersonalCrew, slug string) (store.Crew, error) {
	n := crew.NewCrew{Slug: slug, Name: m.Name, Description: m.Description, MonthlyBudgetCents: s.BudgetCents,
		Owners: []store.CrewMember{{Kind: store.CrewMemberPerson, Subject: p.ID}}}
	for _, cg := range s.templateGrants(CrewTemplate{Name: "my-work", Title: m.Name, Bots: m.Bots}, false) {
		if !slices.Contains(n.Grants, cg) {
			n.Grants = append(n.Grants, cg)
		}
	}
	c, _, err := s.Crews.Create(ctx, a, n)
	return c, err
}

// myWorkBots makes the crew's default bots it has never had: turned on for
// a crew just made, paused for one that exists.
func (s *Service) myWorkBots(ctx context.Context, a crew.Actor, owner bot.Person, c store.Crew, m PersonalCrew, fresh bool) (Seeded, error) {
	out := Seeded{Crew: c, NewCrew: fresh}
	had, err := s.Store.ListBots(ctx, store.BotFilter{CrewID: c.ID}, store.Page{Size: 500})
	if err != nil {
		return out, err
	}
	var missing []DefaultBot
	for _, b := range m.Bots {
		if !slices.ContainsFunc(had, func(h store.Bot) bool { return h.Name == b.Name }) {
			missing = append(missing, b)
		}
	}
	if len(missing) == 0 {
		return out, nil
	}
	if !fresh {
		// A crew that exists gets the tools its new bots need, as a
		// template applied to it would (a crew just made has them).
		have, err := s.Store.CrewToolGrants(ctx, c.ID)
		if err != nil {
			return out, err
		}
		grants, added := slices.Clone(have), false
		for _, cg := range s.templateGrants(CrewTemplate{Name: "my-work", Bots: missing}, false) {
			if !slices.ContainsFunc(grants, func(g store.CrewToolGrant) bool { return g.Server == cg.Server && (g.Tool == "*" || g.Tool == cg.Tool) }) {
				grants, added = append(grants, cg), true
			}
		}
		if added {
			if _, err := s.Crews.SetGrants(ctx, a, c.ID, grants); err != nil {
				return out, err
			}
		}
	}
	ceiling, err := s.Crews.MaxAutonomy(ctx, c.ID)
	if err != nil {
		return out, err
	}
	for _, b := range missing {
		def, dropped := s.definition(b.Name, ceiling, b.Autonomy)
		var made store.Bot
		if fresh {
			made, err = s.Bots.Create(ctx, owner, c.ID, def)
			if err == nil {
				made, err = s.Bots.SetStatus(ctx, owner, made.ID, store.BotActive, "made with your My work crew")
			}
		} else {
			made, err = s.Bots.CreatePaused(ctx, owner, c.ID, def, PausedReason)
		}
		if err != nil {
			out.Skipped = append(out.Skipped, b.Name+": "+err.Error())
			continue
		}
		if len(dropped) > 0 {
			out.Skipped = append(out.Skipped, fmt.Sprintf("%s starts at %s without %s", b.Name, def.Spec.Autonomy, strings.Join(dropped, ", ")))
		}
		out.Bots = append(out.Bots, made.Name)
	}
	if s.Audit != nil && (fresh || len(out.Bots) > 0) {
		summary := fmt.Sprintf("Added %s to a My work crew", strings.Join(out.Bots, ", "))
		if fresh {
			summary = fmt.Sprintf("Created a My work crew with %s", strings.Join(out.Bots, ", "))
		}
		s.Audit.Record(ctx, store.AuditEvent{Type: EventMyWork, ActorID: a.ID, Surface: a.Surface, Summary: summary,
			Detail: map[string]any{"crewId": c.ID, "crewSlug": c.Slug, "newCrew": fresh, "owner": owner.ID, "bots": out.Bots,
				"skipped": out.Skipped, "rule": MyWorkRule, "preset": m.Preset}})
	}
	return out, nil
}
