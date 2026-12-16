package mcptools

import (
	"context"
	"errors"
	"fmt"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/thehaymaker/kagent-porcelain/server/internal/integration"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// Integration setup from chat (ADR 0022). The Concierge offers a setup run
// for a project and shows it as a SetupCard; a crew maintainer starts it
// from the card. The Concierge never sees, asks for or handles a token.

// ToolIntegrationSetupOffer offers a setup run.
const ToolIntegrationSetupOffer = "integration_setup_offer"

// IntegrationSetupOfferInput is integration_setup_offer's input.
type IntegrationSetupOfferInput struct {
	URL  string `json:"url" jsonschema:"the GitLab project's address as the person gave it, e.g. https://gitlab.com/platform/api"`
	Crew string `json:"crew,omitempty" jsonschema:"the crew's ID or short name; leave out for this conversation's crew or the person's only crew"`
}

// IntegrationSetupOffer is what integration_setup_offer returns.
type IntegrationSetupOffer struct {
	SetupID string `json:"setupId"`
	Project string `json:"project"`
	Crew    string `json:"crew"`
	// WayIn is connect (a maintainer presses Start and signs in to GitLab),
	// browser (a maintainer presses Start and signs in to GitLab in the
	// setup browser on the card) or manual (a maintainer adds it on the
	// Integrations page).
	WayIn  string `json:"wayIn"`
	Status string `json:"status"`
	// Token is the plan in words: the token Workbench would make.
	Token string `json:"token"`
	// MayStart says whether the person in this conversation may start it.
	MayStart bool `json:"mayStart"`
	// Next says what to tell the person.
	Next string `json:"next"`
}

func (t *Tools) registerSetup(s *mcp.Server) {
	if t.Integrations == nil {
		return
	}
	no := new(false)
	mcp.AddTool(s, &mcp.Tool{Name: ToolIntegrationSetupOffer, Title: "Offer to connect a GitLab project",
		Description: "When the person asks to connect a GitLab project to Workbench (so its issues, merge requests and pipelines reach their crew's bots), " +
			"offer a setup run for it, then show it once with workbench_show as a SetupCard with the setupId this returns: " +
			`{"id": "root", "component": "SetupCard", "setupId": "<setupId>", "title": "Connect <project>"}. ` +
			"This only offers: nothing is made until a maintainer of the crew presses Start on the card. The card shows the plan (a project token with the Developer role " +
			"and the api scope for 90 days, stored for the crew's bots) and the steps. Never ask for a token, password or key in chat, and never repeat one if the person pastes it: " +
			"tell them to delete it from the chat and use the card. Asking again for the same project returns the same run. GitLab only for now.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: no, IdempotentHint: true, OpenWorldHint: no}}, t.integrationSetupOffer)
}

func (t *Tools) integrationSetupOffer(ctx context.Context, _ *mcp.CallToolRequest, in IntegrationSetupOfferInput) (*mcp.CallToolResult, IntegrationSetupOffer, error) {
	c, err := t.runtime(ctx)
	if err != nil {
		return nil, IntegrationSetupOffer{}, err
	}
	cr, err := t.crewFor(ctx, c, in.Crew, "a project")
	if err != nil {
		return nil, IntegrationSetupOffer{}, err
	}
	who := t.requester(ctx, c)
	a := integration.Actor{ID: who.ID, Groups: who.Groups, Surface: "agent", Platform: t.IsPlatform != nil && t.IsPlatform(who.Groups)}
	v, err := t.Integrations.OfferSetup(ctx, a, integration.NewSetup{Kind: integration.KindGitLab, URL: in.URL, CrewID: cr.ID})
	switch {
	case errors.Is(err, integration.ErrInvalid), errors.Is(err, integration.ErrPermission):
		return nil, IntegrationSetupOffer{}, err
	case err != nil:
		return nil, IntegrationSetupOffer{}, fmt.Errorf("offering the setup did not work just now: %s", firstLine(err.Error()))
	}
	out := IntegrationSetupOffer{SetupID: v.ID, Project: v.Target, Crew: v.CrewSlug, WayIn: v.WayIn, Status: v.Status, MayStart: v.CanStart,
		Token: fmt.Sprintf("a project token named %s, %s role, %v scope, %d days, stored as the crew secret %s",
			v.TokenName, v.TokenRole, v.TokenScopes, v.TokenDays, v.SecretName)}
	switch {
	case v.Status != store.SetupOffered && v.Status != store.SetupStarted:
		out.Next = "This setup has " + v.Status + "; show the card so the person sees how it went."
	case v.WayIn == store.WayInManual:
		out.Next = "Workbench can't sign in to GitLab for the person yet. Show the card: a maintainer of the crew adds the project on the Integrations page from its link, and the card turns to Connected."
	case v.CanStart && v.WayIn == store.WayInBrowser:
		out.Next = "Show the card. The person maintains the crew: they check the plan and press Start. A browser opens on the card: they sign in to GitLab there " +
			"themselves, Workbench fills in the token form, and they check it and press Create. They press Add webhook the same way."
	case v.CanStart:
		out.Next = "Show the card. The person maintains the crew: they check the plan and press Start, then sign in to GitLab in the window that opens."
	default:
		out.Next = "Show the card. Only a maintainer of crew " + v.CrewSlug + " can press Start: suggest the person asks one to open this conversation or the card's link."
	}
	return nil, out, nil
}
