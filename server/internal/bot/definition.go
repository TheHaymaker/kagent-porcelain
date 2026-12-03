package bot

import (
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"sigs.k8s.io/yaml"

	"github.com/thehaymaker/kagent-porcelain/server/internal/bot/heartbeat"
	"github.com/thehaymaker/kagent-porcelain/server/internal/duration"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// APIVersion and KindBot identify a bot definition document: the seeds in
// agents/bots/, what ExportBot returns and what ImportBot reads.
const (
	APIVersion = "workbench.dev/v1"
	KindBot    = "Bot"
)

// Memory scopes. The scope names where a bot's memory lives; the memory
// itself never travels with the definition.
const (
	MemoryBot  = "bot"
	MemoryCrew = "crew"
	MemoryNone = "none"
)

// Definition is a bot as a portable document. It is the whole of what an
// export carries: no memory, transcripts, run history, heartbeat state,
// owner or credentials, because none of them have a field here.
type Definition struct {
	APIVersion string   `json:"apiVersion"`
	Kind       string   `json:"kind"`
	Metadata   Metadata `json:"metadata"`
	Spec       Spec     `json:"spec"`
}

// Metadata names the bot.
type Metadata struct {
	Name        string `json:"name"`
	DisplayName string `json:"displayName,omitempty"`
}

// Spec is what the bot is for and what it may use.
type Spec struct {
	Goal        string            `json:"goal"`
	Agent       string            `json:"agent"`
	Model       string            `json:"model,omitempty"`
	Triggers    []string          `json:"triggers,omitempty"`
	Schedules   []Schedule        `json:"schedules,omitempty"`
	Heartbeat   *Heartbeat        `json:"heartbeat,omitempty"`
	Milestones  []Milestone       `json:"milestones,omitempty"`
	MemoryScope string            `json:"memoryScope,omitempty"`
	ToolGrants  []store.ToolGrant `json:"toolGrants,omitempty"`
	// Lessons are references (IDs) into the lesson store, not lesson text.
	Lessons []string `json:"lessons,omitempty"`
}

// Schedule is a schedule without kagent's bookkeeping.
type Schedule struct {
	Name     string `json:"name"`
	Cron     string `json:"cron"`
	TimeZone string `json:"timeZone,omitempty"`
	Prompt   string `json:"prompt"`
}

// Heartbeat is a heartbeat as defined; what it last saw is not part of it.
type Heartbeat struct {
	Interval duration.Duration `json:"interval"`
	Watcher  string            `json:"watcher"`
	Config   map[string]any    `json:"config,omitempty"`
}

// Milestone is a milestone as defined: progress is not exported.
type Milestone struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}

// ParseDefinition reads a YAML or JSON bot definition.
func ParseDefinition(b []byte) (Definition, error) {
	var d Definition
	if err := yaml.UnmarshalStrict(b, &d); err != nil {
		return d, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	if d.APIVersion != APIVersion || d.Kind != KindBot {
		return d, fmt.Errorf("%w: expected apiVersion %s and kind %s", ErrInvalid, APIVersion, KindBot)
	}
	return d, nil
}

// Marshal renders a definition as YAML.
func (d Definition) Marshal() ([]byte, error) { return yaml.Marshal(d) }

// DefinitionOf returns a bot's portable definition. Heartbeat config keys
// that look like credentials are dropped even though validation refuses
// them, so an export is safe whatever an older record holds.
func DefinitionOf(b store.Bot) Definition {
	d := Definition{APIVersion: APIVersion, Kind: KindBot, Metadata: Metadata{Name: b.Name, DisplayName: b.DisplayName},
		Spec: Spec{Goal: b.Goal, Agent: b.AgentRef, Model: b.Model, Triggers: slices.Clone(b.Triggers), MemoryScope: b.MemoryScope,
			Lessons: slices.Clone(b.LessonRefs)}}
	for _, s := range b.Schedules {
		d.Spec.Schedules = append(d.Spec.Schedules, Schedule{Name: s.Name, Cron: s.Cron, TimeZone: s.TimeZone, Prompt: s.Prompt})
	}
	if h := b.Heartbeat; h != nil {
		cfg := map[string]any{}
		for k, v := range h.Config {
			if !heartbeat.LooksSecret(k) {
				cfg[k] = v
			}
		}
		d.Spec.Heartbeat = &Heartbeat{Interval: h.Interval, Watcher: h.Watcher, Config: cfg}
	}
	for _, m := range b.Milestones {
		d.Spec.Milestones = append(d.Spec.Milestones, Milestone{ID: m.ID, Title: m.Title})
	}
	for _, g := range b.ToolGrants {
		d.Spec.ToolGrants = append(d.Spec.ToolGrants, store.ToolGrant{Server: g.Server, Tools: slices.Clone(g.Tools)})
	}
	return d
}

// apply writes a definition's fields onto a bot record.
func (d Definition) apply(b *store.Bot) {
	b.Name = d.Metadata.Name
	b.DisplayName = d.Metadata.DisplayName
	b.Goal = d.Spec.Goal
	b.AgentRef = d.Spec.Agent
	b.Model = d.Spec.Model
	b.Triggers = d.Spec.Triggers
	b.Schedules = nil
	for _, s := range d.Spec.Schedules {
		b.Schedules = append(b.Schedules, store.BotSchedule{Name: s.Name, Cron: s.Cron, TimeZone: s.TimeZone, Prompt: s.Prompt})
	}
	b.Heartbeat = nil
	if h := d.Spec.Heartbeat; h != nil {
		b.Heartbeat = &store.BotHeartbeat{Interval: h.Interval, Watcher: h.Watcher, Config: h.Config}
	}
	b.Milestones = nil
	for _, m := range d.Spec.Milestones {
		b.Milestones = append(b.Milestones, store.BotMilestone{ID: m.ID, Title: m.Title, Status: MilestoneOpen})
	}
	b.MemoryScope = d.Spec.MemoryScope
	b.ToolGrants = d.Spec.ToolGrants
	b.LessonRefs = d.Spec.Lessons
}

// Milestone states.
const (
	MilestoneOpen = "open"
	MilestoneDone = "done"
)

var (
	nameRE    = regexp.MustCompile(`^[a-z][a-z0-9-]{1,38}[a-z0-9]$`)
	refRE     = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?/[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	triggerRE = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,79}$`)
	toolRE    = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,99}$`)
)

// forbiddenTools are what a bot may never be granted, whoever asks: bots
// comment and open merge requests, but never merge, approve, deploy, change
// access or delete. Production stays behind Workbench's approved promotion.
var forbiddenTools = []string{
	"*merge_request_merge*", "*_merge", "*merge_merge_request*", "*accept_merge_request*", "gitlab_merge*",
	"*approve*", "*promot*", "*deploy*", "*iam*", "*_grant_*", "*_revoke_*", "*set_policy*",
	"*delete*", "*drop*", "*truncate*",
}

// Forbidden reports whether no bot may hold a tool.
func Forbidden(tool string) bool {
	t := strings.ToLower(tool)
	return slices.ContainsFunc(forbiddenTools, func(p string) bool { ok, _ := path.Match(p, t); return ok })
}

// validate checks a bot record's definition fields.
func validate(b store.Bot) error {
	var errs []string
	add := func(f string, a ...any) { errs = append(errs, fmt.Sprintf(f, a...)) }
	if !nameRE.MatchString(b.Name) {
		add("name must be 3-40 lowercase letters, digits and dashes, starting with a letter")
	}
	if g := strings.TrimSpace(b.Goal); g == "" || len(g) > 4000 {
		add("goal must be 1-4000 characters")
	}
	if !refRE.MatchString(b.AgentRef) {
		add("agent must be a kagent Agent as namespace/name")
	}
	if len(b.DisplayName) > 80 || len(b.Model) > 200 {
		add("display name or model is too long")
	}
	for _, t := range b.Triggers {
		if !triggerRE.MatchString(t) {
			add("trigger %q is not a routing target name", t)
		}
	}
	seen := map[string]bool{}
	for _, s := range b.Schedules {
		if s.Name == "" || seen[s.Name] {
			add("every schedule needs a unique name")
		}
		seen[s.Name] = true
		if len(strings.Fields(s.Cron)) != 5 {
			add("schedule %q: cron must have five fields", s.Name)
		}
		if s.TimeZone != "" {
			if _, err := time.LoadLocation(s.TimeZone); err != nil {
				add("schedule %q: unknown time zone %q", s.Name, s.TimeZone)
			}
		}
		if strings.TrimSpace(s.Prompt) == "" {
			add("schedule %q needs a prompt", s.Name)
		}
	}
	if h := b.Heartbeat; h != nil {
		if h.Interval.D() < heartbeat.MinInterval {
			add("heartbeat interval must be at least %s", heartbeat.MinInterval)
		}
		if err := heartbeat.ValidateConfig(h.Watcher, h.Config); err != nil {
			add("heartbeat: %v", err)
		}
	}
	ids := map[string]bool{}
	for _, m := range b.Milestones {
		if m.ID == "" || ids[m.ID] || strings.TrimSpace(m.Title) == "" {
			add("every milestone needs a unique id and a title")
		}
		ids[m.ID] = true
		if m.Status != MilestoneOpen && m.Status != MilestoneDone {
			add("milestone %q: status must be open or done", m.ID)
		}
	}
	switch b.MemoryScope {
	case MemoryBot, MemoryCrew, MemoryNone:
	default:
		add("memory scope must be bot, crew or none")
	}
	servers := map[string]bool{}
	for _, g := range b.ToolGrants {
		if g.Server == "" || servers[g.Server] {
			add("every tool grant needs its own server")
		}
		servers[g.Server] = true
		if len(g.Tools) == 0 {
			add("grant for %s must list its tools: a bot never gets a whole server", g.Server)
		}
		for _, t := range g.Tools {
			if !toolRE.MatchString(t) {
				add("tool %q must be an exact tool name", t)
			} else if Forbidden(t) {
				add("bots may not hold %s: bots never merge, approve, deploy, change access or delete", t)
			}
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("%w: %s", ErrInvalid, strings.Join(errs, "; "))
	}
	return nil
}
