package jira

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/thehaymaker/kagent-porcelain/tools/internal/httpx"
	"github.com/thehaymaker/kagent-porcelain/tools/internal/mcpx"
	"github.com/thehaymaker/kagent-porcelain/tools/internal/validate"
)

// Limits.
const (
	MaxSearchResults   = 50
	DefaultSearchLimit = 20
	MaxJQLBytes        = 2000
	MaxCommentBytes    = 16 << 10
	MaxDescription     = 16 << 10
	MaxComments        = 20
	MaxCommentShown    = 4 << 10
	MaxListArg         = 20
	// MaxRequestBytes bounds MCP request bodies: comments are the largest input.
	MaxRequestBytes = 1 << 20
)

// Instructions is advertised to MCP clients.
const Instructions = `Jira tools for Workbench bots. Only issues in the configured projects can be read or changed; searches are confined to them.
Typical flow: jira_search_issues or jira_get_issue -> do the work -> write back with jira_add_comment (which says which bot acted and who directed it).
Use jira_link_issues for duplicates, jira_update_fields for labels, components, story points and estimates (an assignee is suggested in a comment unless reassigning is enabled), and jira_transition_issue to move an issue through its workflow (a person approves each transition).
Nothing is ever deleted.`

// Register adds all Jira tools to s.
func Register(s *mcpx.Server, c *Client) {
	mcpx.AddTool(s, &mcp.Tool{
		Name:        "jira_get_issue",
		Description: fmt.Sprintf("Read one issue: summary, status, type, priority, people, labels, components, estimate, description and its last %d comments.", MaxComments),
		Annotations: mcpx.ReadOnly("Get Jira issue", false),
	}, c.getIssue)
	mcpx.AddTool(s, &mcp.Tool{
		Name: "jira_search_issues",
		Description: fmt.Sprintf("Search issues with JQL (at most %d per page; pass next_page_token back for more). "+
			"The query is always limited to the allowed projects, so leave project out. ORDER BY is kept.", MaxSearchResults),
		Annotations: mcpx.ReadOnly("Search Jira issues", false),
	}, c.searchIssues)
	mcpx.AddTool(s, &mcp.Tool{
		Name:        "jira_add_comment",
		Description: "Add a comment to an issue. A line saying which bot posted it and which person directed it is appended.",
		Annotations: mcpx.Mutating("Comment on Jira issue", false, false, false),
	}, c.addComment)
	mcpx.AddTool(s, &mcp.Tool{
		Name: "jira_link_issues",
		Description: "Link two issues, e.g. mark issue as a duplicate of related_issue (type Duplicate: \"issue duplicates related_issue\"). " +
			"Only the configured link types are allowed. Does nothing if the link already exists.",
		Annotations: mcpx.Mutating("Link Jira issues", false, true, false),
	}, c.linkIssues)
	mcpx.AddTool(s, &mcp.Tool{
		Name: "jira_update_fields",
		Description: "Change an issue's labels, components, story points or original estimate. " +
			"An assignee is posted as a suggestion comment unless this server may reassign. No other field can be changed.",
		Annotations: mcpx.Mutating("Update Jira fields", true, true, false),
	}, c.updateFields)
	mcpx.AddTool(s, &mcp.Tool{
		Name:        "jira_transition_issue",
		Description: "Move an issue through its workflow (e.g. to In Progress or Done) by transition name or id, optionally with a comment. Always asks a person first.",
		Annotations: mcpx.Mutating("Transition Jira issue", true, false, false),
	}, c.transitionIssue)
}

// ---- shared shapes ----

type apiUser struct {
	DisplayName string `json:"displayName"`
	AccountID   string `json:"accountId"`
	Name        string `json:"name"`
}

func (u *apiUser) String() string {
	if u == nil {
		return ""
	}
	return u.DisplayName
}

type named struct {
	Name string `json:"name"`
}

type apiComment struct {
	ID      string   `json:"id"`
	Author  *apiUser `json:"author"`
	Created string   `json:"created"`
	Body    string   `json:"body"`
}

type apiFields struct {
	Summary     string   `json:"summary"`
	Description string   `json:"description"`
	Status      *named   `json:"status"`
	IssueType   *named   `json:"issuetype"`
	Priority    *named   `json:"priority"`
	Assignee    *apiUser `json:"assignee"`
	Reporter    *apiUser `json:"reporter"`
	Labels      []string `json:"labels"`
	Components  []named  `json:"components"`
	Created     string   `json:"created"`
	Updated     string   `json:"updated"`
	Project     *struct {
		Key string `json:"key"`
	} `json:"project"`
	TimeTracking *struct {
		OriginalEstimate string `json:"originalEstimate"`
	} `json:"timetracking"`
	Comment *struct {
		Comments []apiComment `json:"comments"`
		Total    int          `json:"total"`
	} `json:"comment"`
	IssueLinks []apiLink `json:"issuelinks"`
}

type apiLink struct {
	Type        named `json:"type"`
	InwardIssue *struct {
		Key string `json:"key"`
	} `json:"inwardIssue"`
	OutwardIssue *struct {
		Key string `json:"key"`
	} `json:"outwardIssue"`
}

type apiIssue struct {
	ID     string                     `json:"id"`
	Key    string                     `json:"key"`
	Fields apiFields                  `json:"-"`
	Raw    map[string]json.RawMessage `json:"fields"`
}

// decode fills Fields from the raw field map (kept for custom fields).
func (i *apiIssue) decode() error {
	b, err := json.Marshal(i.Raw)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, &i.Fields)
}

func (i *apiIssue) projectKey() string {
	if i.Fields.Project != nil && i.Fields.Project.Key != "" {
		return i.Fields.Project.Key
	}
	if j := strings.LastIndexByte(i.Key, '-'); j > 0 {
		return i.Key[:j]
	}
	return ""
}

func names(ns []named) []string {
	out := []string{}
	for _, n := range ns {
		out = append(out, n.Name)
	}
	return out
}

func nameOf(n *named) string {
	if n == nil {
		return ""
	}
	return n.Name
}

// IssueSummary is one search hit.
type IssueSummary struct {
	Key      string   `json:"key"`
	URL      string   `json:"url"`
	Summary  string   `json:"summary"`
	Status   string   `json:"status,omitempty"`
	Type     string   `json:"type,omitempty"`
	Priority string   `json:"priority,omitempty"`
	Assignee string   `json:"assignee,omitempty"`
	Labels   []string `json:"labels"`
	Updated  string   `json:"updated,omitempty"`
}

func (c *Client) issueURL(key string) string { return c.cfg.BaseURL + "/browse/" + key }

func (c *Client) summary(i apiIssue) IssueSummary {
	f := i.Fields
	labels := f.Labels
	if labels == nil {
		labels = []string{}
	}
	return IssueSummary{Key: i.Key, URL: c.issueURL(i.Key), Summary: f.Summary, Status: nameOf(f.Status),
		Type: nameOf(f.IssueType), Priority: nameOf(f.Priority), Assignee: f.Assignee.String(), Labels: labels, Updated: f.Updated}
}

// fetch reads an issue and re-checks its project: Jira redirects a moved
// issue's old key to its new one, which may be in another project.
func (c *Client) fetch(ctx context.Context, key string, fields []string) (apiIssue, error) {
	var is apiIssue
	q := url.Values{"fields": {strings.Join(append(fields, "project"), ",")}}
	if err := c.do(ctx, http.MethodGet, "/issue/"+url.PathEscape(key), q, nil, &is); err != nil {
		if httpx.IsNotFound(err) {
			return is, fmt.Errorf("issue %s not found (or the bot account cannot see it)", key)
		}
		return is, err
	}
	if err := is.decode(); err != nil {
		return is, fmt.Errorf("decoding issue %s: %w", key, err)
	}
	if !c.allowedProject(is.projectKey()) {
		return is, fmt.Errorf("issue %s is now %s, outside the allowed projects", key, is.Key)
	}
	return is, nil
}

// person picks who directed the call: the forwarded caller identity when
// there is one, else what the bot says (both are caller-asserted and used
// for attribution only).
func person(call mcpx.Call, directedBy string) string {
	if call.Requester != mcpx.UnknownRequester {
		return call.Requester
	}
	return mcpx.SanitizeRequester(directedBy)
}

// Attribution are the optional arguments every write tool takes.
type Attribution struct {
	Bot        string `json:"bot,omitempty" jsonschema:"the bot's name as shown in Workbench (defaults to the server's bot name)"`
	DirectedBy string `json:"directed_by,omitempty" jsonschema:"the person who directed this work, if the call carries no user identity"`
}

var botName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 ._-]{0,62}$`)

func (a Attribution) check() error {
	if a.Bot != "" {
		if err := validate.Match("bot", a.Bot, botName, "a short bot name (letters, digits, spaces, '.', '_', '-')"); err != nil {
			return err
		}
	}
	return validate.Text("directed_by", a.DirectedBy, false, 128)
}

// ---- get issue ----

// IssueIn identifies an issue.
type IssueIn struct {
	Issue string `json:"issue" jsonschema:"issue key, e.g. ABC-123"`
}

// Comment is one comment as shown to the bot.
type Comment struct {
	ID      string `json:"id"`
	Author  string `json:"author,omitempty"`
	Created string `json:"created,omitempty"`
	Body    string `json:"body"`
}

// Issue is the result of jira_get_issue.
type Issue struct {
	IssueSummary
	Project          string    `json:"project"`
	Reporter         string    `json:"reporter,omitempty"`
	Components       []string  `json:"components"`
	StoryPoints      *float64  `json:"story_points,omitempty"`
	OriginalEstimate string    `json:"original_estimate,omitempty"`
	Created          string    `json:"created,omitempty"`
	Description      string    `json:"description,omitempty"`
	Comments         []Comment `json:"comments" jsonschema:"the most recent comments, oldest first"`
	CommentsTotal    int       `json:"comments_total"`
	Links            []string  `json:"links" jsonschema:"existing links, e.g. 'duplicates ABC-7'"`
}

func (c *Client) getIssue(ctx context.Context, _ mcpx.Call, in IssueIn) (Issue, error) {
	key, err := c.checkKey("issue", in.Issue)
	if err != nil {
		return Issue{}, err
	}
	fields := []string{"summary", "description", "status", "issuetype", "priority", "assignee", "reporter",
		"labels", "components", "created", "updated", "timetracking", "comment", "issuelinks"}
	if c.cfg.StoryPointsField != "" {
		fields = append(fields, c.cfg.StoryPointsField)
	}
	is, err := c.fetch(ctx, key, fields)
	if err != nil {
		return Issue{}, err
	}
	f := is.Fields
	out := Issue{IssueSummary: c.summary(is), Project: is.projectKey(), Reporter: f.Reporter.String(),
		Components: names(f.Components), Created: f.Created, Description: httpx.Truncate(f.Description, MaxDescription),
		Comments: []Comment{}, Links: []string{}}
	if f.TimeTracking != nil {
		out.OriginalEstimate = f.TimeTracking.OriginalEstimate
	}
	if raw, ok := is.Raw[c.cfg.StoryPointsField]; ok && c.cfg.StoryPointsField != "" {
		var sp *float64
		if json.Unmarshal(raw, &sp) == nil {
			out.StoryPoints = sp
		}
	}
	if f.Comment != nil {
		cs := f.Comment.Comments
		if len(cs) > MaxComments {
			cs = cs[len(cs)-MaxComments:]
		}
		for _, cm := range cs {
			out.Comments = append(out.Comments, Comment{ID: cm.ID, Author: cm.Author.String(), Created: cm.Created, Body: httpx.Truncate(cm.Body, MaxCommentShown)})
		}
		out.CommentsTotal = max(f.Comment.Total, len(f.Comment.Comments))
	}
	for _, l := range f.IssueLinks {
		switch {
		case l.OutwardIssue != nil:
			out.Links = append(out.Links, strings.ToLower(l.Type.Name)+" -> "+l.OutwardIssue.Key)
		case l.InwardIssue != nil:
			out.Links = append(out.Links, strings.ToLower(l.Type.Name)+" <- "+l.InwardIssue.Key)
		}
	}
	return out, nil
}

// ---- search ----

// SearchIn are the arguments of jira_search_issues.
type SearchIn struct {
	JQL           string `json:"jql" jsonschema:"JQL filter, e.g. status = \"To Do\" AND labels = bug ORDER BY created DESC; project is added for you"`
	MaxResults    int    `json:"max_results,omitempty" jsonschema:"issues per page (default 20, max 50)"`
	NextPageToken string `json:"next_page_token,omitempty" jsonschema:"from the previous page, unchanged"`
}

// SearchOut is the result of jira_search_issues.
type SearchOut struct {
	Issues        []IssueSummary `json:"issues"`
	JQL           string         `json:"jql" jsonschema:"the query as run, limited to the allowed projects"`
	NextPageToken string         `json:"next_page_token,omitempty" jsonschema:"pass back for the next page; absent on the last page"`
}

var searchFields = []string{"summary", "status", "issuetype", "priority", "assignee", "labels", "updated", "project"}

func (c *Client) searchIssues(ctx context.Context, _ mcpx.Call, in SearchIn) (SearchOut, error) {
	if err := validate.Text("jql", in.JQL, false, MaxJQLBytes); err != nil {
		return SearchOut{}, err
	}
	if err := validate.PageToken("next_page_token", in.NextPageToken); err != nil {
		return SearchOut{}, err
	}
	jql, err := scopeJQL(c.cfg.AllowedProjects, in.JQL)
	if err != nil {
		return SearchOut{}, err
	}
	limit := validate.Bounded(in.MaxResults, DefaultSearchLimit, MaxSearchResults)
	var resp struct {
		Issues        []apiIssue `json:"issues"`
		NextPageToken string     `json:"nextPageToken"`
		StartAt       int        `json:"startAt"`
		Total         int        `json:"total"`
		IsLast        *bool      `json:"isLast"`
	}
	body := map[string]any{"jql": jql, "maxResults": limit, "fields": searchFields}
	path := "/search/jql" // Jira Cloud's token-paginated search
	if c.cfg.Flavor == DataCenter {
		path = "/search"
		start := 0
		if in.NextPageToken != "" {
			if start, err = strconv.Atoi(in.NextPageToken); err != nil || start < 0 {
				return SearchOut{}, validate.Errorf("next_page_token", "is malformed; pass back the token from the previous result unchanged")
			}
		}
		body["startAt"] = start
	} else if in.NextPageToken != "" {
		body["nextPageToken"] = in.NextPageToken
	}
	if err := c.do(ctx, http.MethodPost, path, nil, body, &resp); err != nil {
		return SearchOut{}, err
	}
	out := SearchOut{Issues: []IssueSummary{}, JQL: jql}
	for _, is := range resp.Issues {
		if err := is.decode(); err != nil {
			return SearchOut{}, fmt.Errorf("decoding search results: %w", err)
		}
		if !c.allowedProject(is.projectKey()) {
			continue // the scoped JQL should make this impossible; never show it if not
		}
		if len(out.Issues) < limit {
			out.Issues = append(out.Issues, c.summary(is))
		}
	}
	if c.cfg.Flavor == DataCenter {
		if next := resp.StartAt + len(resp.Issues); len(resp.Issues) > 0 && next < resp.Total {
			out.NextPageToken = strconv.Itoa(next)
		}
	} else if resp.IsLast == nil || !*resp.IsLast {
		out.NextPageToken = resp.NextPageToken
	}
	return out, nil
}

// ---- comment ----

// AddCommentIn are the arguments of jira_add_comment.
type AddCommentIn struct {
	Issue string `json:"issue" jsonschema:"issue key, e.g. ABC-123"`
	Body  string `json:"body" jsonschema:"comment text (Jira wiki markup); the attribution line is added for you"`
	Attribution
}

// CommentOut is the result of jira_add_comment.
type CommentOut struct {
	Issue     string `json:"issue"`
	CommentID string `json:"comment_id"`
	URL       string `json:"url"`
}

func (c *Client) addComment(ctx context.Context, call mcpx.Call, in AddCommentIn) (CommentOut, error) {
	key, err := c.checkKey("issue", in.Issue)
	if err != nil {
		return CommentOut{}, err
	}
	if err := validate.Text("body", strings.TrimSpace(in.Body), true, MaxCommentBytes); err != nil {
		return CommentOut{}, err
	}
	if err := in.Attribution.check(); err != nil {
		return CommentOut{}, err
	}
	if _, err := c.fetch(ctx, key, []string{"summary"}); err != nil {
		return CommentOut{}, err
	}
	return c.comment(ctx, key, strings.TrimSpace(in.Body)+c.attribution(in.Bot, person(call, in.DirectedBy)))
}

func (c *Client) comment(ctx context.Context, key, body string) (CommentOut, error) {
	var cm apiComment
	if err := c.do(ctx, http.MethodPost, "/issue/"+url.PathEscape(key)+"/comment", nil, map[string]any{"body": body}, &cm); err != nil {
		return CommentOut{}, err
	}
	return CommentOut{Issue: key, CommentID: cm.ID,
		URL: c.issueURL(key) + "?focusedCommentId=" + url.QueryEscape(cm.ID)}, nil
}

// ---- link ----

// LinkIn are the arguments of jira_link_issues.
type LinkIn struct {
	Issue        string `json:"issue" jsonschema:"the issue the link is read from, e.g. the duplicate"`
	RelatedIssue string `json:"related_issue" jsonschema:"the other issue, e.g. the original"`
	Type         string `json:"type,omitempty" jsonschema:"link type name (default Duplicate)"`
	Comment      string `json:"comment,omitempty" jsonschema:"optional comment to post on issue with the link"`
	Attribution
}

// LinkOut is the result of jira_link_issues.
type LinkOut struct {
	Issue        string `json:"issue"`
	RelatedIssue string `json:"related_issue"`
	Type         string `json:"type"`
	Created      bool   `json:"created" jsonschema:"false if the link already existed"`
}

func (c *Client) linkIssues(ctx context.Context, call mcpx.Call, in LinkIn) (LinkOut, error) {
	a, err := c.checkKey("issue", in.Issue)
	if err != nil {
		return LinkOut{}, err
	}
	b, err := c.checkKey("related_issue", in.RelatedIssue)
	if err != nil {
		return LinkOut{}, err
	}
	if a == b {
		return LinkOut{}, validate.Errorf("related_issue", "must differ from issue")
	}
	typ := strings.TrimSpace(in.Type)
	if typ == "" {
		typ = "Duplicate"
	}
	i := slices.IndexFunc(c.cfg.LinkTypes, func(t string) bool { return strings.EqualFold(t, typ) })
	if i < 0 {
		return LinkOut{}, validate.Errorf("type", "%q is not an allowed link type (%s)", validate.Clip(typ, 40), strings.Join(c.cfg.LinkTypes, ", "))
	}
	typ = c.cfg.LinkTypes[i]
	if err := validate.Text("comment", in.Comment, false, MaxCommentBytes); err != nil {
		return LinkOut{}, err
	}
	if err := in.Attribution.check(); err != nil {
		return LinkOut{}, err
	}
	is, err := c.fetch(ctx, a, []string{"issuelinks"})
	if err != nil {
		return LinkOut{}, err
	}
	if _, err := c.fetch(ctx, b, []string{"summary"}); err != nil {
		return LinkOut{}, err
	}
	out := LinkOut{Issue: a, RelatedIssue: b, Type: typ}
	for _, l := range is.Fields.IssueLinks {
		// On the issue's own view, the issue it points at is the outward one.
		if strings.EqualFold(l.Type.Name, typ) && l.OutwardIssue != nil && l.OutwardIssue.Key == b {
			return out, nil
		}
	}
	// Jira's REST naming is the reverse of what it shows: the inwardIssue
	// gets the outward description, so {inward: A, outward: B} with type
	// Duplicate reads "A duplicates B".
	body := map[string]any{
		"type":         map[string]any{"name": typ},
		"inwardIssue":  map[string]any{"key": a},
		"outwardIssue": map[string]any{"key": b},
	}
	if txt := strings.TrimSpace(in.Comment); txt != "" {
		body["comment"] = map[string]any{"body": txt + c.attribution(in.Bot, person(call, in.DirectedBy))}
	}
	if err := c.do(ctx, http.MethodPost, "/issueLink", nil, body, nil); err != nil {
		return LinkOut{}, err
	}
	out.Created = true
	return out, nil
}

// ---- update fields ----

// UpdateFieldsIn are the arguments of jira_update_fields. Only these fields
// can change; there is no generic field argument.
type UpdateFieldsIn struct {
	Issue            string   `json:"issue" jsonschema:"issue key, e.g. ABC-123"`
	AddLabels        []string `json:"add_labels,omitempty" jsonschema:"labels to add (no spaces)"`
	RemoveLabels     []string `json:"remove_labels,omitempty" jsonschema:"labels to remove"`
	AddComponents    []string `json:"add_components,omitempty" jsonschema:"existing component names to add"`
	RemoveComponents []string `json:"remove_components,omitempty" jsonschema:"component names to remove"`
	StoryPoints      *float64 `json:"story_points,omitempty" jsonschema:"story points, 0 to 100"`
	OriginalEstimate string   `json:"original_estimate,omitempty" jsonschema:"original estimate in Jira duration form, e.g. 3d 4h"`
	Assignee         string   `json:"assignee,omitempty" jsonschema:"who should take it: Jira accountId (Cloud) or username (Data Center); posted as a suggestion unless reassigning is enabled"`
	Reason           string   `json:"reason,omitempty" jsonschema:"why, shown with an assignee suggestion"`
	Attribution
}

// UpdateFieldsOut is the result of jira_update_fields.
type UpdateFieldsOut struct {
	Issue             string   `json:"issue"`
	Updated           []string `json:"updated" jsonschema:"fields changed"`
	AssigneeSuggested bool     `json:"assignee_suggested,omitempty" jsonschema:"true if the assignee was posted as a suggestion comment rather than set"`
	CommentID         string   `json:"comment_id,omitempty"`
}

var (
	labelRe    = regexp.MustCompile(`^[^\s]{1,255}$`)
	estimateRe = regexp.MustCompile(`^(\d{1,4}[wdhm]\s*){1,4}$`)
	userRe     = regexp.MustCompile(`^[A-Za-z0-9:._@-]{1,128}$`)
)

func checkList(field string, vs []string, re *regexp.Regexp, desc string) error {
	if len(vs) > MaxListArg {
		return validate.Errorf(field, "has more than %d entries", MaxListArg)
	}
	for _, v := range vs {
		if re != nil {
			if err := validate.Match(field, v, re, desc); err != nil {
				return err
			}
		} else if err := validate.Text(field, v, true, 255); err != nil {
			return err
		}
	}
	return nil
}

func (c *Client) updateFields(ctx context.Context, call mcpx.Call, in UpdateFieldsIn) (UpdateFieldsOut, error) {
	key, err := c.checkKey("issue", in.Issue)
	if err != nil {
		return UpdateFieldsOut{}, err
	}
	if err := checkList("add_labels", in.AddLabels, labelRe, "a label without spaces"); err != nil {
		return UpdateFieldsOut{}, err
	}
	if err := checkList("remove_labels", in.RemoveLabels, labelRe, "a label without spaces"); err != nil {
		return UpdateFieldsOut{}, err
	}
	if err := checkList("add_components", in.AddComponents, nil, ""); err != nil {
		return UpdateFieldsOut{}, err
	}
	if err := checkList("remove_components", in.RemoveComponents, nil, ""); err != nil {
		return UpdateFieldsOut{}, err
	}
	if in.StoryPoints != nil {
		if c.cfg.StoryPointsField == "" {
			return UpdateFieldsOut{}, validate.Errorf("story_points", "story points are not configured on this server")
		}
		if *in.StoryPoints < 0 || *in.StoryPoints > 100 {
			return UpdateFieldsOut{}, validate.Errorf("story_points", "must be between 0 and 100")
		}
	}
	if in.OriginalEstimate != "" {
		if err := validate.Match("original_estimate", strings.TrimSpace(in.OriginalEstimate), estimateRe, "a Jira duration such as 2d 4h"); err != nil {
			return UpdateFieldsOut{}, err
		}
	}
	if in.Assignee != "" {
		if err := validate.Match("assignee", in.Assignee, userRe, "a Jira accountId or username"); err != nil {
			return UpdateFieldsOut{}, err
		}
	}
	if err := validate.Text("reason", in.Reason, false, 2000); err != nil {
		return UpdateFieldsOut{}, err
	}
	if err := in.Attribution.check(); err != nil {
		return UpdateFieldsOut{}, err
	}

	update := map[string]any{}
	fields := map[string]any{}
	var changed []string
	ops := func(add, remove []string, wrap func(string) any) []any {
		var out []any
		for _, v := range add {
			out = append(out, map[string]any{"add": wrap(v)})
		}
		for _, v := range remove {
			out = append(out, map[string]any{"remove": wrap(v)})
		}
		return out
	}
	if o := ops(in.AddLabels, in.RemoveLabels, func(v string) any { return v }); len(o) > 0 {
		update["labels"] = o
		changed = append(changed, "labels")
	}
	if o := ops(in.AddComponents, in.RemoveComponents, func(v string) any { return map[string]any{"name": v} }); len(o) > 0 {
		update["components"] = o
		changed = append(changed, "components")
	}
	if in.StoryPoints != nil {
		fields[c.cfg.StoryPointsField] = *in.StoryPoints
		changed = append(changed, "story_points")
	}
	if in.OriginalEstimate != "" {
		update["timetracking"] = []any{map[string]any{"edit": map[string]any{"originalEstimate": strings.TrimSpace(in.OriginalEstimate)}}}
		changed = append(changed, "original_estimate")
	}
	if len(changed) == 0 && in.Assignee == "" {
		return UpdateFieldsOut{}, validate.Errorf("issue", "nothing to change: pass labels, components, story_points, original_estimate or assignee")
	}
	if _, err := c.fetch(ctx, key, []string{"summary"}); err != nil {
		return UpdateFieldsOut{}, err
	}
	out := UpdateFieldsOut{Issue: key, Updated: []string{}}
	if len(changed) > 0 {
		body := map[string]any{}
		if len(update) > 0 {
			body["update"] = update
		}
		if len(fields) > 0 {
			body["fields"] = fields
		}
		if err := c.do(ctx, http.MethodPut, "/issue/"+url.PathEscape(key), url.Values{"notifyUsers": {"false"}}, body, nil); err != nil {
			return UpdateFieldsOut{}, err
		}
		out.Updated = changed
	}
	if in.Assignee != "" {
		if c.cfg.AllowAssign {
			who := map[string]any{"accountId": in.Assignee}
			if c.cfg.Flavor == DataCenter {
				who = map[string]any{"name": in.Assignee}
			}
			if err := c.do(ctx, http.MethodPut, "/issue/"+url.PathEscape(key)+"/assignee", nil, who, nil); err != nil {
				return out, err
			}
			out.Updated = append(out.Updated, "assignee")
		} else {
			mention := "[~accountid:" + in.Assignee + "]"
			if c.cfg.Flavor == DataCenter {
				mention = "[~" + in.Assignee + "]"
			}
			txt := "Suggested assignee: " + mention + "."
			if r := strings.TrimSpace(in.Reason); r != "" {
				txt += " " + r
			}
			cm, err := c.comment(ctx, key, txt+c.attribution(in.Bot, person(call, in.DirectedBy)))
			if err != nil {
				return out, err
			}
			out.AssigneeSuggested, out.CommentID = true, cm.CommentID
		}
	}
	return out, nil
}

// ---- transition ----

// TransitionIn are the arguments of jira_transition_issue.
type TransitionIn struct {
	Issue      string `json:"issue" jsonschema:"issue key, e.g. ABC-123"`
	Transition string `json:"transition" jsonschema:"transition name as shown on the issue's workflow buttons (e.g. Start Progress, Done) or its id"`
	Comment    string `json:"comment,omitempty" jsonschema:"optional comment explaining the move"`
	Attribution
}

// TransitionOut is the result of jira_transition_issue.
type TransitionOut struct {
	Issue      string `json:"issue"`
	Transition string `json:"transition"`
	From       string `json:"from_status"`
	To         string `json:"to_status"`
}

func (c *Client) transitionIssue(ctx context.Context, call mcpx.Call, in TransitionIn) (TransitionOut, error) {
	key, err := c.checkKey("issue", in.Issue)
	if err != nil {
		return TransitionOut{}, err
	}
	want := strings.TrimSpace(in.Transition)
	if err := validate.Text("transition", want, true, 100); err != nil {
		return TransitionOut{}, err
	}
	if err := validate.Text("comment", in.Comment, false, MaxCommentBytes); err != nil {
		return TransitionOut{}, err
	}
	if err := in.Attribution.check(); err != nil {
		return TransitionOut{}, err
	}
	is, err := c.fetch(ctx, key, []string{"status"})
	if err != nil {
		return TransitionOut{}, err
	}
	var resp struct {
		Transitions []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
			To   named  `json:"to"`
		} `json:"transitions"`
	}
	if err := c.do(ctx, http.MethodGet, "/issue/"+url.PathEscape(key)+"/transitions", nil, nil, &resp); err != nil {
		return TransitionOut{}, err
	}
	var avail []string
	for _, t := range resp.Transitions {
		allowed := len(c.cfg.Transitions) == 0 || slices.ContainsFunc(c.cfg.Transitions, func(n string) bool { return strings.EqualFold(n, t.Name) })
		if !allowed {
			continue
		}
		avail = append(avail, t.Name)
		if t.ID != want && !strings.EqualFold(t.Name, want) {
			continue
		}
		body := map[string]any{"transition": map[string]any{"id": t.ID}}
		if txt := strings.TrimSpace(in.Comment); txt != "" {
			body["update"] = map[string]any{"comment": []any{map[string]any{"add": map[string]any{
				"body": txt + c.attribution(in.Bot, person(call, in.DirectedBy))}}}}
		}
		if err := c.do(ctx, http.MethodPost, "/issue/"+url.PathEscape(key)+"/transitions", nil, body, nil); err != nil {
			return TransitionOut{}, err
		}
		return TransitionOut{Issue: key, Transition: t.Name, From: nameOf(is.Fields.Status), To: t.To.Name}, nil
	}
	if len(avail) == 0 {
		return TransitionOut{}, fmt.Errorf("issue %s has no transitions this bot may apply from status %q", key, nameOf(is.Fields.Status))
	}
	return TransitionOut{}, validate.Errorf("transition", "%q is not available on %s now; choose one of: %s", validate.Clip(want, 60), key, strings.Join(avail, ", "))
}
