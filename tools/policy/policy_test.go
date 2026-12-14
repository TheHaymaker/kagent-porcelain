package policy_test

import (
	"bytes"
	"io"
	"log/slog"
	"os"
	"path"
	"slices"
	"sort"
	"testing"

	"github.com/thehaymaker/kagent-porcelain/tools/internal/artifactregistry"
	"github.com/thehaymaker/kagent-porcelain/tools/internal/bigquery"
	"github.com/thehaymaker/kagent-porcelain/tools/internal/browser"
	"github.com/thehaymaker/kagent-porcelain/tools/internal/build"
	"github.com/thehaymaker/kagent-porcelain/tools/internal/cloudrun"
	"github.com/thehaymaker/kagent-porcelain/tools/internal/gitlab"
	"github.com/thehaymaker/kagent-porcelain/tools/internal/jira"
	"github.com/thehaymaker/kagent-porcelain/tools/internal/mcpx"
	"github.com/thehaymaker/kagent-porcelain/tools/policy"
)

func servers(t *testing.T) map[string]*mcpx.Server {
	mk := func(name string) *mcpx.Server {
		return mcpx.NewServer(mcpx.Options{Name: name, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	}
	out := map[string]*mcpx.Server{}
	s := mk("gitlab-mcp")
	gitlab.Register(s, gitlab.NewClient(gitlab.Config{BaseURL: "https://g", AllowedGroup: "a", TemplateGroup: "b"}, nil, nil))
	out["gitlab-mcp"] = s
	s = mk("build-mcp")
	bc := build.Config{Project: "wb-builds", Location: "europe-west1", Repository: "builds", Bucket: "wb-src", ServiceAccount: "b@wb-builds.iam.gserviceaccount.com"}
	if err := bc.Validate(); err != nil {
		t.Fatal(err)
	}
	build.Register(s, build.NewClient(bc, nil, nil))
	out["build-mcp"] = s
	s = mk("cloudrun-mcp")
	crc := cloudrun.Config{PreviewProject: "wb-preview", Region: "europe-west1", ImagePrefix: "europe-west1-docker.pkg.dev/p/r/"}
	if err := crc.Validate(); err != nil {
		t.Fatal(err)
	}
	cloudrun.Register(s, cloudrun.NewClient(crc, nil))
	out["cloudrun-mcp"] = s
	s = mk("artifactregistry-mcp")
	arc := artifactregistry.Config{Project: "wb-builds", Location: "europe-west1", Repository: "builds"}
	_ = arc.Validate()
	artifactregistry.Register(s, artifactregistry.NewClient(arc, nil))
	out["artifactregistry-mcp"] = s
	s = mk("bigquery-mcp")
	bqc := bigquery.Config{Project: "wb-data", Location: "EU", MaxBytesBilled: 1}
	_ = bqc.Validate()
	bigquery.Register(s, bigquery.NewClient(bqc, nil))
	out["bigquery-mcp"] = s
	s = mk("jira-mcp")
	jc := jira.Config{BaseURL: "https://jira.example.com", AllowedProjects: []string{"OPS"}, TokenFile: "t", User: "bot@example.com"}
	if err := jc.Validate(); err != nil {
		t.Fatal(err)
	}
	jira.Register(s, jira.NewClient(jc, nil, nil))
	out["jira-mcp"] = s
	s = mk("browser-mcp")
	bm := browser.NewManager(browser.Config{})
	t.Cleanup(bm.Close)
	browser.Register(s, bm)
	out["browser-mcp"] = s
	return out
}

func TestCatalogMatchesServersAndAnnotations(t *testing.T) {
	for name, s := range servers(t) {
		var got []string
		for _, tl := range s.Tools() {
			got = append(got, tl.Name)
			classes := policy.Classify(tl.Name, nil)
			a := tl.Annotations
			destructive := a.DestructiveHint == nil || *a.DestructiveHint
			if slices.Contains(classes, policy.DataDeletion) || slices.Contains(classes, policy.IAMChange) {
				if a.ReadOnlyHint || !destructive {
					t.Errorf("%s is %v but not annotated destructive", tl.Name, classes)
				}
			}
			if a.ReadOnlyHint && len(classes) > 0 {
				t.Errorf("%s is read-only but classified %v", tl.Name, classes)
			}
		}
		want := slices.Clone(policy.Tools[name])
		sort.Strings(got)
		sort.Strings(want)
		if !slices.Equal(got, want) {
			t.Errorf("%s: registered %v, catalog %v", name, got, want)
		}
	}
}

func TestClassify(t *testing.T) {
	cases := []struct {
		tool string
		args map[string]any
		want []policy.Class
	}{
		{"bigquery_delete_table", nil, []policy.Class{policy.DataDeletion}},
		{"cloudrun_delete_preview_service", nil, []policy.Class{policy.DataDeletion}},
		{"cloudrun_set_iam_invoker", nil, []policy.Class{policy.IAMChange}},
		{"cloudrun_share_preview", nil, []policy.Class{policy.IAMChange}},
		{"bigquery_create_dataset", nil, []policy.Class{policy.NewSpend}},
		{"cloudrun_deploy_preview", map[string]any{"allow_create": true}, []policy.Class{policy.NewSpend}},
		{"cloudrun_deploy_preview", map[string]any{"image": "x"}, nil},
		{"cloudrun_deploy_preview", nil, []policy.Class{policy.NewSpend}},
		{"bigquery_run_query", nil, nil},
		{"gitlab_commit_files", nil, nil},
		{"jira_transition_issue", nil, []policy.Class{policy.WorkflowChange}},
		{"jira_update_fields", nil, []policy.Class{policy.WorkflowChange}},
		{"jira_update_fields", map[string]any{"assignee": "acc-1"}, []policy.Class{policy.WorkflowChange}},
		{"jira_update_fields", map[string]any{"add_labels": []any{"x"}}, nil},
		{"jira_add_comment", nil, nil},
		{"jira_link_issues", nil, nil},
		{"browser_open_page", nil, nil},
		{"build_start_image", nil, nil},
		{"cloudrun_deploy_preview", map[string]any{"allow_create": "TRUE"}, []policy.Class{policy.NewSpend}},
		{"cloudrun_deploy_preview", map[string]any{"allow_create": false}, nil},
		{"jira_update_fields", map[string]any{"assignee": ""}, nil},
		{"jira_update_fields", map[string]any{"assignee": nil}, nil},
		// A tool the table does not list falls back to the naming patterns.
		{"newserver_delete_thing", nil, []policy.Class{policy.DataDeletion}},
		{"newserver_share_thing", nil, []policy.Class{policy.IAMChange}},
	}
	for _, c := range cases {
		if got := policy.Classify(c.tool, c.args); !slices.Equal(got, c.want) {
			t.Errorf("Classify(%s, %v) = %v, want %v", c.tool, c.args, got, c.want)
		}
	}
}

// TestServerCopyIsIdentical: Workbench's approval policy embeds a copy of the
// table (server/internal/policy/toolservers.json) and builds its rules from
// it. The copies must be byte-identical, so the tool servers and Workbench
// never disagree about what always asks (review A7).
func TestServerCopyIsIdentical(t *testing.T) {
	b, err := os.ReadFile("../../server/internal/policy/toolservers.json")
	if err != nil {
		t.Fatalf("read the server copy: %v", err)
	}
	if !bytes.Equal(b, policy.TableJSON()) {
		t.Fatal("server/internal/policy/toolservers.json differs from tools/policy/table.json; copy the table across")
	}
}

// TestNamesAgreeWithTable: a tool whose name follows an always-ask naming
// convention must carry that class in the table, unconditionally, so a
// rename or a new tool cannot quietly become ordinary.
func TestNamesAgreeWithTable(t *testing.T) {
	for _, e := range policy.Table {
		for _, p := range policy.Patterns {
			if ok, _ := path.Match(p.Pattern, e.Tool); ok && (e.Class != p.Class || e.When != nil) {
				t.Errorf("%s matches %s but the table classes it %s (when %v)", e.Tool, p.Pattern, e.Class, e.When)
			}
		}
	}
}

// TestEveryToolClassified checks each table entry: always-ask classes ask
// with no arguments (the conservative answer), and ordinary tools never do.
func TestEveryToolClassified(t *testing.T) {
	for _, e := range policy.Table {
		got := policy.Classify(e.Tool, nil)
		if e.Class == policy.Ordinary {
			if len(got) > 0 {
				t.Errorf("%s is ordinary in the table but classified %v", e.Tool, got)
			}
			continue
		}
		if !slices.Equal(got, []policy.Class{e.Class}) {
			t.Errorf("%s: classified %v, table says %s", e.Tool, got, e.Class)
		}
		if e.When != nil && policy.AlwaysAsk(e.Tool, map[string]any{}) {
			t.Errorf("%s asks although its condition on %s does not hold", e.Tool, e.When.Arg)
		}
	}
}
