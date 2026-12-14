package integration

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/thehaymaker/kagent-porcelain/server/internal/ingest"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

var workflowRule = ingest.Rule{Name: "workflow-bug-fix", Bot: "triage",
	Match: ingest.Match{Source: ingest.Values{"gitlab"}, Kind: ingest.Values{"issue"}, Label: ingest.Values{"bug", "regression"}}}

// A rule is added first, keeping the rest of the file and its comments;
// adding it again changes nothing; removing it leaves the file as it was.
func TestEditRepoRules(t *testing.T) {
	file := "# Who takes what in this repository.\nrules:\n  # Bugs go to triage.\n  - name: bugs\n    match: {kind: issue, label: bug}\n    bot: triage\n"
	added, changed, err := EditRepoRules([]byte(file), workflowRule.Name, &workflowRule)
	if err != nil || !changed {
		t.Fatalf("add: %v %v", changed, err)
	}
	rules, err := ingest.ParseRepoRules(added, "payments")
	if err != nil {
		t.Fatalf("the edited file is not valid: %v\n%s", err, added)
	}
	if len(rules.Rules) != 2 || rules.Rules[0].Name != "workflow-bug-fix" || rules.Rules[0].Crew != "payments" || rules.Rules[1].Name != "bugs" ||
		len(rules.Rules[0].Match.Label) != 2 {
		t.Fatalf("rules: %+v", rules.Rules)
	}
	for _, kept := range []string{"# Who takes what in this repository.", "# Bugs go to triage."} {
		if !strings.Contains(string(added), kept) {
			t.Fatalf("lost the comment %q:\n%s", kept, added)
		}
	}
	if _, changed, err := EditRepoRules(added, workflowRule.Name, &workflowRule); err != nil || changed {
		t.Fatalf("adding the same rule again: %v %v", changed, err)
	}
	// A changed rule replaces the old one in place.
	other := workflowRule
	other.Bot = "implementer"
	replaced, changed, err := EditRepoRules(added, other.Name, &other)
	if rules, perr := ingest.ParseRepoRules(replaced, "payments"); err != nil || perr != nil || !changed || len(rules.Rules) != 2 || rules.Rules[0].Bot != "implementer" {
		t.Fatalf("replace: %v %v %v", changed, err, perr)
	}
	removed, changed, err := EditRepoRules(added, workflowRule.Name, nil)
	if err != nil || !changed {
		t.Fatalf("remove: %v %v", changed, err)
	}
	rules, err = ingest.ParseRepoRules(removed, "payments")
	if err != nil || len(rules.Rules) != 1 || rules.Rules[0].Name != "bugs" || !strings.Contains(string(removed), "# Bugs go to triage.") {
		t.Fatalf("after removing: %v\n%s", err, removed)
	}
	if _, changed, _ := EditRepoRules(removed, workflowRule.Name, nil); changed {
		t.Fatal("removing a rule that is not there changed the file")
	}
	// No file yet: the rule starts one.
	fresh, changed, err := EditRepoRules(nil, workflowRule.Name, &workflowRule)
	if rules, perr := ingest.ParseRepoRules(fresh, "payments"); err != nil || perr != nil || !changed || len(rules.Rules) != 1 {
		t.Fatalf("a new file: %v %v %v\n%s", changed, err, perr, fresh)
	}
	if _, changed, _ := EditRepoRules(nil, workflowRule.Name, nil); changed {
		t.Fatal("removing from no file changed something")
	}
	if !strings.Contains(RuleYAML(workflowRule, false), "label: [bug, regression]") {
		t.Fatalf("rule yaml:\n%s", RuleYAML(workflowRule, false))
	}
}

// writableGitLab is a project that takes commits and merge requests.
type writableGitLab struct {
	*httptest.Server
	mu      sync.Mutex
	file    string
	commits []map[string]any
	mrs     []map[string]any
}

func newWritableGitLab(t *testing.T) *writableGitLab {
	f := &writableGitLab{}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		var body map[string]any
		if b, _ := io.ReadAll(r.Body); len(b) > 0 {
			_ = json.Unmarshal(b, &body)
		}
		switch p := r.URL.EscapedPath(); {
		case p == "/api/v4/projects/acme%2Fsample":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 42, "path_with_namespace": "acme/sample", "default_branch": "main"})
		case strings.HasSuffix(p, "/repository/files/.workbench%2Frouting.yaml"):
			if f.file == "" {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"encoding": "base64", "content": base64.StdEncoding.EncodeToString([]byte(f.file)), "last_commit_id": "c1"})
		case strings.HasSuffix(p, "/repository/commits") && r.Method == http.MethodPost:
			f.commits = append(f.commits, body)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "c2"})
		case strings.HasSuffix(p, "/merge_requests") && r.Method == http.MethodGet:
			var open []map[string]any
			for _, m := range f.mrs {
				if m["source_branch"] == r.URL.Query().Get("source_branch") {
					open = append(open, m)
				}
			}
			_ = json.NewEncoder(w).Encode(open)
		case strings.HasSuffix(p, "/merge_requests") && r.Method == http.MethodPost:
			body["iid"], body["web_url"] = len(f.mrs)+1, f.URL+"/acme/sample/-/merge_requests/1"
			f.mrs = append(f.mrs, body)
			_ = json.NewEncoder(w).Encode(body)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.Close)
	return f
}

// The rule is proposed as a merge request to the linked repository's
// routing file; Workbench never writes the default branch.
func TestProposeWorkflowRule(t *testing.T) {
	f := newFixture(t)
	gl := newWritableGitLab(t)
	// A crew with no linked repository has nowhere to propose it.
	if _, err := f.svc.ProposeWorkflowRule(ctx, f.crew, workflowRule, "why"); !errors.Is(err, ErrNoRepository) {
		t.Fatalf("no repository: %v", err)
	}
	i, err := f.s.CreateIntegration(ctx, store.Integration{Kind: KindGitLab, Name: "sample", URL: gl.URL + "/acme/sample", BaseURL: gl.URL,
		Target: "acme/sample", CrewID: f.crew, Enabled: true, CreatedBy: "pat"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.LinkApp(ctx, store.App{Name: "sample", OwnerID: "mallory", RepositoryURL: gl.URL + "/acme/sample", CrewID: f.crew}, i.ID); err != nil {
		t.Fatal(err)
	}
	// A rule for another source does not belong in a GitLab repository.
	jira := workflowRule
	jira.Match.Source = ingest.Values{"jira"}
	if _, err := f.svc.ProposeWorkflowRule(ctx, f.crew, jira, "why"); !errors.Is(err, ErrNoRepository) {
		t.Fatalf("a jira rule: %v", err)
	}
	p, err := f.svc.ProposeWorkflowRule(ctx, f.crew, workflowRule, "Because the workflow was published.")
	if err != nil {
		t.Fatal(err)
	}
	if !p.Changed || p.URL == "" || p.IntegrationID != i.ID || len(gl.commits) != 1 || len(gl.mrs) != 1 {
		t.Fatalf("proposal %+v, %d commits, %d merge requests", p, len(gl.commits), len(gl.mrs))
	}
	c, mr := gl.commits[0], gl.mrs[0]
	action := c["actions"].([]any)[0].(map[string]any)
	if c["branch"] != "workbench/workflow-bug-fix-add" || c["start_branch"] != "main" || action["action"] != "create" ||
		action["file_path"] != ".workbench/routing.yaml" || !strings.Contains(action["content"].(string), "name: workflow-bug-fix") {
		t.Fatalf("commit: %+v", c)
	}
	if mr["source_branch"] != "workbench/workflow-bug-fix-add" || mr["target_branch"] != "main" || mr["description"] != "Because the workflow was published." {
		t.Fatalf("merge request: %+v", mr)
	}
	// Asked again while the merge request is open: the same one, no new commit.
	again, err := f.svc.ProposeWorkflowRule(ctx, f.crew, workflowRule, "why")
	if err != nil || again.URL != p.URL || len(gl.commits) != 1 || len(gl.mrs) != 1 {
		t.Fatalf("asked again: %+v %v", again, err)
	}
	// Once it has merged, the file has the rule: nothing to propose.
	gl.file, gl.mrs = action["content"].(string), nil
	merged, err := f.svc.ProposeWorkflowRule(ctx, f.crew, workflowRule, "why")
	if err != nil || merged.Changed || merged.URL != "" || len(gl.commits) != 1 {
		t.Fatalf("after merging: %+v %v", merged, err)
	}
	// Removing is proposed the same way, as an update to the file.
	gone, err := f.svc.ProposeWorkflowRuleRemoval(ctx, i.ID, workflowRule.Name, "No longer published.")
	if err != nil || !gone.Changed || gone.URL == "" || len(gl.commits) != 2 {
		t.Fatalf("removal: %+v %v", gone, err)
	}
	c = gl.commits[1]
	action = c["actions"].([]any)[0].(map[string]any)
	if c["branch"] != "workbench/workflow-bug-fix-remove" || action["action"] != "update" || strings.Contains(action["content"].(string), "workflow-bug-fix") {
		t.Fatalf("removal commit: %+v", c)
	}
}
