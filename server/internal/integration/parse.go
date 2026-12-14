// Package integration connects a Jira project, a GitLab project or an alert
// source to Workbench from inside the app (ADR 0017): it reads a pasted URL,
// keeps the integration and its (encrypted) credential, adds the webhook at
// the source where it can, and otherwise says exactly what to paste where.
//
// Each integration has its own webhook address and secret, derived in
// package ingest from the integration key, so the database-less receivers
// can authenticate a delivery for any integration.
package integration

import (
	"net/url"
	"regexp"
	"strings"

	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// Kinds, as stored; each is also the ingest source of its deliveries.
const (
	KindGitLab          = store.IntegrationGitLab
	KindJira            = store.IntegrationJira
	KindCloudMonitoring = store.IntegrationCloudMonitoring
	KindGrafana         = store.IntegrationGrafana
)

// Kinds lists every kind.
var Kinds = []string{KindGitLab, KindJira, KindCloudMonitoring, KindGrafana}

// Parsed is what a pasted URL points at.
type Parsed struct {
	Kind string
	// BaseURL is the source's address: https://acme.atlassian.net,
	// https://gitlab.com, https://jira.example.com/jira.
	BaseURL string
	// Target is a GitLab project path or a Jira project key.
	Target string
	// Cloud is true for Jira Cloud (atlassian.net).
	Cloud         bool
	SuggestedName string
	// Problem says, for a person, why the URL cannot be used; empty when it can.
	Problem        string
	CredentialHelp string
}

// CredentialHelp says what a credential is used for with a kind, and what it
// must allow. Whether one is needed is the screen's to say: the same text
// helps someone adding a credential later, where it is not optional.
func CredentialHelp(kind string) string {
	switch kind {
	case KindGitLab:
		return "A personal, project or group access token. With the api scope and the Maintainer role, Workbench checks the " +
			"project and adds the webhook itself; the read_api scope (any role) is enough to check the project and import " +
			"its open issues."
	case KindJira:
		return "An account email and API token (Jira Cloud), or a personal access token (Jira Data Center), lets Workbench " +
			"check the project, add the webhook (Jira administrators only) and look for missed events every five minutes."
	case KindCloudMonitoring, KindGrafana:
		return "None: Workbench gives the address and secret to paste; it holds no credential for this source."
	}
	return ""
}

var (
	jiraKeyRE     = regexp.MustCompile(`^[A-Z][A-Z0-9_]{1,19}$`)
	jiraIssueRE   = regexp.MustCompile(`^([A-Za-z][A-Za-z0-9_]{1,19})-[0-9]+$`)
	jqlProjectRE  = regexp.MustCompile(`(?i)\bproject\s*(?:=|\bin\s*\()\s*"?'?([A-Za-z][A-Za-z0-9_]{1,19})\b`)
	scpLikeRE     = regexp.MustCompile(`^(?:[A-Za-z0-9._-]+@)?([A-Za-z0-9.-]+):([^/].*)$`)
	gitlabSegment = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]*$`)
)

// gitlabReserved are first path segments that are GitLab pages, not groups.
var gitlabReserved = map[string]bool{"groups": true, "dashboard": true, "explore": true, "users": true, "admin": true, "help": true,
	"-": true, "search": true, "projects": true, "api": true, "oauth": true, "profile": true}

// gitlabPages are project sub-pages in GitLab's older addresses, without "/-/".
var gitlabPages = map[string]bool{"issues": true, "merge_requests": true, "pipelines": true, "tree": true, "blob": true, "commits": true,
	"commit": true, "wikis": true, "jobs": true, "settings": true, "hooks": true, "environments": true, "raw": true, "blame": true}

// jiraMarkers start the part of a Jira address after its base (Data Center
// may live under a context path, e.g. /jira).
var jiraMarkers = []string{"/browse/", "/jira/software/", "/jira/core/", "/jira/servicedesk/", "/jira/servicemanagement/",
	"/projects/", "/secure/", "/issues/", "/plugins/", "/rest/"}

// ParseURL reads a pasted URL. kind is what the person chose, or empty: it
// decides for an address that does not say (a self-managed GitLab or Jira
// on a company domain). It calls nothing.
func ParseURL(raw, kind string) Parsed {
	raw = strings.TrimSpace(raw)
	if kind == KindCloudMonitoring || kind == KindGrafana {
		return Parsed{Kind: kind, SuggestedName: map[string]string{KindCloudMonitoring: "Cloud Monitoring", KindGrafana: "Grafana"}[kind],
			CredentialHelp: CredentialHelp(kind)}
	}
	p := parse(raw, kind)
	if p.Kind != "" {
		p.CredentialHelp = CredentialHelp(p.Kind)
	}
	return p
}

func problem(kind, s string) Parsed { return Parsed{Kind: kind, Problem: s} }

func parse(raw, kind string) Parsed {
	if kind != "" && kind != KindGitLab && kind != KindJira {
		return problem("", "Unknown kind of integration.")
	}
	if raw == "" {
		return problem(kind, "Paste the address of a Jira project, board or issue, or of a GitLab project.")
	}
	if len(raw) > 2048 || strings.ContainsAny(raw, " \t\r\n") && !strings.Contains(raw, "?") {
		return problem(kind, "That does not look like an address.")
	}
	// SSH clone addresses: git@host:group/project.git and ssh://git@host/group/project.git.
	if m := scpLikeRE.FindStringSubmatch(raw); m != nil && !strings.Contains(raw, "://") {
		if kind == KindJira {
			return problem(kind, "That is a Git clone address; paste the address of a Jira project, board or issue.")
		}
		return gitlabProject("https://"+strings.ToLower(m[1]), m[2])
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		if !strings.Contains(raw, "://") {
			if u2, err2 := url.Parse("https://" + raw); err2 == nil && u2.Host != "" && strings.Contains(u2.Hostname(), ".") {
				u, err = u2, nil
			}
		}
		if err != nil || u == nil || u.Host == "" {
			return problem(kind, "That does not look like an address: start it with https://.")
		}
	}
	host := strings.ToLower(u.Hostname())
	if host == "" || strings.ContainsAny(host, "_ ") {
		return problem(kind, "The address has no valid host.")
	}
	hostport := host
	if port := u.Port(); port != "" {
		hostport = host + ":" + port
	}
	switch u.Scheme {
	case "https", "http":
	case "ssh", "git+ssh":
		if kind == KindJira {
			return problem(kind, "That is a Git clone address; paste the address of a Jira project, board or issue.")
		}
		return gitlabProject("https://"+host, u.Path)
	default:
		return problem(kind, "Use the https:// address.")
	}
	origin := u.Scheme + "://" + hostport
	cloud := strings.HasSuffix(host, ".atlassian.net") || strings.HasSuffix(host, ".jira.com")
	path := strings.TrimRight(u.EscapedPath(), "/")
	if p, err := url.PathUnescape(path); err == nil {
		path = p
	}

	detected := ""
	switch {
	case cloud:
		detected = KindJira
	case host == "gitlab.com" || strings.HasPrefix(host, "gitlab.") || strings.Contains(path, "/-/") || strings.HasSuffix(path, ".git"):
		detected = KindGitLab
	case jiraMarkerAt(path) >= 0 || u.Query().Get("jql") != "" || strings.HasPrefix(host, "jira."):
		detected = KindJira
	}
	switch {
	case kind == "" && detected == "":
		return problem("", "Workbench cannot tell whether this is Jira or GitLab. Choose which it is.")
	case kind != "" && detected != "" && detected != kind && (cloud || host == "gitlab.com"):
		return problem(kind, "That is a "+label(detected)+" address, not "+label(kind)+".")
	case kind == "":
		kind = detected
	}
	if kind == KindGitLab {
		return gitlabProject(origin, path)
	}
	return jiraProject(u, origin, path, cloud)
}

func label(kind string) string {
	return map[string]string{KindGitLab: "GitLab", KindJira: "Jira", KindCloudMonitoring: "Cloud Monitoring", KindGrafana: "Grafana"}[kind]
}

func jiraMarkerAt(path string) int {
	best := -1
	for _, m := range jiraMarkers {
		if i := strings.Index(path+"/", m); i >= 0 && (best < 0 || i < best) {
			best = i
		}
	}
	return best
}

func gitlabProject(origin, path string) Parsed {
	path = strings.Trim(path, "/")
	if i := strings.Index(path, "/-/"); i >= 0 {
		path = path[:i]
	} else if path == "-" || strings.HasPrefix(path, "-/") {
		path = ""
	}
	path = strings.TrimSuffix(path, ".git")
	segs := strings.Split(path, "/")
	for i, s := range segs {
		if i >= 2 && gitlabPages[s] {
			segs = segs[:i]
			break
		}
	}
	if len(segs) == 0 || segs[0] == "" {
		return problem(KindGitLab, "Paste the address of a GitLab project, e.g. https://gitlab.com/group/project.")
	}
	if gitlabReserved[segs[0]] {
		return problem(KindGitLab, "That is a GitLab page, not a project. Open the project and paste its address.")
	}
	if len(segs) < 2 {
		return problem(KindGitLab, "That is a GitLab group or user, not a project. Open the project and paste its address.")
	}
	for _, s := range segs {
		if !gitlabSegment.MatchString(s) || strings.HasSuffix(s, ".") || s == ".." {
			return problem(KindGitLab, "The project path has characters GitLab does not allow.")
		}
	}
	target := strings.Join(segs, "/")
	return Parsed{Kind: KindGitLab, BaseURL: origin, Target: target, SuggestedName: target}
}

func jiraProject(u *url.URL, origin, path string, cloud bool) Parsed {
	base := origin
	rest := path
	if i := jiraMarkerAt(path); i >= 0 {
		if !cloud {
			base = origin + path[:i]
		}
		rest = path[i:]
	} else if !cloud {
		base = origin + path
		rest = ""
	}
	key := ""
	segs := strings.Split(strings.Trim(rest, "/"), "/")
	for i := 0; i < len(segs) && key == ""; i++ {
		switch segs[i] {
		case "browse":
			if i+1 < len(segs) {
				if m := jiraIssueRE.FindStringSubmatch(segs[i+1]); m != nil {
					key = m[1]
				} else {
					key = segs[i+1]
				}
			}
		case "projects":
			if i+1 < len(segs) {
				key = segs[i+1]
			}
		}
	}
	q := u.Query()
	for _, p := range []string{"projectKey", "project"} {
		if key == "" && q.Get(p) != "" {
			key = q.Get(p)
		}
	}
	if key == "" {
		if m := jqlProjectRE.FindStringSubmatch(q.Get("jql")); m != nil {
			key = m[1]
		}
	}
	if key == "" {
		for _, p := range []string{"selectedIssue", "issueKey"} {
			if m := jiraIssueRE.FindStringSubmatch(q.Get(p)); m != nil {
				key = m[1]
			}
		}
	}
	if key == "" {
		if q.Get("filter") != "" {
			return problem(KindJira, "That is a saved filter: its project is not in the address. Paste the address of an issue, board or project instead.")
		}
		return problem(KindJira, "Workbench cannot find a Jira project in that address. Paste the address of an issue, board or project.")
	}
	key = strings.ToUpper(key)
	if !jiraKeyRE.MatchString(key) {
		return problem(KindJira, "\""+key+"\" is not a Jira project key.")
	}
	return Parsed{Kind: KindJira, BaseURL: strings.TrimRight(base, "/"), Target: key, Cloud: cloud, SuggestedName: key}
}
