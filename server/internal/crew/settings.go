package crew

import (
	"context"
	"encoding/json"
	"fmt"
)

// Who may start a crew's bots (P5.13, decided 12 Dec 2026). By default any
// member starts a bot on one item and maintainers start many at once. A
// crew may only tighten either. Platform engineers may always act (ADR
// 0021, decision 7).

// Start roles, loosest first.
const (
	StartMembers     = "members"
	StartMaintainers = "maintainers"
	StartPlatform    = "platform"
)

var startRank = map[string]int{StartMembers: 1, StartMaintainers: 2, StartPlatform: 3}

// Defaults: the loosest a crew may be.
const (
	DefaultSingleStart = StartMembers
	DefaultBulkStart   = StartMaintainers
)

// StartPolicy says who may start the crew's bots on work items: Single for
// one item (start or assign), Bulk for many at once.
type StartPolicy struct {
	Single string `json:"single,omitempty"`
	Bulk   string `json:"bulk,omitempty"`
}

// SingleRole is who may start one item, with the default filled in.
func (p StartPolicy) SingleRole() string {
	if p.Single == "" {
		return DefaultSingleStart
	}
	return p.Single
}

// BulkRole is who may start many items, with the default filled in.
func (p StartPolicy) BulkRole() string {
	if p.Bulk == "" {
		return DefaultBulkStart
	}
	return p.Bulk
}

// Validate refuses unknown roles, and anything looser than the default:
// bulk starts are never opened to every member.
func (p StartPolicy) Validate() error {
	for _, r := range []string{p.Single, p.Bulk} {
		if _, ok := startRank[r]; r != "" && !ok {
			return fmt.Errorf("%w: %q must be members, maintainers or platform", ErrInvalid, r)
		}
	}
	if startRank[p.BulkRole()] < startRank[DefaultBulkStart] {
		return fmt.Errorf("%w: bulk starts are for maintainers at least", ErrWidens)
	}
	return nil
}

// Allows reports whether someone with the crew role (member or
// maintainer) may start the bots on one item, or many with bulk. Platform
// engineers always may.
func (p StartPolicy) Allows(role Role, platform, bulk bool) bool {
	if platform {
		return true
	}
	need := p.SingleRole()
	if bulk {
		need = p.BulkRole()
	}
	switch need {
	case StartMembers:
		return role.atLeast(Member)
	case StartMaintainers:
		return role.atLeast(Maintainer)
	}
	return false
}

// StartRoles implements ingest.StartPolicies: who may start one item and
// many, for a crew.
func (s *Service) StartRoles(ctx context.Context, crewID string) (single, bulk string, err error) {
	c, err := s.ceiling(ctx, crewID)
	if err != nil {
		return "", "", err
	}
	p := c.Ceiling.Starts()
	return p.SingleRole(), p.BulkRole(), nil
}

// Starts is the crew's start policy, defaults filled in.
func (c Ceiling) Starts() StartPolicy {
	if c.StartPolicy == nil {
		return StartPolicy{Single: DefaultSingleStart, Bulk: DefaultBulkStart}
	}
	return StartPolicy{Single: c.StartPolicy.SingleRole(), Bulk: c.StartPolicy.BulkRole()}
}

// SetStartPolicy changes who may start the crew's bots, and nothing else
// of its ceiling. Maintainers and platform engineers may.
func (s *Service) SetStartPolicy(ctx context.Context, a Actor, crewID string, p StartPolicy) (StoredCeiling, error) {
	if err := p.Validate(); err != nil {
		return StoredCeiling{}, err
	}
	cur, err := s.ceiling(ctx, crewID)
	if err != nil {
		return StoredCeiling{}, err
	}
	next := cur.Ceiling
	next.StartPolicy = &StartPolicy{Single: p.SingleRole(), Bulk: p.BulkRole()}
	return s.setCeiling(ctx, a, crewID, next, EventStartPolicySet, fmt.Sprintf("one item: %s; many: %s", next.StartPolicy.Single, next.StartPolicy.Bulk))
}

// SetMaxAutonomy changes the crew's autonomy ceiling, and nothing else of
// it. Bots above the new ceiling keep their setting but cannot run until
// lowered (bot.checkCeiling).
func (s *Service) SetMaxAutonomy(ctx context.Context, a Actor, crewID, level string) (StoredCeiling, error) {
	cur, err := s.ceiling(ctx, crewID)
	if err != nil {
		return StoredCeiling{}, err
	}
	next := cur.Ceiling
	next.MaxAutonomy = level
	return s.setCeiling(ctx, a, crewID, next, EventCeilingSet, "autonomy ceiling "+next.Autonomy())
}

// LockedRule is a rule no crew setting and no role can change. The
// Settings screen shows them so people know where the edges are.
type LockedRule struct {
	ID          string
	Title       string
	Description string
}

// LockedRules are held by code and the database, not by any setting:
// there is no call that changes them.
var LockedRules = []LockedRule{
	{ID: "human_merge", Title: "People merge",
		Description: "Bots open merge requests as drafts and comment; only a person merges. No bot may hold a merge or approve tool."},
	{ID: "human_production_deploy", Title: "People put apps into production",
		Description: "A production deploy needs a person other than the requester to approve it, and no bot ever decides one."},
	{ID: "human_access_and_deletes", Title: "People change access and delete data",
		Description: "IAM changes and data deletion always ask a person, every time; no bot decides them and no answer is remembered."},
	{ID: "human_bot_changes", Title: "People change bots",
		Description: "A bot asking to change its own goal, tools or model waits for someone other than the person it works for."},
}

// setCeiling stores a whole ceiling after validating it, as SetCeiling.
func (s *Service) setCeiling(ctx context.Context, a Actor, crewID string, c Ceiling, event, summary string) (StoredCeiling, error) {
	cr, _, err := s.manage(ctx, a, crewID)
	if err != nil {
		return StoredCeiling{}, err
	}
	if err := c.Validate(s.Org); err != nil {
		return StoredCeiling{}, err
	}
	raw, err := json.Marshal(c)
	if err != nil {
		return StoredCeiling{}, err
	}
	stored, err := s.Store.SetCrewPolicyCeiling(ctx, crewID, a.ID, raw)
	if err != nil {
		return StoredCeiling{}, err
	}
	var detail map[string]any
	_ = json.Unmarshal(raw, &detail)
	s.record(ctx, a, event, cr, "Set crew "+cr.Name+"'s "+summary, detail)
	return StoredCeiling{Ceiling: c, StoredCeiling: stored}, nil
}

// MayManage reports whether the actor may change the crew's settings.
func (s *Service) MayManage(ctx context.Context, a Actor, crewID string) bool {
	_, _, err := s.manage(ctx, a, crewID)
	return err == nil
}
