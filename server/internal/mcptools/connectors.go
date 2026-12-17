package mcptools

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/thehaymaker/kagent-porcelain/server/internal/connector"
)

// Connectors (P4.5, P4.6). The connector builder runs the connector it
// built as a test copy, apart from every crew's real tools, and tries each
// read-only tool so the person sees the real result in chat. A connector
// belongs to the person who built it, not to a crew: once it is tested
// they can share it, and any crew can ask to add it, each with its own
// approval and its own copy of any credential. Writes are off throughout.

const (
	// ToolConnectorTestCopy starts, or moves to a new image, a test copy.
	ToolConnectorTestCopy = "connector_test_copy"
	// ToolConnectorTryTool calls one tool of a test copy.
	ToolConnectorTryTool = "connector_try_tool"
	// ToolConnectorStatus reads a connector and its checks.
	ToolConnectorStatus = "connector_status"
	// ToolConnectorRequestDeploy asks for a tested connector to be added to
	// one crew (P4.6).
	ToolConnectorRequestDeploy = "connector_request_deploy"
	// ToolConnectorShare shares a tested connector, or stops sharing it.
	ToolConnectorShare = "connector_share"
	// ToolConnectorList lists the connectors the person may add or test.
	ToolConnectorList = "connector_list"
)

// ConnectorTestCopyInput is connector_test_copy's input.
type ConnectorTestCopyInput struct {
	Crew     string `json:"crew,omitempty" jsonschema:"only for a connector that needs a credential: the person's crew that holds it as a secret, by ID or short name; leave out otherwise, since the connector belongs to no crew"`
	Project  string `json:"project" jsonschema:"the connector's GitLab project path, e.g. research/census-mcp"`
	Commit   string `json:"commit,omitempty" jsonschema:"the full 40-character commit SHA whose pipeline passed, from gitlab_get_pipeline_status"`
	Build    string `json:"build,omitempty" jsonschema:"default_branch for a build of the project's default branch, merge_request for a merge request's; default merge_request"`
	ImageRef string `json:"imageRef,omitempty" jsonschema:"instead of commit and build: the image itself, tagged with its commit or pinned by digest"`
	Spec     string `json:"spec" jsonschema:"the project's connector.yaml, exactly as committed"`
}

// ConnectorTryToolInput is connector_try_tool's input.
type ConnectorTryToolInput struct {
	ConnectorID string         `json:"connectorId" jsonschema:"from connector_test_copy"`
	Tool        string         `json:"tool" jsonschema:"one of the connector's read-only tools"`
	Arguments   map[string]any `json:"arguments,omitempty" jsonschema:"the tool's arguments, as the person would give them"`
}

// ConnectorStatusInput is connector_status' input.
type ConnectorStatusInput struct {
	ConnectorID string `json:"connectorId" jsonschema:"from connector_test_copy"`
}

// ConnectorRequestDeployInput is connector_request_deploy's input.
type ConnectorRequestDeployInput struct {
	ConnectorID string `json:"connectorId" jsonschema:"from connector_test_copy or connector_list; every read-only tool must have passed on it"`
	Crew        string `json:"crew,omitempty" jsonschema:"the person's crew that adds it, by ID or short name; ask them which if they are in more than one"`
}

// ConnectorShareInput is connector_share's input.
type ConnectorShareInput struct {
	ConnectorID string `json:"connectorId" jsonschema:"from connector_test_copy; one the person built"`
	Share       *bool  `json:"share,omitempty" jsonschema:"false stops sharing it; default true"`
}

// ConnectorListInput is connector_list's input.
type ConnectorListInput struct {
	Query string `json:"query,omitempty" jsonschema:"words from the connector's name or description; leave out for all"`
}

// ConnectorList is connector_list's result.
type ConnectorList struct {
	Connectors []connector.Summary `json:"connectors"`
}

func (t *Tools) registerConnectors(s *mcp.Server) {
	if t.Connectors == nil {
		return
	}
	no, yes := new(false), new(true)
	mcp.AddTool(s, &mcp.Tool{Name: ToolConnectorTestCopy, Title: "Run a connector's test copy",
		Description: "Run the connector you built as a test copy, apart from the crew's real tools, so its tools can be tried before anyone asks to deploy it. " +
			"Pass the project, the commit whose GitLab pipeline passed (its build-image job pushed the image) and which kind of build it is, and the project's connector.yaml as committed. Writes are always off in a test copy. " +
			"The connector belongs to the person, not to a crew, so no crew is needed, unless it needs a credential: credentials are crew secrets, so then pass the person's crew that holds it (ask which if they have several), stored by the system's owner with the secure form on the crew's page; never ask for it in chat. " +
			"Calling it again with a new image moves the same test copy to it and clears the earlier results. " +
			"Returns whether the copy is running, each tool with its last result, and any difference between connector.yaml and what the copy serves; fix those first. " +
			"It waits only a little for the copy to start: if it comes back still starting, read connector_status in a minute rather than calling this again.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: no, IdempotentHint: true, OpenWorldHint: no}}, t.connectorTestCopy)
	mcp.AddTool(s, &mcp.Tool{Name: ToolConnectorTryTool, Title: "Try a connector tool",
		Description: "Call one read-only tool of a connector's test copy with real arguments and record what came back. " +
			"Show the person the result in chat, in plain words, for every tool, before the connector goes any further: a tool counts as tested only once it has passed against the current image. " +
			"Outcome secret_rejected means the other system refused the stored credential: tell the person to have its owner check it, never to paste it.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: no, OpenWorldHint: yes}}, t.connectorTryTool)
	mcp.AddTool(s, &mcp.Tool{Name: ToolConnectorStatus, Title: "Read a connector",
		Description: "Read a connector: whether its test copy is running, each tool's last result against the current image, whether it is shared, and the crews that added it or asked to, with each one's merge request.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: no}}, t.connectorStatus)
	mcp.AddTool(s, &mcp.Tool{Name: ToolConnectorRequestDeploy, Title: "Ask to add a connector to a crew",
		Description: "Ask for a tested connector to be added to one of the person's crews, once they have seen every tool's result (or, for someone else's shared connector, what it does) and want it there. " +
			"Any number of crews can add the same connector; each asks on its own, and each one's copy uses that crew's own secret if it needs a credential. " +
			"Every read-only tool must have passed on the test copy's current image, and that image must be a build of the project's default branch (connector_test_copy with build default_branch). " +
			"This only asks: the crew's approval reviewer looks first and sends anything risky, such as a new data source, to a maintainer of that crew who isn't the person asking. " +
			"Once approved, Workbench opens a merge request in that crew's GitOps project, and merging it is the deploy. Writes stay off. " +
			"Tell the person who decides next and that the connector reaches the crew only after the merge request is merged; never say it is deployed. Read connector_status later for the merge request.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: no, OpenWorldHint: no}}, t.connectorRequestDeploy)
	mcp.AddTool(s, &mcp.Tool{Name: ToolConnectorShare, Title: "Share a connector",
		Description: "Share a connector the person built, so that anyone in Workbench can find it with connector_list and ask to add it to their own crew; share false stops sharing it. " +
			"Only its maker shares it, and only once every read-only tool has passed on a build of its project's default branch. " +
			"Sharing shows its tools and the sites it calls, never a credential, and adds it to no crew: each crew still asks, with its own approval. Crews that already added it keep it when sharing stops. " +
			"Share only when the person asks to.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: no, IdempotentHint: true, OpenWorldHint: no}}, t.connectorShare)
	mcp.AddTool(s, &mcp.Tool{Name: ToolConnectorList, Title: "Find connectors",
		Description: "List the connectors the person can add to a crew or keep testing: the ones they built, the ones their crews have, and everyone's shared ones. " +
			"Each shows its tools, the sites it calls, whether it is tested, the crew secret it needs if any, and the person's crews that added it or asked to. " +
			"Look here before building a connector: one that already exists can be added as it is.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: no}}, t.connectorList)
}

// connectorErr keeps the service's own words for what the agent should fix.
func connectorErr(err error, what string) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, connector.ErrNotFound):
		return errors.New("there is no such connector that the person can see: it is not theirs, not in their crews and not shared")
	case errors.Is(err, connector.ErrInvalid), errors.Is(err, connector.ErrConflict):
		return err
	default:
		return fmt.Errorf("%s did not work just now: %s", what, firstLine(err.Error()))
	}
}

func firstLine(s string) string {
	if i := strings.IndexAny(s, "\r\n"); i >= 0 {
		return s[:i]
	}
	return s
}

func (t *Tools) connectorTestCopy(ctx context.Context, _ *mcp.CallToolRequest, in ConnectorTestCopyInput) (*mcp.CallToolResult, connector.View, error) {
	c, err := t.runtime(ctx)
	if err != nil {
		return nil, connector.View{}, err
	}
	// A crew bot's credentials are its own crew's secrets.
	var crewID string
	if strings.TrimSpace(in.Crew) == "" && t.Bots != nil {
		if b, err := t.Bots.ForSession(ctx, c.RuntimeSessionID); err == nil {
			crewID = b.CrewID
		}
	}
	if strings.TrimSpace(in.Crew) != "" {
		cr, err := t.crewFor(ctx, c, in.Crew, "the credential's secret")
		if err != nil {
			return nil, connector.View{}, err
		}
		crewID = cr.ID
	}
	v, err := t.Connectors.TestCopy(ctx, t.requester(ctx, c), connector.TestCopyInput{CrewID: crewID, Project: in.Project,
		ImageRef: in.ImageRef, Commit: strings.TrimSpace(in.Commit), Build: in.Build, Spec: in.Spec})
	return nil, v, connectorErr(err, "starting the test copy")
}

func (t *Tools) connectorTryTool(ctx context.Context, _ *mcp.CallToolRequest, in ConnectorTryToolInput) (*mcp.CallToolResult, connector.TryResult, error) {
	c, err := t.runtime(ctx)
	if err != nil {
		return nil, connector.TryResult{}, err
	}
	r, err := t.Connectors.Try(ctx, t.requester(ctx, c), in.ConnectorID, in.Tool, in.Arguments)
	return nil, r, connectorErr(err, "calling "+in.Tool)
}

func (t *Tools) connectorStatus(ctx context.Context, _ *mcp.CallToolRequest, in ConnectorStatusInput) (*mcp.CallToolResult, connector.View, error) {
	c, err := t.runtime(ctx)
	if err != nil {
		return nil, connector.View{}, err
	}
	v, err := t.Connectors.Get(ctx, t.requester(ctx, c), in.ConnectorID)
	return nil, v, connectorErr(err, "reading the connector")
}

func (t *Tools) connectorRequestDeploy(ctx context.Context, _ *mcp.CallToolRequest, in ConnectorRequestDeployInput) (*mcp.CallToolResult, connector.View, error) {
	c, err := t.runtime(ctx)
	if err != nil {
		return nil, connector.View{}, err
	}
	var agent string
	if ws, err := t.sessionOf(ctx, c.RuntimeSessionID); err == nil {
		agent = ws.Agent
	}
	cr, err := t.crewFor(ctx, c, in.Crew, "the connector")
	if err != nil {
		return nil, connector.View{}, err
	}
	v, err := t.Connectors.RequestDeploy(ctx, t.requester(ctx, c), connector.DeployInput{ConnectorID: in.ConnectorID, CrewID: cr.ID,
		SessionID: c.RuntimeSessionID, Agent: agent})
	return nil, v, connectorErr(err, "asking to add the connector")
}

func (t *Tools) connectorShare(ctx context.Context, _ *mcp.CallToolRequest, in ConnectorShareInput) (*mcp.CallToolResult, connector.View, error) {
	c, err := t.runtime(ctx)
	if err != nil {
		return nil, connector.View{}, err
	}
	share := in.Share == nil || *in.Share
	v, err := t.Connectors.Share(ctx, t.requester(ctx, c), in.ConnectorID, share)
	return nil, v, connectorErr(err, "sharing the connector")
}

func (t *Tools) connectorList(ctx context.Context, _ *mcp.CallToolRequest, in ConnectorListInput) (*mcp.CallToolResult, ConnectorList, error) {
	c, err := t.runtime(ctx)
	if err != nil {
		return nil, ConnectorList{}, err
	}
	crews, err := t.creatorCrews(ctx, c.CreatorID)
	if err != nil {
		return nil, ConnectorList{}, err
	}
	ids := make([]string, 0, len(crews))
	for _, cr := range crews {
		ids = append(ids, cr.ID)
	}
	list, err := t.Connectors.List(ctx, t.requester(ctx, c), ids, in.Query)
	return nil, ConnectorList{Connectors: list}, connectorErr(err, "listing connectors")
}
