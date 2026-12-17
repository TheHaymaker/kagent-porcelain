package library

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"

	"sigs.k8s.io/yaml"

	"github.com/thehaymaker/kagent-porcelain/server/internal/policy"
)

// Kind is a Library entry kind.
type Kind string

// The entry kinds: the five of requirement 29, and Workbench bots (P1.26).
const (
	KindAgent     Kind = "agent"
	KindSkill     Kind = "skill"
	KindMCPServer Kind = "mcp_server"
	KindWorkflow  Kind = "workflow"
	KindAppView   Kind = "app_view"
	// KindBot is a Workbench bot record (agents/bots/seeds' shape) that
	// other crews use or copy; it is never installed through GitOps.
	KindBot Kind = "bot"
)

// Kinds lists every entry kind.
var Kinds = []Kind{KindAgent, KindSkill, KindMCPServer, KindWorkflow, KindAppView, KindBot}

// Valid reports whether k is a known kind.
func (k Kind) Valid() bool { return slices.Contains(Kinds, k) }

// Scope says who an entry belongs to and who may see it.
type Scope string

// Scopes.
const (
	ScopePersonal     Scope = "personal"
	ScopeCrew         Scope = "crew"
	ScopeOrganisation Scope = "organisation"
)

// Valid reports whether s is a known scope.
func (s Scope) Valid() bool {
	return s == ScopePersonal || s == ScopeCrew || s == ScopeOrganisation
}

var (
	nameRE      = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	toolNameRE  = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`)
	semverRE    = regexp.MustCompile(`^(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)(-[0-9A-Za-z.-]+)?(\+[0-9A-Za-z.-]+)?$`)
	methodRE    = regexp.MustCompile(`^workbench\.v1\.[A-Z][A-Za-z]+Service/(Get|List)[A-Za-z]*$`)
	frontmatter = regexp.MustCompile(`(?s)\A---\r?\n(.*?)\r?\n---\r?\n`)
)

// AgentManifest is an agent entry: kagent references, a prompt and tool
// bindings. Installed as an Agent (and its AgentTemplate) in a crew namespace.
type AgentManifest struct {
	Description string `json:"description"`
	// TemplateRef names an existing AgentTemplate in the crew namespace. When
	// empty, the Library renders one from the fields below.
	TemplateRef    string `json:"templateRef,omitempty"`
	ModelConfigRef string `json:"modelConfigRef,omitempty"`
	HarnessRef     string `json:"harnessRef"`
	// SystemPrompt is the agent's prompt, inline.
	SystemPrompt     string        `json:"systemPrompt,omitempty"`
	Tools            []ToolBinding `json:"tools,omitempty"`
	EgressPolicyRefs []string      `json:"egressPolicyRefs,omitempty"`
	// Skills are OCI plugin sources (digest-pinned) and the skills to select.
	Skills []PluginRef `json:"skills,omitempty"`
}

// ToolBinding binds one RemoteMCPServer to an agent.
type ToolBinding struct {
	Server          string   `json:"server"`
	Tools           []string `json:"tools,omitempty"`
	RequireApproval bool     `json:"requireApproval,omitempty"`
}

// PluginRef is an Agent Plugins OCI source.
type PluginRef struct {
	OCI    string   `json:"oci"`
	Skills []string `json:"skills"`
}

// SkillManifest is a skill entry. Its files (SKILL.md and anything it
// refers to) travel in the version's files.
type SkillManifest struct {
	Description string `json:"description"`
}

// MCPServerManifest is an MCP server entry: a RemoteMCPServer, the egress it
// needs, and the tools it exposes with their policy classes.
type MCPServerManifest struct {
	Description string `json:"description"`
	URL         string `json:"url"`
	// Protocol is STREAMABLE_HTTP (default) or SSE.
	Protocol string `json:"protocol,omitempty"`
	// ActorJWTAudiences, when set, authenticate calls with a Substrate
	// actor JWT for these audiences.
	ActorJWTAudiences []string     `json:"actorJwtAudiences,omitempty"`
	Egress            []EgressNeed `json:"egress,omitempty"`
	Tools             []MCPTool    `json:"tools"`
}

// EgressNeed is one origin the server's callers need.
type EgressNeed struct {
	Origin string `json:"origin"`
	// SecretRef names a Secret in the crew namespace whose key is injected
	// as a header. Never the credential itself.
	SecretRef *SecretRef `json:"secretRef,omitempty"`
}

// SecretRef points at a credential the egress proxy injects.
type SecretRef struct {
	Name   string `json:"name"`
	Key    string `json:"key"`
	Header string `json:"header"`
	Prefix string `json:"prefix,omitempty"`
}

// MCPTool is one tool and its approval policy class.
type MCPTool struct {
	Name        string      `json:"name"`
	Description string      `json:"description,omitempty"`
	PolicyClass policy.Kind `json:"policyClass"`
}

// WorkflowManifest is a bot or conductor recipe. It has two forms.
//
// The linear form names one bot: a trigger, steps, verification and
// write-back. It is installed as a bot record and routing rules.
//
// The graph form (P6.1) has Nodes and Edges instead: sources, bots,
// connector tools, data queries, conditions, person approvals and outputs,
// joined by control flow. Graph reads either form as a graph, with the
// linear steps as a chain.
type WorkflowManifest struct {
	Description  string        `json:"description"`
	Bot          string        `json:"bot,omitempty"`
	Agent        string        `json:"agent,omitempty"`
	Trigger      *Trigger      `json:"trigger,omitempty"`
	Steps        []Step        `json:"steps,omitempty"`
	Verification *Verification `json:"verification,omitempty"`
	WriteBack    *WriteBack    `json:"writeBack,omitempty"`
	Heartbeat    *Heartbeat    `json:"heartbeat,omitempty"`
	Routing      []RoutingRule `json:"routing,omitempty"`
	// Nodes and Edges are the graph form. See workflow.go.
	Nodes []WorkflowNode `json:"nodes,omitempty"`
	Edges []WorkflowEdge `json:"edges,omitempty"`
}

// Trigger says what starts the workflow.
type Trigger struct {
	// Source is gitlab, jira, alert, teams, schedule or manual.
	Source string `json:"source"`
	// Events narrows the source, e.g. pipeline_failed, merge_request_opened.
	Events []string `json:"events,omitempty"`
	// Schedule is a cron expression, for source schedule.
	Schedule string `json:"schedule,omitempty"`
}

// Step is one step of the recipe.
type Step struct {
	Name        string `json:"name"`
	Instruction string `json:"instruction"`
	// Agent runs the step; empty means the workflow's agent.
	Agent string `json:"agent,omitempty"`
}

// Verification is the independent check a task must pass to count as done.
type Verification struct {
	// Kind is checks, reviewer, verifier or none.
	Kind string `json:"kind"`
	// Detail names the checks or reviewer.
	Detail string `json:"detail,omitempty"`
}

// WriteBack is where results go.
type WriteBack struct {
	// Target is merge_request_note, jira_comment, teams_reply or none.
	Target string `json:"target"`
}

// Heartbeat is a code-first change check (ADR 0010).
type Heartbeat struct {
	Interval string `json:"interval"`
}

// RoutingRule maps a label, component, pipeline or alert name to the bot.
type RoutingRule struct {
	Match map[string]string `json:"match"`
}

// AppViewManifest is an app view (requirement 30): a tab with declared data
// sources, required roles and a renderer. ADR 0003's trust rule holds: a view
// displays authority but never holds it, so its data sources are reads, and
// approvals or promotions it shows are fetched and decided by the server.
type AppViewManifest struct {
	Title         string       `json:"title"`
	Description   string       `json:"description,omitempty"`
	DataSources   []DataSource `json:"dataSources"`
	RequiredRoles []string     `json:"requiredRoles,omitempty"`
	Renderer      Renderer     `json:"renderer"`
}

// DataSource is a Workbench API read or an MCP tool called through the server.
type DataSource struct {
	Name string `json:"name"`
	// Kind is workbench_api or mcp_tool.
	Kind string `json:"kind"`
	// Method is a read method, e.g. workbench.v1.AppService/ListApps.
	Method string `json:"method,omitempty"`
	// Server and Tool name an MCP tool, called by the server on the viewer's
	// behalf; the view never holds a token for it.
	Server string         `json:"server,omitempty"`
	Tool   string         `json:"tool,omitempty"`
	Args   map[string]any `json:"args,omitempty"`
}

// Renderer is declarative (the default) or micro_frontend.
type Renderer struct {
	Kind string `json:"kind"`
	// Layout is A2UI components (catalogue shape: id, component, ...), for
	// declarative views. Bindings refer to data sources by name.
	Layout []map[string]any `json:"layout,omitempty"`
	// MicroFrontend is the web-only sandboxed iframe.
	MicroFrontend *MicroFrontend `json:"microFrontend,omitempty"`
}

// MicroFrontend is a web-only view on its own origin with a strict CSP; its
// postMessage bridge may call only AllowedAPIs, each a declared data source.
type MicroFrontend struct {
	Origin      string   `json:"origin"`
	Entry       string   `json:"entry"`
	CSP         string   `json:"csp"`
	AllowedAPIs []string `json:"allowedApis"`
}

// Roles an app view may require.
var viewRoles = []string{"requester", "approver", "platform", "auditor"}

// ManifestRules are deployment-specific inputs to validation.
type ManifestRules struct {
	// Components is the A2UI catalogue; empty skips the component check.
	Components []string
	// ForbiddenOrigins are origins a micro-frontend may not use (Workbench's
	// own): a view must not share the origin that holds the person's token.
	ForbiddenOrigins []string
	// Bot checks a bot entry's manifest, a bot definition, and returns it
	// in canonical form; the bot package's rules (bot.LibraryManifest).
	// Without it bot versions are refused.
	Bot func(raw []byte) (json.RawMessage, error)
}

// decodeStrict parses JSON, refusing unknown fields, so a typo is an error
// rather than a silently dropped setting.
func decodeStrict(raw []byte, v any) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return fmt.Errorf("%w: manifest: %v", ErrInvalid, err)
	}
	return nil
}

// ValidateManifest checks a version's manifest and files for its kind and
// returns the manifest in canonical form.
func ValidateManifest(kind Kind, name string, raw []byte, files map[string]string, rules ManifestRules) (json.RawMessage, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		raw = []byte(`{}`)
	}
	if err := validateFiles(files); err != nil {
		return nil, err
	}
	var v any
	var err error
	switch kind {
	case KindAgent:
		var m AgentManifest
		if err = decodeStrict(raw, &m); err == nil {
			err = m.validate()
		}
		v = m
	case KindSkill:
		var m SkillManifest
		if err = decodeStrict(raw, &m); err == nil {
			err = validateSkill(name, &m, files)
		}
		v = m
	case KindMCPServer:
		var m MCPServerManifest
		if err = decodeStrict(raw, &m); err == nil {
			err = m.validate()
		}
		v = m
	case KindWorkflow:
		var m WorkflowManifest
		if err = decodeStrict(raw, &m); err == nil {
			err = m.validate()
		}
		v = m
	case KindAppView:
		var m AppViewManifest
		if err = decodeStrict(raw, &m); err == nil {
			err = m.validate(rules)
		}
		v = m
	case KindBot:
		if rules.Bot == nil {
			return nil, fmt.Errorf("%w: this server does not take bot versions", ErrInvalid)
		}
		if len(files) > 0 {
			return nil, fmt.Errorf("%w: a bot version is its definition only, with no files", ErrInvalid)
		}
		out, err := rules.Bot(raw)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrInvalid, err)
		}
		return out, nil
	default:
		return nil, fmt.Errorf("%w: unknown kind %q", ErrInvalid, kind)
	}
	if err != nil {
		return nil, err
	}
	out, err := json.Marshal(v)
	return out, err
}

func invalid(f string, a ...any) error {
	return fmt.Errorf("%w: "+f, append([]any{ErrInvalid}, a...)...)
}

const (
	maxFiles     = 64
	maxFileBytes = 256 << 10
	maxAllBytes  = 1 << 20
)

func validateFiles(files map[string]string) error {
	if len(files) > maxFiles {
		return invalid("at most %d files", maxFiles)
	}
	total := 0
	for p, c := range files {
		clean := path.Clean(p)
		if p == "" || clean != p || path.IsAbs(p) || strings.HasPrefix(p, "../") || p == ".." || strings.Contains(p, "\\") {
			return invalid("file path %q must be relative and clean", p)
		}
		if len(c) > maxFileBytes {
			return invalid("file %s is larger than %d KiB", p, maxFileBytes>>10)
		}
		total += len(c)
	}
	if total > maxAllBytes {
		return invalid("files total more than %d MiB", maxAllBytes>>20)
	}
	return nil
}

func isDNSName(s string) bool { return nameRE.MatchString(s) }

func (m *AgentManifest) validate() error {
	if strings.TrimSpace(m.Description) == "" {
		return invalid("agent: description is required")
	}
	if !isDNSName(m.HarnessRef) {
		return invalid("agent: harnessRef must name a Harness")
	}
	if m.TemplateRef != "" {
		if !isDNSName(m.TemplateRef) {
			return invalid("agent: templateRef must name an AgentTemplate")
		}
		if m.SystemPrompt != "" || len(m.Tools) > 0 || len(m.Skills) > 0 || m.ModelConfigRef != "" {
			return invalid("agent: give either templateRef or the template's fields (prompt, model, tools, skills), not both")
		}
	} else {
		if strings.TrimSpace(m.SystemPrompt) == "" {
			return invalid("agent: systemPrompt is required without templateRef")
		}
		if !isDNSName(m.ModelConfigRef) {
			return invalid("agent: modelConfigRef must name a ModelConfig")
		}
	}
	seen := map[string]bool{}
	for _, t := range m.Tools {
		if !isDNSName(t.Server) {
			return invalid("agent: tool binding server %q must name a RemoteMCPServer", t.Server)
		}
		if seen[t.Server] {
			return invalid("agent: server %s is bound twice", t.Server)
		}
		seen[t.Server] = true
		for _, n := range t.Tools {
			if !toolNameRE.MatchString(n) {
				return invalid("agent: bad tool name %q", n)
			}
		}
	}
	for _, e := range m.EgressPolicyRefs {
		if !isDNSName(e) {
			return invalid("agent: egressPolicyRefs entry %q must name an EgressPolicy", e)
		}
	}
	for _, p := range m.Skills {
		if !digestPinned(p.OCI) {
			return invalid("agent: skill source %q must be pinned by digest (…@sha256:…)", p.OCI)
		}
		if len(p.Skills) == 0 {
			return invalid("agent: select the skills to use from %s", p.OCI)
		}
	}
	return nil
}

func digestPinned(ref string) bool {
	i := strings.LastIndex(ref, "@sha256:")
	return i > 0 && len(ref)-i-len("@sha256:") == 64
}

// validateSkill checks the SKILL.md bundle: it must exist and its front
// matter must name the skill and describe when to use it.
func validateSkill(name string, m *SkillManifest, files map[string]string) error {
	body, ok := files["SKILL.md"]
	if !ok {
		return invalid("skill: SKILL.md is required")
	}
	fm := frontmatter.FindStringSubmatch(body)
	if fm == nil {
		return invalid("skill: SKILL.md must start with front matter (--- name, description ---)")
	}
	var meta struct {
		Name        string `json:"name"`
		Description string `json:"description"`
	}
	if err := yaml.Unmarshal([]byte(fm[1]), &meta); err != nil {
		return invalid("skill: SKILL.md front matter: %v", err)
	}
	if meta.Name != name {
		return invalid("skill: SKILL.md names %q but the entry is %q", meta.Name, name)
	}
	if strings.TrimSpace(meta.Description) == "" {
		return invalid("skill: SKILL.md needs a description")
	}
	if m.Description == "" {
		m.Description = meta.Description
	}
	return nil
}

func (m *MCPServerManifest) validate() error {
	if strings.TrimSpace(m.Description) == "" {
		return invalid("mcp_server: description is required")
	}
	u, err := url.Parse(m.URL)
	if err != nil || u.Host == "" {
		return invalid("mcp_server: url must be absolute")
	}
	// Plain HTTP only inside the cluster.
	if u.Scheme != "https" && !(u.Scheme == "http" && strings.HasSuffix(u.Hostname(), ".svc.cluster.local")) {
		return invalid("mcp_server: url must be https, or http to a .svc.cluster.local service")
	}
	switch m.Protocol {
	case "":
		m.Protocol = "STREAMABLE_HTTP"
	case "STREAMABLE_HTTP", "SSE":
	default:
		return invalid("mcp_server: protocol must be STREAMABLE_HTTP or SSE")
	}
	for _, a := range m.ActorJWTAudiences {
		if !isDNSName(a) {
			return invalid("mcp_server: bad actor JWT audience %q", a)
		}
	}
	for _, e := range m.Egress {
		o, err := url.Parse(e.Origin)
		if err != nil || o.Scheme != "https" || o.Host == "" || (o.Path != "" && o.Path != "/") || o.RawQuery != "" {
			return invalid("mcp_server: egress origin %q must be https://host[:port]", e.Origin)
		}
		if s := e.SecretRef; s != nil && (!isDNSName(s.Name) || s.Key == "" || s.Header == "") {
			return invalid("mcp_server: egress %s: secretRef needs name, key and header", e.Origin)
		}
	}
	if len(m.Tools) == 0 {
		return invalid("mcp_server: list the tools it exposes")
	}
	seen := map[string]bool{}
	for i, t := range m.Tools {
		if !toolNameRE.MatchString(t.Name) || seen[t.Name] {
			return invalid("mcp_server: tool %q is missing, malformed or listed twice", t.Name)
		}
		seen[t.Name] = true
		if t.PolicyClass == "" {
			m.Tools[i].PolicyClass = policy.Ordinary
		} else if !t.PolicyClass.Valid() || t.PolicyClass.Direct() {
			return invalid("mcp_server: tool %s: policy class %q is not a tool-call kind", t.Name, t.PolicyClass)
		}
	}
	return nil
}

var (
	triggerSources   = []string{"gitlab", "jira", "alert", "teams", "schedule", "manual"}
	verificationKind = []string{"checks", "reviewer", "verifier", "none"}
	writeBackTargets = []string{"merge_request_note", "jira_comment", "teams_reply", "none"}
)

func (m *WorkflowManifest) validate() error {
	if strings.TrimSpace(m.Description) == "" {
		return invalid("workflow: description is required")
	}
	if m.IsGraph() {
		if p := m.graphProblems(); len(p) > 0 {
			return invalid("workflow: %s", p[0].Message)
		}
		return nil
	}
	if !isDNSName(m.Bot) || !isDNSName(m.Agent) {
		return invalid("workflow: bot and agent must be names")
	}
	if m.Trigger == nil {
		m.Trigger = &Trigger{}
	}
	if m.Verification == nil {
		m.Verification = &Verification{}
	}
	if m.WriteBack == nil {
		m.WriteBack = &WriteBack{}
	}
	if err := m.Trigger.validate(); err != nil {
		return invalid("workflow: %v", err)
	}
	if len(m.Steps) == 0 {
		return invalid("workflow: at least one step is required")
	}
	for _, s := range m.Steps {
		if strings.TrimSpace(s.Name) == "" || strings.TrimSpace(s.Instruction) == "" {
			return invalid("workflow: every step needs a name and an instruction")
		}
		if s.Agent != "" && !isDNSName(s.Agent) {
			return invalid("workflow: step %s: bad agent %q", s.Name, s.Agent)
		}
	}
	if !slices.Contains(verificationKind, m.Verification.Kind) {
		return invalid("workflow: verification.kind must be one of %s", strings.Join(verificationKind, ", "))
	}
	if !slices.Contains(writeBackTargets, m.WriteBack.Target) {
		return invalid("workflow: writeBack.target must be one of %s", strings.Join(writeBackTargets, ", "))
	}
	for _, r := range m.Routing {
		if err := validateMatch(r.Match); err != nil {
			return invalid("workflow: %v", err)
		}
	}
	return nil
}

// validate checks a trigger. The error is words for a person, without the
// ErrInvalid wrapper, so callers can say where it is.
func (t *Trigger) validate() error {
	if !slices.Contains(triggerSources, t.Source) {
		return fmt.Errorf("trigger.source must be one of %s", strings.Join(triggerSources, ", "))
	}
	if (t.Source == "schedule") != (t.Schedule != "") {
		return errors.New("a schedule trigger needs trigger.schedule, and only a schedule trigger has one")
	}
	if t.Schedule != "" && len(strings.Fields(t.Schedule)) != 5 {
		return errors.New("trigger.schedule must be a five-field cron expression")
	}
	return nil
}

var matchKeys = []string{"label", "component", "pipeline", "alert", "project", "channel"}

func validateMatch(match map[string]string) error {
	if len(match) == 0 {
		return errors.New("a routing rule must match something")
	}
	for k := range match {
		if !slices.Contains(matchKeys, k) {
			return fmt.Errorf("routing rules match label, component, pipeline, alert, project or channel, not %q", k)
		}
	}
	return nil
}

func (m *AppViewManifest) validate(rules ManifestRules) error {
	if strings.TrimSpace(m.Title) == "" {
		return invalid("app_view: title is required")
	}
	for _, r := range m.RequiredRoles {
		if !slices.Contains(viewRoles, r) {
			return invalid("app_view: unknown role %q", r)
		}
	}
	sources := map[string]bool{}
	for _, d := range m.DataSources {
		if !isDNSName(d.Name) || sources[d.Name] {
			return invalid("app_view: data source name %q is missing, malformed or repeated", d.Name)
		}
		sources[d.Name] = true
		switch d.Kind {
		case "workbench_api":
			// A view displays authority but never holds it: reads only.
			if !methodRE.MatchString(d.Method) {
				return invalid("app_view: data source %s: method must be a workbench.v1 Get or List method", d.Name)
			}
		case "mcp_tool":
			if !isDNSName(d.Server) || !toolNameRE.MatchString(d.Tool) {
				return invalid("app_view: data source %s: name the MCP server and tool", d.Name)
			}
			if k := policy.Default("x").Classify(d.Tool, d.Args); k != policy.Ordinary {
				return invalid("app_view: data source %s: %s is a %s tool; views only read", d.Name, d.Tool, k)
			}
		default:
			return invalid("app_view: data source %s: kind must be workbench_api or mcp_tool", d.Name)
		}
	}
	switch m.Renderer.Kind {
	case "", "declarative":
		m.Renderer.Kind = "declarative"
		if m.Renderer.MicroFrontend != nil {
			return invalid("app_view: a declarative view has no microFrontend")
		}
		return validateLayout(m.Renderer.Layout, rules.Components)
	case "micro_frontend":
		if len(m.Renderer.Layout) > 0 {
			return invalid("app_view: a micro-frontend has no layout")
		}
		return validateMicroFrontend(m.Renderer.MicroFrontend, sources, rules.ForbiddenOrigins)
	}
	return invalid("app_view: renderer.kind must be declarative or micro_frontend")
}

func validateLayout(layout []map[string]any, catalogue []string) error {
	if len(layout) == 0 {
		return invalid("app_view: a declarative view needs a layout")
	}
	ids := map[string]bool{}
	for _, c := range layout {
		id, _ := c["id"].(string)
		comp, _ := c["component"].(string)
		if id == "" || comp == "" || ids[id] {
			return invalid("app_view: every layout component needs a unique id and a component")
		}
		ids[id] = true
		if len(catalogue) > 0 && !slices.Contains(catalogue, comp) {
			return invalid("app_view: component %q is not in the A2UI catalogue", comp)
		}
		// An ApprovalCard carries only an approval ID; clients fetch the
		// approval and caller_may_decide from the server (ADR 0003).
		if comp == "ApprovalCard" {
			for k := range c {
				if k != "id" && k != "component" && k != "approvalId" {
					return invalid("app_view: an ApprovalCard carries only approvalId")
				}
			}
		}
	}
	if !ids["root"] {
		return invalid("app_view: one layout component must have id \"root\"")
	}
	return nil
}

func validateMicroFrontend(mf *MicroFrontend, sources map[string]bool, forbidden []string) error {
	if mf == nil {
		return invalid("app_view: a micro_frontend renderer needs microFrontend")
	}
	o, err := url.Parse(mf.Origin)
	if err != nil || o.Scheme != "https" || o.Host == "" || (o.Path != "" && o.Path != "/") {
		return invalid("app_view: microFrontend.origin must be https://host")
	}
	for _, f := range forbidden {
		if fo, err := url.Parse(f); err == nil && strings.EqualFold(fo.Host, o.Host) {
			return invalid("app_view: a micro-frontend must have its own origin, not Workbench's")
		}
	}
	if !strings.HasPrefix(mf.Entry, "/") {
		return invalid("app_view: microFrontend.entry must be a path on its origin")
	}
	csp := strings.ToLower(mf.CSP)
	if !strings.Contains(csp, "default-src") {
		return invalid("app_view: the CSP must set default-src")
	}
	for _, bad := range []string{"'unsafe-eval'", "'unsafe-inline'", " * ", "*;", " data:", " http:"} {
		if strings.Contains(" "+csp+" ", bad) {
			return invalid("app_view: the CSP must not allow %s", strings.TrimSpace(bad))
		}
	}
	for _, a := range mf.AllowedAPIs {
		if !sources[a] {
			return invalid("app_view: allowed API %q is not a declared data source", a)
		}
	}
	return nil
}
