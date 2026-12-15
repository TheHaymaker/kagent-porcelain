package mcptools

import (
	"context"
	"errors"
	"fmt"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/thehaymaker/kagent-porcelain/server/internal/images"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// ToolDesignMakeImage makes one image for the platform Designer (plan
// P0.14). Bots may never hold it (bot.Forbidden).
const ToolDesignMakeImage = "design_make_image"

// MakeImageInput is design_make_image's input.
type MakeImageInput struct {
	Prompt string `json:"prompt" jsonschema:"what the image shows, in plain words: subject, layout, style and colours; at most 2000 characters"`
}

// MakeImageOutput is design_make_image's result. The chat shows the image
// from imageId; it is never at a public URL.
type MakeImageOutput struct {
	ImageID   string  `json:"imageId"`
	MediaType string  `json:"mediaType"`
	Prompt    string  `json:"prompt"`
	CostUSD   float64 `json:"costUsd"`
	Message   string  `json:"message"`
}

// registerImages always serves the tool, so the Designer's tool list stays
// valid; until the images section is configured every call is refused.
func (t *Tools) registerImages(s *mcp.Server) {
	price := 0.0
	if t.Images != nil {
		price = float64(t.Images.PriceMicros) / 1e6
	}
	no := new(false)
	mcp.AddTool(s, &mcp.Tool{Name: ToolDesignMakeImage, Title: "Make an image",
		Description: fmt.Sprintf("Make one image (a mock-up, an illustration, an icon) and show it to the requester in the chat. Each image costs $%.3f "+
			"from Workbench's monthly image budget, so make one only when the requester asks for an image or agrees to one, and one at a time. "+
			"When the month's budget is spent you are told so: tell the requester that no more images can be made until it resets, and offer "+
			"a description instead.", price),
		Annotations: &mcp.ToolAnnotations{DestructiveHint: no, OpenWorldHint: no}}, t.designMakeImage)
}

func (t *Tools) designMakeImage(ctx context.Context, _ *mcp.CallToolRequest, in MakeImageInput) (*mcp.CallToolResult, MakeImageOutput, error) {
	c, err := t.runtime(ctx)
	if err != nil {
		return nil, MakeImageOutput{}, err
	}
	if t.Images == nil {
		return nil, MakeImageOutput{}, errors.New("making images isn't turned on in Workbench yet, so no image was made. Tell the " +
			"requester so, and offer to describe the design in words instead")
	}
	refuse := errors.New("only Workbench's platform Designer may make images")
	// Bots never make images, even if their agent is allowed below.
	if t.Bots != nil {
		if _, err := t.Bots.ForSession(ctx, c.RuntimeSessionID); err == nil {
			return nil, MakeImageOutput{}, refuse
		}
	}
	ws, err := t.sessionOf(ctx, c.RuntimeSessionID)
	if err != nil || !t.Images.AgentAllowed(ws.Agent) {
		return nil, MakeImageOutput{}, refuse
	}
	img, err := t.Images.Make(ctx, images.Request{SessionID: c.RuntimeSessionID, RequesterID: c.CreatorID, Agent: ws.Agent, Prompt: in.Prompt})
	if errors.Is(err, images.ErrBudgetSpent) {
		return nil, MakeImageOutput{}, errors.New("this month's image budget is spent, so no image was made. Tell the requester that no more " +
			"images can be made until the budget resets next month, and offer to describe the design in words instead")
	}
	if err != nil {
		return nil, MakeImageOutput{}, err
	}
	if t.Audit != nil {
		t.Audit.Record(ctx, store.AuditEvent{Type: EventToolCalled, ActorID: c.ID, OnBehalfOfID: c.CreatorID, SessionID: c.RuntimeSessionID,
			Summary: "Made an image", Detail: map[string]any{"tool": ToolDesignMakeImage, "imageId": img.ID, "model": img.Model,
				"costMicros": img.CostMicros}})
	}
	return nil, MakeImageOutput{ImageID: img.ID, MediaType: img.ContentType, Prompt: img.Prompt, CostUSD: float64(img.CostMicros) / 1e6,
		Message: "The image is shown to the requester in the chat. Describe it in a sentence; do not paste its ID."}, nil
}

// sessionOf returns the agent and requester of a runtime session, from the
// sessions Workbench watches, or else from kagent through the approval
// service, which records it.
func (t *Tools) sessionOf(ctx context.Context, sessionID string) (store.WatchedSession, error) {
	if ws, err := t.Store.GetWatchedSession(ctx, sessionID); err == nil && ws.Agent != "" {
		return ws, nil
	}
	if t.Approvals == nil {
		return store.WatchedSession{}, errors.New("unknown session")
	}
	return t.Approvals.Session(ctx, sessionID)
}
