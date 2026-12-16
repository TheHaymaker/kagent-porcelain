package mcptools

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/thehaymaker/kagent-porcelain/server/internal/connector"
)

// Connector test copies (P4.5). The connector builder runs the connector it
// built as a test copy, apart from the crew's real tools, and tries each
// read-only tool so the person sees the real result in chat before anyone
// asks to deploy it. Writes are off in every test copy, and nothing here
// touches the crew's namespace.

const (
	// ToolConnectorTestCopy starts, or moves to a new image, a test copy.
	ToolConnectorTestCopy = "connector_test_copy"
	// ToolConnectorTryTool calls one tool of a test copy.
	ToolConnectorTryTool = "connector_try_tool"
	// ToolConnectorStatus reads a connector and its checks.
	ToolConnectorStatus = "connector_status"
	// ToolConnectorRequestDeploy asks for a tested connector to be deployed
	// into its crew (P4.6).
	ToolConnectorRequestDeploy = "connector_request_deploy"
)

// ConnectorTestCopyInput is connector_test_copy's input.
type ConnectorTestCopyInput struct {
	Crew     string `json:"crew,omitempty" jsonschema:"the crew's ID or short name; leave out for this conversation's crew"`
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
	ConnectorID string `json:"connectorId" jsonschema:"from connector_test_copy; every read-only tool must have passed on it"`
}

func (t *Tools) registerConnectors(s *mcp.Server) {
	if t.Connectors == nil {
		return
	}
	no, yes := new(false), new(true)
	mcp.AddTool(s, &mcp.Tool{Name: ToolConnectorTestCopy, Title: "Run a connector's test copy",
		Description: "Run the connector you built as a test copy, apart from the crew's real tools, so its tools can be tried before anyone asks to deploy it. " +
			"Pass the project, the commit whose GitLab pipeline passed (its build-image job pushed the image) and which kind of build it is, and the project's connector.yaml as committed. Writes are always off in a test copy. " +
			"If the connector needs a credential, the crew must already hold it as a secret, stored by the system's owner with the secure form on the crew's page; never ask for it in chat. " +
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
		Description: "Read a connector: its status, whether its test copy is running, and each tool's last result against the current image.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: no}}, t.connectorStatus)
	mcp.AddTool(s, &mcp.Tool{Name: ToolConnectorRequestDeploy, Title: "Ask to deploy a connector into the crew",
		Description: "Ask for a tested connector to be deployed into its crew, once the person has seen every tool's result and wants it. " +
			"Every read-only tool must have passed on the test copy's current image, and that image must be a build of the project's default branch (connector_test_copy with build default_branch). " +
			"This only asks: the crew's approval reviewer looks first and sends anything risky, such as a new data source, to a crew maintainer who isn't the person asking. " +
			"Once approved, Workbench opens a merge request in the crew's GitOps project, and merging it is the deploy. Writes stay off. " +
			"Tell the person who decides next and that the deploy happens only after the merge request is merged; never say it is deployed. Read connector_status later for the merge request.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: no, OpenWorldHint: no}}, t.connectorRequestDeploy)
}

// connectorErr keeps the service's own words for what the agent should fix.
func connectorErr(err error, what string) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, connector.ErrNotFound):
		return errors.New("there is no such connector in the person's crews")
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
	cr, err := t.workflowCrew(ctx, c, in.Crew)
	if err != nil {
		return nil, connector.View{}, err
	}
	v, err := t.Connectors.TestCopy(ctx, t.requester(ctx, c), connector.TestCopyInput{CrewID: cr.ID, Project: in.Project,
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
	v, err := t.Connectors.RequestDeploy(ctx, t.requester(ctx, c), connector.DeployInput{ConnectorID: in.ConnectorID,
		SessionID: c.RuntimeSessionID, Agent: agent})
	return nil, v, connectorErr(err, "asking to deploy the connector")
}
