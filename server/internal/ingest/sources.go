package ingest

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// GitLab pipeline statuses that end a pipeline. Others (created, pending,
// running, manual) are progress, not work.
var gitlabFinished = map[string]bool{"failed": true, "success": true, "canceled": true, "skipped": true}

type gitlabProject struct {
	ID                int64  `json:"id"`
	PathWithNamespace string `json:"path_with_namespace"`
	WebURL            string `json:"web_url"`
}

type gitlabUser struct {
	Username string `json:"username"`
	Name     string `json:"name"`
	// Email is the user's public email, when GitLab sends one (it redacts
	// it on most instances).
	Email string `json:"email"`
}

func parseGitLab(body []byte, now time.Time) ([]WorkItem, error) {
	var head struct {
		ObjectKind string `json:"object_kind"`
	}
	if err := json.Unmarshal(body, &head); err != nil {
		return nil, err
	}
	switch head.ObjectKind {
	case "pipeline":
		return parseGitLabPipeline(body, now)
	case "merge_request":
		return parseGitLabMergeRequest(body, now)
	case "issue":
		return parseGitLabIssue(body, now)
	case "note":
		return parseGitLabNote(body, now)
	}
	return nil, errIgnored
}

func parseGitLabPipeline(body []byte, now time.Time) ([]WorkItem, error) {
	var p struct {
		Attrs struct {
			ID     int64  `json:"id"`
			Name   string `json:"name"`
			Ref    string `json:"ref"`
			SHA    string `json:"sha"`
			Status string `json:"status"`
			Source string `json:"source"`
			URL    string `json:"url"`
		} `json:"object_attributes"`
		MergeRequest *struct {
			IID          int64  `json:"iid"`
			Title        string `json:"title"`
			URL          string `json:"url"`
			SourceBranch string `json:"source_branch"`
		} `json:"merge_request"`
		User    gitlabUser    `json:"user"`
		Project gitlabProject `json:"project"`
		Builds  []struct {
			Stage         string `json:"stage"`
			Name          string `json:"name"`
			Status        string `json:"status"`
			FailureReason string `json:"failure_reason"`
		} `json:"builds"`
	}
	if err := json.Unmarshal(body, &p); err != nil {
		return nil, err
	}
	a := p.Attrs
	if a.ID == 0 || p.Project.ID == 0 {
		return nil, fmt.Errorf("pipeline event without pipeline or project ID")
	}
	if !gitlabFinished[a.Status] {
		return nil, errIgnored
	}
	pid := strconv.FormatInt(p.Project.ID, 10)
	w := WorkItem{Source: SourceGitLab, Kind: KindPipeline, State: a.Status, ExternalID: strconv.FormatInt(a.ID, 10),
		DedupeKey: fmt.Sprintf("gitlab:pipeline:%s:%d:%s", pid, a.ID, a.Status),
		Title:     fmt.Sprintf("Pipeline %d %s on %s in %s", a.ID, a.Status, a.Ref, p.Project.PathWithNamespace),
		Reporter:  p.User.Username, Project: p.Project.PathWithNamespace, Pipeline: a.Name, ReceivedAt: now,
		ReplyTo: map[string]string{"project": pid}}
	var b strings.Builder
	fmt.Fprintf(&b, "Ref %s at %s, triggered by %s (%s).\n", a.Ref, a.SHA, a.Source, p.User.Username)
	for _, j := range p.Builds {
		if j.Status == "failed" {
			fmt.Fprintf(&b, "Failed job %s/%s: %s\n", j.Stage, j.Name, j.FailureReason)
		}
	}
	w.Body = truncate(b.String(), 20000)
	if a.URL != "" {
		w.Links = append(w.Links, a.URL)
	}
	if mr := p.MergeRequest; mr != nil && mr.IID != 0 {
		w.ThreadKey = fmt.Sprintf("gitlab:mr:%s:%d", pid, mr.IID)
		w.ReplyTo["mergeRequest"] = strconv.FormatInt(mr.IID, 10)
		if mr.URL != "" {
			w.Links = append(w.Links, mr.URL)
		}
	} else {
		w.ThreadKey = fmt.Sprintf("gitlab:ref:%s:%s", pid, a.Ref)
		w.ReplyTo["commit"] = a.SHA
	}
	branch := a.Ref
	if mr := p.MergeRequest; mr != nil && mr.SourceBranch != "" {
		branch = mr.SourceBranch
	}
	setBotBranch(w.ReplyTo, branch)
	return []WorkItem{w}, nil
}

// ReplyOriginIssue is the ReplyTo key naming the issue (its IID, in the
// same project) a bot's own branch was made for. It is not a write-back
// target; routing reads it to keep the branch's merge requests and
// pipelines with the crew that holds that issue.
const ReplyOriginIssue = "originIssue"

// ReplyBranchBot is the ReplyTo key naming the bot whose own branch a merge
// request, pipeline or comment is on (the <bot> of bot/<bot>/<issue>-…).
// Like ReplyOriginIssue it is read by routing, never by write-back.
const ReplyBranchBot = store.ReplyBranchBot

var botBranch = regexp.MustCompile(`^bot/([a-z0-9][a-z0-9-]*)/([0-9]+)-`)

// BotBranchIssue reports the issue a bot's own branch was made for: bots
// name their branches bot/<bot>/<issue number>-<short-name>
// (agents/bots/prompts/implementer.md).
func BotBranchIssue(branch string) (int64, bool) {
	_, iid, ok := BotBranch(branch)
	return iid, ok
}

// BotBranch reports the bot whose own branch this is and the issue it was
// made for.
func BotBranch(branch string) (bot string, iid int64, ok bool) {
	m := botBranch.FindStringSubmatch(strings.TrimPrefix(branch, "refs/heads/"))
	if m == nil {
		return "", 0, false
	}
	iid, err := strconv.ParseInt(m[2], 10, 64)
	if err != nil || iid <= 0 {
		return "", 0, false
	}
	return m[1], iid, true
}

// setBotBranch records, for routing, the bot and issue of a bot's own
// branch.
func setBotBranch(reply map[string]string, branch string) {
	if bot, iid, ok := BotBranch(branch); ok {
		reply[ReplyOriginIssue] = strconv.FormatInt(iid, 10)
		reply[ReplyBranchBot] = bot
	} else if b := strings.TrimPrefix(branch, "refs/heads/"); strings.HasPrefix(b, "bot/") {
		reply[ReplyBadBotBranch] = b
	}
}

// ReplyBadBotBranch is the ReplyTo key naming a branch under bot/ that is
// not of the form bot/<bot>/<issue>-…. Routing ignores its merge requests
// and pipelines: a bot made it outside the naming rule (the CI watcher's
// bot/ci-fix/* loop of 12 Dec 2026), so no crew can be told from it, and a
// group-wide rule would hand the bot its own work back.
const ReplyBadBotBranch = "badBotBranch"

// ReplyMergeRequestState is the ReplyTo key carrying a merge request's
// state as GitLab sent it (object_attributes.state: opened, closed, merged,
// locked). Routing ignores events for closed or merged merge requests: a
// person closing a bot's draft MR must not wake a bot (the closed-MR loop
// of 12 Dec 2026). Like ReplyOriginIssue it is read by routing only.
const ReplyMergeRequestState = store.ReplyMergeRequestState

func parseGitLabMergeRequest(body []byte, now time.Time) ([]WorkItem, error) {
	var m struct {
		User    gitlabUser    `json:"user"`
		Project gitlabProject `json:"project"`
		Attrs   struct {
			IID          int64  `json:"iid"`
			Title        string `json:"title"`
			Description  string `json:"description"`
			Action       string `json:"action"`
			State        string `json:"state"`
			URL          string `json:"url"`
			SourceBranch string `json:"source_branch"`
			TargetBranch string `json:"target_branch"`
			UpdatedAt    string `json:"updated_at"`
			Draft        *bool  `json:"draft"`
			WIP          *bool  `json:"work_in_progress"`
			LastCommit   struct {
				ID string `json:"id"`
			} `json:"last_commit"`
		} `json:"object_attributes"`
		Labels []struct {
			Title string `json:"title"`
		} `json:"labels"`
	}
	if err := json.Unmarshal(body, &m); err != nil {
		return nil, err
	}
	a := m.Attrs
	if a.IID == 0 || m.Project.ID == 0 {
		return nil, fmt.Errorf("merge request event without IID or project ID")
	}
	pid := strconv.FormatInt(m.Project.ID, 10)
	action := a.Action
	if action == "" {
		action = "update"
	}
	w := WorkItem{Source: SourceGitLab, Kind: KindMergeRequest, State: action, ExternalID: fmt.Sprintf("%s!%d", m.Project.PathWithNamespace, a.IID),
		DedupeKey: fmt.Sprintf("gitlab:mr:%s:%d:%s:%s:%s", pid, a.IID, action, a.LastCommit.ID, a.UpdatedAt),
		ThreadKey: fmt.Sprintf("gitlab:mr:%s:%d", pid, a.IID),
		Title:     truncate(a.Title, 200), Body: truncate(fmt.Sprintf("%s → %s\n\n%s", a.SourceBranch, a.TargetBranch, a.Description), 20000),
		Reporter: m.User.Username, Project: m.Project.PathWithNamespace, ReceivedAt: now,
		ReplyTo: map[string]string{"project": pid, "mergeRequest": strconv.FormatInt(a.IID, 10)}}
	if a.URL != "" {
		w.Links = []string{a.URL}
	}
	setBotBranch(w.ReplyTo, a.SourceBranch)
	if a.State != "" {
		w.ReplyTo[ReplyMergeRequestState] = a.State
	}
	// GitLab sends draft, and work_in_progress on older versions; the
	// Inbox shows it (P1.21).
	if d := cmp.Or(a.Draft, a.WIP); d != nil {
		w.ReplyTo[store.ReplyDraft] = strconv.FormatBool(*d)
	}
	if a.LastCommit.ID != "" {
		// Routing compares it with the commit last reviewed (P1.30).
		w.ReplyTo[store.ReplyHeadSHA] = a.LastCommit.ID
	}
	for _, l := range m.Labels {
		w.Labels = append(w.Labels, l.Title)
	}
	return []WorkItem{w}, nil
}

// Comment states. A person's comment is work for the bot whose branch the
// merge request is on; one Workbench or its bots posted (it ends with
// Workbench's footer) is recorded and wakes no one, so bots never answer
// each other in a loop.
const (
	StateComment          = "comment"
	StateWorkbenchComment = "workbench_comment"
)

// workbenchFooter matches the last line of everything Workbench posts:
// write-back's attribution ("_Posted via Workbench by <bot> for crew …_",
// package writeback) and gitlab-mcp's comment footer ("<sub>Posted via
// Workbench by <bot> for crew …</sub>", "<sub>Posted via Workbench for
// …</sub>", tools/internal/gitlab), and the older write-back form
// ("_Posted by Workbench bot … _") still on earlier comments.
var workbenchFooter = regexp.MustCompile(`(?i)^[_*\s]*(<sub>\s*)?(posted via workbench( by | for |\.)|posted by workbench bot ).*$`)

// PostedByWorkbench reports whether a comment carries Workbench's footer on
// its last line. A footer quoted inside a person's comment ("> …") does not
// count, nor does one followed by more text.
func PostedByWorkbench(note string) bool {
	lines := strings.Split(strings.ReplaceAll(note, "\r\n", "\n"), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		l := strings.TrimSpace(lines[i])
		if l == "" {
			continue
		}
		return workbenchFooter.MatchString(l)
	}
	return false
}

// parseGitLabNote takes a comment on a merge request (object_kind "note",
// noteable_type MergeRequest). Comments on issues, commits and snippets,
// and GitLab's own system notes, are not work. A comment is its own kind
// of item (KindComment) on the merge request's thread: rules written for
// merge requests (kind merge_request) never catch it by accident, and
// routing sends it only to the bot whose branch it is on. Each comment is
// one item: an edit of it is the same item, so it wakes no one twice.
func parseGitLabNote(body []byte, now time.Time) ([]WorkItem, error) {
	var n struct {
		User    gitlabUser    `json:"user"`
		Project gitlabProject `json:"project"`
		Attrs   struct {
			ID           int64  `json:"id"`
			Note         string `json:"note"`
			NoteableType string `json:"noteable_type"`
			System       bool   `json:"system"`
			URL          string `json:"url"`
		} `json:"object_attributes"`
		MergeRequest *struct {
			IID          int64  `json:"iid"`
			Title        string `json:"title"`
			URL          string `json:"url"`
			SourceBranch string `json:"source_branch"`
			TargetBranch string `json:"target_branch"`
		} `json:"merge_request"`
	}
	if err := json.Unmarshal(body, &n); err != nil {
		return nil, err
	}
	a := n.Attrs
	if a.NoteableType != "MergeRequest" || a.System {
		return nil, errIgnored
	}
	mr := n.MergeRequest
	if a.ID == 0 || n.Project.ID == 0 || mr == nil || mr.IID == 0 {
		return nil, fmt.Errorf("merge request comment without note, merge request or project ID")
	}
	pid := strconv.FormatInt(n.Project.ID, 10)
	state := StateComment
	if PostedByWorkbench(a.Note) {
		state = StateWorkbenchComment
	}
	w := WorkItem{Source: SourceGitLab, Kind: KindComment, State: state,
		ExternalID: fmt.Sprintf("%s!%d#note_%d", n.Project.PathWithNamespace, mr.IID, a.ID),
		DedupeKey:  fmt.Sprintf("gitlab:note:%s:%d", pid, a.ID),
		ThreadKey:  fmt.Sprintf("gitlab:mr:%s:%d", pid, mr.IID),
		Title:      truncate(fmt.Sprintf("Comment on !%d: %s", mr.IID, mr.Title), 200),
		// The branch line first, as a merge request's body has it, so a
		// stored comment still names its branch.
		Body: truncate(fmt.Sprintf("%s → %s\n\n%s commented on merge request !%d:\n\n%s", mr.SourceBranch, mr.TargetBranch,
			n.User.Username, mr.IID, a.Note), 20000),
		Reporter: n.User.Username, Project: n.Project.PathWithNamespace, ReceivedAt: now,
		ReplyTo: map[string]string{"project": pid, "mergeRequest": strconv.FormatInt(mr.IID, 10)}}
	for _, l := range []string{a.URL, mr.URL} {
		if l != "" {
			w.Links = append(w.Links, l)
		}
	}
	setBotBranch(w.ReplyTo, mr.SourceBranch)
	if state == StateComment && IsReviewPanelCommand(a.Note) {
		w.ReplyTo[ReplyCommand] = CommandReviewPanel
		w.ReplyTo[ReplyCommandNote] = strconv.FormatInt(a.ID, 10)
		if e := strings.TrimSpace(n.User.Email); strings.Contains(e, "@") && !strings.Contains(e, "REDACTED") {
			w.ReplyTo[ReplyAuthorEmail] = e
		}
	}
	return []WorkItem{w}, nil
}

// gitlabIssueWork are the issue actions that are work: a new issue, or one
// opened again. Updates (a label, the assignee, an edit) and closes are
// answered 200 and dropped, like a running pipeline: a bot acts on an issue
// when it opens, and comments are not issue events.
var gitlabIssueWork = map[string]bool{"open": true, "reopen": true}

// GitLabIssueEvent is a GitLab issue event (object_kind "issue") as its
// webhook sends it. Importing a project's open issues (ADR 0017) builds one
// per issue, so an imported issue is the same work item a webhook delivery
// of its opening would be.
type GitLabIssueEvent struct {
	ObjectKind string        `json:"object_kind"`
	User       gitlabUser    `json:"user"`
	Project    gitlabProject `json:"project"`
	Attrs      struct {
		IID         int64  `json:"iid"`
		Title       string `json:"title"`
		Description string `json:"description"`
		Action      string `json:"action"`
		URL         string `json:"url"`
		UpdatedAt   string `json:"updated_at"`
	} `json:"object_attributes"`
	Labels []struct {
		Title string `json:"title"`
	} `json:"labels"`
	// WorkbenchImport marks an event Workbench built from GitLab's API, not
	// one GitLab sent; it is kept in the raw payload only.
	WorkbenchImport bool `json:"workbenchImport,omitempty"`
}

// OpenedGitLabIssue is the event GitLab sends when an issue is opened.
func OpenedGitLabIssue(projectID int64, projectPath, projectURL string, iid int64, title, description, url, updatedAt, author, authorName string,
	labels []string) GitLabIssueEvent {
	e := GitLabIssueEvent{ObjectKind: "issue", User: gitlabUser{Username: author, Name: authorName},
		Project: gitlabProject{ID: projectID, PathWithNamespace: projectPath, WebURL: projectURL}}
	e.Attrs.IID, e.Attrs.Title, e.Attrs.Description, e.Attrs.Action, e.Attrs.URL, e.Attrs.UpdatedAt = iid, title, description, "open", url, updatedAt
	for _, l := range labels {
		e.Labels = append(e.Labels, struct {
			Title string `json:"title"`
		}{l})
	}
	return e
}

func parseGitLabIssue(body []byte, now time.Time) ([]WorkItem, error) {
	var e GitLabIssueEvent
	if err := json.Unmarshal(body, &e); err != nil {
		return nil, err
	}
	w, err := e.WorkItem(now)
	if err != nil {
		return nil, err
	}
	return []WorkItem{w}, nil
}

// WorkItem normalises the event. Opening happens once per issue, so its
// dedupe key is the issue alone: a webhook redelivery, a test delivery and
// an import of the same issue agree whatever its update time (and GitLab
// writes that time differently in webhooks and in its API). A reopen can
// happen many times and keeps the update time.
func (e GitLabIssueEvent) WorkItem(now time.Time) (WorkItem, error) {
	a := e.Attrs
	if a.IID == 0 || e.Project.ID == 0 {
		return WorkItem{}, fmt.Errorf("issue event without IID or project ID")
	}
	if !gitlabIssueWork[a.Action] {
		return WorkItem{}, errIgnored
	}
	pid := strconv.FormatInt(e.Project.ID, 10)
	dedupe := fmt.Sprintf("gitlab:issue:%s:%d:%s", pid, a.IID, a.Action)
	if a.Action != "open" {
		dedupe += ":" + a.UpdatedAt
	}
	w := WorkItem{Source: SourceGitLab, Kind: KindIssue, State: a.Action, ExternalID: fmt.Sprintf("%s#%d", e.Project.PathWithNamespace, a.IID),
		DedupeKey: dedupe, ThreadKey: GitLabIssueThread(e.Project.ID, a.IID),
		Title: truncate(fmt.Sprintf("#%d: %s", a.IID, a.Title), 200), Body: truncate(a.Description, 20000),
		Reporter: e.User.Username, Project: e.Project.PathWithNamespace, ReceivedAt: now,
		ReplyTo: map[string]string{"project": pid, "issue": strconv.FormatInt(a.IID, 10)}}
	if a.URL != "" {
		w.Links = []string{a.URL}
	}
	for _, l := range e.Labels {
		w.Labels = append(w.Labels, l.Title)
	}
	return w, nil
}

// GitLabIssueThread is the thread key of every work item about one issue.
func GitLabIssueThread(projectID, iid int64) string {
	return fmt.Sprintf("gitlab:issue:%d:%d", projectID, iid)
}

// JiraIssue is an issue as the Jira REST API and webhooks both carry it.
type JiraIssue struct {
	ID     string `json:"id"`
	Key    string `json:"key"`
	Self   string `json:"self"`
	Fields struct {
		Summary     string          `json:"summary"`
		Description json.RawMessage `json:"description"`
		Labels      []string        `json:"labels"`
		Components  []struct {
			Name string `json:"name"`
		} `json:"components"`
		Project struct {
			Key string `json:"key"`
		} `json:"project"`
		Reporter *struct {
			DisplayName  string `json:"displayName"`
			EmailAddress string `json:"emailAddress"`
		} `json:"reporter"`
		Updated string `json:"updated"`
		Status  *struct {
			Name string `json:"name"`
		} `json:"status"`
		IssueType *struct {
			Name string `json:"name"`
		} `json:"issuetype"`
	} `json:"fields"`
}

// workItem normalises an issue. The dedupe key is the issue and its update
// time, so the webhook and the poll that sees the same change agree.
func (i JiraIssue) workItem(state string, now time.Time) WorkItem {
	f := i.Fields
	w := WorkItem{Source: SourceJira, Kind: KindIssue, State: state, ExternalID: i.Key,
		DedupeKey: "jira:" + i.Key + ":" + f.Updated, ThreadKey: "jira:" + i.Key,
		Title: truncate(i.Key+": "+f.Summary, 200), Body: truncate(text(f.Description), 20000), Labels: f.Labels,
		Project: f.Project.Key, ReceivedAt: now, ReplyTo: map[string]string{"issue": i.Key}}
	if len(f.Components) > 0 {
		w.Component = f.Components[0].Name
	}
	if f.Reporter != nil {
		w.Reporter = f.Reporter.EmailAddress
		if w.Reporter == "" {
			w.Reporter = f.Reporter.DisplayName
		}
	}
	if u, err := url.Parse(i.Self); err == nil && u.Host != "" {
		w.Links = []string{u.Scheme + "://" + u.Host + "/browse/" + i.Key}
	}
	return w
}

func parseJira(body []byte, now time.Time) ([]WorkItem, error) {
	var e struct {
		WebhookEvent string     `json:"webhookEvent"`
		Issue        *JiraIssue `json:"issue"`
	}
	if err := json.Unmarshal(body, &e); err != nil {
		return nil, err
	}
	event := strings.TrimPrefix(e.WebhookEvent, "jira:")
	if e.Issue == nil || !strings.HasPrefix(event, "issue_") || event == "issue_deleted" {
		return nil, errIgnored
	}
	if e.Issue.Key == "" || e.Issue.Fields.Updated == "" {
		return nil, fmt.Errorf("issue event without key or update time")
	}
	return []WorkItem{e.Issue.workItem(event, now)}, nil
}

// text returns a Jira description as plain text: a v2 string as is, a v3
// Atlassian Document's text nodes joined.
func text(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var node struct {
		Type    string            `json:"type"`
		Text    string            `json:"text"`
		Content []json.RawMessage `json:"content"`
	}
	if json.Unmarshal(raw, &node) != nil {
		return ""
	}
	if node.Type == "text" {
		return node.Text
	}
	var parts []string
	for _, c := range node.Content {
		parts = append(parts, text(c))
	}
	sep := ""
	if node.Type == "doc" {
		sep = "\n"
	}
	return strings.Join(parts, sep)
}

func parseCloudMonitoring(body []byte, now time.Time) ([]WorkItem, error) {
	var p struct {
		Incident *struct {
			IncidentID       string            `json:"incident_id"`
			ScopingProjectID string            `json:"scoping_project_id"`
			URL              string            `json:"url"`
			State            string            `json:"state"`
			Summary          string            `json:"summary"`
			PolicyName       string            `json:"policy_name"`
			ConditionName    string            `json:"condition_name"`
			Severity         string            `json:"severity"`
			PolicyUserLabels map[string]string `json:"policy_user_labels"`
			Documentation    *struct {
				Content string `json:"content"`
			} `json:"documentation"`
		} `json:"incident"`
	}
	if err := json.Unmarshal(body, &p); err != nil {
		return nil, err
	}
	in := p.Incident
	if in == nil || in.IncidentID == "" {
		return nil, fmt.Errorf("not a Cloud Monitoring incident")
	}
	w := WorkItem{Source: SourceCloudMonitoring, Kind: KindAlert, State: in.State, ExternalID: in.IncidentID,
		DedupeKey: "cloudmonitoring:" + in.IncidentID + ":" + in.State, ThreadKey: "cloudmonitoring:" + in.IncidentID,
		Title: truncate(fmt.Sprintf("%s (%s): %s", in.PolicyName, in.State, in.Summary), 200), Reporter: in.PolicyName,
		AlertName: in.PolicyName, Project: in.ScopingProjectID, Labels: labelPairs(in.PolicyUserLabels),
		Component: in.PolicyUserLabels["component"], ReceivedAt: now}
	var b strings.Builder
	fmt.Fprintf(&b, "%s\nCondition: %s\nSeverity: %s\n", in.Summary, in.ConditionName, in.Severity)
	if in.Documentation != nil && in.Documentation.Content != "" {
		b.WriteString("\n" + in.Documentation.Content)
	}
	w.Body = truncate(b.String(), 20000)
	if in.URL != "" {
		w.Links = []string{in.URL}
	}
	return []WorkItem{w}, nil
}

func parseGrafana(body []byte, now time.Time) ([]WorkItem, error) {
	var p struct {
		Alerts []struct {
			Status       string            `json:"status"`
			Labels       map[string]string `json:"labels"`
			Annotations  map[string]string `json:"annotations"`
			StartsAt     string            `json:"startsAt"`
			Fingerprint  string            `json:"fingerprint"`
			GeneratorURL string            `json:"generatorURL"`
			DashboardURL string            `json:"dashboardURL"`
			PanelURL     string            `json:"panelURL"`
		} `json:"alerts"`
	}
	if err := json.Unmarshal(body, &p); err != nil {
		return nil, err
	}
	if len(p.Alerts) == 0 {
		return nil, errIgnored
	}
	var out []WorkItem
	for _, a := range p.Alerts {
		if a.Fingerprint == "" {
			return nil, fmt.Errorf("grafana alert without fingerprint")
		}
		name := a.Labels["alertname"]
		w := WorkItem{Source: SourceGrafana, Kind: KindAlert, State: a.Status, ExternalID: a.Fingerprint,
			DedupeKey: "grafana:" + a.Fingerprint + ":" + a.Status + ":" + a.StartsAt, ThreadKey: "grafana:" + a.Fingerprint + ":" + a.StartsAt,
			Title: truncate(fmt.Sprintf("%s (%s): %s", name, a.Status, a.Annotations["summary"]), 200),
			Body:  truncate(a.Annotations["description"], 20000), Reporter: "grafana", AlertName: name,
			Labels: labelPairs(a.Labels), Component: a.Labels["component"], Project: a.Labels["grafana_folder"], ReceivedAt: now}
		for _, l := range []string{a.GeneratorURL, a.DashboardURL, a.PanelURL} {
			if l != "" {
				w.Links = append(w.Links, l)
			}
		}
		out = append(out, w)
	}
	return out, nil
}

// labelPairs renders alert labels as sorted key=value strings, so routing
// rules match them as labels ("team=payments").
func labelPairs(m map[string]string) []string {
	var out []string
	for k, v := range m {
		out = append(out, k+"="+v)
	}
	sort.Strings(out)
	return out
}
