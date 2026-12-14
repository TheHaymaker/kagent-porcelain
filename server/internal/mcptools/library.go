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
