package crew

import (
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/thehaymaker/kagent-porcelain/server/internal/policy"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// ErrWidens is returned for a ceiling that would loosen the organisation's
// policy. A crew may only narrow it (requirement 41).
var ErrWidens = errors.New("a crew's policy may only narrow the organisation's")

// Ceiling is what a crew adds to the organisation's approval policy for its
// own bots. Every field can only make the policy stricter:
//
//   - DeniedTools: tools the crew's bots may never call, asked or not.
//
//   - ExtraRules: more tools that ask, as an existing always-ask kind.
//
//   - Overrides: bar the requester from deciding a kind the organisation
//     lets them decide, or route a kind to fewer of its approver groups.
//
//   - AskEveryCall: ordinary calls ask too, and no answer is remembered.
//
//   - StartPolicy: who may start the crew's bots, one item or many. It
//     may only be tightened from members (one) and maintainers (many).
//
//   - MaxAutonomy: the highest autonomy level (suggest, draft or ready) a
//     bot of the crew may be set to. Empty is draft: Ready stays off until
//     a crew turns it on (ADR 0021, decision 5). The organisation's policy
//     has no autonomy, so this narrows nothing of it; merging, approving
//     and deploying are on no level.
//
//   - AllowedModels: the gateway model aliases the crew's bots may run
//     on, a subset of the organisation's model list (ADR 0019 decision 3;
//     models.go). Empty is the whole list.
//
// It cannot add an approver group, let a requester decide what the
// organisation bars them from, or remove a rule: those widen.
type Ceiling struct {
	DeniedTools  []string       `json:"deniedTools,omitempty"`
	ExtraRules   []CeilingRule  `json:"extraRules,omitempty"`
	Overrides    []KindOverride `json:"overrides,omitempty"`
	AskEveryCall bool           `json:"askEveryCall,omitempty"`
	MaxAutonomy  string         `json:"maxAutonomy,omitempty"`
	// StartPolicy says who may start the crew's bots (P5.13); nil is the
	// default: any member for one item, maintainers for many.
	StartPolicy *StartPolicy `json:"startPolicy,omitempty"`
	// AllowedModels narrows the organisation's model list for the crew's
	// bots (P0.11); empty allows all of it. Service.SetAllowedModels
	// checks it against the list, which Validate does not know.
	AllowedModels []string `json:"allowedModels,omitempty"`
}

// DefaultMaxAutonomy is a crew's autonomy ceiling until it sets one.
const DefaultMaxAutonomy = store.AutonomyDraft

// Autonomy is the crew's autonomy ceiling, with the default filled in.
func (c Ceiling) Autonomy() string {
	if c.MaxAutonomy == "" {
		return DefaultMaxAutonomy
	}
	return c.MaxAutonomy
}

// CeilingRule makes more tools ask, as Kind.
type CeilingRule struct {
	Kind  policy.Kind `json:"kind"`
	Tools []string    `json:"tools"`
}

// KindOverride narrows who decides one kind.
type KindOverride struct {
	Kind policy.Kind `json:"kind"`
	// RequesterMayDecide, when set, may only be false where the
	// organisation's policy says true, or match it.
	RequesterMayDecide *bool `json:"requesterMayDecide,omitempty"`
	// ApproverGroups, when set, must be a subset of the organisation's
	// approver groups for the kind. Empty keeps the organisation's.
	ApproverGroups []string `json:"approverGroups,omitempty"`
}

// Validate checks the ceiling against the organisation's policy. Malformed
// ceilings wrap ErrInvalid; ceilings that would loosen the policy wrap
// ErrWidens.
func (c Ceiling) Validate(org policy.Policy) error {
	if c.MaxAutonomy != "" && store.AutonomyRank(c.MaxAutonomy) == 0 {
		return fmt.Errorf("%w: max autonomy %q must be suggest, draft or ready", ErrInvalid, c.MaxAutonomy)
	}
	if c.StartPolicy != nil {
		if err := c.StartPolicy.Validate(); err != nil {
			return err
		}
	}
	for _, pat := range c.DeniedTools {
		if err := checkPattern(pat); err != nil {
			return fmt.Errorf("%w: denied tool %v", ErrInvalid, err)
		}
	}
	orgKind := func(k policy.Kind) (policy.KindPolicy, error) {
		if !k.Valid() || k == policy.Ordinary {
			return policy.KindPolicy{}, fmt.Errorf("%w: %q is not an always-ask kind", ErrInvalid, k)
		}
		kp := org.For(k)
		if kp.Kind != k {
			return policy.KindPolicy{}, fmt.Errorf("%w: the organisation's policy has no kind %s", ErrInvalid, k)
		}
		return kp, nil
	}
	for _, r := range c.ExtraRules {
		if _, err := orgKind(r.Kind); err != nil {
			return err
		}
		if len(r.Tools) == 0 {
			return fmt.Errorf("%w: a rule for %s names no tools", ErrInvalid, r.Kind)
		}
		for _, pat := range r.Tools {
			if err := checkPattern(pat); err != nil {
				return fmt.Errorf("%w: rule for %s: %v", ErrInvalid, r.Kind, err)
			}
		}
	}
	seen := map[policy.Kind]bool{}
	for _, o := range c.Overrides {
		kp, err := orgKind(o.Kind)
		if err != nil {
			return err
		}
		if seen[o.Kind] {
			return fmt.Errorf("%w: kind %s is overridden twice", ErrInvalid, o.Kind)
		}
		seen[o.Kind] = true
		if o.RequesterMayDecide != nil && *o.RequesterMayDecide && !kp.RequesterMayDecide {
			return fmt.Errorf("%w: the organisation bars requesters from deciding %s", ErrWidens, o.Kind)
		}
		for _, g := range o.ApproverGroups {
			if !slices.Contains(kp.ApproverGroups, g) {
				return fmt.Errorf("%w: %q is not an approver group for %s", ErrWidens, g, o.Kind)
			}
		}
	}
	// Belt and braces: whatever the fields say, the result must narrow.
	if err := Narrows(org, c.Effective(org).Policy); err != nil {
		return err
	}
	return c.Effective(org).Policy.Validate()
}

func checkPattern(pat string) error {
	if strings.TrimSpace(pat) == "" {
		return errors.New("empty pattern")
	}
	if _, err := path.Match(pat, ""); err != nil {
		return fmt.Errorf("bad pattern %q: %w", pat, err)
	}
	return nil
}

// Effective is the policy a crew's bots run under: the organisation's
// policy intersected with the crew's ceiling.
type Effective struct {
	Policy       policy.Policy
	DeniedTools  []string
	AskEveryCall bool
}

// Effective combines the organisation's policy with the ceiling. It assumes
// the ceiling validated; parts that would widen are ignored regardless.
func (c Ceiling) Effective(org policy.Policy) Effective {
	out := Effective{DeniedTools: slices.Clone(c.DeniedTools), AskEveryCall: c.AskEveryCall}
	for _, kp := range org.Kinds {
		kp.Rules = slices.Clone(kp.Rules)
		kp.ApproverGroups = slices.Clone(kp.ApproverGroups)
		for _, r := range c.ExtraRules {
			if r.Kind == kp.Kind {
				kp.Rules = append(kp.Rules, policy.Rule{Tools: slices.Clone(r.Tools)})
			}
		}
		for _, o := range c.Overrides {
			if o.Kind != kp.Kind {
				continue
			}
			if o.RequesterMayDecide != nil {
				kp.RequesterMayDecide = kp.RequesterMayDecide && *o.RequesterMayDecide
			}
			if len(o.ApproverGroups) > 0 {
				kp.ApproverGroups = slices.DeleteFunc(kp.ApproverGroups, func(g string) bool { return !slices.Contains(o.ApproverGroups, g) })
			}
		}
		out.Policy.Kinds = append(out.Policy.Kinds, kp)
	}
	return out
}

// Denied reports whether the crew's bots may never call the tool.
func (e Effective) Denied(tool string) bool {
	name := strings.ToLower(tool)
	if i := strings.LastIndex(name, "__"); i >= 0 {
		name = name[i+2:]
	}
	if i := strings.LastIndex(name, "/"); i >= 0 {
		name = name[i+1:]
	}
	return slices.ContainsFunc(e.DeniedTools, func(p string) bool { ok, _ := path.Match(strings.ToLower(p), name); return ok })
}

// Classify returns the call's kind under the effective policy.
func (e Effective) Classify(tool string, args map[string]any) policy.Kind {
	return e.Policy.Classify(tool, args)
}

// AlwaysAsk reports whether a call of this kind must ask and may never be
// answered from a remembered answer.
func (e Effective) AlwaysAsk(k policy.Kind) bool { return e.AskEveryCall || k.AlwaysAsk() }

// Route is who may decide a call of this kind. It is never wider than the
// organisation's routing; crew membership plays no part in it.
func (e Effective) Route(k policy.Kind, requesterID string) policy.Routing {
	return e.Policy.Route(k, requesterID)
}

// Narrows checks that eff is no looser than org: every kind and rule the
// organisation has is still there, no requester may decide what the
// organisation bars them from, and no approver group was added.
func Narrows(org, eff policy.Policy) error {
	for _, ok := range org.Kinds {
		ek := eff.For(ok.Kind)
		if ek.Kind != ok.Kind {
			return fmt.Errorf("%w: kind %s was removed", ErrWidens, ok.Kind)
		}
		if ek.RequesterMayDecide && !ok.RequesterMayDecide {
			return fmt.Errorf("%w: requesters may decide %s", ErrWidens, ok.Kind)
		}
		for _, g := range ek.ApproverGroups {
			if !slices.Contains(ok.ApproverGroups, g) {
				return fmt.Errorf("%w: approver group %q added to %s", ErrWidens, g, ok.Kind)
			}
		}
		for _, r := range ok.Rules {
			if !slices.ContainsFunc(ek.Rules, func(x policy.Rule) bool { return sameRule(r, x) }) {
				return fmt.Errorf("%w: a rule for %s was removed", ErrWidens, ok.Kind)
			}
		}
	}
	for _, ek := range eff.Kinds {
		if org.For(ek.Kind).Kind != ek.Kind {
			return fmt.Errorf("%w: kind %s is not in the organisation's policy", ErrInvalid, ek.Kind)
		}
	}
	return nil
}

func sameRule(a, b policy.Rule) bool {
	return slices.Equal(a.Tools, b.Tools) && slices.EqualFunc(a.When, b.When, func(x, y policy.Condition) bool {
		return x.Arg == y.Arg && slices.Equal(x.Equals, y.Equals) && x.NotEmpty == y.NotEmpty
	})
}
