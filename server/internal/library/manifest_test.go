package library

import (
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"

	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

var rules = ManifestRules{Components: []string{"Column", "Text", "Card", "ApprovalCard", "AppCard"}, ForbiddenOrigins: []string{"https://workbench.example.com"}}

const pin = "@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func goodManifests() map[Kind]string {
	return map[Kind]string{
		KindAgent: `{"description":"Watches CI","modelConfigRef":"crew-model","harnessRef":"workbench-claude","systemPrompt":"You watch CI.",
			"tools":[{"server":"gitlab-mcp","tools":["build_get_status"]}],"egressPolicyRefs":["crew-gitlab"],
			"skills":[{"oci":"europe-docker.pkg.dev/a/b/skill/x` + pin + `","skills":["triaging-ci"]}]}`,
		KindSkill: `{}`,
		KindMCPServer: `{"description":"Jira","url":"http://jira-mcp.workbench-tools.svc.cluster.local:8080/mcp","actorJwtAudiences":["jira-mcp"],
			"egress":[{"origin":"https://acme.atlassian.net","secretRef":{"name":"jira","key":"token","header":"Authorization","prefix":"Bearer "}}],
			"tools":[{"name":"jira_get_issue"},{"name":"jira_delete_issue","policyClass":"data_deletion"}]}`,
		KindWorkflow: `{"description":"Classify failed pipelines","bot":"ci-watcher","agent":"ci-watcher","trigger":{"source":"gitlab","events":["pipeline_failed"]},
			"steps":[{"name":"read","instruction":"Read the log"},{"name":"classify","instruction":"flaky, dependency or real"}],
			"verification":{"kind":"reviewer"},"writeBack":{"target":"merge_request_note"},"routing":[{"match":{"pipeline":"payments-*"}}]}`,
		KindAppView: `{"title":"CI health","dataSources":[{"name":"apps","kind":"workbench_api","method":"workbench.v1.AppService/ListApps"},
			{"name":"pipelines","kind":"mcp_tool","server":"gitlab-mcp","tool":"build_get_status"}],"requiredRoles":["requester"],
			"renderer":{"layout":[{"id":"root","component":"Column","children":["t"]},{"id":"t","component":"Text","text":{"path":"/apps/0/name"}}]}}`,
	}
}

func TestEveryKindValidates(t *testing.T) {
	files := map[string]string{"SKILL.md": skillMD}
	for kind, m := range goodManifests() {
		out, err := ValidateManifest(kind, "triaging-ci", []byte(m), files, rules)
		if err != nil {
			t.Errorf("%s: %v", kind, err)
			continue
		}
		var back map[string]any
		if err := json.Unmarshal(out, &back); err != nil {
			t.Errorf("%s: canonical form: %v", kind, err)
		}
	}
}

func TestManifestRefusals(t *testing.T) {
	skill := map[string]string{"SKILL.md": skillMD}
	cases := []struct {
		kind  Kind
		name  string
		raw   string
		files map[string]string
		want  string
	}{
		{KindAgent, "a", `{"description":"x","harnessRef":"h","systemPrompt":"p","modelConfigRef":"m","surprise":1}`, nil, "unknown field"},
		{KindAgent, "a", `{"description":"x","harnessRef":"h","templateRef":"t","systemPrompt":"p"}`, nil, "not both"},
		{KindAgent, "a", `{"description":"x","harnessRef":"h","systemPrompt":"p","modelConfigRef":"m","skills":[{"oci":"repo:latest","skills":["s"]}]}`, nil, "pinned by digest"},
		{KindAgent, "a", `{"description":"x","harnessRef":"h","systemPrompt":"p","modelConfigRef":"m","tools":[{"server":"g"},{"server":"g"}]}`, nil, "bound twice"},
		{KindSkill, "other-name", `{}`, skill, "names \"triaging-ci\""},
		{KindSkill, "triaging-ci", `{}`, map[string]string{"README.md": "x"}, "SKILL.md is required"},
		{KindSkill, "triaging-ci", `{}`, map[string]string{"SKILL.md": skillMD, "../escape": "x"}, "relative and clean"},
		{KindMCPServer, "m", `{"description":"x","url":"http://example.com/mcp","tools":[{"name":"t"}]}`, nil, "must be https"},
		{KindMCPServer, "m", `{"description":"x","url":"https://example.com/mcp","tools":[]}`, nil, "list the tools"},
		{KindMCPServer, "m", `{"description":"x","url":"https://example.com/mcp","tools":[{"name":"t","policyClass":"library_publish"}]}`, nil, "not a tool-call kind"},
		{KindMCPServer, "m", `{"description":"x","url":"https://example.com/mcp","egress":[{"origin":"https://x.com/path"}],"tools":[{"name":"t"}]}`, nil, "egress origin"},
		{KindWorkflow, "w", `{"description":"x","bot":"b","agent":"a","trigger":{"source":"schedule"},"steps":[{"name":"s","instruction":"i"}],"verification":{"kind":"none"},"writeBack":{"target":"none"}}`, nil, "schedule"},
		{KindWorkflow, "w", `{"description":"x","bot":"b","agent":"a","trigger":{"source":"gitlab"},"steps":[],"verification":{"kind":"none"},"writeBack":{"target":"none"}}`, nil, "at least one step"},
		{KindWorkflow, "w", `{"description":"x","bot":"b","agent":"a","trigger":{"source":"gitlab"},"steps":[{"name":"s","instruction":"i"}],"verification":{"kind":"vibes"},"writeBack":{"target":"none"}}`, nil, "verification.kind"},
		// The app view trust rule: reads only, ApprovalCards carry only an ID.
		{KindAppView, "v", `{"title":"x","dataSources":[{"name":"d","kind":"workbench_api","method":"workbench.v1.ApprovalService/Decide"}],"renderer":{"layout":[{"id":"root","component":"Text"}]}}`, nil, "Get or List"},
		{KindAppView, "v", `{"title":"x","dataSources":[{"name":"d","kind":"mcp_tool","server":"cloudrun-mcp","tool":"workbench_request_promotion"}],"renderer":{"layout":[{"id":"root","component":"Text"}]}}`, nil, "views only read"},
		{KindAppView, "v", `{"title":"x","dataSources":[],"renderer":{"layout":[{"id":"root","component":"ApprovalCard","approvalId":"a","approved":true}]}}`, nil, "only approvalId"},
		{KindAppView, "v", `{"title":"x","dataSources":[],"renderer":{"layout":[{"id":"root","component":"Iframe"}]}}`, nil, "not in the A2UI catalogue"},
		{KindAppView, "v", `{"title":"x","dataSources":[],"renderer":{"layout":[{"id":"a","component":"Text"}]}}`, nil, "root"},
		{KindAppView, "v", `{"title":"x","dataSources":[],"requiredRoles":["owner"],"renderer":{"layout":[{"id":"root","component":"Text"}]}}`, nil, "unknown role"},
		{KindAppView, "v", `{"title":"x","dataSources":[],"renderer":{"kind":"micro_frontend","microFrontend":{"origin":"https://workbench.example.com","entry":"/","csp":"default-src 'self'","allowedApis":[]}}}`, nil, "own origin"},
		{KindAppView, "v", `{"title":"x","dataSources":[],"renderer":{"kind":"micro_frontend","microFrontend":{"origin":"https://views.example.com","entry":"/","csp":"default-src 'self'; script-src 'unsafe-eval'","allowedApis":[]}}}`, nil, "unsafe-eval"},
		{KindAppView, "v", `{"title":"x","dataSources":[],"renderer":{"kind":"micro_frontend","microFrontend":{"origin":"https://views.example.com","entry":"/","csp":"default-src 'self'","allowedApis":["apps"]}}}`, nil, "not a declared data source"},
	}
	for _, c := range cases {
		_, err := ValidateManifest(c.kind, c.name, []byte(c.raw), c.files, rules)
		if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s %s: got %v, want %q", c.kind, c.raw, err, c.want)
		}
	}
	mf := `{"title":"x","dataSources":[{"name":"apps","kind":"workbench_api","method":"workbench.v1.AppService/ListApps"}],"renderer":{"kind":"micro_frontend","microFrontend":{"origin":"https://views.example.com","entry":"/cost/","csp":"default-src 'self'; connect-src 'none'","allowedApis":["apps"]}}}`
	if _, err := ValidateManifest(KindAppView, "v", []byte(mf), nil, rules); err != nil {
		t.Fatalf("good micro-frontend refused: %v", err)
	}
}

func TestLifecycle(t *testing.T) {
	allowed := [][2]string{{"draft", "in_review"}, {"draft", "retired"}, {"in_review", "published"}, {"in_review", "draft"},
		{"published", "deprecated"}, {"published", "retired"}, {"deprecated", "retired"}}
	all := []string{"draft", "in_review", "published", "deprecated", "retired"}
	for _, from := range all {
		for _, to := range all {
			want := false
			for _, a := range allowed {
				want = want || (a[0] == from && a[1] == to)
			}
			if CanTransition(from, to) != want {
				t.Errorf("%s → %s: got %v", from, to, !want)
			}
		}
	}
}

func TestRenderEveryKind(t *testing.T) {
	crew := Crew{ID: "payments", Namespace: "crew-payments", GitOpsPath: "crews/payments"}
	want := map[Kind][]string{
		KindAgent:     {"agenttemplate.yaml", "agent.yaml", "kustomization.yaml"},
		KindSkill:     {"kustomization.yaml"},
		KindMCPServer: {"remotemcpserver.yaml", "egresspolicy.yaml", "kustomization.yaml", "policy-entries.yaml"},
		KindWorkflow:  {"bot.yaml", "routing-rules.yaml"},
		KindAppView:   {"app-view.yaml"},
	}
	for kind, raw := range goodManifests() {
		m, err := ValidateManifest(kind, "triaging-ci", []byte(raw), map[string]string{"SKILL.md": skillMD}, rules)
		if err != nil {
			t.Fatal(err)
		}
		e := store.LibraryEntry{ID: "lib_1", Kind: string(kind), Name: "triaging-ci", Scope: "organisation"}
		v := store.LibraryVersion{Semver: "1.2.0+build.1", OCIRef: "europe-docker.pkg.dev/a/b/x" + pin, Manifest: m}
		files, err := Render(e, v, crew, "ci-watcher")
		if err != nil {
			t.Fatalf("%s: %v", kind, err)
		}
		dir := InstallDir(crew, kind, "triaging-ci") + "/"
		if len(files) != len(want[kind]) {
			t.Errorf("%s: files %v", kind, keys(files))
		}
		for _, f := range want[kind] {
			body, ok := files[dir+f]
			if !ok {
				t.Errorf("%s: no %s in %v", kind, f, keys(files))
				continue
			}
			var doc map[string]any
			if err := yaml.Unmarshal([]byte(body), &doc); err != nil {
				t.Errorf("%s %s: not YAML: %v", kind, f, err)
			}
			if md, ok := doc["metadata"].(map[string]any); ok && md["namespace"] != nil && md["namespace"] != "crew-payments" {
				t.Errorf("%s %s: namespace %v", kind, f, md["namespace"])
			}
		}
	}
	// The agent's plugin source stays digest-pinned, and policy entries
	// carry the non-ordinary tools only.
	m, _ := ValidateManifest(KindMCPServer, "jira", []byte(goodManifests()[KindMCPServer]), nil, rules)
	files, _ := Render(store.LibraryEntry{Kind: "mcp_server", Name: "jira"}, store.LibraryVersion{Semver: "1.0.0", Manifest: m}, crew, "")
	pe := files["crews/payments/library/mcp-server-jira/policy-entries.yaml"]
	if !strings.Contains(pe, "jira_delete_issue") || strings.Contains(pe, "jira_get_issue") || !strings.Contains(pe, "data_deletion") {
		t.Fatalf("policy entries:\n%s", pe)
	}
	if k := files["crews/payments/library/mcp-server-jira/kustomization.yaml"]; strings.Contains(k, "policy-entries") {
		t.Fatalf("Workbench records are not Kubernetes resources:\n%s", k)
	}
}

func keys(m map[string]string) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

func TestTheExistingSkillsImport(t *testing.T) {
	drafts, err := SkillsFromPlugin(os.DirFS("../../../agents/skills"), "platform-seed")
	if err != nil {
		t.Fatal(err)
	}
	dirs, err := os.ReadDir("../../../agents/skills/skills")
	if err != nil {
		t.Fatal(err)
	}
	if len(drafts) != len(dirs) || len(drafts) < 6 {
		t.Fatalf("want one draft per skill directory (%d), got %d", len(dirs), len(drafts))
	}
	for _, d := range drafts {
		if d.Scope != ScopeOrganisation || d.Semver != "0.1.0" || d.Files["SKILL.md"] == "" || d.Description == "" {
			t.Errorf("%s: %+v", d.Name, d)
		}
		if _, err := ValidateManifest(KindSkill, d.Name, d.Manifest, d.Files, rules); err != nil {
			t.Errorf("%s: %v", d.Name, err)
		}
	}
}
