package mcptools

import (
	"context"
	"errors"
	"fmt"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/library"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// ToolLibrarySearch searches the Library. It is also ADR 0006's Discovery
// agent's catalogue search.
const ToolLibrarySearch = "library_search"

// ToolLibraryOffers lists what the Concierge may offer a person from the
// Library before a goal builds something new (P5.9).
const ToolLibraryOffers = "library_offers"

// LibraryOffersInput is library_offers's input.
type LibraryOffersInput struct {
	Need string `json:"need,omitempty" jsonschema:"what the person wants to reach or do, in a few plain words (room bookings, CRM records); empty lists everything they may use"`
}

// LibraryOfferTool is one tool of an offered connector.
type LibraryOfferTool struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

// LibraryOffer is one published connector or skill the person may use.
type LibraryOffer struct {
	EntryID     string `json:"entryId"`
	Kind        string `json:"kind" jsonschema:"connector or skill"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Version     string `json:"version"`
	WhoMayUse   string `json:"whoMayUse" jsonschema:"your own chats, your crew, or everyone"`
	CrewID      string `json:"crewId,omitempty" jsonschema:"the crew that shares it, when whoMayUse is your crew"`
	// Tools says what a connector can do; a skill has none.
	Tools []LibraryOfferTool `json:"tools,omitempty"`
}

// LibraryOffersOutput is library_offers's result.
type LibraryOffersOutput struct {
	Offers []LibraryOffer `json:"offers"`
}

// LibrarySearchInput is library_search's input.
type LibrarySearchInput struct {
	Query string `json:"query,omitempty" jsonschema:"words to match in names and descriptions; empty lists everything"`
	Kind  string `json:"kind,omitempty" jsonschema:"agent, skill, mcp_server, workflow or app_view; empty for all"`
	// IncludeUnpublished also lists entries with no published version yet.
	IncludeUnpublished bool `json:"includeUnpublished,omitempty" jsonschema:"also list entries nobody has published yet"`
	Limit              int  `json:"limit,omitempty" jsonschema:"at most this many results (default 20, at most 50)"`
}

// LibraryHit is one search result.
type LibraryHit struct {
	EntryID     string `json:"entryId"`
	Kind        string `json:"kind"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Scope       string `json:"scope"`
	ScopeID     string `json:"scopeId,omitempty"`
	// The latest published version, its ID (to install) and artifact.
	Version   string `json:"version,omitempty"`
	VersionID string `json:"versionId,omitempty"`
	OCIRef    string `json:"ociRef,omitempty"`
	// FromLesson is set when the entry was promoted from a lesson.
	FromLesson string `json:"fromLesson,omitempty"`
}

// LibrarySearchOutput is library_search's result.
type LibrarySearchOutput struct {
	Results []LibraryHit `json:"results"`
}

func (t *Tools) registerLibrary(s *mcp.Server) {
	if t.Library == nil {
		return
	}
	mcp.AddTool(s, &mcp.Tool{Name: ToolLibrarySearch, Title: "Search the Library",
		Description: "Search Workbench's Library of reviewed definitions: agents, skills, MCP servers, workflows and app views. " +
			"Returns each entry's latest published version and its digest-pinned artifact. Results are what the person this conversation is for may see. " +
			"Installing is done by a person in Workbench, which opens a merge request; this tool only reads.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: new(false)}}, t.librarySearch)
	mcp.AddTool(s, &mcp.Tool{Name: ToolLibraryOffers, Title: "What the Library already has for this person",
		Description: "List the published connectors (ways to reach another system) and skills in Workbench's Library that the person this conversation is for " +
			"may use: their own, their crew's, and those shared with everyone. Each comes with a description, who may use it and, for a connector, its tools. " +
			"Call it before proposing to build a connector or anything that needs another system's data, and offer a fitting one instead. " +
			"need narrows the list by a few plain words. This tool only reads: it installs and changes nothing.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: new(false)}}, t.libraryOffers)
}

func (t *Tools) libraryOffers(ctx context.Context, _ *mcp.CallToolRequest, in LibraryOffersInput) (*mcp.CallToolResult, LibraryOffersOutput, error) {
	c, err := t.runtime(ctx)
	if err != nil {
		return nil, LibraryOffersOutput{}, err
	}
	// The agent asks as the person it works for, never as itself.
	offers, err := t.Library.Offers(ctx, identity.Caller{ID: c.CreatorID, Surface: "agent"}, in.Need)
	if err != nil {
		return nil, LibraryOffersOutput{}, errors.New("the Library could not be read just now")
	}
	out := LibraryOffersOutput{Offers: []LibraryOffer{}}
	for _, o := range offers {
		lo := LibraryOffer{EntryID: o.EntryID, Kind: "skill", Name: o.Name, Description: o.Description, Version: o.Version,
			WhoMayUse: o.WhoMayUse, CrewID: o.CrewID}
		if o.Kind == library.KindMCPServer {
			lo.Kind = "connector"
		}
		for _, tool := range o.Tools {
			lo.Tools = append(lo.Tools, LibraryOfferTool{Name: tool.Name, Description: tool.Description})
		}
		out.Offers = append(out.Offers, lo)
	}
	return nil, out, nil
}

func (t *Tools) librarySearch(ctx context.Context, _ *mcp.CallToolRequest, in LibrarySearchInput) (*mcp.CallToolResult, LibrarySearchOutput, error) {
	c, err := t.runtime(ctx)
	if err != nil {
		return nil, LibrarySearchOutput{}, err
	}
	kind := library.Kind(in.Kind)
	if in.Kind != "" && !kind.Valid() {
		return nil, LibrarySearchOutput{}, fmt.Errorf("kind must be agent, skill, mcp_server, workflow or app_view")
	}
	limit := in.Limit
	if limit <= 0 {
		limit = 20
	}
	limit = min(limit, 50)
	// The agent searches as the person it works for, never as itself.
	as := identity.Caller{ID: c.CreatorID, Surface: "agent"}
	list, err := t.Library.ListEntries(ctx, as, library.ListFilter{Kind: kind, Query: in.Query, PublishedOnly: !in.IncludeUnpublished},
		store.Page{Size: limit})
	if errors.Is(err, library.ErrInvalid) {
		return nil, LibrarySearchOutput{}, err
	}
	if err != nil {
		return nil, LibrarySearchOutput{}, errors.New("the Library could not be searched just now")
	}
	out := LibrarySearchOutput{Results: []LibraryHit{}}
	for _, e := range list {
		h := LibraryHit{EntryID: e.ID, Kind: e.Kind, Name: e.Name, Description: e.Description, Scope: e.Scope, ScopeID: e.ScopeID,
			FromLesson: e.PromotedFromLessonID}
		if e.Latest != nil {
			h.Version, h.VersionID, h.OCIRef = e.Latest.Semver, e.Latest.ID, e.Latest.OCIRef
		}
		out.Results = append(out.Results, h)
	}
	return nil, out, nil
}
