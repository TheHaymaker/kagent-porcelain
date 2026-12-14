package crew

import (
	"context"
	"fmt"
	"slices"
	"strings"
)

// A crew's allowed models (ADR 0019 decisions 3 to 5; plan P0.11).
//
// The organisation's list (Service.Models, crews.liteLLM.models) is what any
// crew may run a bot on. A crew may narrow it to its own allowed list, kept
// in its ceiling; it can never add a model the organisation's list lacks.
// The default model (Service.DefaultModel, crews.liteLLM.agentModel) is
// always allowed: a bot that names no model runs on it.
//
// The server refuses a bot set to a model outside the crew's list
// (ModelAllowed, which bot.Service asks), and limits the crew's gateway key
// to the list (KeyModels), so a hand-written ModelConfig in the crew's
// namespace cannot reach another model either.

// OrgModels is the organisation's list with the default model, sorted. It
// is empty when no list is configured: then nothing is restricted.
func (s *Service) OrgModels() []string {
	if len(s.Models) == 0 {
		return nil
	}
	out := slices.Clone(s.Models)
	if s.DefaultModel != "" {
		out = append(out, s.DefaultModel)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// ModelsFor narrows the organisation's list by a crew's ceiling. It returns
// nil when there is no organisation list.
func (s *Service) ModelsFor(c Ceiling) []string {
	org := s.OrgModels()
	if len(org) == 0 || len(c.AllowedModels) == 0 {
		return org
	}
	var out []string
	for _, m := range org {
		// A model taken off the organisation's list since the crew chose
		// it is no longer allowed.
		if m == s.DefaultModel || slices.Contains(c.AllowedModels, m) {
			out = append(out, m)
		}
	}
	return out
}

// AllowedModels are the gateway model aliases the crew's bots may run on,
// sorted; nil when no organisation list is configured (any model).
func (s *Service) AllowedModels(ctx context.Context, crewID string) ([]string, error) {
	if len(s.Models) == 0 {
		return nil, nil
	}
	c, err := s.ceiling(ctx, crewID)
	if err != nil {
		return nil, err
	}
	return s.ModelsFor(c.Ceiling), nil
}

// ModelAllowed refuses a gateway model alias the crew does not allow, with
// ErrInvalid. An empty alias is the crew's default. It implements
// bot.CrewModels.
func (s *Service) ModelAllowed(ctx context.Context, crewID, alias string) error {
	if alias == "" || alias == s.DefaultModel {
		return nil
	}
	allowed, err := s.AllowedModels(ctx, crewID)
	if err != nil || allowed == nil || slices.Contains(allowed, alias) {
		return err
	}
	if !slices.Contains(s.OrgModels(), alias) {
		return fmt.Errorf("%w: model %s is not on the organisation's model list (%s)", ErrInvalid, alias, strings.Join(s.OrgModels(), ", "))
	}
	return fmt.Errorf("%w: this crew does not allow model %s (it allows %s)", ErrInvalid, alias, strings.Join(allowed, ", "))
}

// SetAllowedModels narrows the models the crew's bots may run on to the
// given aliases, and changes nothing else of its ceiling. An empty list
// allows the whole organisation list again. Maintainers and platform
// engineers may; a model the organisation's list lacks is refused with
// ErrWidens. Bots already on a model no longer allowed keep their setting
// and cannot run until someone changes it. The crew's gateway key follows
// at once.
func (s *Service) SetAllowedModels(ctx context.Context, a Actor, crewID string, models []string) (StoredCeiling, error) {
	org := s.OrgModels()
	if len(org) == 0 {
		return StoredCeiling{}, fmt.Errorf("%w: no organisation model list is configured (crews.liteLLM.models), so there is nothing to narrow", ErrInvalid)
	}
	cur, err := s.ceiling(ctx, crewID)
	if err != nil {
		return StoredCeiling{}, err
	}
	next := cur.Ceiling
	next.AllowedModels = nil
	for _, m := range models {
		m = strings.TrimSpace(m)
		switch {
		case m == "" || m == s.DefaultModel || slices.Contains(next.AllowedModels, m):
			// The default is always allowed, so it is not stored.
		case !slices.Contains(org, m):
			return StoredCeiling{}, fmt.Errorf("%w: model %s is not on the organisation's model list (%s)", ErrWidens, m, strings.Join(org, ", "))
		default:
			next.AllowedModels = append(next.AllowedModels, m)
		}
	}
	slices.Sort(next.AllowedModels)
	if len(models) > 0 && len(next.AllowedModels) == 0 {
		// Only the default was named: say so, instead of storing an empty
		// list, which means every model.
		next.AllowedModels = []string{s.DefaultModel}
	}
	summary := "allowed models: " + strings.Join(s.ModelsFor(next), ", ")
	out, err := s.setCeiling(ctx, a, crewID, next, EventModelsSet, summary)
	if err != nil {
		return out, err
	}
	if cr, err := s.Store.GetCrew(ctx, crewID); err == nil {
		if err := s.syncGateway(ctx, cr); err != nil {
			// The reconciler brings the key in line on its next pass; the
			// server's own check already refuses the bots.
			s.log().WarnContext(ctx, "crew gateway key models", "crew", cr.Slug, "error", err)
		}
	}
	return out, nil
}

// KeyModels are the gateway aliases a crew's key may call: its allowed
// models, or nil (any) when no organisation list is configured.
func (s *Service) KeyModels(ctx context.Context, crewID string) ([]string, error) {
	return s.AllowedModels(ctx, crewID)
}
