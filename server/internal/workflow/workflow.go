// Package workflow publishes and runs a crew's workflow graphs (P6.2).
//
// A workflow is a graph a crew drew (the Library workflow manifest's graph
// form, P6.1). Saving keeps a draft. Publishing asks for a workflow_publish
// approval, which the crew's approval reviewer looks at first (P3.10); once
// it is approved the workflow is compiled to what Workbench already runs:
// a routing rule (proposed as a merge request to the repository's
// .workbench/routing.yaml), tool grants on the bots that carry out its
// steps, and a goal template whose tasks follow the edges. Nothing here
// runs a step: each run is a goal in the work ledger.
//
// Publishing records exactly what it added, so unpublishing (or a
// maintainer reversing the approval) takes away that and nothing else.
package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/thehaymaker/kagent-porcelain/server/internal/approval"
	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/bot"
	"github.com/thehaymaker/kagent-porcelain/server/internal/hitl"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/ingest"
	"github.com/thehaymaker/kagent-porcelain/server/internal/integration"
	"github.com/thehaymaker/kagent-porcelain/server/internal/ledger"
	"github.com/thehaymaker/kagent-porcelain/server/internal/library"
	"github.com/thehaymaker/kagent-porcelain/server/internal/policy"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// Errors, shared with the Library so the API maps them the same way.
var (
	ErrInvalid    = library.ErrInvalid
	ErrPermission = library.ErrPermission
	ErrNotFound   = store.ErrNotFound
	ErrConflict   = store.ErrConflict
)

// Audit event types.
const (
	AuditSaved       = "workflow.saved"
	AuditSubmitted   = "workflow.submitted"
	AuditPublished   = "workflow.published"
	AuditUnpublished = "workflow.unpublished"
	AuditDeleted     = "workflow.deleted"
	AuditRunStarted  = "workflow.run_started"
	AuditSignedOff   = "workflow.step_signed_off"
	AuditStepStopped = "workflow.step_stopped"
	AuditStepRetried = "workflow.step_retried"
)

// ToolPublish is the call an approval of a workflow shows.
const ToolPublish = "workflow_publish"

// Checker validates a workflow for a crew. *library.Service implements it.
type Checker interface {
	CheckWorkflowForCrew(ctx context.Context, crewID string, raw []byte) (library.WorkflowCheck, error)
}

// Approvals opens the reviewed approval. *approval.Service implements it.
type Approvals interface {
	RequestReview(ctx context.Context, r approval.ReviewRequest) (store.Approval, error)
}

// Bots changes a bot's grants. *bot.Service implements it.
type Bots interface {
	Update(ctx context.Context, p bot.Person, id string, version int, c bot.Change) (store.Bot, error)
}

// Routing proposes routing rule changes in a crew's linked repository.
// *integration.Service implements it.
type Routing interface {
	ProposeWorkflowRule(ctx context.Context, crewID string, rule ingest.Rule, why string) (integration.RuleProposal, error)
	ProposeWorkflowRuleRemoval(ctx context.Context, integrationID, ruleName, why string) (integration.RuleProposal, error)
}

// Goals runs goals. *ledger.Conductor implements it.
type Goals interface {
	CreateGoal(ctx context.Context, a ledger.Actor, spec ledger.GoalSpec) (store.WorkGoal, []store.WorkTask, error)
	RecordVerification(ctx context.Context, a ledger.Actor, taskID string, check store.Check) (store.WorkTask, error)
	CancelTask(ctx context.Context, a ledger.Actor, taskID, reason string) (store.WorkTask, error)
	RetryTask(ctx context.Context, a ledger.Actor, taskID string) (store.WorkTask, error)
}

// Service is the workflow component.
type Service struct {
	Store     *store.Store
	Checker   Checker
	Approvals Approvals
	Bots      Bots
	Goals     Goals
	// Routing, when set, proposes a published workflow's routing rule in
	// the crew's linked repository. Without it (or without a repository)
	// the rule is kept for a platform engineer to add to the central rules.
	Routing Routing
	// Role says what a person is in a crew: "", "member" or "maintainer".
	Role func(ctx context.Context, personID string, groups []string, crewID string) (string, error)
	// IsPlatform reports whether directory groups make someone a platform
	// engineer.
	IsPlatform func(groups []string) bool
	Audit      audit.Recorder
	// Next takes routed work that is not a published workflow's.
	Next ingest.BotStarter
	Log  *slog.Logger
	now  func() time.Time
}

func (s *Service) log() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.Default()
}

func (s *Service) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

func (s *Service) record(ctx context.Context, e store.AuditEvent) {
	if s.Audit != nil {
		s.Audit.Record(ctx, e)
	}
}

func invalid(f string, a ...any) error { return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(f, a...)) }
func denied(f string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrPermission, fmt.Sprintf(f, a...))
}

func (s *Service) platform(c identity.Caller) bool {
	return s.IsPlatform != nil && s.IsPlatform(c.Groups)
}

// role is the caller's role in a crew; a platform engineer counts as a
// maintainer of every crew.
func (s *Service) role(ctx context.Context, c identity.Caller, crewID string) (string, error) {
	if s.platform(c) {
		return store.CrewRoleMaint, nil
	}
	if s.Role == nil || c.ID == "" {
		return "", nil
	}
	return s.Role(ctx, c.ID, c.Groups, crewID)
}

// member refuses anyone outside the crew as if the crew were not there.
func (s *Service) member(ctx context.Context, c identity.Caller, crewID string) (string, error) {
	r, err := s.role(ctx, c, crewID)
	if err != nil {
		return "", err
	}
	if r == "" {
		return "", ErrNotFound
	}
	return r, nil
}

var nameRE = regexp.MustCompile(`^[a-z][a-z0-9-]{1,38}[a-z0-9]$`)

// Applied is what publishing a workflow added.
type Applied struct {
	Grants []AppliedGrant `json:"grants,omitempty"`
	Route  *AppliedRoute  `json:"route,omitempty"`
}

// AppliedGrant is tools publishing granted a bot.
type AppliedGrant struct {
	BotID  string `json:"botId"`
	Bot    string `json:"bot"`
	Server string `json:"server"`
	// Tools are the tools added; tools the bot already had are not here.
	Tools []string `json:"tools"`
	// AddedServer says the bot had no grant for the server before.
	AddedServer bool `json:"addedServer,omitempty"`
}

// Where a workflow's routing rule lives.
const (
	// RouteRepository: proposed as a merge request to the linked
	// repository's routing file.
	RouteRepository = "repository"
	// RouteCentral: there is no repository for it; a platform engineer
	// adds it to the central rules.
	RouteCentral = "central"
)

// AppliedRoute is the routing rule publishing proposed.
type AppliedRoute struct {
	Rule   ingest.Rule `json:"rule"`
	Target string      `json:"target"`
	// YAML is the rule as it is written in a rules file.
	YAML          string `json:"yaml"`
	IntegrationID string `json:"integrationId,omitempty"`
	Project       string `json:"project,omitempty"`
	// URL is the merge request adding the rule; empty when the file
	// already had it. RemovalURL is the merge request taking it out again.
	URL        string `json:"url,omitempty"`
	RemovalURL string `json:"removalUrl,omitempty"`
	// Problem says why the rule could not be proposed.
	Problem string `json:"problem,omitempty"`
}

// Workflow is a workflow as its crew sees it.
type Workflow struct {
	store.Workflow
	Applied Applied
	// Changed says the draft differs from what was sent for review or is
	// published.
	Changed bool
}

func view(w store.Workflow) Workflow {
	out := Workflow{Workflow: w}
	_ = json.Unmarshal(w.Applied, &out.Applied)
	out.Changed = len(w.Published) > 0 && !sameJSON(w.Manifest, w.Published)
	return out
}

func sameJSON(a, b []byte) bool {
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return false
	}
	ja, _ := json.Marshal(x)
	jb, _ := json.Marshal(y)
	return string(ja) == string(jb)
}

// Save is a draft to keep.
type Save struct {
	// ID is the workflow to change; empty makes a new one in CrewID called
	// Name.
	ID      string
	CrewID  string
	Name    string
	Version int
	// Manifest is the workflow manifest in graph form, as JSON.
	Manifest []byte
}

// SaveDraft keeps a draft. Any member of the crew may; the draft need not
// be valid yet, only readable, so half a drawing can be saved. Saving never
// changes what is published.
func (s *Service) SaveDraft(ctx context.Context, c identity.Caller, in Save) (Workflow, error) {
	var m library.WorkflowManifest
	d := json.NewDecoder(strings.NewReader(string(in.Manifest)))
	d.DisallowUnknownFields()
	if err := d.Decode(&m); err != nil {
		return Workflow{}, invalid("the workflow could not be read: %v", err)
	}
	if len(m.Nodes) > library.MaxWorkflowNodes || len(m.Edges) > library.MaxWorkflowEdges {
		return Workflow{}, invalid("a workflow has at most %d nodes and %d edges; split this one", library.MaxWorkflowNodes, library.MaxWorkflowEdges)
	}
	if !m.IsGraph() && (m.Bot != "" || len(m.Steps) > 0) {
		return Workflow{}, invalid("a crew's workflow is drawn as nodes and edges; the linear form is published to the Library instead")
	}
	canonical, err := json.Marshal(m)
	if err != nil {
		return Workflow{}, err
	}
	if in.ID == "" {
		if _, err := s.member(ctx, c, in.CrewID); err != nil {
			return Workflow{}, err
		}
		if !nameRE.MatchString(in.Name) {
			return Workflow{}, invalid("name the workflow in lower-case letters, digits and hyphens, 3 to 40 characters, starting with a letter")
		}
		w, err := s.Store.CreateWorkflow(ctx, store.Workflow{CrewID: in.CrewID, Name: in.Name, Description: m.Description, Manifest: canonical, CreatedBy: c.ID})
		if errors.Is(err, store.ErrConflict) {
			return Workflow{}, fmt.Errorf("%w: the crew already has a workflow called %s", ErrConflict, in.Name)
		}
		if err != nil {
			return Workflow{}, err
		}
		s.record(ctx, store.AuditEvent{Type: AuditSaved, ActorID: c.ID, Surface: c.Surface, Summary: fmt.Sprintf("Started the workflow %s", w.Name),
			Detail: map[string]any{"workflow": w.ID, "crew": w.CrewID}})
		return view(w), nil
	}
	w, err := s.Store.GetWorkflow(ctx, in.ID)
	if err != nil {
		return Workflow{}, err
	}
	if _, err := s.member(ctx, c, w.CrewID); err != nil {
		return Workflow{}, err
	}
	w, err = s.Store.SaveWorkflowDraft(ctx, w.ID, in.Version, m.Description, canonical, c.ID)
	if errors.Is(err, store.ErrConflict) {
		return Workflow{}, fmt.Errorf("%w: someone else saved this workflow since you opened it; reload and try again", ErrConflict)
	}
	if err != nil {
		return Workflow{}, err
	}
	s.record(ctx, store.AuditEvent{Type: AuditSaved, ActorID: c.ID, Surface: c.Surface, Summary: fmt.Sprintf("Saved a draft of the workflow %s", w.Name),
		Detail: map[string]any{"workflow": w.ID, "crew": w.CrewID, "version": w.Version}})
	return view(w), nil
}

// Get returns a workflow to a member of its crew.
func (s *Service) Get(ctx context.Context, c identity.Caller, id string) (Workflow, error) {
	w, err := s.Store.GetWorkflow(ctx, id)
	if err != nil {
		return Workflow{}, err
	}
	if _, err := s.member(ctx, c, w.CrewID); err != nil {
		return Workflow{}, err
	}
	return view(s.settle(ctx, w)), nil
}

// List lists a crew's workflows for a member.
func (s *Service) List(ctx context.Context, c identity.Caller, crewID string) ([]Workflow, error) {
	if _, err := s.member(ctx, c, crewID); err != nil {
		return nil, err
	}
	list, err := s.Store.ListWorkflows(ctx, crewID, "")
	if err != nil {
		return nil, err
	}
	out := make([]Workflow, len(list))
	for i, w := range list {
		out[i] = view(s.settle(ctx, w))
	}
	return out, nil
}

// Delete removes a draft that is not published or in review.
func (s *Service) Delete(ctx context.Context, c identity.Caller, id string) error {
	w, err := s.Store.GetWorkflow(ctx, id)
	if err != nil {
		return err
	}
	if _, err := s.member(ctx, c, w.CrewID); err != nil {
		return err
	}
	if err := s.Store.DeleteWorkflow(ctx, id); errors.Is(err, store.ErrConflict) {
		return fmt.Errorf("%w: unpublish the workflow before deleting it", ErrConflict)
	} else if err != nil {
		return err
	}
	s.record(ctx, store.AuditEvent{Type: AuditDeleted, ActorID: c.ID, Surface: c.Surface, Summary: fmt.Sprintf("Deleted the workflow %s", w.Name),
		Detail: map[string]any{"workflow": w.ID, "crew": w.CrewID}})
	return nil
}

// settle brings a workflow in review up to date with its approval, which
// tells nobody when it is refused: a refused one goes back to a draft with
// the reason, and an approved one whose publishing failed is tried again.
func (s *Service) settle(ctx context.Context, w store.Workflow) store.Workflow {
	if w.Status != store.WorkflowInReview || w.ApprovalID == "" {
		return w
	}
	a, err := s.Store.GetApproval(ctx, w.ApprovalID)
	if err != nil {
		return w
	}
	switch {
	case a.State == store.ApprovalApproved && a.Reversal == nil:
		if err := s.ApplyApproved(ctx, a); err != nil {
			s.log().WarnContext(ctx, "publish an approved workflow", "workflow", w.ID, "error", err)
		}
	case a.State == store.ApprovalRejected || a.State == store.ApprovalSuperseded || a.Reversal != nil:
		note := "The request to publish was not approved."
		if a.Reason != "" {
			note += " " + a.Reason
		}
		if _, err := s.Store.TransitionWorkflow(ctx, store.WorkflowTransition{ID: w.ID, From: []string{store.WorkflowInReview}, To: store.WorkflowDraft,
			ClearPublished: true, ReviewNote: &note}); err != nil && !errors.Is(err, store.ErrConflict) {
			s.log().WarnContext(ctx, "return a refused workflow to draft", "workflow", w.ID, "error", err)
		}
	default:
		return w
	}
	if fresh, err := s.Store.GetWorkflow(ctx, w.ID); err == nil {
		return fresh
	}
	return w
}

// compile checks a manifest for the crew and compiles it, refusing one
// with errors.
func (s *Service) compile(ctx context.Context, w store.Workflow, raw []byte) (library.WorkflowCheck, library.CompiledWorkflow, error) {
	check, err := s.Checker.CheckWorkflowForCrew(ctx, w.CrewID, raw)
	if err != nil {
		return check, library.CompiledWorkflow{}, err
	}
	if !check.Valid() {
		return check, library.CompiledWorkflow{}, invalid("%s", check.FirstError())
	}
	var m library.WorkflowManifest
	if err := json.Unmarshal(check.Manifest, &m); err != nil {
		return check, library.CompiledWorkflow{}, err
	}
	compiled, err := library.CompileWorkflow(w.Name, m)
	return check, compiled, err
}

// Publish asks for a workflow's draft to be published. The request goes
// to the crew's approval reviewer first; the workflow runs only once it is
// approved. Publishing a workflow that is already published as drawn, or
// already in review, changes nothing.
func (s *Service) Publish(ctx context.Context, c identity.Caller, id string) (Workflow, error) {
	w, err := s.Store.GetWorkflow(ctx, id)
	if err != nil {
		return Workflow{}, err
	}
	if _, err := s.member(ctx, c, w.CrewID); err != nil {
		return Workflow{}, err
	}
	w = s.settle(ctx, w)
	switch w.Status {
	case store.WorkflowInReview:
		return view(w), nil
	case store.WorkflowPublished:
		if sameJSON(w.Manifest, w.Published) {
			return view(w), nil
		}
		return Workflow{}, fmt.Errorf("%w: %s is published as it was drawn before. Unpublish it, then publish the new drawing", ErrConflict, w.Name)
	}
	check, compiled, err := s.compile(ctx, w, w.Manifest)
	if err != nil {
		return Workflow{}, err
	}
	bots, err := s.crewBots(ctx, w.CrewID)
	if err != nil {
		return Workflow{}, err
	}
	if _, err := grantPlan(bots, compiled.Grants); err != nil {
		return Workflow{}, err
	}
	first := bots[compiled.Tasks[0].Bot]
	// Marked in review before the approval opens, so an approval decided
	// at once finds the workflow waiting for it.
	empty, by := "", c.ID
	w, err = s.Store.TransitionWorkflow(ctx, store.WorkflowTransition{ID: w.ID, From: []string{store.WorkflowDraft}, To: store.WorkflowInReview,
		Published: check.Manifest, ApprovalID: &empty, ReviewNote: &empty, SubmittedBy: &by, Applied: json.RawMessage(`{}`)})
	if err != nil {
		return Workflow{}, err
	}
	facts := policy.ReviewFacts{Declared: true, DataSources: compiled.DataSources}
	a, err := s.Approvals.RequestReview(ctx, approval.ReviewRequest{Kind: policy.WorkflowPublish, CrewID: w.CrewID, RequesterID: c.ID, ActorID: c.ID,
		Agent: first.AgentRef, Hint: fmt.Sprintf("Publish the workflow %s: %s", w.Name, w.Description), Facts: facts, Surface: c.Surface,
		Call: hitl.Tool{ID: ToolPublish, Name: ToolPublish, Args: map[string]any{"workflowId": w.ID, "workflow": w.Name, "version": w.Version,
			"steps": len(compiled.Tasks), "grants": compiled.Grants, "estimateMicros": check.Estimate.TypicalMicros}}})
	if err != nil && a.ID == "" {
		back := "The request to publish could not be opened: " + err.Error()
		_, _ = s.Store.TransitionWorkflow(ctx, store.WorkflowTransition{ID: w.ID, From: []string{store.WorkflowInReview}, To: store.WorkflowDraft,
			ClearPublished: true, ReviewNote: &back})
		return Workflow{}, err
	}
	// The approval may have been decided, and the workflow published,
	// inside RequestReview; only a workflow still waiting takes its ID.
	if _, terr := s.Store.TransitionWorkflow(ctx, store.WorkflowTransition{ID: w.ID, From: []string{store.WorkflowInReview}, To: store.WorkflowInReview,
		ApprovalID: &a.ID}); terr != nil && !errors.Is(terr, store.ErrConflict) {
		return Workflow{}, terr
	}
	s.record(ctx, store.AuditEvent{Type: AuditSubmitted, ActorID: c.ID, ApprovalID: a.ID, Surface: c.Surface,
		Summary: fmt.Sprintf("Asked to publish the workflow %s", w.Name), Detail: map[string]any{"workflow": w.ID, "crew": w.CrewID, "version": w.Version}})
	w, err = s.Store.GetWorkflow(ctx, w.ID)
	if err != nil {
		return Workflow{}, err
	}
	return view(s.settle(ctx, w)), nil
}

func (s *Service) crewBots(ctx context.Context, crewID string) (map[string]store.Bot, error) {
	list, err := s.Store.ListBots(ctx, store.BotFilter{CrewID: crewID}, store.Page{Size: 200})
	if err != nil {
		return nil, err
	}
	out := map[string]store.Bot{}
	for _, b := range list {
		if b.Status != store.BotRetired {
			out[b.Name] = b
		}
	}
	return out, nil
}

// grantPlan works out which tools each bot lacks. A step that names a
// server but no tool needs the bot to have some grant for it already,
// since there is no tool to add.
func grantPlan(bots map[string]store.Bot, want []library.CompiledGrant) ([]AppliedGrant, error) {
	var out []AppliedGrant
	for _, g := range want {
		b, ok := bots[g.Bot]
		if !ok {
			return nil, invalid("the crew has no bot called %q", g.Bot)
		}
		at := slices.IndexFunc(b.ToolGrants, func(t store.ToolGrant) bool { return t.Server == g.Server })
		if len(g.Tools) == 0 {
			if at < 0 {
				return nil, invalid("%s has no tools of %s, and the step that reads through it names none. Name the tool on the step, or grant the bot the server's tools on its page", b.Name, g.Server)
			}
			continue
		}
		add := AppliedGrant{BotID: b.ID, Bot: b.Name, Server: g.Server, AddedServer: at < 0}
		for _, t := range g.Tools {
			if at >= 0 && (slices.Contains(b.ToolGrants[at].Tools, t) || slices.Contains(b.ToolGrants[at].Tools, "*")) {
				continue
			}
			add.Tools = append(add.Tools, t)
		}
		if len(add.Tools) > 0 {
			out = append(out, add)
		}
	}
	return out, nil
}

// ApplyApproved implements approval.Applier for workflow_publish: it
// publishes the workflow the approval is for. It is safe to call again:
// what was already added is not added twice.
func (s *Service) ApplyApproved(ctx context.Context, a store.Approval) error {
	if a.Kind != policy.WorkflowPublish || a.State != store.ApprovalApproved || len(a.Calls) != 1 {
		return invalid("approval %s is not an approved workflow publish", a.ID)
	}
	id, _ := a.Calls[0].Args["workflowId"].(string)
	w, err := s.Store.GetWorkflow(ctx, id)
	if err != nil {
		return err
	}
	if w.Status != store.WorkflowInReview || (w.ApprovalID != "" && w.ApprovalID != a.ID) || w.SubmittedBy != a.RequesterID {
		// Withdrawn, already published, or sent again since: nothing to do.
		return nil
	}
	_, compiled, err := s.compile(ctx, w, w.Published)
	if err != nil {
		return s.publishFailed(ctx, w, a, err)
	}
	applied := view(w).Applied
	// Grants first, recording each as it lands so a failure part-way is
	// still undone exactly.
	bots, err := s.crewBots(ctx, w.CrewID)
	if err != nil {
		return err
	}
	plan, err := grantPlan(bots, compiled.Grants)
	if err != nil {
		return s.publishFailed(ctx, w, a, err)
	}
	actor := bot.Person{ID: a.DecidedByID, Surface: "workflow", Platform: true}
	for _, g := range plan {
		b := bots[g.Bot]
		grants := cloneGrants(b.ToolGrants)
		if at := slices.IndexFunc(grants, func(t store.ToolGrant) bool { return t.Server == g.Server }); at >= 0 {
			grants[at].Tools = append(grants[at].Tools, g.Tools...)
		} else {
			grants = append(grants, store.ToolGrant{Server: g.Server, Tools: slices.Clone(g.Tools)})
		}
		updated, err := s.Bots.Update(ctx, actor, b.ID, 0, bot.Change{ToolGrants: &grants})
		if err != nil {
			return s.publishFailed(ctx, w, a, fmt.Errorf("grant %s the tools of %s: %w", b.Name, g.Server, err))
		}
		bots[g.Bot] = updated
		applied.Grants = append(applied.Grants, g)
		if err := s.saveApplied(ctx, w.ID, applied); err != nil {
			return err
		}
	}
	if compiled.Route != nil && applied.Route == nil {
		applied.Route = s.proposeRoute(ctx, w, *compiled.Route)
		if err := s.saveApplied(ctx, w.ID, applied); err != nil {
			return err
		}
	}
	raw, err := json.Marshal(applied)
	if err != nil {
		return err
	}
	by, empty := a.DecidedByID, ""
	if _, err := s.Store.TransitionWorkflow(ctx, store.WorkflowTransition{ID: w.ID, From: []string{store.WorkflowInReview}, To: store.WorkflowPublished,
		ApprovalID: &a.ID, Applied: raw, PublishedBy: &by, ReviewNote: &empty}); err != nil {
		return err
	}
	s.record(ctx, store.AuditEvent{Type: AuditPublished, ActorID: a.DecidedByID, OnBehalfOfID: a.RequesterID, ApprovalID: a.ID,
		Summary: fmt.Sprintf("Published the workflow %s", w.Name), Detail: map[string]any{"workflow": w.ID, "crew": w.CrewID, "applied": applied}})
	return nil
}

// publishFailed undoes what a failed publish added and returns the
// workflow to a draft, with the reason for its makers.
func (s *Service) publishFailed(ctx context.Context, w store.Workflow, a store.Approval, cause error) error {
	if fresh, err := s.Store.GetWorkflow(ctx, w.ID); err == nil {
		w = fresh
	}
	left := s.unapply(ctx, w, view(w).Applied, bot.Person{ID: a.DecidedByID, Surface: "workflow", Platform: true})
	raw, _ := json.Marshal(left)
	note := "It was approved, but could not be published: " + strings.TrimPrefix(cause.Error(), ErrInvalid.Error()+": ")
	if _, err := s.Store.TransitionWorkflow(ctx, store.WorkflowTransition{ID: w.ID, From: []string{store.WorkflowInReview}, To: store.WorkflowDraft,
		ClearPublished: true, Applied: raw, ReviewNote: &note}); err != nil {
		return errors.Join(cause, err)
	}
	return cause
}

func (s *Service) saveApplied(ctx context.Context, id string, a Applied) error {
	raw, err := json.Marshal(a)
	if err != nil {
		return err
	}
	return s.Store.SetWorkflowApplied(ctx, id, raw)
}

func cloneGrants(in []store.ToolGrant) []store.ToolGrant {
	out := make([]store.ToolGrant, len(in))
	for i, g := range in {
		out[i] = store.ToolGrant{Server: g.Server, Tools: slices.Clone(g.Tools)}
	}
	return out
}

// Rule turns a compiled route into the routing rule of a crew.
func Rule(r library.CompiledRoute, crewSlug string) ingest.Rule {
	return ingest.Rule{Name: r.Name, Bot: r.Bot, Crew: crewSlug, Match: ingest.Match{Source: r.Match["source"], Kind: r.Match["kind"],
		Label: r.Match["label"], Component: r.Match["component"], Pipeline: r.Match["pipeline"], AlertName: r.Match["alertName"], Project: r.Match["project"]}}
}

// proposeRoute proposes the workflow's routing rule where it belongs. A
// failure does not stop publishing: the rule and the reason are kept, and
// the workflow can still be run by hand.
func (s *Service) proposeRoute(ctx context.Context, w store.Workflow, r library.CompiledRoute) *AppliedRoute {
	slug := w.CrewID
	if crew, err := s.Store.GetCrew(ctx, w.CrewID); err == nil && crew.Slug != "" {
		slug = crew.Slug
	}
	rule := Rule(r, slug)
	out := &AppliedRoute{Rule: rule, Target: RouteCentral, YAML: integration.RuleYAML(rule, true)}
	if s.Routing == nil {
		return out
	}
	why := fmt.Sprintf("Workbench proposes this rule because the workflow %s was published for the crew %s. Work matching it starts a run of the workflow. "+
		"Merging adds the rule; closing this leaves the workflow to be run by hand.", w.Name, slug)
	p, err := s.Routing.ProposeWorkflowRule(ctx, w.CrewID, rule, why)
	switch {
	case errors.Is(err, integration.ErrNoRepository):
	case err != nil:
		out.Problem = err.Error()
	default:
		out.Target, out.IntegrationID, out.Project, out.URL = RouteRepository, p.IntegrationID, p.Project, p.URL
		out.YAML = integration.RuleYAML(rule, false)
	}
	return out
}

// unapply removes what publishing added and returns what could not be
// removed. A tool is taken from a bot only if publishing this workflow
// added it. If another published workflow of the crew uses the tool too,
// the tool stays and that workflow takes over the record of it, so it is
// taken away when the last workflow that needs it is unpublished.
func (s *Service) unapply(ctx context.Context, w store.Workflow, applied Applied, actor bot.Person) Applied {
	var left Applied
	heirs := s.neededElsewhere(ctx, w)
	inherited := map[string][]AppliedGrant{}
	for _, g := range applied.Grants {
		var take []string
		for _, t := range g.Tools {
			if heir, ok := heirs[g.Bot+"\x00"+g.Server+"\x00"+t]; ok {
				at := slices.IndexFunc(inherited[heir], func(x AppliedGrant) bool { return x.BotID == g.BotID && x.Server == g.Server })
				if at < 0 {
					inherited[heir] = append(inherited[heir], AppliedGrant{BotID: g.BotID, Bot: g.Bot, Server: g.Server, AddedServer: g.AddedServer})
					at = len(inherited[heir]) - 1
				}
				inherited[heir][at].Tools = append(inherited[heir][at].Tools, t)
				continue
			}
			take = append(take, t)
		}
		if len(take) == 0 {
			continue
		}
		b, err := s.Store.GetBot(ctx, g.BotID)
		if errors.Is(err, store.ErrNotFound) || (err == nil && b.Status == store.BotRetired) {
			continue
		}
		if err != nil {
			left.Grants = append(left.Grants, g)
			continue
		}
		grants := cloneGrants(b.ToolGrants)
		at := slices.IndexFunc(grants, func(t store.ToolGrant) bool { return t.Server == g.Server })
		if at < 0 {
			continue
		}
		before := len(grants[at].Tools)
		grants[at].Tools = slices.DeleteFunc(grants[at].Tools, func(t string) bool { return slices.Contains(take, t) })
		if len(grants[at].Tools) == before {
			continue
		}
		if len(grants[at].Tools) == 0 {
			grants = slices.Delete(grants, at, at+1)
		}
		if _, err := s.Bots.Update(ctx, actor, b.ID, 0, bot.Change{ToolGrants: &grants}); err != nil {
			s.log().WarnContext(ctx, "take back a workflow's grant", "workflow", w.ID, "bot", b.ID, "server", g.Server, "error", err)
			kept := g
			kept.Tools = take
			left.Grants = append(left.Grants, kept)
		}
	}
	for heir, grants := range inherited {
		o, err := s.Store.GetWorkflow(ctx, heir)
		if err != nil {
			continue
		}
		theirs := view(o).Applied
		theirs.Grants = append(theirs.Grants, grants...)
		if err := s.saveApplied(ctx, heir, theirs); err != nil {
			s.log().WarnContext(ctx, "hand a workflow's grant to another that uses it", "workflow", w.ID, "to", heir, "error", err)
		}
	}
	if r := applied.Route; r != nil && r.Target == RouteRepository && s.Routing != nil {
		why := fmt.Sprintf("Workbench proposes removing this rule because the workflow %s is no longer published. Until this merges, work matching the rule goes to %s alone.",
			w.Name, r.Rule.Bot)
		p, err := s.Routing.ProposeWorkflowRuleRemoval(ctx, r.IntegrationID, r.Rule.Name, why)
		if err != nil {
			kept := *r
			kept.Problem = "The rule could not be proposed for removal: " + err.Error()
			left.Route = &kept
		} else if p.URL != "" {
			// Kept until the next publish so people can find the merge
			// request that takes the rule out.
			kept := *r
			kept.RemovalURL = p.URL
			left.Route = &kept
		}
	}
	return left
}

// neededElsewhere maps each bot tool the crew's other published workflows
// use (bot name, server and tool joined by NUL) to one such workflow.
func (s *Service) neededElsewhere(ctx context.Context, w store.Workflow) map[string]string {
	out := map[string]string{}
	others, err := s.Store.ListWorkflows(ctx, w.CrewID, store.WorkflowPublished)
	if err != nil {
		return out
	}
	for _, o := range others {
		if o.ID == w.ID {
			continue
		}
		var m library.WorkflowManifest
		if json.Unmarshal(o.Published, &m) != nil {
			continue
		}
		compiled, err := library.CompileWorkflow(o.Name, m)
		if err != nil {
			continue
		}
		for _, g := range compiled.Grants {
			for _, t := range g.Tools {
				if key := g.Bot + "\x00" + g.Server + "\x00" + t; out[key] == "" {
					out[key] = o.ID
				}
			}
		}
	}
	return out
}

// ReverseApproved implements approval.Reverser: a maintainer reversed the
// reviewer's approval, so the workflow stops being published.
func (s *Service) ReverseApproved(ctx context.Context, a store.Approval) error {
	w, err := s.Store.GetWorkflowByApproval(ctx, a.ID)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	by, reason := "", ""
	if a.Reversal != nil {
		by, reason = a.Reversal.ByID, a.Reversal.Reason
	}
	note := strings.TrimSpace("A maintainer reversed the approval. " + reason)
	return s.takeDown(ctx, w, bot.Person{ID: by, Surface: "workflow", Platform: true}, by, note)
}

// Unpublish stops a workflow running and removes what publishing added.
// The person who published it, a crew maintainer or a platform engineer
// may; a request still in review is withdrawn the same way.
func (s *Service) Unpublish(ctx context.Context, c identity.Caller, id string) (Workflow, error) {
	w, err := s.Store.GetWorkflow(ctx, id)
	if err != nil {
		return Workflow{}, err
	}
	role, err := s.member(ctx, c, w.CrewID)
	if err != nil {
		return Workflow{}, err
	}
	if role != store.CrewRoleMaint && c.ID != w.SubmittedBy {
		return Workflow{}, denied("only the person who published %s or a crew maintainer can unpublish it", w.Name)
	}
	w = s.settle(ctx, w)
	if w.Status == store.WorkflowDraft {
		return view(w), nil
	}
	if err := s.takeDown(ctx, w, bot.Person{ID: c.ID, Surface: c.Surface, Platform: true}, c.ID, ""); err != nil {
		return Workflow{}, err
	}
	w, err = s.Store.GetWorkflow(ctx, id)
	return view(w), err
}

func (s *Service) takeDown(ctx context.Context, w store.Workflow, actor bot.Person, by, note string) error {
	if w.Status == store.WorkflowDraft {
		return nil
	}
	left := s.unapply(ctx, w, view(w).Applied, actor)
	raw, err := json.Marshal(left)
	if err != nil {
		return err
	}
	empty := ""
	if _, err := s.Store.TransitionWorkflow(ctx, store.WorkflowTransition{ID: w.ID, From: []string{store.WorkflowPublished, store.WorkflowInReview},
		To: store.WorkflowDraft, ClearPublished: true, ApprovalID: &empty, Applied: raw, ReviewNote: &note}); err != nil && !errors.Is(err, store.ErrConflict) {
		return err
	}
	s.record(ctx, store.AuditEvent{Type: AuditUnpublished, ActorID: by, ApprovalID: w.ApprovalID,
		Summary: fmt.Sprintf("Unpublished the workflow %s", w.Name), Detail: map[string]any{"workflow": w.ID, "crew": w.CrewID, "notRemoved": left, "note": note}})
	return nil
}
