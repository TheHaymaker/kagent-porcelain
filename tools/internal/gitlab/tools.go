package gitlab

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/thehaymaker/kagent-porcelain/tools/internal/httpx"
	"github.com/thehaymaker/kagent-porcelain/tools/internal/mcpx"
	"github.com/thehaymaker/kagent-porcelain/tools/internal/validate"
)

// Limits.
const (
	MaxCommitActions = 100
	MaxCommitBytes   = 5 << 20 // total content per commit
	MaxJobs          = 50
	MaxPerPage       = 100
	// MaxRequestBytes is the MCP request body limit the gitlab server needs to
	// accept a maximal commit (JSON escaping can roughly double content size).
	MaxRequestBytes = 2*MaxCommitBytes + 1<<20
)

// Instructions is advertised to MCP clients.
const Instructions = `GitLab tools for Workbench apps. Projects live in one fixed group; pass a project as its bare name or full path.
Templates live in a separate template group: gitlab_list_templates lists their exact names; pass one as gitlab_create_project's template.
Typical flow: gitlab_list_templates -> gitlab_create_project (from a scaffold template) -> gitlab_create_branch -> gitlab_commit_files -> gitlab_create_merge_request -> gitlab_get_pipeline_status.
Never commit secrets; credentials are configured outside the repository.`

// Register adds all GitLab tools to s.
func Register(s *mcpx.Server, c *Client) {
	mcpx.AddTool(s, &mcp.Tool{
		Name: "gitlab_list_templates",
		Description: "List the scaffold templates an app can be created from: their exact names (pass one as gitlab_create_project's template), " +
			"descriptions and whether they are published (have files).",
		Annotations: mcpx.ReadOnly("List scaffold templates", false),
	}, c.listTemplates)
	mcpx.AddTool(s, &mcp.Tool{
		Name: "gitlab_create_project",
		Description: "Create a new private Workbench project by forking a scaffold template into the Workbench group. " +
			"template is a name from gitlab_list_templates (e.g. python-fastapi-cloudrun); name is the new project's bare name (e.g. team-gift-list). " +
			"The fork is asynchronous: poll gitlab_get_project until import_status is 'finished' before committing.",
		Annotations: mcpx.Mutating("Create GitLab project from template", false, false, false),
	}, c.createProject)
	mcpx.AddTool(s, &mcp.Tool{
		Name:        "gitlab_get_project",
		Description: "Get a Workbench project's id, URL, default branch and import status.",
		Annotations: mcpx.ReadOnly("Get GitLab project", false),
	}, c.getProjectTool)
	mcpx.AddTool(s, &mcp.Tool{
		Name:        "gitlab_list_branches",
		Description: "List branches of a Workbench project (paginated; pass next_page back as page).",
		Annotations: mcpx.ReadOnly("List GitLab branches", false),
	}, c.listBranches)
	mcpx.AddTool(s, &mcp.Tool{
		Name:        "gitlab_list_files",
		Description: "List file paths in a Workbench project at a ref (default branch by default), optionally under a directory. Recursive, paginated.",
		Annotations: mcpx.ReadOnly("List files", false),
	}, c.listFiles)
	mcpx.AddTool(s, &mcp.Tool{
		Name:        "gitlab_get_file",
		Description: "Read one text file from a Workbench project at a ref (default branch by default). Files over 256 KiB or binary files are refused.",
		Annotations: mcpx.ReadOnly("Read file", false),
	}, c.getFile)
	mcpx.AddTool(s, &mcp.Tool{
		Name:        "gitlab_create_branch",
		Description: "Create a branch in a Workbench project from a ref (branch, tag or commit; defaults to the default branch).",
		Annotations: mcpx.Mutating("Create GitLab branch", false, false, false),
	}, c.createBranch)
	mcpx.AddTool(s, &mcp.Tool{
		Name: "gitlab_commit_files",
		Description: fmt.Sprintf("Create one commit on a branch with up to %d file actions (create, update, delete, move). "+
			"Content is text unless encoding is base64. Total content is limited to %d bytes. "+
			"A Workbench-Requester trailer is appended to the message.", MaxCommitActions, MaxCommitBytes),
		Annotations: mcpx.Mutating("Commit files to GitLab", true, false, false),
	}, c.commitFiles)
	mcpx.AddTool(s, &mcp.Tool{
		Name: "gitlab_restore_from_template",
		Description: fmt.Sprintf("Put up to %d files back as they are in the project's template (the scaffold it was forked from), in one commit. "+
			"Use it to undo a broken lockfile (uv.lock, package-lock.json), Dockerfile, Makefile, CI file or pyproject.toml/package.json: files you cannot read or regenerate yourself. "+
			"Files the template does not have are refused.", MaxRestoreFiles),
		Annotations: mcpx.Mutating("Restore files from the template", true, false, false),
	}, c.restoreFromTemplate)
	mcpx.AddTool(s, &mcp.Tool{
		Name:        "gitlab_create_merge_request",
		Description: "Open a merge request within the same Workbench project (source branch -> target branch, default: the project's default branch).",
		Annotations: mcpx.Mutating("Create GitLab merge request", false, false, false),
	}, c.createMergeRequest)
	mcpx.AddTool(s, &mcp.Tool{
		Name:        "gitlab_get_pipeline_status",
		Description: fmt.Sprintf("Get the latest pipeline for a ref (or a pipeline by id) with up to %d of its jobs.", MaxJobs),
		Annotations: mcpx.ReadOnly("Get GitLab pipeline status", false),
	}, c.getPipelineStatus)
}

// ---- create project ----

// CreateProjectIn are the arguments of gitlab_create_project.
type CreateProjectIn struct {
	Name        string `json:"name" jsonschema:"new project name and path: lowercase letters, digits, hyphens; starts with a letter (a full path inside the Workbench group is accepted too)"`
	Template    string `json:"template" jsonschema:"scaffold template name, exactly as gitlab_list_templates returns it, e.g. python-fastapi-cloudrun"`
	Description string `json:"description,omitempty" jsonschema:"short project description"`
}

// trimGroup turns "<group>/<name>" into "<name>"; anything else is returned
// unchanged, for the slug check to judge.
func trimGroup(arg, group string) string {
	arg = strings.TrimSpace(arg)
	if len(arg) > len(group)+1 && strings.EqualFold(arg[:len(group)+1], group+"/") {
		return arg[len(group)+1:]
	}
	return arg
}

func (c *Client) createProject(ctx context.Context, call mcpx.Call, in CreateProjectIn) (Project, error) {
	in.Name = trimGroup(in.Name, c.cfg.AllowedGroup)
	in.Template = trimGroup(in.Template, c.cfg.TemplateGroup)
	if err := validate.Match("name", in.Name, validate.Slug, "lowercase letters, digits and hyphens, starting with a letter, at most 63 characters"); err != nil {
		return Project{}, err
	}
	if err := validate.Match("template", in.Template, validate.Slug, "a template name from gitlab_list_templates (lowercase letters, digits, hyphens)"); err != nil {
		return Project{}, err
	}
	if err := validate.Text("description", in.Description, false, 1000); err != nil {
		return Project{}, err
	}
	tmplPath := c.cfg.TemplateGroup + "/" + in.Template
	var tmpl apiProject
	if _, err := c.do(ctx, http.MethodGet, "/projects/"+url.PathEscape(tmplPath), nil, nil, &tmpl); err != nil {
		if httpx.IsNotFound(err) {
			return Project{}, c.unknownTemplate(ctx, in.Template)
		}
		return Project{}, fmt.Errorf("template %q: %w", in.Template, err)
	}
	if !strings.EqualFold(tmpl.PathWithNamespace, tmplPath) {
		return Project{}, fmt.Errorf("template %q resolves outside the template group", in.Template)
	}
	if tmpl.EmptyRepo || tmpl.DefaultBranch == "" {
		return Project{}, fmt.Errorf("template %q has no files yet: the platform team needs to publish the templates (up.sh gitlab-setup)", in.Template)
	}
	desc := strings.TrimSpace(in.Description)
	if desc != "" {
		desc += " "
	}
	desc += "(Workbench app, requested by " + call.Requester + ")"
	body := map[string]any{
		"namespace_path":         c.cfg.AllowedGroup,
		"name":                   in.Name,
		"path":                   in.Name,
		"visibility":             "private",
		"description":            desc,
		"mr_default_target_self": true,
	}
	var p apiProject
	if _, err := c.do(ctx, http.MethodPost, "/projects/"+strconv.Itoa(tmpl.ID)+"/fork", nil, body, &p); err != nil {
		return Project{}, err
	}
	if !c.inGroup(p.PathWithNamespace) {
		return Project{}, fmt.Errorf("fork landed at %q, outside the Workbench group", p.PathWithNamespace)
	}
	return p.summary(), nil
}

// unknownTemplate explains a template name that is not in the template group,
// naming the ones that are, so the caller can correct itself in one step.
func (c *Client) unknownTemplate(ctx context.Context, name string) error {
	out, err := c.listTemplates(ctx, mcpx.Call{}, struct{}{})
	if err != nil {
		return fmt.Errorf("template %q not found in %s (listing the templates failed too: %w)", name, c.cfg.TemplateGroup, err)
	}
	if len(out.Templates) == 0 {
		return fmt.Errorf("template %q not found: %s has no templates (or the Workbench bot cannot see them); the platform team needs to run up.sh gitlab-setup", name, c.cfg.TemplateGroup)
	}
	names := make([]string, 0, len(out.Templates))
	for _, t := range out.Templates {
		names = append(names, t.Name)
	}
	return fmt.Errorf("template %q not found in %s; use one of: %s", name, c.cfg.TemplateGroup, strings.Join(names, ", "))
}

// ---- list templates ----

// Template is a scaffold template summary.
type Template struct {
	Name        string `json:"name" jsonschema:"the name to pass as gitlab_create_project's template"`
	Path        string `json:"path" jsonschema:"full path in the template group"`
	Description string `json:"description,omitempty"`
	WebURL      string `json:"web_url,omitempty"`
	Published   bool   `json:"published" jsonschema:"false when the template project has no files yet (it cannot be used until the platform team publishes it)"`
}

// ListTemplatesOut is the result of gitlab_list_templates.
type ListTemplatesOut struct {
	Group     string     `json:"group" jsonschema:"the template group"`
	Templates []Template `json:"templates"`
}

// MaxTemplates bounds gitlab_list_templates (one page).
const MaxTemplates = 100

func (c *Client) listTemplates(ctx context.Context, _ mcpx.Call, _ struct{}) (ListTemplatesOut, error) {
	q := url.Values{"per_page": {strconv.Itoa(MaxTemplates)}, "order_by": {"path"}, "sort": {"asc"}, "archived": {"false"}}
	var ps []apiProject
	if _, err := c.do(ctx, http.MethodGet, "/groups/"+url.PathEscape(c.cfg.TemplateGroup)+"/projects", q, nil, &ps); err != nil {
		if httpx.IsNotFound(err) {
			return ListTemplatesOut{}, fmt.Errorf("template group %s not found (or the Workbench bot has no access); the platform team needs to run up.sh gitlab-setup", c.cfg.TemplateGroup)
		}
		return ListTemplatesOut{}, err
	}
	out := ListTemplatesOut{Group: c.cfg.TemplateGroup, Templates: []Template{}}
	prefix := strings.ToLower(c.cfg.TemplateGroup) + "/"
	for _, p := range ps {
		lower := strings.ToLower(p.PathWithNamespace)
		// Direct children only: a template name is one path segment.
		if !strings.HasPrefix(lower, prefix) || strings.Contains(lower[len(prefix):], "/") {
			continue
		}
		out.Templates = append(out.Templates, Template{
			Name: p.PathWithNamespace[len(prefix):], Path: p.PathWithNamespace, Description: p.Description,
			WebURL: p.WebURL, Published: !p.EmptyRepo && p.DefaultBranch != "",
		})
	}
	return out, nil
}

// ---- get project ----

// ProjectIn identifies a project.
type ProjectIn struct {
	Project string `json:"project" jsonschema:"project name in the Workbench group, or its full path"`
}

func (c *Client) getProjectTool(ctx context.Context, _ mcpx.Call, in ProjectIn) (Project, error) {
	p, err := c.resolve(ctx, in.Project)
	if err != nil {
		return Project{}, err
	}
	return p.summary(), nil
}

// ---- branches ----

// ListBranchesIn are the arguments of gitlab_list_branches.
type ListBranchesIn struct {
	Project string `json:"project" jsonschema:"project name or full path"`
	Search  string `json:"search,omitempty" jsonschema:"only branches containing this string"`
	Page    int    `json:"page,omitempty" jsonschema:"page number, starting at 1"`
	PerPage int    `json:"per_page,omitempty" jsonschema:"results per page (default 20, max 100)"`
}

// Branch is a branch summary.
type Branch struct {
	Name        string `json:"name"`
	CommitSHA   string `json:"commit_sha"`
	CommitTitle string `json:"commit_title,omitempty"`
	Protected   bool   `json:"protected"`
	Default     bool   `json:"default"`
	WebURL      string `json:"web_url,omitempty"`
}

// ListBranchesOut is the result of gitlab_list_branches.
type ListBranchesOut struct {
	Branches []Branch `json:"branches"`
	NextPage int      `json:"next_page,omitempty" jsonschema:"pass as page to get more; absent when this is the last page"`
}

type apiBranch struct {
	Name      string `json:"name"`
	Protected bool   `json:"protected"`
	Default   bool   `json:"default"`
	WebURL    string `json:"web_url"`
	Commit    struct {
		ID    string `json:"id"`
		Title string `json:"title"`
	} `json:"commit"`
}

func (b apiBranch) summary() Branch {
	return Branch{Name: b.Name, CommitSHA: b.Commit.ID, CommitTitle: b.Commit.Title, Protected: b.Protected, Default: b.Default, WebURL: b.WebURL}
}

func (c *Client) listBranches(ctx context.Context, _ mcpx.Call, in ListBranchesIn) (ListBranchesOut, error) {
	if err := validate.Text("search", in.Search, false, 200); err != nil {
		return ListBranchesOut{}, err
	}
	p, err := c.resolve(ctx, in.Project)
	if err != nil {
		return ListBranchesOut{}, err
	}
	q := url.Values{}
	q.Set("per_page", strconv.Itoa(validate.Bounded(in.PerPage, 20, MaxPerPage)))
	q.Set("page", strconv.Itoa(max(in.Page, 1)))
	if in.Search != "" {
		q.Set("search", in.Search)
	}
	var bs []apiBranch
	h, err := c.do(ctx, http.MethodGet, "/projects/"+pid(p)+"/repository/branches", q, nil, &bs)
	if err != nil {
		return ListBranchesOut{}, err
	}
	out := ListBranchesOut{Branches: make([]Branch, 0, len(bs)), NextPage: nextPage(h)}
	for _, b := range bs {
		out.Branches = append(out.Branches, b.summary())
	}
	return out, nil
}

// CreateBranchIn are the arguments of gitlab_create_branch.
type CreateBranchIn struct {
	Project string `json:"project" jsonschema:"project name or full path"`
	Branch  string `json:"branch" jsonschema:"new branch name"`
	Ref     string `json:"ref,omitempty" jsonschema:"branch, tag or commit SHA to branch from (default: the default branch)"`
}

func (c *Client) createBranch(ctx context.Context, _ mcpx.Call, in CreateBranchIn) (Branch, error) {
	if err := validate.GitRefName("branch", in.Branch); err != nil {
		return Branch{}, err
	}
	if in.Ref != "" {
		if err := validate.GitRefName("ref", in.Ref); err != nil {
			return Branch{}, err
		}
	}
	p, err := c.resolve(ctx, in.Project)
	if err != nil {
		return Branch{}, err
	}
	ref := in.Ref
	if ref == "" {
		ref = p.DefaultBranch
	}
	if ref == "" {
		return Branch{}, fmt.Errorf("project %q has no default branch yet (is the import finished?)", p.PathWithNamespace)
	}
	q := url.Values{"branch": {in.Branch}, "ref": {ref}}
	var b apiBranch
	if _, err := c.do(ctx, http.MethodPost, "/projects/"+pid(p)+"/repository/branches", q, nil, &b); err != nil {
		return Branch{}, err
	}
	return b.summary(), nil
}

// ---- commits ----

// CommitAction is one file operation.
type CommitAction struct {
	Action       string `json:"action" jsonschema:"one of create, update, delete, move"`
	FilePath     string `json:"file_path" jsonschema:"repository-relative path"`
	PreviousPath string `json:"previous_path,omitempty" jsonschema:"for move: the old path"`
	Content      string `json:"content,omitempty" jsonschema:"file content for create/update (and optionally move)"`
	Encoding     string `json:"encoding,omitempty" jsonschema:"text (default) or base64"`
}

// CommitFilesIn are the arguments of gitlab_commit_files.
type CommitFilesIn struct {
	Project     string         `json:"project" jsonschema:"project name or full path"`
	Branch      string         `json:"branch" jsonschema:"branch to commit to"`
	StartBranch string         `json:"start_branch,omitempty" jsonschema:"create branch from this branch if it does not exist"`
	Message     string         `json:"message" jsonschema:"commit message"`
	Actions     []CommitAction `json:"actions" jsonschema:"file actions, applied atomically in one commit"`
}

// Commit is a commit summary.
type Commit struct {
	SHA     string `json:"sha"`
	ShortID string `json:"short_id"`
	Title   string `json:"title"`
	WebURL  string `json:"web_url,omitempty"`
	Files   int    `json:"files"`
}

var validActions = map[string]bool{"create": true, "update": true, "delete": true, "move": true}

func validateActions(actions []CommitAction) error {
	if len(actions) == 0 {
		return validate.Errorf("actions", "at least one action is required")
	}
	if len(actions) > MaxCommitActions {
		return validate.Errorf("actions", "at most %d actions per commit (got %d)", MaxCommitActions, len(actions))
	}
	total := 0
	seen := map[string]bool{}
	for i, a := range actions {
		f := fmt.Sprintf("actions[%d]", i)
		if !validActions[a.Action] {
			return validate.Errorf(f+".action", "%q must be one of create, update, delete, move", validate.Clip(a.Action, 20))
		}
		if err := validate.RepoPath(f+".file_path", a.FilePath); err != nil {
			return err
		}
		if seen[a.FilePath] {
			return validate.Errorf(f+".file_path", "%q appears more than once", a.FilePath)
		}
		seen[a.FilePath] = true
		switch a.Action {
		case "move":
			if err := validate.RepoPath(f+".previous_path", a.PreviousPath); err != nil {
				return err
			}
		case "delete":
			if a.Content != "" {
				return validate.Errorf(f+".content", "must be empty for delete")
			}
		}
		if a.Encoding != "" && a.Encoding != "text" && a.Encoding != "base64" {
			return validate.Errorf(f+".encoding", "must be text or base64")
		}
		total += len(a.Content)
	}
	if total > MaxCommitBytes {
		return validate.Errorf("actions", "total content is %d bytes; the limit is %d", total, MaxCommitBytes)
	}
	return nil
}

// withTrailer appends the requester trailer to a commit message.
func withTrailer(msg, requester string) string {
	return strings.TrimRight(msg, "\n") + "\n\nWorkbench-Requester: " + requester
}

func (c *Client) commitFiles(ctx context.Context, call mcpx.Call, in CommitFilesIn) (Commit, error) {
	if err := validate.GitRefName("branch", in.Branch); err != nil {
		return Commit{}, err
	}
	if in.StartBranch != "" {
		if err := validate.GitRefName("start_branch", in.StartBranch); err != nil {
			return Commit{}, err
		}
	}
	if err := validate.Text("message", in.Message, true, 5000); err != nil {
		return Commit{}, err
	}
	if err := validateActions(in.Actions); err != nil {
		return Commit{}, err
	}
	p, err := c.resolve(ctx, in.Project)
	if err != nil {
		return Commit{}, err
	}
	acts := make([]map[string]any, 0, len(in.Actions))
	for _, a := range in.Actions {
		m := map[string]any{"action": a.Action, "file_path": a.FilePath}
		if a.PreviousPath != "" {
			m["previous_path"] = a.PreviousPath
		}
		if a.Action != "delete" {
			m["content"] = a.Content
			enc := a.Encoding
			if enc == "" {
				enc = "text"
			}
			m["encoding"] = enc
		}
		acts = append(acts, m)
	}
	body := map[string]any{
		"branch":         in.Branch,
		"commit_message": withTrailer(in.Message, call.Requester),
		"actions":        acts,
	}
	if in.StartBranch != "" {
		body["start_branch"] = in.StartBranch
	}
	var res struct {
		ID      string `json:"id"`
		ShortID string `json:"short_id"`
		Title   string `json:"title"`
		WebURL  string `json:"web_url"`
	}
	if _, err := c.do(ctx, http.MethodPost, "/projects/"+pid(p)+"/repository/commits", nil, body, &res); err != nil {
		return Commit{}, err
	}
	return Commit{SHA: res.ID, ShortID: res.ShortID, Title: res.Title, WebURL: res.WebURL, Files: len(in.Actions)}, nil
}

// ---- merge requests ----

// CreateMergeRequestIn are the arguments of gitlab_create_merge_request.
type CreateMergeRequestIn struct {
	Project      string `json:"project" jsonschema:"project name or full path"`
	SourceBranch string `json:"source_branch"`
	TargetBranch string `json:"target_branch,omitempty" jsonschema:"default: the project's default branch"`
	Title        string `json:"title"`
	Description  string `json:"description,omitempty" jsonschema:"markdown description"`
	Draft        bool   `json:"draft,omitempty" jsonschema:"open as a draft"`
}

// MergeRequest is a merge request summary.
type MergeRequest struct {
	IID          int    `json:"iid"`
	Title        string `json:"title"`
	State        string `json:"state"`
	WebURL       string `json:"web_url"`
	SourceBranch string `json:"source_branch"`
	TargetBranch string `json:"target_branch"`
	MergeStatus  string `json:"merge_status,omitempty"`
}

func (c *Client) createMergeRequest(ctx context.Context, call mcpx.Call, in CreateMergeRequestIn) (MergeRequest, error) {
	if err := validate.GitRefName("source_branch", in.SourceBranch); err != nil {
		return MergeRequest{}, err
	}
	if in.TargetBranch != "" {
		if err := validate.GitRefName("target_branch", in.TargetBranch); err != nil {
			return MergeRequest{}, err
		}
	}
	if err := validate.Text("title", in.Title, true, 255); err != nil {
		return MergeRequest{}, err
	}
	if err := validate.Text("description", in.Description, false, 50000); err != nil {
		return MergeRequest{}, err
	}
	p, err := c.resolve(ctx, in.Project)
	if err != nil {
		return MergeRequest{}, err
	}
	target := in.TargetBranch
	if target == "" {
		target = p.DefaultBranch
	}
	if target == in.SourceBranch {
		return MergeRequest{}, validate.Errorf("target_branch", "must differ from source_branch")
	}
	title := in.Title
	if in.Draft && !strings.HasPrefix(strings.ToLower(title), "draft:") {
		title = "Draft: " + title
	}
	desc := strings.TrimRight(in.Description, "\n") + "\n\n---\nOpened via Workbench for " + call.Requester + "."
	body := map[string]any{
		"source_branch":        in.SourceBranch,
		"target_branch":        target,
		"target_project_id":    p.ID, // never the template upstream
		"title":                title,
		"description":          strings.TrimLeft(desc, "\n"),
		"remove_source_branch": true,
	}
	var mr struct {
		IID                 int    `json:"iid"`
		Title               string `json:"title"`
		State               string `json:"state"`
		WebURL              string `json:"web_url"`
		SourceBranch        string `json:"source_branch"`
		TargetBranch        string `json:"target_branch"`
		DetailedMergeStatus string `json:"detailed_merge_status"`
	}
	if _, err := c.do(ctx, http.MethodPost, "/projects/"+pid(p)+"/merge_requests", nil, body, &mr); err != nil {
		return MergeRequest{}, err
	}
	return MergeRequest{IID: mr.IID, Title: mr.Title, State: mr.State, WebURL: mr.WebURL,
		SourceBranch: mr.SourceBranch, TargetBranch: mr.TargetBranch, MergeStatus: mr.DetailedMergeStatus}, nil
}

// ---- pipelines ----

// PipelineIn are the arguments of gitlab_get_pipeline_status.
type PipelineIn struct {
	Project    string `json:"project" jsonschema:"project name or full path"`
	Ref        string `json:"ref,omitempty" jsonschema:"branch or tag; the latest pipeline for it is returned (default: the default branch)"`
	PipelineID int    `json:"pipeline_id,omitempty" jsonschema:"a specific pipeline id (overrides ref)"`
}

// Job is a pipeline job summary.
type Job struct {
	ID            int    `json:"id"`
	Name          string `json:"name"`
	Stage         string `json:"stage"`
	Status        string `json:"status"`
	FailureReason string `json:"failure_reason,omitempty"`
	WebURL        string `json:"web_url,omitempty"`
}

// PipelineOut is the result of gitlab_get_pipeline_status.
type PipelineOut struct {
	Found         bool   `json:"found" jsonschema:"false when no pipeline exists for the ref"`
	ID            int    `json:"id,omitempty"`
	Status        string `json:"status,omitempty" jsonschema:"created, pending, running, success, failed, canceled, skipped, manual, ..."`
	Ref           string `json:"ref,omitempty"`
	SHA           string `json:"sha,omitempty"`
	WebURL        string `json:"web_url,omitempty"`
	CreatedAt     string `json:"created_at,omitempty"`
	UpdatedAt     string `json:"updated_at,omitempty"`
	Jobs          []Job  `json:"jobs,omitempty"`
	JobsTruncated bool   `json:"jobs_truncated,omitempty"`
}

type apiPipeline struct {
	ID        int    `json:"id"`
	Status    string `json:"status"`
	Ref       string `json:"ref"`
	SHA       string `json:"sha"`
	WebURL    string `json:"web_url"`
	CreatedAt string `json:"created_at"`
	UpdatedAt string `json:"updated_at"`
}

func (c *Client) getPipelineStatus(ctx context.Context, _ mcpx.Call, in PipelineIn) (PipelineOut, error) {
	if in.Ref != "" {
		if err := validate.GitRefName("ref", in.Ref); err != nil {
			return PipelineOut{}, err
		}
	}
	if in.PipelineID < 0 {
		return PipelineOut{}, validate.Errorf("pipeline_id", "must be positive")
	}
	p, err := c.resolve(ctx, in.Project)
	if err != nil {
		return PipelineOut{}, err
	}
	var pl apiPipeline
	if in.PipelineID > 0 {
		if _, err := c.do(ctx, http.MethodGet, "/projects/"+pid(p)+"/pipelines/"+strconv.Itoa(in.PipelineID), nil, nil, &pl); err != nil {
			return PipelineOut{}, err
		}
	} else {
		ref := in.Ref
		if ref == "" {
			ref = p.DefaultBranch
		}
		q := url.Values{"ref": {ref}, "per_page": {"1"}, "order_by": {"id"}, "sort": {"desc"}}
		var pls []apiPipeline
		if _, err := c.do(ctx, http.MethodGet, "/projects/"+pid(p)+"/pipelines", q, nil, &pls); err != nil {
			return PipelineOut{}, err
		}
		if len(pls) == 0 {
			return PipelineOut{Found: false, Ref: ref}, nil
		}
		pl = pls[0]
	}
	out := PipelineOut{Found: true, ID: pl.ID, Status: pl.Status, Ref: pl.Ref, SHA: pl.SHA, WebURL: pl.WebURL, CreatedAt: pl.CreatedAt, UpdatedAt: pl.UpdatedAt}
	var jobs []struct {
		Job
	}
	q := url.Values{"per_page": {strconv.Itoa(MaxJobs + 1)}}
	if _, err := c.do(ctx, http.MethodGet, "/projects/"+pid(p)+"/pipelines/"+strconv.Itoa(pl.ID)+"/jobs", q, nil, &jobs); err != nil {
		return PipelineOut{}, err
	}
	for i, j := range jobs {
		if i >= MaxJobs {
			out.JobsTruncated = true
			break
		}
		out.Jobs = append(out.Jobs, j.Job)
	}
	return out, nil
}

// ListFilesIn are the arguments of gitlab_list_files.
type ListFilesIn struct {
	Project string `json:"project" jsonschema:"project name or full path"`
	Ref     string `json:"ref,omitempty" jsonschema:"branch, tag or commit SHA (default: the default branch)"`
	Path    string `json:"path,omitempty" jsonschema:"directory to list under (default: the repository root)"`
	Page    int    `json:"page,omitempty"`
}

// ListFilesOut is the result of gitlab_list_files.
type ListFilesOut struct {
	Files    []string `json:"files"`
	NextPage int      `json:"next_page,omitempty"`
}

func (c *Client) listFiles(ctx context.Context, _ mcpx.Call, in ListFilesIn) (ListFilesOut, error) {
	p, err := c.resolve(ctx, in.Project)
	if err != nil {
		return ListFilesOut{}, err
	}
	q := url.Values{"recursive": {"true"}, "per_page": {strconv.Itoa(MaxPerPage)}, "page": {strconv.Itoa(max(in.Page, 1))}}
	if in.Ref != "" {
		if err := validate.GitRefName("ref", in.Ref); err != nil && !shaRe.MatchString(in.Ref) {
			return ListFilesOut{}, err
		}
		q.Set("ref", in.Ref)
	}
	if in.Path != "" {
		if err := validate.RepoPath("path", in.Path); err != nil {
			return ListFilesOut{}, err
		}
		q.Set("path", in.Path)
	}
	var tree []struct {
		Path string `json:"path"`
		Type string `json:"type"`
	}
	h, err := c.do(ctx, http.MethodGet, "/projects/"+pid(p)+"/repository/tree", q, nil, &tree)
	if err != nil {
		return ListFilesOut{}, err
	}
	out := ListFilesOut{Files: []string{}, NextPage: nextPage(h)}
	for _, t := range tree {
		if t.Type == "blob" {
			out.Files = append(out.Files, t.Path)
		}
	}
	return out, nil
}

// GetFileIn are the arguments of gitlab_get_file.
type GetFileIn struct {
	Project string `json:"project" jsonschema:"project name or full path"`
	Path    string `json:"path" jsonschema:"file path relative to the repository root"`
	Ref     string `json:"ref,omitempty" jsonschema:"branch, tag or commit SHA (default: the default branch)"`
}

// GetFileOut is the result of gitlab_get_file.
type GetFileOut struct {
	Path    string `json:"path"`
	Ref     string `json:"ref"`
	Content string `json:"content"`
}

// MaxFileBytes bounds gitlab_get_file.
const MaxFileBytes = 256 << 10

func (c *Client) getFile(ctx context.Context, _ mcpx.Call, in GetFileIn) (GetFileOut, error) {
	if err := validate.RepoPath("path", in.Path); err != nil {
		return GetFileOut{}, err
	}
	p, err := c.resolve(ctx, in.Project)
	if err != nil {
		return GetFileOut{}, err
	}
	ref := in.Ref
	if ref == "" {
		ref = p.DefaultBranch
	}
	if err := validate.GitRefName("ref", ref); err != nil && !shaRe.MatchString(ref) {
		return GetFileOut{}, err
	}
	var f struct {
		Size     int    `json:"size"`
		Encoding string `json:"encoding"`
		Content  string `json:"content"`
	}
	q := url.Values{"ref": {ref}}
	if _, err := c.do(ctx, http.MethodGet, "/projects/"+pid(p)+"/repository/files/"+url.PathEscape(in.Path), q, nil, &f); err != nil {
		if httpx.IsNotFound(err) {
			return GetFileOut{}, fmt.Errorf("%s not found at %s", in.Path, ref)
		}
		return GetFileOut{}, err
	}
	if f.Size > MaxFileBytes {
		return GetFileOut{}, fmt.Errorf("%s is %d bytes; files over %d bytes are not returned", in.Path, f.Size, MaxFileBytes)
	}
	data, err := base64.StdEncoding.DecodeString(f.Content)
	if err != nil || f.Encoding != "base64" {
		return GetFileOut{}, fmt.Errorf("unexpected encoding for %s", in.Path)
	}
	if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		return GetFileOut{}, fmt.Errorf("%s is not a text file", in.Path)
	}
	return GetFileOut{Path: in.Path, Ref: ref, Content: string(data)}, nil
}

// ---- restore from template ----

// RestoreIn are the arguments of gitlab_restore_from_template.
type RestoreIn struct {
	Project string   `json:"project" jsonschema:"project name or full path"`
	Paths   []string `json:"paths" jsonschema:"files to put back as the template has them, e.g. [\"uv.lock\", \"pyproject.toml\"]"`
	Branch  string   `json:"branch,omitempty" jsonschema:"branch to commit to (default: the default branch)"`
}

// RestoreOut is the result of gitlab_restore_from_template.
type RestoreOut struct {
	Commit
	Template string   `json:"template" jsonschema:"the template project the files came from"`
	Restored []string `json:"restored"`
}

// Restore limits: a lockfile is a few hundred KiB.
const (
	MaxRestoreFiles = 20
	MaxRestoreBytes = 4 << 20
)

func (c *Client) restoreFromTemplate(ctx context.Context, call mcpx.Call, in RestoreIn) (RestoreOut, error) {
	if len(in.Paths) == 0 || len(in.Paths) > MaxRestoreFiles {
		return RestoreOut{}, validate.Errorf("paths", "give 1 to %d files", MaxRestoreFiles)
	}
	seen := map[string]bool{}
	for i, path := range in.Paths {
		if err := validate.RepoPath(fmt.Sprintf("paths[%d]", i), path); err != nil {
			return RestoreOut{}, err
		}
		if seen[path] {
			return RestoreOut{}, validate.Errorf("paths", "%q appears more than once", path)
		}
		seen[path] = true
	}
	p, err := c.resolve(ctx, in.Project)
	if err != nil {
		return RestoreOut{}, err
	}
	branch := in.Branch
	if branch == "" {
		branch = p.DefaultBranch
	}
	if err := validate.GitRefName("branch", branch); err != nil {
		return RestoreOut{}, err
	}
	// The template is the project the app was forked from, and only a
	// project in the template group counts.
	if p.ForkedFromProject == nil || p.ForkedFromProject.PathWithNamespace == "" {
		return RestoreOut{}, fmt.Errorf("%s was not created from a template, so there is nothing to restore from", p.PathWithNamespace)
	}
	tmplPath := p.ForkedFromProject.PathWithNamespace
	if !strings.HasPrefix(strings.ToLower(tmplPath), strings.ToLower(c.cfg.TemplateGroup)+"/") {
		return RestoreOut{}, fmt.Errorf("%s was forked from %s, which is not a Workbench template", p.PathWithNamespace, tmplPath)
	}
	var tmpl apiProject
	if _, err := c.do(ctx, http.MethodGet, "/projects/"+url.PathEscape(tmplPath), nil, nil, &tmpl); err != nil {
		return RestoreOut{}, fmt.Errorf("template %s: %w", tmplPath, err)
	}
	total := 0
	acts := make([]map[string]any, 0, len(in.Paths))
	for _, path := range in.Paths {
		var f struct {
			Size     int    `json:"size"`
			Encoding string `json:"encoding"`
			Content  string `json:"content"`
		}
		q := url.Values{"ref": {tmpl.DefaultBranch}}
		if _, err := c.do(ctx, http.MethodGet, "/projects/"+strconv.Itoa(tmpl.ID)+"/repository/files/"+url.PathEscape(path), q, nil, &f); err != nil {
			if httpx.IsNotFound(err) {
				return RestoreOut{}, fmt.Errorf("the template %s has no %s", tmplPath, path)
			}
			return RestoreOut{}, err
		}
		if f.Encoding != "base64" {
			return RestoreOut{}, fmt.Errorf("unexpected encoding for %s", path)
		}
		total += f.Size
		if total > MaxRestoreBytes {
			return RestoreOut{}, fmt.Errorf("the files total more than %d bytes; restore fewer at once", MaxRestoreBytes)
		}
		// update if the project still has the file, create if it was deleted.
		action := "update"
		if _, err := c.do(ctx, http.MethodHead, "/projects/"+pid(p)+"/repository/files/"+url.PathEscape(path), url.Values{"ref": {branch}}, nil, nil); err != nil {
			if !httpx.IsNotFound(err) {
				return RestoreOut{}, err
			}
			action = "create"
		}
		acts = append(acts, map[string]any{"action": action, "file_path": path, "content": f.Content, "encoding": "base64"})
	}
	body := map[string]any{
		"branch":         branch,
		"commit_message": withTrailer("Restore "+strings.Join(in.Paths, ", ")+" from the "+tmpl.Name+" template", call.Requester),
		"actions":        acts,
	}
	var res struct {
		ID      string `json:"id"`
		ShortID string `json:"short_id"`
		Title   string `json:"title"`
		WebURL  string `json:"web_url"`
	}
	if _, err := c.do(ctx, http.MethodPost, "/projects/"+pid(p)+"/repository/commits", nil, body, &res); err != nil {
		return RestoreOut{}, err
	}
	return RestoreOut{
		Commit:   Commit{SHA: res.ID, ShortID: res.ShortID, Title: res.Title, WebURL: res.WebURL, Files: len(acts)},
		Template: tmplPath, Restored: in.Paths,
	}, nil
}
