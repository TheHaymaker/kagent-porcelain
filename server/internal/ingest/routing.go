package ingest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"slices"
	"strings"

	"sigs.k8s.io/yaml"

	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// Rule actions.
const (
	ActionRoute    = "route"
	ActionIgnore   = "ignore"
	ActionUnrouted = "unrouted"
)

// Rules are the routing rules: which bot in which crew takes which work.
// They live in Git (deploy/routing/rules.yaml) and change by merge request,
// reviewed like the approval policy. The first rule that matches wins.
type Rules struct {
	Rules []Rule `json:"rules"`
	// Default says what happens to work no rule matches: left unrouted (the
	// default, visible in the work item list) or routed to a catch-all bot.
	Default *Default `json:"default,omitempty"`
	// Version identifies this set of rules in routing decisions. Load sets
	// it from the file's content.
	Version string `json:"-"`
	// Origin names where the rules came from when that is a repository's
	// own file (RepoRulesFile at a commit); empty for the central rules.
	// Decisions say it in their reason.
	Origin string `json:"-"`
}

// RepoRulesFile is where a linked repository keeps its routing rules, on
// its default branch (P5.16). The file has the same shape as the central
// rules; it routes only that repository's items, and only to bots of the
// crew that owns the app.
const RepoRulesFile = ".workbench/routing.yaml"

// MaxRepoRulesBytes bounds a repository's rules file.
const MaxRepoRulesBytes = 64 << 10

// RepoRuleSource gives the rules a linked app's repository holds: nil when
// it has none (or none that ever passed validation), and the central rules
// then apply. The integrations component implements it.
type RepoRuleSource interface {
	RepoRules(ctx context.Context, appID string) (*Rules, error)
}

// ParseRepoRules parses and validates a repository's own rules. They may
// route only to the crew that owns the app: a rule (or the default) may
// leave crew out, which means that crew, or name it by its slug; naming
// any other crew is refused, so a merge request in one repository can
// never send work to, or spend the budget of, another crew.
func ParseRepoRules(b []byte, crewSlug string) (*Rules, error) {
	if len(b) > MaxRepoRulesBytes {
		return nil, fmt.Errorf("routing rules: the file is larger than %d KiB", MaxRepoRulesBytes>>10)
	}
	var r Rules
	if err := yaml.UnmarshalStrict(b, &r); err != nil {
		return nil, err
	}
	var errs []string
	own := func(where string, crew *string) {
		switch *crew {
		case "", crewSlug:
			*crew = crewSlug
		default:
			errs = append(errs, fmt.Sprintf("%s: crew %q is not this repository's crew (%s); leave crew out", where, *crew, crewSlug))
		}
	}
	for i := range r.Rules {
		if rule := &r.Rules[i]; rule.Action == "" || rule.Action == ActionRoute {
			own(fmt.Sprintf("rule %q", rule.Name), &rule.Crew)
		}
	}
	if d := r.Default; d != nil && d.Action == ActionRoute {
		own("default", &d.Crew)
	}
	if len(errs) > 0 {
		return nil, fmt.Errorf("routing rules:\n  %s", strings.Join(errs, "\n  "))
	}
	sum := sha256.Sum256(b)
	r.Version = hex.EncodeToString(sum[:6])
	return &r, r.Validate()
}

// Rule maps matching work to a bot, or drops it.
type Rule struct {
	Name  string `json:"name"`
	Match Match  `json:"match"`
	// Action is route (the default) or ignore.
	Action string `json:"action,omitempty"`
	Bot    string `json:"bot,omitempty"`
	Crew   string `json:"crew,omitempty"`
}

// Default is the no-match behaviour.
type Default struct {
	// Action is unrouted (the default), ignore, or route.
	Action string `json:"action,omitempty"`
	Bot    string `json:"bot,omitempty"`
	Crew   string `json:"crew,omitempty"`
}

// Match selects work. Every field set must match; a field with several
// values matches any of them. Values are path.Match globs ("apps/*").
// Label matches when any of the item's labels matches any value.
type Match struct {
	Source    Values `json:"source,omitempty"`
	Kind      Values `json:"kind,omitempty"`
	State     Values `json:"state,omitempty"`
	Label     Values `json:"label,omitempty"`
	Component Values `json:"component,omitempty"`
	Pipeline  Values `json:"pipeline,omitempty"`
	AlertName Values `json:"alertName,omitempty"`
	Project   Values `json:"project,omitempty"`
}

// Values is one value or a list of them.
type Values []string

// UnmarshalJSON accepts "x" or ["x", "y"].
func (v *Values) UnmarshalJSON(b []byte) error {
	var one string
	if err := json.Unmarshal(b, &one); err == nil {
		*v = Values{one}
		return nil
	}
	var many []string
	if err := json.Unmarshal(b, &many); err != nil {
		return errors.New("must be a string or a list of strings")
	}
	*v = many
	return nil
}

func (m Match) fields() map[string]Values {
	return map[string]Values{"source": m.Source, "kind": m.Kind, "state": m.State, "label": m.Label, "component": m.Component,
		"pipeline": m.Pipeline, "alertName": m.AlertName, "project": m.Project}
}

// matchOrder is the order Describe names fields in.
var matchOrder = []string{"source", "kind", "state", "label", "component", "pipeline", "alertName", "project"}

// Describe says what the match selects, in words, for a read-only view:
// "kind issue; label bug or urgent".
func (m Match) Describe() string {
	fields := m.fields()
	var parts []string
	for _, f := range matchOrder {
		if v := fields[f]; len(v) > 0 {
			parts = append(parts, f+" "+strings.Join(v, " or "))
		}
	}
	return strings.Join(parts, "; ")
}

func (m Match) empty() bool {
	for _, v := range m.fields() {
		if len(v) > 0 {
			return false
		}
	}
	return true
}

// LoadRules reads and validates a rules file.
func LoadRules(file string) (*Rules, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	r, err := ParseRules(b)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	return r, nil
}

// ParseRules parses and validates rules. The version is a hash of the text,
// so a decision names exactly the rules that made it.
func ParseRules(b []byte) (*Rules, error) {
	var r Rules
	if err := yaml.UnmarshalStrict(b, &r); err != nil {
		return nil, err
	}
	sum := sha256.Sum256(b)
	r.Version = hex.EncodeToString(sum[:6])
	return &r, r.Validate()
}

var kinds = []string{KindPipeline, KindMergeRequest, KindIssue, KindAlert, KindMessage, KindComment}

// Validate checks the rules: every rule named once, says what to do, and
// matches on something; every pattern is a valid glob.
func (r *Rules) Validate() error {
	var errs []string
	add := func(f string, a ...any) { errs = append(errs, fmt.Sprintf(f, a...)) }
	seen := map[string]bool{}
	for i, rule := range r.Rules {
		where := fmt.Sprintf("rules[%d]", i)
		if rule.Name == "" {
			add("%s: name is required", where)
		} else {
			where = fmt.Sprintf("rule %q", rule.Name)
			if seen[rule.Name] {
				add("%s: names must be unique", where)
			}
			seen[rule.Name] = true
		}
		switch rule.Action {
		case "", ActionRoute:
			if rule.Bot == "" || rule.Crew == "" {
				add("%s: bot and crew are required to route", where)
			}
		case ActionIgnore:
			if rule.Bot != "" || rule.Crew != "" {
				add("%s: an ignore rule names no bot or crew", where)
			}
		default:
			add("%s: action must be route or ignore", where)
		}
		if rule.Match.empty() {
			add("%s: match on at least one field (use default for everything else)", where)
		}
		for field, vals := range rule.Match.fields() {
			for _, v := range vals {
				if v == "" {
					add("%s: match.%s has an empty value", where, field)
				} else if _, err := path.Match(v, ""); err != nil {
					add("%s: match.%s %q is not a valid pattern", where, field, v)
				}
			}
		}
		for _, s := range rule.Match.Source {
			if !slices.Contains(Sources, s) && !strings.ContainsAny(s, "*?[") {
				add("%s: unknown source %q (one of %s)", where, s, strings.Join(Sources, ", "))
			}
		}
		for _, k := range rule.Match.Kind {
			if !slices.Contains(kinds, k) && !strings.ContainsAny(k, "*?[") {
				add("%s: unknown kind %q (one of %s)", where, k, strings.Join(kinds, ", "))
			}
		}
	}
	if d := r.Default; d != nil {
		switch d.Action {
		case "", ActionUnrouted, ActionIgnore:
			if d.Bot != "" || d.Crew != "" {
				add("default: bot and crew are only used with action: route")
			}
		case ActionRoute:
			if d.Bot == "" || d.Crew == "" {
				add("default: bot and crew are required with action: route")
			}
		default:
			add("default: action must be unrouted, ignore or route")
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("routing rules:\n  %s", strings.Join(errs, "\n  "))
	}
	return nil
}

// Decision is the result of routing one item.
type Decision struct {
	Outcome string // store.RouteRouted, RouteIgnored or RouteUnrouted
	Rule    string
	Bot     string
	Crew    string
	Reason  string
	Version string
	// Code says why, for pages to act on (store.RoutingDecision.Code).
	Code string
	// MissingCrew and MissingBot name the crew (by slug) and bot the
	// decision wanted but Workbench does not have (P1.24).
	MissingCrew string
	MissingBot  string
	// Round, when set, makes the decision a review/fix round of the merge
	// request (store.ReviewComment or store.ReviewHandBack+reviewer):
	// counted, at most MaxReviewRounds, and recorded with a numbered rule.
	Round string
}

// Route applies the rules to an item. The first matching rule wins.
func (r *Rules) Route(w WorkItem) Decision {
	if r == nil {
		return Decision{Outcome: store.RouteUnrouted, Reason: "no routing rules are configured"}
	}
	d := r.route(w)
	if r.Origin != "" {
		d.Reason += " in " + r.Origin
	}
	return d
}

func (r *Rules) route(w WorkItem) Decision {
	for _, rule := range r.Rules {
		if !rule.Match.matches(w) {
			continue
		}
		if rule.Action == ActionIgnore {
			return Decision{Outcome: store.RouteIgnored, Rule: rule.Name, Version: r.Version, Reason: "rule " + rule.Name + " ignores it"}
		}
		return Decision{Outcome: store.RouteRouted, Rule: rule.Name, Bot: rule.Bot, Crew: rule.Crew, Version: r.Version,
			Reason: "rule " + rule.Name + " matched"}
	}
	d := r.Default
	switch {
	case d != nil && d.Action == ActionRoute:
		return Decision{Outcome: store.RouteRouted, Rule: "default", Bot: d.Bot, Crew: d.Crew, Version: r.Version, Reason: "no rule matched; default route"}
	case d != nil && d.Action == ActionIgnore:
		return Decision{Outcome: store.RouteIgnored, Rule: "default", Version: r.Version, Reason: "no rule matched; default ignores it"}
	}
	return Decision{Outcome: store.RouteUnrouted, Version: r.Version, Reason: "no rule matched"}
}

func (m Match) matches(w WorkItem) bool {
	one := func(vals Values, s string) bool {
		if len(vals) == 0 {
			return true
		}
		for _, v := range vals {
			if ok, _ := path.Match(v, s); ok {
				return true
			}
		}
		return false
	}
	if !one(m.Source, w.Source) || !one(m.Kind, w.Kind) || !one(m.State, w.State) || !one(m.Component, w.Component) ||
		!one(m.Pipeline, w.Pipeline) || !one(m.AlertName, w.AlertName) || !one(m.Project, w.Project) {
		return false
	}
	if len(m.Label) > 0 {
		return slices.ContainsFunc(w.Labels, func(l string) bool { return one(m.Label, l) })
	}
	return true
}
