package crew

import (
	"context"
	"errors"
	"maps"
	"slices"

	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// This file is what other components ask of crews: who belongs to which
// crew (work items, lessons, the Library, the work ledger), which crew a
// name in a routing rule or a Teams mention means, and which ceilings a
// session runs under (the approval service).

// Lookup finds a crew by ID or by slug. Routing rules and Teams mentions
// name crews by slug; records refer to them by ID.
func (s *Service) Lookup(ctx context.Context, ref string) (store.Crew, error) {
	if ref == "" {
		return store.Crew{}, ErrNotFound
	}
	c, err := s.Store.GetCrew(ctx, ref)
	if errors.Is(err, store.ErrNotFound) {
		c, err = s.Store.GetCrewBySlug(ctx, ref)
	}
	return c, err
}

// CrewID resolves a crew named by ID or slug to its ID.
func (s *Service) CrewID(ctx context.Context, ref string) (string, error) {
	c, err := s.Lookup(ctx, ref)
	return c.ID, err
}

// personGroups returns the directory groups of a person's last sign-in, as
// identity links do (ADR 0004). Someone who never signed in has none.
func (s *Service) personGroups(ctx context.Context, personID string) ([]string, error) {
	p, err := s.Store.GetPerson(ctx, personID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	return p.Groups, err
}

// CrewsOf lists the IDs of the crews a person belongs to, by their own
// membership or a group's. It implements api.CrewMemberships and
// lesson.Crews.
func (s *Service) CrewsOf(ctx context.Context, personID string) ([]string, error) {
	if personID == "" {
		return nil, nil
	}
	groups, err := s.personGroups(ctx, personID)
	if err != nil {
		return nil, err
	}
	roles, err := s.roles(ctx, personID, groups)
	if err != nil {
		return nil, err
	}
	return slices.Sorted(maps.Keys(roles)), nil
}

// IsMember reports whether a person belongs to a crew named by ID or slug.
// Errors count as no: callers use it to allow things.
func (s *Service) IsMember(ctx context.Context, crewRef, personID string) bool {
	c, err := s.Lookup(ctx, crewRef)
	if err != nil || personID == "" {
		return false
	}
	groups, err := s.personGroups(ctx, personID)
	if err != nil {
		return false
	}
	role, err := s.RoleOf(ctx, personID, groups, c.ID)
	return err == nil && role != None
}

// SessionCeilings returns the effective policy of every crew that owns a
// session, by crew ID: the crew of the bot running it (BotCrew), and any
// crew it was shared with. A session no crew owns gets none, and runs under
// the organisation's policy alone.
func (s *Service) SessionCeilings(ctx context.Context, sessionID string) (map[string]Effective, error) {
	ids := map[string]bool{}
	shared, err := s.Store.SessionCrews(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	for _, cs := range shared {
		ids[cs.CrewID] = true
	}
	if s.BotCrew != nil {
		id, err := s.BotCrew(ctx, sessionID)
		if err != nil {
			return nil, err
		}
		if id != "" {
			ids[id] = true
		}
	}
	out := make(map[string]Effective, len(ids))
	for id := range ids {
		eff, err := s.EffectivePolicy(ctx, id)
		if err != nil {
			return nil, err
		}
		out[id] = eff
	}
	return out, nil
}
