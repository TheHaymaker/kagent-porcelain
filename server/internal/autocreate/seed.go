package autocreate

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"sigs.k8s.io/yaml"

	"github.com/thehaymaker/kagent-porcelain/server/internal/autocreate/defaults"
	"github.com/thehaymaker/kagent-porcelain/server/internal/bot"
	"github.com/thehaymaker/kagent-porcelain/server/internal/crew"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// Defaults are the default crews and bots per kind of user (P1.25), from
// agents/crews/defaults.yaml.
type Defaults struct {
	Version  int         `json:"version"`
	Platform DefaultCrew `json:"platform"`
	// MyWork is the personal crew every maker gets on first sign-in.
	MyWork *PersonalCrew `json:"myWork,omitempty"`
	// Templates are the crews a platform engineer starts a team's crew
	// from, such as the Team crew.
	Templates []CrewTemplate `json:"templates,omitempty"`
}

// CrewTemplate is a crew to start from: its bots, made when the crew is.
type CrewTemplate struct {
	Name        string       `json:"name"`
	Title       string       `json:"title"`
	Description string       `json:"description,omitempty"`
	Bots        []DefaultBot `json:"bots"`
	// DefaultBot, when set, becomes the default bot of the crew's GitLab
	// and Jira integrations that have none.
	DefaultBot string `json:"defaultBot,omitempty"`
}

// Template returns the crew template of that name.
func (d Defaults) Template(name string) (CrewTemplate, bool) {
	i := slices.IndexFunc(d.Templates, func(t CrewTemplate) bool { return t.Name == name })
	if i < 0 {
		return CrewTemplate{}, false
	}
	return d.Templates[i], true
}

// PersonalCrew is a crew each person gets for themselves, such as "My
// work": its slug comes from the person (MyWorkSlug). Its bots are a
// preset's (one of Templates, such as the Maker workspace), or its own.
type PersonalCrew struct {
	Name        string       `json:"name"`
	Description string       `json:"description,omitempty"`
	Preset      string       `json:"preset,omitempty"`
	Bots        []DefaultBot `json:"bots,omitempty"`
}

// MyWorkBots are the bots of a person's "My work" crew: its preset's, or
// its own; none without a myWork.
func (d Defaults) MyWorkBots() []DefaultBot {
	if d.MyWork == nil {
		return nil
	}
	if d.MyWork.Preset != "" {
		t, _ := d.Template(d.MyWork.Preset)
		return t.Bots
	}
	return d.MyWork.Bots
}

// DefaultCrew is a crew Workbench seeds.
type DefaultCrew struct {
	Slug        string       `json:"slug"`
	Name        string       `json:"name"`
	Description string       `json:"description,omitempty"`
	Bots        []DefaultBot `json:"bots"`
}

// DefaultBot is one of a default crew's bots: a template, at its own
// autonomy unless Autonomy sets a lower one.
type DefaultBot struct {
	Name     string `json:"name"`
	Autonomy string `json:"autonomy,omitempty"`
	// IfAlertSource, in a crew template, makes the bot only for a crew with
	// an alert integration (Cloud Monitoring or Grafana).
	IfAlertSource bool `json:"ifAlertSource,omitempty"`
	// LinkedRepos, in a crew template, makes the Dependency maintainer the
	// crew's own: at draft, on the repositories linked to the crew (P1.22).
	// Without it the maintainer is report-only.
	LinkedRepos bool `json:"linkedRepos,omitempty"`
}

// ParseDefaults reads and checks a defaults file: every bot has a template
// and a known autonomy, and no crew names a bot twice.
func ParseDefaults(raw []byte) (Defaults, error) {
	var d Defaults
	if err := yaml.UnmarshalStrict(raw, &d); err != nil {
		return d, fmt.Errorf("default crews: %w", err)
	}
	var problems []string
	if d.Version < 1 {
		problems = append(problems, "version must be 1 or more")
	}
	c := d.Platform
	if !crew.ValidSlug(c.Slug) || strings.TrimSpace(c.Name) == "" {
		problems = append(problems, fmt.Sprintf("platform: slug %q and a name are required", c.Slug))
	}
	problems = append(problems, botProblems("platform", c.Bots)...)
	if slices.ContainsFunc(c.Bots, func(b DefaultBot) bool { return b.LinkedRepos }) {
		problems = append(problems, "platform: linkedRepos is for crew templates")
	}
	if m := d.MyWork; m != nil {
		if strings.TrimSpace(m.Name) == "" {
			problems = append(problems, "myWork: a name is required")
		}
		switch {
		case m.Preset != "" && len(m.Bots) > 0:
			problems = append(problems, "myWork: give a preset or bots, not both")
		case m.Preset != "":
			if _, ok := d.Template(m.Preset); !ok {
				problems = append(problems, fmt.Sprintf("myWork: there is no preset called %q in templates", m.Preset))
			}
		default:
			problems = append(problems, botProblems("myWork", m.Bots)...)
		}
		if slices.ContainsFunc(d.MyWorkBots(), func(b DefaultBot) bool { return b.IfAlertSource }) {
			problems = append(problems, "myWork: a personal crew has no alert integration, so none of its bots may be ifAlertSource")
		}
		if slices.ContainsFunc(m.Bots, func(b DefaultBot) bool { return b.LinkedRepos }) {
			problems = append(problems, "myWork: linkedRepos is for crew templates")
		}
	}
	names := map[string]bool{}
	for _, t := range d.Templates {
		where := "template " + t.Name
		switch {
		case !crew.ValidSlug(t.Name) || strings.TrimSpace(t.Title) == "":
			problems = append(problems, fmt.Sprintf("%s: a name (lowercase, like a slug) and a title are required", where))
		case names[t.Name]:
			problems = append(problems, where+" is listed twice")
		}
		names[t.Name] = true
		problems = append(problems, botProblems(where, t.Bots)...)
		for _, b := range t.Bots {
			if b.LinkedRepos && !slices.Contains(ReportOnlyBots, b.Name) {
				problems = append(problems, fmt.Sprintf("%s: linkedRepos is for the Dependency maintainer, not %s", where, b.Name))
			}
		}
		if t.DefaultBot != "" && !slices.ContainsFunc(t.Bots, func(b DefaultBot) bool { return b.Name == t.DefaultBot && !b.IfAlertSource }) {
			problems = append(problems, fmt.Sprintf("%s: default bot %s is not one of its bots", where, t.DefaultBot))
		}
	}
	if len(problems) > 0 {
		return d, fmt.Errorf("default crews: %s", strings.Join(problems, "; "))
	}
	return d, nil
}

func botProblems(where string, bots []DefaultBot) []string {
	if len(bots) == 0 {
		return []string{where + ": no bots"}
	}
	var problems []string
	seen := map[string]bool{}
	for _, b := range bots {
		switch {
		case seen[b.Name]:
			problems = append(problems, fmt.Sprintf("%s: bot %s is listed twice", where, b.Name))
		case !bot.HasTemplate(b.Name):
			problems = append(problems, fmt.Sprintf("%s: no template makes bot %s", where, b.Name))
		case b.Autonomy != "" && store.AutonomyRank(b.Autonomy) == 0:
			problems = append(problems, fmt.Sprintf("%s: bot %s: autonomy %q must be suggest, draft or ready", where, b.Name, b.Autonomy))
		}
		seen[b.Name] = true
	}
	return problems
}

// LoadDefaults returns the defaults built into the server.
func LoadDefaults() (Defaults, error) { return ParseDefaults(defaults.YAML) }

// platformBots are the Platform crew's bots from the built-in defaults.
func platformBots() []PlatformBot {
	d, err := LoadDefaults()
	if err != nil {
		// The package's tests fail on a bad file; a server built with one
		// still offers Create for the bots a rule names.
		return nil
	}
	out := make([]PlatformBot, 0, len(d.Platform.Bots))
	for _, b := range d.Platform.Bots {
		out = append(out, PlatformBot{Name: b.Name, Autonomy: b.Autonomy})
	}
	return out
}

// SeedRule is what a seeded crew or bot was created for, in the audit trail.
const SeedRule = "the default crews (agents/crews/defaults.yaml)"

// Seeded is what Seed made.
type Seeded struct {
	Crew    store.Crew
	NewCrew bool
	// Bots are the bots made, by name.
	Bots []string
	// Skipped are default bots not made, each with why.
	Skipped []string
}

// Seed makes the default crews and bots that are missing (P1.25), as the
// server's own platform actor: the Platform crew, owned by the platform
// engineers' groups, with its bots from the templates, turned on; or, when
// the crew exists, any default bot it has never had, paused for a person
// to turn on. It never changes a crew or bot
// that exists, never brings back a bot someone retired, and leaves an
// archived crew alone, so seeding again changes nothing.
func (s *Service) Seed(ctx context.Context) (Seeded, error) {
	d, err := LoadDefaults()
	if err != nil {
		return Seeded{}, err
	}
	a := crew.Actor{ID: identity.SystemPrincipal, Surface: "system", Platform: true}
	by := identity.Caller{ID: identity.SystemPrincipal}
	slug := d.Platform.Slug
	c, err := s.Crews.Lookup(ctx, slug)
	if errors.Is(err, store.ErrNotFound) {
		res, err := s.Create(ctx, a, by, Target{Crew: slug, Rule: SeedRule}, "")
		return seeded(res), err
	}
	if err != nil {
		return Seeded{}, err
	}
	out := Seeded{Crew: c}
	if c.Archived {
		return out, nil
	}
	had, err := s.Store.ListBots(ctx, store.BotFilter{CrewID: c.ID}, store.Page{Size: 500})
	if err != nil {
		return out, err
	}
	for _, b := range d.Platform.Bots {
		if slices.ContainsFunc(had, func(h store.Bot) bool { return h.Name == b.Name }) {
			continue
		}
		// A crew that exists is someone's: a bot the seed adds to it is made
		// paused, never active, for a person to turn on.
		res, err := s.create(ctx, a, by, Target{Crew: c.Slug, Bot: b.Name, Rule: SeedRule}, "", PausedReason)
		if err != nil {
			out.Skipped = append(out.Skipped, b.Name+": "+err.Error())
			continue
		}
		r := seeded(res)
		out.Bots, out.Skipped = append(out.Bots, r.Bots...), append(out.Skipped, r.Skipped...)
	}
	return out, nil
}

// PausedReason is why a bot the seed added to an existing crew is paused.
const PausedReason = "added by the default crews (agents/crews/defaults.yaml); paused until a person turns it on"

func seeded(res Result) Seeded {
	out := Seeded{Crew: res.Crew, NewCrew: res.NewCrew, Skipped: res.Skipped}
	for _, b := range res.Bots {
		out.Bots = append(out.Bots, b.Name)
	}
	return out
}
