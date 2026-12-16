package bot

import (
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"time"

	"sigs.k8s.io/yaml"

	"github.com/thehaymaker/kagent-porcelain/server/internal/approval"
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
	// Skills are Library skills the bot works with, each pinned to one
	// published version by entry, version and the digest that was reviewed
	// (plan P2.26, option A). Their text is added to the bot's prompt; a
	// skill grants no tool.
	Skills []store.SkillPin `json:"skills,omitempty"`
	// Autonomy is how far the bot takes a change on its own: suggest
	// (comments only, the default), draft (its own branch and draft merge
	// requests) or ready (also marks its own merge request ready once checks
	// pass). It must match the tools granted, and the crew's ceiling caps
	// it.
	Autonomy string `json:"autonomy,omitempty"`
	// Handoff lets the bot pass a work item to another bot of its crew, once
	// (ADR 0020 section 8). The Triage template sets it.
	Handoff bool `json:"handoff,omitempty"`
	// MaxRunsPerMergeRequest is how many times the bot may be set to work on
	// one merge request; then the merge request waits for a person. 0 is no
	// limit.
	MaxRunsPerMergeRequest int `json:"maxRunsPerMergeRequest,omitempty"`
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

// ValidationError lists every problem found in a bot definition, so a
// person fixes them all in one go rather than one per attempt. Each problem
// names the field as the document spells it (spec.agent,
// spec.schedules[0].cron). It is ErrInvalid.
type ValidationError struct {
	Problems []string
}

func (e *ValidationError) Error() string {
	if len(e.Problems) == 1 {
		return "the bot definition has a problem:\n- " + e.Problems[0]
	}
	return fmt.Sprintf("the bot definition has %d problems:\n- %s", len(e.Problems), strings.Join(e.Problems, "\n- "))
}

// Is makes a ValidationError ErrInvalid.
func (e *ValidationError) Is(target error) bool { return target == ErrInvalid }

func invalidDefinition(problems []string) error {
	if len(problems) == 0 {
		return nil
	}
	return &ValidationError{Problems: problems}
}

// ParseDefinition reads a YAML or JSON bot definition. It reports every
// problem it can find at once: unknown fields, values of the wrong type, the
// wrong apiVersion or kind. The definition's values are checked by
// validate, which Import runs on what this returns.
func ParseDefinition(b []byte) (Definition, error) {
	d, problems, _ := parseDefinition(b)
	return d, invalidDefinition(problems)
}

// parseDefinition returns what it could read of a definition and the
// problems it found. read is false when the document could not be read at
// all, so there are no fields to check further.
func parseDefinition(b []byte) (d Definition, problems []string, read bool) {
	if strings.TrimSpace(string(b)) == "" {
		return d, []string{"the document is empty: paste an exported bot (apiVersion " + APIVersion + ", kind " + KindBot + ")"}, false
	}
	j, err := yaml.YAMLToJSON(b)
	if err != nil {
		return d, []string{fmt.Sprintf("the document is not valid YAML or JSON: %v", err)}, false
	}
	var raw any
	if err := json.Unmarshal(j, &raw); err != nil {
		return d, []string{fmt.Sprintf("the document is not valid YAML or JSON: %v", err)}, false
	}
	if _, ok := raw.(map[string]any); !ok {
		return d, []string{"the document must be a mapping with apiVersion, kind, metadata and spec"}, false
	}
	problems = unknownFields(raw, reflect.TypeOf(d), "")
	if err := json.Unmarshal(j, &d); err != nil {
		var te *json.UnmarshalTypeError
		if errors.As(err, &te) && te.Field != "" {
			problems = append(problems, fmt.Sprintf("%s: expected %s, not %s", te.Field, typeName(te.Type), te.Value))
		} else {
			problems = append(problems, err.Error())
		}
	}
	if d.APIVersion != APIVersion {
		problems = append(problems, fmt.Sprintf("apiVersion: must be %s (got %q)", APIVersion, d.APIVersion))
	}
	if d.Kind != KindBot {
		problems = append(problems, fmt.Sprintf("kind: must be %s (got %q)", KindBot, d.Kind))
	}
	return d, problems, true
}

var unmarshaler = reflect.TypeOf((*json.Unmarshaler)(nil)).Elem()

// unknownFields lists the fields of v that t has no place for, with the
// fields t does have, so a misspelt name is easy to fix.
func unknownFields(v any, t reflect.Type, at string) []string {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if reflect.PointerTo(t).Implements(unmarshaler) {
		return nil
	}
	join := func(name string) string {
		if at == "" {
			return name
		}
		return at + "." + name
	}
	var out []string
	switch t.Kind() {
	case reflect.Struct:
		m, ok := v.(map[string]any)
		if !ok {
			return nil // a type error, which decoding reports
		}
		fields := map[string]reflect.Type{}
		var names []string
		for i := 0; i < t.NumField(); i++ {
			name, _, _ := strings.Cut(t.Field(i).Tag.Get("json"), ",")
			if name == "" || name == "-" {
				continue
			}
			fields[name] = t.Field(i).Type
			names = append(names, name)
		}
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			ft, ok := fields[k]
			if !ok {
				out = append(out, fmt.Sprintf("%s: unknown field (fields here: %s)", join(k), strings.Join(names, ", ")))
				continue
			}
			out = append(out, unknownFields(m[k], ft, join(k))...)
		}
	case reflect.Slice:
		l, ok := v.([]any)
		if !ok {
			return nil
		}
		for i, e := range l {
			out = append(out, unknownFields(e, t.Elem(), fmt.Sprintf("%s[%d]", at, i))...)
		}
	case reflect.Map:
		if t.Elem().Kind() == reflect.Interface {
			return nil // free-form, such as a heartbeat's config
		}
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		for k, e := range m {
			out = append(out, unknownFields(e, t.Elem(), join(k))...)
		}
	}
	return out
}

// typeName says what a Go type is in a document's terms.
func typeName(t reflect.Type) string {
	switch t.Kind() {
	case reflect.String:
		return "text"
	case reflect.Slice:
		return "a list of " + strings.TrimPrefix(typeName(t.Elem()), "a ")
	case reflect.Struct, reflect.Map:
		return "a mapping"
	case reflect.Bool:
		return "true or false"
	case reflect.Int, reflect.Int64, reflect.Float64:
		return "a number"
	}
	return t.String()
}

// Marshal renders a definition as YAML.
func (d Definition) Marshal() ([]byte, error) { return yaml.Marshal(d) }

// DefinitionOf returns a bot's portable definition. Heartbeat config keys
// that look like credentials are dropped even though validation refuses
// them, so an export is safe whatever an older record holds.
func DefinitionOf(b store.Bot) Definition {
	d := Definition{APIVersion: APIVersion, Kind: KindBot, Metadata: Metadata{Name: b.Name, DisplayName: b.DisplayName},
		Spec: Spec{Goal: b.Goal, Agent: b.AgentRef, Model: b.Model, Triggers: slices.Clone(b.Triggers), MemoryScope: b.MemoryScope,
			Lessons: slices.Clone(b.LessonRefs), Skills: slices.Clone(b.Skills), Autonomy: b.Autonomy, Handoff: b.Handoff, MaxRunsPerMergeRequest: b.MaxRunsPerMergeRequest}}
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
	b.Skills = d.Spec.Skills
	b.Autonomy = d.Spec.Autonomy
	if b.Autonomy == "" {
		b.Autonomy = store.AutonomySuggest
	}
	b.Handoff = d.Spec.Handoff
	b.MaxRunsPerMergeRequest = d.Spec.MaxRunsPerMergeRequest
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
// Nor do they make images: each one is paid for, from a monthly budget the
// platform Designer alone draws on (plan P0.14).
var forbiddenTools = []string{
	"*merge_request_merge*", "*_merge", "*merge_merge_request*", "*accept_merge_request*", "gitlab_merge*",
	"*approve*", "*promot*", "*deploy*", "*iam*", "*_grant_*", "*_revoke_*", "*set_policy*",
	"*delete*", "*drop*", "*truncate*", "*make_image*",
}

// ReviewTools are the approval reviewer's own tools (P3.10): only a bot
// named approval.ReviewerBotName may hold them, and the server checks the
// caller again on every call. They decide data sharing, connector deploys
// and workflow publishing only; every other approval stays with people.
var ReviewTools = []string{"approval_review_get", "approval_review_decide"}

// Forbidden reports whether no bot may hold a tool.
func Forbidden(tool string) bool {
	t := strings.ToLower(tool)
	return slices.ContainsFunc(forbiddenTools, func(p string) bool { ok, _ := path.Match(p, t); return ok })
}

// Tools by the autonomy level they need. A tool not listed here needs none:
// reading and commenting are open to every level.
var (
	// draftTools change code on the bot's own branch and open draft merge
	// requests, or create a project from a scaffold template for it, or run
	// a connector's test copy apart from the crew's real tools (P4.5).
	draftTools = []string{"gitlab_create_branch", "gitlab_commit_files", "gitlab_restore_from_template", "gitlab_create_draft_merge_request", "gitlab_create_project",
		"connector_test_copy"}
	// readyTools mark the bot's own merge request ready for review.
	readyTools = []string{"gitlab_mark_merge_request_ready"}
	// nonDraftTools could open a merge request that is not a draft. A bot
	// is granted the always-draft tool instead, at every level.
	nonDraftTools = map[string]string{"gitlab_create_merge_request": "gitlab_create_draft_merge_request"}
)

// MaxRunsPerMergeRequestLimit bounds spec.maxRunsPerMergeRequest.
const MaxRunsPerMergeRequestLimit = 20

// MaxSkills is how many Library skills one bot may have, and MaxSkillText
// how much of its prompt they may take together, in bytes. Every pinned
// skill is in every run's prompt, so both stay small.
const (
	MaxSkills    = 8
	MaxSkillText = 24 << 10
)

var (
	skillVersionRE = regexp.MustCompile(`^(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)(-[0-9A-Za-z.-]+)?(\+[0-9A-Za-z.-]+)?$`)
	digestRE       = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
)

// autonomyOf is the bot's level; a record without one only suggests.
func autonomyOf(b store.Bot) string {
	if b.Autonomy == "" {
		return store.AutonomySuggest
	}
	return b.Autonomy
}

// CrewDefaultAutonomy is a crew's ceiling when it has set none: Ready stays
// off until a crew turns it on (ADR 0021, decision 5).
const CrewDefaultAutonomy = store.AutonomyDraft

// WithinCeiling checks a bot's autonomy against its crew's ceiling. An
// empty ceiling is CrewDefaultAutonomy.
func WithinCeiling(autonomy, ceiling string) error {
	if autonomy == "" {
		autonomy = store.AutonomySuggest
	}
	if ceiling == "" {
		ceiling = CrewDefaultAutonomy
	}
	if store.AutonomyRank(ceiling) == 0 {
		return fmt.Errorf("%w: the crew's autonomy ceiling %q is not suggest, draft or ready", ErrInvalid, ceiling)
	}
	if store.AutonomyRank(autonomy) > store.AutonomyRank(ceiling) {
		return invalidDefinition([]string{fmt.Sprintf("spec.autonomy: %s is above the crew's ceiling, %s: a crew maintainer raises the ceiling first", autonomy, ceiling)})
	}
	return nil
}

// validate checks a bot record's definition fields and reports every
// problem at once, naming each field as a definition document does.
func validate(b store.Bot) error { return invalidDefinition(problemsOf(b)) }

func problemsOf(b store.Bot) []string {
	var errs []string
	add := func(f string, a ...any) { errs = append(errs, fmt.Sprintf(f, a...)) }
	switch {
	case b.Name == "":
		add("metadata.name: required: 3-40 lowercase letters, digits and dashes, starting with a letter")
	case !nameRE.MatchString(b.Name):
		add("metadata.name: %q must be 3-40 lowercase letters, digits and dashes, starting with a letter", b.Name)
	}
	if len(b.DisplayName) > 80 {
		add("metadata.displayName: at most 80 characters")
	}
	switch g := strings.TrimSpace(b.Goal); {
	case g == "":
		add("spec.goal: required: what the bot is for, in a sentence or two")
	case len(g) > 4000:
		add("spec.goal: at most 4000 characters")
	}
	switch {
	case b.AgentRef == "":
		add("spec.agent: required: the kagent Agent it runs as, as namespace/name")
	case !refRE.MatchString(b.AgentRef):
		add("spec.agent: %q must be a kagent Agent as namespace/name", b.AgentRef)
	}
	if len(b.Model) > 200 {
		add("spec.model: at most 200 characters")
	}
	for i, t := range b.Triggers {
		if !triggerRE.MatchString(t) {
			add("spec.triggers[%d]: %q is not a routing target name", i, t)
		}
	}
	seen := map[string]bool{}
	for i, s := range b.Schedules {
		if s.Name == "" || seen[s.Name] {
			add("spec.schedules[%d].name: every schedule needs a unique name", i)
		}
		seen[s.Name] = true
		if len(strings.Fields(s.Cron)) != 5 {
			add("spec.schedules[%d].cron: %q must have five fields (minute hour day month weekday)", i, s.Cron)
		}
		if s.TimeZone != "" {
			if _, err := time.LoadLocation(s.TimeZone); err != nil {
				add("spec.schedules[%d].timeZone: unknown time zone %q", i, s.TimeZone)
			}
		}
		if strings.TrimSpace(s.Prompt) == "" {
			add("spec.schedules[%d].prompt: required", i)
		}
	}
	if h := b.Heartbeat; h != nil {
		if h.Interval.D() < heartbeat.MinInterval {
			add("spec.heartbeat.interval: must be at least %s", heartbeat.MinInterval)
		}
		if err := heartbeat.ValidateConfig(h.Watcher, h.Config); err != nil {
			add("spec.heartbeat: %v", err)
		}
	}
	ids := map[string]bool{}
	for i, m := range b.Milestones {
		if m.ID == "" || ids[m.ID] || strings.TrimSpace(m.Title) == "" {
			add("spec.milestones[%d]: every milestone needs a unique id and a title", i)
		}
		ids[m.ID] = true
		if m.Status != MilestoneOpen && m.Status != MilestoneDone {
			add("spec.milestones[%d]: status must be open or done", i)
		}
	}
	switch b.MemoryScope {
	case MemoryBot, MemoryCrew, MemoryNone:
	default:
		add("spec.memoryScope: %q must be bot, crew or none", b.MemoryScope)
	}
	level := autonomyOf(b)
	if store.AutonomyRank(level) == 0 {
		add("spec.autonomy: %q must be suggest, draft or ready", b.Autonomy)
	}
	if b.MaxRunsPerMergeRequest < 0 || b.MaxRunsPerMergeRequest > MaxRunsPerMergeRequestLimit {
		add("spec.maxRunsPerMergeRequest: must be 0 (no limit) to %d", MaxRunsPerMergeRequestLimit)
	}
	if len(b.Skills) > MaxSkills {
		add("spec.skills: at most %d skills", MaxSkills)
	}
	entries := map[string]bool{}
	for i, p := range b.Skills {
		if p.Entry == "" || entries[p.Entry] {
			add("spec.skills[%d].entry: every skill needs the ID of its own Library entry", i)
		}
		entries[p.Entry] = true
		if !skillVersionRE.MatchString(p.Version) {
			add("spec.skills[%d].version: %q must be the skill's published version, like 1.2.0", i, p.Version)
		}
		if p.Digest != "" && !digestRE.MatchString(p.Digest) {
			add("spec.skills[%d].digest: %q must be a sha256 digest (sha256: and 64 hex digits)", i, p.Digest)
		}
	}
	servers := map[string]bool{}
	for i, g := range b.ToolGrants {
		if g.Server == "" || servers[g.Server] {
			add("spec.toolGrants[%d].server: every tool grant needs its own server", i)
		}
		servers[g.Server] = true
		if len(g.Tools) == 0 {
			add("spec.toolGrants[%d].tools: list the tools of %s: a bot never gets a whole server", i, g.Server)
		}
		for _, t := range g.Tools {
			if !toolRE.MatchString(t) {
				add("spec.toolGrants[%d].tools: %q must be an exact tool name", i, t)
			} else if Forbidden(t) {
				add("spec.toolGrants[%d].tools: bots may not hold %s: bots never merge, approve, deploy, change access or delete", i, t)
			} else if slices.Contains(ReviewTools, t) && b.Name != approval.ReviewerBotName {
				add("spec.toolGrants[%d].tools: only the %s bot may hold %s", i, approval.ReviewerBotName, t)
			} else if instead, ok := nonDraftTools[t]; ok {
				add("spec.toolGrants[%d].tools: bots open merge requests as drafts: grant %s instead of %s", i, instead, t)
			} else if slices.Contains(readyTools, t) && store.AutonomyRank(level) < store.AutonomyRank(store.AutonomyReady) {
				add("spec.toolGrants[%d].tools: %s marks merge requests ready, which needs spec.autonomy ready (it is %s)", i, t, level)
			} else if slices.Contains(draftTools, t) && store.AutonomyRank(level) < store.AutonomyRank(store.AutonomyDraft) {
				add("spec.toolGrants[%d].tools: %s changes code, which needs spec.autonomy draft or ready (it is %s: comments only)", i, t, level)
			}
		}
	}
	return errs
}
