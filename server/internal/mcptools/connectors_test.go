package mcptools

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/connector"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

type censusAPI struct{}

func (censusAPI) ListTools(context.Context, string, string) ([]string, error) {
	return []string{"get_population"}, nil
}

func (censusAPI) CallTool(_ context.Context, _, _, tool string, args map[string]any) (connector.Result, error) {
	return connector.Result{Text: `[["NAME","P1_001N"],["Iowa","3190369"]] for state ` + args["state"].(string)}, nil
}

const openCensus = `
name: census
description: Population figures from the Census Data API.
egress: [{origin: "https://api.census.gov"}]
tools:
  - {name: get_population, description: Population of a state., readOnly: true}
`

func TestConnectorTestCopyInChat(t *testing.T) {
	tools, s, _ := setup(t)
	ctx := context.Background()
	crew, err := s.CreateCrew(ctx, store.Crew{Slug: "research", Name: "Research", Namespace: "crew-research", CreatedBy: "bob"}, []store.CrewMember{
		{Kind: store.CrewMemberPerson, Subject: "alice", Role: store.CrewRoleMember, AddedBy: "bob"},
	})
	if err != nil {
		t.Fatal(err)
	}
	prefix := "us-central1-docker.pkg.dev/p/workbench-apps-mr/"
	tools.Connectors = &connector.Service{Store: s, Cluster: &connector.MemoryCluster{}, Caller: censusAPI{}, Audit: &audit.Memory{},
		Config: connector.Config{DraftNamespace: "workbench-connector-drafts", TestImagePrefixes: []string{prefix},
			DeployImagePrefixes: []string{"us-central1-docker.pkg.dev/p/workbench-apps/"}, CallerNamespace: "kagent",
			CallerPodLabels: map[string]string{"app": "workbench"}, ReadyTimeout: time.Second},
		Role: func(ctx context.Context, person string, groups []string, crewID string) (string, error) {
			rows, err := s.MembershipsFor(ctx, person, groups)
			for _, m := range rows {
				if m.CrewID == crewID {
					return m.Role, err
				}
			}
			return "", err
		}}
	cs := connect(t, tools, runtime)

	out, isErr := call(t, cs, ToolConnectorTestCopy, map[string]any{"project": "research/census-mcp",
		"commit": "0123456789abcdef0123456789abcdef01234567", "spec": openCensus})
	// No crew: the connector is alice's, and it needs no credential.
	if isErr || out["ready"] != true || out["ownerId"] != "alice" || out["tested"] != false {
		t.Fatalf("test copy: %v", out)
	}
	id := out["connectorId"].(string)
	got, isErr := call(t, cs, ToolConnectorTryTool, map[string]any{"connectorId": id, "tool": "get_population", "arguments": map[string]any{"state": "19"}})
	if isErr || got["outcome"] != connector.OutcomePassed || !strings.Contains(got["result"].(string), "Iowa") || got["tested"] != true {
		t.Fatalf("try: %v", got)
	}
	st, isErr := call(t, cs, ToolConnectorStatus, map[string]any{"connectorId": id})
	if isErr || st["tested"] != true || !strings.HasSuffix(st["imageRef"].(string), connector.Digest) {
		t.Fatalf("status: %v", st)
	}

	if l, isErr := call(t, cs, ToolConnectorList, map[string]any{"query": "population"}); isErr || len(l["connectors"].([]any)) != 1 ||
		l["connectors"].([]any)[0].(map[string]any)["mine"] != true {
		t.Fatalf("list: %v", l)
	}
	// Sharing needs a build of the default branch.
	if msg, isErr := call(t, cs, ToolConnectorShare, map[string]any{"connectorId": id}); !isErr || !strings.Contains(msg["error"].(string), "default branch") {
		t.Fatalf("share a merge request's build: %v", msg)
	}

	// Deploys need the GitOps project; without it the tool says so.
	if msg, isErr := call(t, cs, ToolConnectorRequestDeploy, map[string]any{"connectorId": id, "crew": crew.Slug}); !isErr || !strings.Contains(msg["error"].(string), "isn't set up") {
		t.Fatalf("deploy without GitOps: %v", msg)
	}

	// Someone outside the crew learns nothing of it.
	other := connect(t, tools, identity.Caller{ID: "runtime:x", RuntimeSessionID: "x", CreatorID: "mallory"})
	if msg, isErr := call(t, other, ToolConnectorStatus, map[string]any{"connectorId": id}); !isErr || strings.Contains(msg["error"].(string), "census") {
		t.Fatalf("outsider: %v", msg)
	}
}
