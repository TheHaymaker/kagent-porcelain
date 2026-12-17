package autocreate

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/thehaymaker/kagent-porcelain/server/internal/bot"
	"github.com/thehaymaker/kagent-porcelain/server/internal/crew"
	"github.com/thehaymaker/kagent-porcelain/server/internal/ingest"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// EventDuplicated records a crew made by Duplicate, with its source.
const EventDuplicated = "crew.duplicated"

// CopiedIntegrationDetail is a copied integration's status detail: it
// waits, turned off, for a credential of its own.
const CopiedIntegrationDetail = "Copied without its credential: add one, then turn it on."

// Copy is what Duplicate makes: the new crew's slug and name, and whether
// it takes the source's members.
type Copy struct {
	Slug           string
	Name           string
	IncludeMembers bool
}

// Duplicated is what Duplicate made.
type Duplicated struct {
	Crew         store.Crew
	Bots         []store.Bot
	Integrations []store.Integration
	// NotCopied are things left behind that someone may expect, each with
	// why: routing rules in Git, bots that failed.
	NotCopied []string
	// Steps are the copy's provisioning steps.
	Steps []string
}

// Duplicate makes a new crew from an existing one (P1.27). It copies the
// crew's bots (definition, autonomy, run caps and on/off state, owned by
// the person duplicating), tool grants, policy ceiling, monthly budget, its
// integrations' routing settings (default bot, label filter, handoff
// comments) and, if asked, its members. It never copies secrets, tokens,
// gateway keys, integrations' credentials or webhooks, or any history:
// work items, sessions, runs and audit stay with the source. The copy is
// provisioned like a new crew. Only platform engineers duplicate crews.
func (s *Service) Duplicate(ctx context.Context, a crew.Actor, sourceID string, n Copy) (Duplicated, error) {
	var out Duplicated
	if !a.Platform {
		return out, fmt.Errorf("%w: only platform engineers duplicate crews", crew.ErrPermission)
	}
	src, err := s.Crews.Get(ctx, a, sourceID)
	if err != nil {
		return out, err
	}
	budget, err := s.Crews.Budget(ctx, src.Crew.ID)
	if err != nil {
		return out, err
	}
	ceiling, err := s.Crews.GetCeiling(ctx, a, src.Crew.ID)
	if err != nil {
		return out, err
	}
	bots, err := s.Store.ListBots(ctx, store.BotFilter{CrewID: src.Crew.ID}, store.Page{Size: 500})
	if err != nil {
		return out, err
	}
	integrations, err := s.Store.ListIntegrations(ctx, store.IntegrationFilter{CrewID: src.Crew.ID}, store.Page{Size: 500})
	if err != nil {
		return out, err
	}

	nc := crew.NewCrew{Slug: n.Slug, Name: n.Name, Description: src.Crew.Description, MonthlyBudgetCents: budget,
		Grants: slices.Clone(src.Grants)}
	if n.IncludeMembers {
		for _, m := range src.Members {
			nc.Members = append(nc.Members, store.CrewMember{Kind: m.Kind, Subject: m.Subject, Role: m.Role})
		}
	}
	// Create validates the slug and name, refuses a taken slug, and
	// provisions the copy: namespace, service account, gateway key.
	c, steps, err := s.Crews.Create(ctx, a, nc)
	if err != nil {
		return out, err
	}
	out.Crew, out.Steps = c, steps

	// The ceiling comes before the bots: they are checked against it.
	if raw, _ := json.Marshal(ceiling.Ceiling); string(raw) != "{}" {
		if _, err := s.Crews.SetCeiling(ctx, a, c.ID, ceiling.Ceiling); err != nil {
			return out, fmt.Errorf("copy the autonomy ceiling: %w", err)
		}
	}

	person := bot.Person{ID: a.ID, Surface: a.Surface, Platform: a.Platform}
	for _, b := range bots {
		if b.Status == store.BotRetired {
			continue
		}
		d := bot.DefinitionOf(b)
		// The source's bots run as Agents in its namespace; the copy's run
		// in its own.
		if agentNS, name, ok := strings.Cut(d.Spec.Agent, "/"); ok && agentNS == src.Crew.Namespace {
			d.Spec.Agent = name
		}
		made, err := s.Bots.Create(ctx, person, c.ID, d)
		if err == nil && (b.Status == store.BotActive || b.Status == store.BotPaused) {
			made, err = s.Bots.SetStatus(ctx, person, made.ID, store.BotActive, "copied from crew "+src.Crew.Slug)
			if err == nil && b.Status == store.BotPaused {
				made, err = s.Bots.SetStatus(ctx, person, made.ID, store.BotPaused, "paused in crew "+src.Crew.Slug)
			}
		}
		if err != nil {
			out.NotCopied = append(out.NotCopied, fmt.Sprintf("bot %s: %v", b.Name, err))
			if made.ID == "" {
				continue
			}
		}
		out.Bots = append(out.Bots, made)
	}

	for _, ig := range integrations {
		copied, err := s.Store.CreateIntegration(ctx, store.Integration{Kind: ig.Kind, Name: ig.Name, URL: ig.URL, BaseURL: ig.BaseURL,
			Target: ig.Target, CrewID: c.ID, DefaultBot: ig.DefaultBot, WebhookMode: store.WebhookManual, Enabled: false,
			Status: store.IntegrationWaiting, StatusDetail: CopiedIntegrationDetail, CreatedBy: a.ID})
		if err == nil {
			copied.HandoffComments, copied.LabelFilter = ig.HandoffComments, slices.Clone(ig.LabelFilter)
			copied, err = s.Store.UpdateIntegration(ctx, copied)
		}
		if err != nil {
			out.NotCopied = append(out.NotCopied, fmt.Sprintf("integration %s: %v", ig.Name, err))
			continue
		}
		out.Integrations = append(out.Integrations, copied)
	}

	out.NotCopied = append(out.NotCopied, s.rulesNaming(src.Crew)...)
	s.recordDuplicate(ctx, a, src.Crew, out, n.IncludeMembers)
	return out, nil
}

// rulesNaming lists the routing rules that send work to a crew. They live
// in Git, so a copy does not get them.
func (s *Service) rulesNaming(c store.Crew) []string {
	if s.Rules == nil {
		return nil
	}
	rules := s.Rules()
	if rules == nil {
		return nil
	}
	names := func(ref string) bool { return ref != "" && (ref == c.Slug || ref == c.ID) }
	var out []string
	const where = "routing rules are kept in Git (deploy/routing/rules.yaml): add one for the copy by merge request"
	for _, r := range rules.Rules {
		if names(r.Crew) {
			out = append(out, fmt.Sprintf("rule %s sends work to crew %s; %s", r.Name, c.Slug, where))
		}
	}
	if d := rules.Default; d != nil && d.Action == ingest.ActionRoute && names(d.Crew) {
		out = append(out, fmt.Sprintf("the routing rules' default sends work to crew %s; %s", c.Slug, where))
	}
	return out
}

func (s *Service) recordDuplicate(ctx context.Context, a crew.Actor, src store.Crew, d Duplicated, members bool) {
	if s.Audit == nil {
		return
	}
	bots := make([]string, 0, len(d.Bots))
	for _, b := range d.Bots {
		bots = append(bots, b.Name)
	}
	igs := make([]string, 0, len(d.Integrations))
	for _, ig := range d.Integrations {
		igs = append(igs, ig.ID)
	}
	s.Audit.Record(ctx, store.AuditEvent{Type: EventDuplicated, ActorID: a.ID, Surface: a.Surface,
		Summary: fmt.Sprintf("Duplicated crew %s as %s", src.Slug, d.Crew.Slug),
		Detail: map[string]any{"crewId": d.Crew.ID, "crewSlug": d.Crew.Slug, "sourceCrewId": src.ID, "sourceCrewSlug": src.Slug,
			"bots": bots, "integrations": igs, "members": members, "notCopied": d.NotCopied}})
}
