package bot

import (
	"context"
	"errors"

	"github.com/thehaymaker/kagent-porcelain/server/internal/ingest"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// Kinds of WorkSource.
const (
	SourceIntegration = "integration"
	SourceRule        = "rule"
	SourceDefaultRule = "default_rule"
)

// WorkSource is one place a bot takes work from.
type WorkSource struct {
	Kind string
	// ID is the integration's ID, or the rule's name.
	ID   string
	Name string
}

// WorkSources says where a bot takes work from: the integrations of its
// crew whose default bot it is, then the routing rules that route to it
// (ADR 0021 decision 16). It is computed each time, so it is never stale
// the way the old triggers field was. A retired bot takes no work.
func (s *Service) WorkSources(ctx context.Context, b store.Bot) ([]WorkSource, error) {
	out := []WorkSource{}
	if b.CrewID == "" || b.Status == store.BotRetired {
		return out, nil
	}
	for page := (store.Page{Size: 200}); ; page.Offset += page.Size {
		igs, err := s.Store.ListIntegrations(ctx, store.IntegrationFilter{CrewID: b.CrewID}, page)
		if err != nil {
			return nil, err
		}
		for _, ig := range igs {
			if ig.DefaultBot == b.Name {
				out = append(out, WorkSource{Kind: SourceIntegration, ID: ig.ID, Name: ig.Name})
			}
		}
		if len(igs) < page.Size {
			break
		}
	}
	var rules *ingest.Rules
	if s.Rules != nil {
		rules = s.Rules()
	}
	if rules == nil {
		return out, nil
	}
	crew, err := s.Store.GetCrew(ctx, b.CrewID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}
	ours := func(bot, crewRef string) bool {
		return bot == b.Name && crewRef != "" && (crewRef == b.CrewID || crewRef == crew.Slug)
	}
	for _, r := range rules.Rules {
		if (r.Action == "" || r.Action == ingest.ActionRoute) && ours(r.Bot, r.Crew) {
			out = append(out, WorkSource{Kind: SourceRule, ID: r.Name, Name: r.Name})
		}
	}
	if d := rules.Default; d != nil && d.Action == ingest.ActionRoute && ours(d.Bot, d.Crew) {
		out = append(out, WorkSource{Kind: SourceDefaultRule, ID: "default", Name: "everything no rule matches"})
	}
	return out, nil
}
