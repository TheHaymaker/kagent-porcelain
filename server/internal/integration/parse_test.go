package integration

import (
	"strings"
	"testing"
)

func TestParseURL(t *testing.T) {
	for _, c := range []struct {
		url, kind            string
		wantKind, base, want string
		cloud                bool
		problem              string // substring; empty means no problem
	}{
		// Jira Cloud.
		{url: "https://acme.atlassian.net/browse/OPS-12", wantKind: KindJira, base: "https://acme.atlassian.net", want: "OPS", cloud: true},
		{url: "https://acme.atlassian.net/browse/OPS", wantKind: KindJira, base: "https://acme.atlassian.net", want: "OPS", cloud: true},
		{url: "https://acme.atlassian.net/browse/ops-7", wantKind: KindJira, base: "https://acme.atlassian.net", want: "OPS", cloud: true},
		{url: "https://acme.atlassian.net/jira/software/projects/OPS/boards/1", wantKind: KindJira, base: "https://acme.atlassian.net", want: "OPS", cloud: true},
		{url: "https://acme.atlassian.net/jira/software/c/projects/PAY/boards/3?selectedIssue=PAY-4", wantKind: KindJira, base: "https://acme.atlassian.net", want: "PAY", cloud: true},
		{url: "https://acme.atlassian.net/jira/core/projects/HR/board", wantKind: KindJira, base: "https://acme.atlassian.net", want: "HR", cloud: true},
		{url: "https://acme.atlassian.net/jira/servicedesk/projects/HELP/queues/custom/1", wantKind: KindJira, base: "https://acme.atlassian.net", want: "HELP", cloud: true},
		{url: "https://acme.atlassian.net/issues/?jql=project%20%3D%20OPS%20ORDER%20BY%20created", wantKind: KindJira, base: "https://acme.atlassian.net", want: "OPS", cloud: true},
		{url: "https://acme.atlassian.net/issues/?jql=project = \"OPS\" AND status = Open", wantKind: KindJira, base: "https://acme.atlassian.net", want: "OPS", cloud: true},
		{url: "https://acme.atlassian.net/issues/?jql=project in (OPS, PAY)", wantKind: KindJira, base: "https://acme.atlassian.net", want: "OPS", cloud: true},
		{url: "https://acme.atlassian.net/secure/RapidBoard.jspa?rapidView=1&projectKey=OPS", wantKind: KindJira, base: "https://acme.atlassian.net", want: "OPS", cloud: true},
		{url: "  https://acme.atlassian.net/browse/OPS-12  ", wantKind: KindJira, base: "https://acme.atlassian.net", want: "OPS", cloud: true},
		{url: "acme.atlassian.net/browse/OPS-12", wantKind: KindJira, base: "https://acme.atlassian.net", want: "OPS", cloud: true},
		{url: "https://acme.atlassian.net/issues/?filter=10010", wantKind: KindJira, problem: "saved filter"},
		{url: "https://acme.atlassian.net/", wantKind: KindJira, problem: "cannot find a Jira project"},
		{url: "https://acme.atlassian.net/browse/1OPS-2", wantKind: KindJira, problem: "not a Jira project key"},
		{url: "https://acme.atlassian.net/browse/OPS-1", kind: KindGitLab, wantKind: KindGitLab, problem: "Jira address, not GitLab"},
		// Jira Data Center, on a company domain, maybe under a context path.
		{url: "https://jira.example.com/browse/OPS-1", wantKind: KindJira, base: "https://jira.example.com", want: "OPS"},
		{url: "https://jira.example.com/projects/OPS/issues/OPS-1?filter=allopenissues", wantKind: KindJira, base: "https://jira.example.com", want: "OPS"},
		{url: "https://tools.example.com/jira/browse/OPS-1", wantKind: KindJira, base: "https://tools.example.com/jira", want: "OPS"},
		{url: "https://tools.example.com:8443/jira/secure/RapidBoard.jspa?rapidView=5&projectKey=PLAT", wantKind: KindJira, base: "https://tools.example.com:8443/jira", want: "PLAT"},
		{url: "https://tracker.example.com/browse/OPS-1", kind: KindJira, wantKind: KindJira, base: "https://tracker.example.com", want: "OPS"},
		// GitLab.
		{url: "https://gitlab.com/platform/api", wantKind: KindGitLab, base: "https://gitlab.com", want: "platform/api"},
		{url: "https://gitlab.com/platform/team/api/", wantKind: KindGitLab, base: "https://gitlab.com", want: "platform/team/api"},
		{url: "https://gitlab.com/platform/api/-/merge_requests/7", wantKind: KindGitLab, base: "https://gitlab.com", want: "platform/api"},
		{url: "https://gitlab.com/platform/api/-/pipelines?page=2", wantKind: KindGitLab, base: "https://gitlab.com", want: "platform/api"},
		{url: "https://gitlab.com/platform/api/-/tree/main/src", wantKind: KindGitLab, base: "https://gitlab.com", want: "platform/api"},
		{url: "https://gitlab.com/platform/api/issues/3", wantKind: KindGitLab, base: "https://gitlab.com", want: "platform/api"},
		{url: "https://gitlab.com/platform/api.git", wantKind: KindGitLab, base: "https://gitlab.com", want: "platform/api"},
		{url: "https://oauth2:tok@gitlab.com/platform/api.git", wantKind: KindGitLab, base: "https://gitlab.com", want: "platform/api"},
		{url: "git@gitlab.com:platform/api.git", wantKind: KindGitLab, base: "https://gitlab.com", want: "platform/api"},
		{url: "git@code.example.com:group/sub/proj.git", wantKind: KindGitLab, base: "https://code.example.com", want: "group/sub/proj"},
		{url: "ssh://git@gitlab.example.com:2222/group/proj.git", wantKind: KindGitLab, base: "https://gitlab.example.com", want: "group/proj"},
		{url: "https://gitlab.example.com/group/proj", wantKind: KindGitLab, base: "https://gitlab.example.com", want: "group/proj"},
		{url: "https://code.example.com/group/proj/-/hooks", wantKind: KindGitLab, base: "https://code.example.com", want: "group/proj"},
		{url: "https://code.example.com/group/proj", kind: KindGitLab, wantKind: KindGitLab, base: "https://code.example.com", want: "group/proj"},
		{url: "http://localhost:8929/group/proj", kind: KindGitLab, wantKind: KindGitLab, base: "http://localhost:8929", want: "group/proj"},
		{url: "https://gitlab.com/platform", wantKind: KindGitLab, problem: "group or user"},
		{url: "https://gitlab.com/groups/platform", wantKind: KindGitLab, problem: "GitLab page"},
		{url: "https://gitlab.com/dashboard/projects", wantKind: KindGitLab, problem: "GitLab page"},
		{url: "https://gitlab.com/", wantKind: KindGitLab, problem: "GitLab project"},
		{url: "https://gitlab.com/plat form/api", problem: "does not look like an address"},
		{url: "https://gitlab.com/platform/api", kind: KindJira, wantKind: KindJira, problem: "GitLab address, not Jira"},
		{url: "git@gitlab.com:platform/api.git", kind: KindJira, wantKind: KindJira, problem: "clone address"},
		// Bad input.
		{url: "", problem: "Paste the address"},
		{url: "not a url", problem: "does not look like an address"},
		{url: "ftp://gitlab.com/a/b", problem: "https://"},
		{url: "https://code.example.com/group/proj", problem: "cannot tell"},
		{url: "https:///nohost", problem: "address"},
		{url: "https://x/" + strings.Repeat("a", 3000), problem: "does not look like an address"},
		{url: "https://gitlab.com/a/b", kind: "github", problem: "Unknown kind"},
		// Alert sources take no URL.
		{url: "", kind: KindCloudMonitoring, wantKind: KindCloudMonitoring},
		{url: "anything", kind: KindGrafana, wantKind: KindGrafana},
	} {
		got := ParseURL(c.url, c.kind)
		name := c.url + " (" + c.kind + ")"
		if c.problem != "" {
			if !strings.Contains(got.Problem, c.problem) {
				t.Errorf("%s: problem %q, want %q", name, got.Problem, c.problem)
			}
			if c.wantKind != "" && got.Kind != c.wantKind {
				t.Errorf("%s: kind %q, want %q", name, got.Kind, c.wantKind)
			}
			continue
		}
		if got.Problem != "" || got.Kind != c.wantKind || got.BaseURL != c.base || got.Target != c.want || got.Cloud != c.cloud {
			t.Errorf("%s: got %+v", name, got)
		}
		if got.CredentialHelp == "" || got.SuggestedName == "" {
			t.Errorf("%s: help and name are always given: %+v", name, got)
		}
		// The add dialog says once that a credential is optional; the help
		// is also shown when adding one later, so it does not say so.
		if strings.HasPrefix(got.CredentialHelp, "Optional") {
			t.Errorf("%s: help repeats that a credential is optional: %q", name, got.CredentialHelp)
		}
	}
}
