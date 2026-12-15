package connector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"

	"github.com/thehaymaker/kagent-porcelain/server/internal/approval"
	"github.com/thehaymaker/kagent-porcelain/server/internal/crew"
	"github.com/thehaymaker/kagent-porcelain/server/internal/hitl"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/library"
	"github.com/thehaymaker/kagent-porcelain/server/internal/policy"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// Deploying a tested connector into its crew (P4.6). A crew member asks; the
// crew's approval reviewer looks first and sends anything risky (a new data
// source above all) to a maintainer who isn't the requester. Once approved,
// Workbench writes the connector's Secrets into the crew's namespace, since
// credentials never go into Git, and opens a merge request in the crew's
// GitOps project with everything else (ADR 0018): merging it is the deploy.
// A maintainer who reverses the approval gets a merge request that takes
// the connector out again. Writes stay off: a deploy serves exactly the
// read-only tools that passed on the test copy, on the same image.

// Audit event types.
const (
	AuditDeployRequested = "connector.deploy_requested"
	AuditDeployOpened    = "connector.deploy_opened"
	AuditDeployFailed    = "connector.deploy_failed"
	AuditDeployReversed  = "connector.deploy_reversed"
)

// ToolDeploy names the approval's call.
const ToolDeploy = "connector_deploy"

// purposeCrew labels a crew connector's objects.
const purposeCrew = "crew"

// Approvals opens the deploy's approval. approval.Service implements it.
type Approvals interface {
	RequestReview(ctx context.Context, r approval.ReviewRequest) (store.Approval, error)
}

// GitOpsCrews finds where a crew's GitOps files live. library.DirectoryCrews
// implements it.
type GitOpsCrews interface {
	Crew(ctx context.Context, id string) (library.Crew, error)
}

// DeployInput asks for a connector to be deployed into its crew.
type DeployInput struct {
	ConnectorID string
	// SessionID and Agent are the conversation asking, for the approval.
	SessionID string
	Agent     string
}

// deployName names a crew connector's objects and its RemoteMCPServer.
func deployName(name string) string { return "mcp-" + name }

func (s *Service) deploysOn() error {
	if s.Approvals == nil || s.GitOps == nil || s.GitOpsCrews == nil {
		return invalid("deploying connectors isn't set up in this Workbench yet (it needs the Library's GitOps project); the test copy and its results stay as they are")
	}
	return nil
}

// RequestDeploy asks for a tested connector to be deployed into its crew.
// Every tool the test copy serves must have passed on the image it runs
// now, and that image must be a build of the project's default branch.
func (s *Service) RequestDeploy(ctx context.Context, c identity.Caller, in DeployInput) (View, error) {
	if err := s.deploysOn(); err != nil {
		return View{}, err
	}
	con, spec, err := s.get(ctx, c, in.ConnectorID)
	if err != nil {
		return View{}, err
	}
	cr, err := s.Store.GetCrew(ctx, con.CrewID)
	if err != nil {
		return View{}, err
	}
	con = s.settle(ctx, con)
	if con.Status != store.ConnectorTesting {
		return View{}, fmt.Errorf("%w: %s is %s; a deploy can be asked for only from a test copy", ErrConflict, con.Name, words(con.Status))
	}
	v, err := s.view(ctx, cr, con, spec, 0)
	if err != nil {
		return View{}, err
	}
	if !v.Tested {
		var untried []string
		for _, t := range v.Tools {
			if t.Served && !(t.Current && t.Outcome == OutcomePassed) {
				untried = append(untried, t.Name)
			}
		}
		msg := "every read-only tool must pass on the test copy's current image first"
		if len(untried) > 0 {
			msg += ": still to pass " + strings.Join(untried, ", ")
		}
		if len(v.Problems) > 0 {
			msg += "; fix first: " + strings.Join(v.Problems, "; ")
		}
		return v, invalid("%s", msg)
	}
	if !imageFrom(v.ImageRef, s.Config.DeployImagePrefixes) {
		return v, invalid("%s's test copy runs a merge request's build; merge it, test the default branch's build (build default_branch), then ask again", con.Name)
	}
	agent := firstNonEmpty(in.Agent, "workbench-connector-builder")
	empty := ""
	if _, err := s.Store.TransitionConnector(ctx, store.ConnectorTransition{ID: con.ID, From: []string{store.ConnectorTesting},
		To: store.ConnectorInReview, ApprovalID: &empty, Note: &empty}); err != nil {
		if errors.Is(err, store.ErrConflict) {
			return v, fmt.Errorf("%w: %s changed just now; read it again", ErrConflict, con.Name)
		}
		return v, err
	}
	var tools []string
	for _, t := range spec.Served(false) {
		tools = append(tools, t.Name)
	}
	a, err := s.Approvals.RequestReview(ctx, approval.ReviewRequest{Kind: policy.ConnectorDeploy, CrewID: cr.ID, RequesterID: c.ID, ActorID: c.ID,
		Agent: agent, SessionID: in.SessionID, Surface: c.Surface,
		Hint:  fmt.Sprintf("Deploy the connector %s into crew %s: %s, calling %s", con.Name, cr.Slug, strings.Join(tools, ", "), strings.Join(spec.Origins(), ", ")),
		Facts: policy.ReviewFacts{Declared: true, DataSources: spec.Origins()},
		Call: hitl.Tool{ID: ToolDeploy, Name: ToolDeploy, Args: map[string]any{"connectorId": con.ID, "connector": con.Name, "imageRef": v.ImageRef,
			"tools": tools, "origins": spec.Origins(), "project": con.Project}}})
	if err != nil && a.ID == "" {
		back := "The deploy could not be asked for: " + err.Error()
		_, _ = s.Store.TransitionConnector(ctx, store.ConnectorTransition{ID: con.ID, From: []string{store.ConnectorInReview}, To: store.ConnectorTesting, Note: &back})
		return v, err
	}
	// The approval may already have been decided and applied; only a
	// connector still waiting takes its ID.
	if _, terr := s.Store.TransitionConnector(ctx, store.ConnectorTransition{ID: con.ID, From: []string{store.ConnectorInReview},
		To: store.ConnectorInReview, ApprovalID: &a.ID}); terr != nil && !errors.Is(terr, store.ErrConflict) {
		return v, terr
	}
	s.Audit.Record(ctx, store.AuditEvent{Type: AuditDeployRequested, ActorID: c.ID, Surface: c.Surface, ApprovalID: a.ID,
		Summary: fmt.Sprintf("Asked to deploy the connector %s into crew %s", con.Name, cr.Slug),
		Detail:  map[string]any{"connector": con.ID, "crew": cr.ID, "image": v.ImageRef, "tools": tools, "origins": spec.Origins()}})
	if con, err = s.Store.GetConnector(ctx, con.ID); err != nil {
		return v, err
	}
	return s.view(ctx, cr, con, spec, 0)
}

// settle moves a connector whose deploy approval was refused, or went
// stale, back to where a new test copy can start; an approved one that was
// never applied is applied now.
func (s *Service) settle(ctx context.Context, con store.Connector) store.Connector {
	if con.Status != store.ConnectorInReview || con.ApprovalID == "" {
		return con
	}
	a, err := s.Store.GetApproval(ctx, con.ApprovalID)
	if err != nil {
		return con
	}
	switch a.State {
	case store.ApprovalRejected, store.ApprovalSuperseded:
		note := "The deploy was refused"
		if a.Reason != "" {
			note += ": " + a.Reason
		}
		if got, err := s.Store.TransitionConnector(ctx, store.ConnectorTransition{ID: con.ID, From: []string{store.ConnectorInReview},
			To: store.ConnectorRefused, Note: &note}); err == nil {
			return got
		}
	case store.ApprovalApproved:
		if err := s.ApplyApproved(ctx, a); err != nil {
			s.log().WarnContext(ctx, "apply an approved connector deploy", "connector", con.ID, "error", err)
		}
	}
	if got, err := s.Store.GetConnector(ctx, con.ID); err == nil {
		return got
	}
	return con
}

// crewWorkload is a connector's real copy in its crew's namespace: called
// by the crew's own agents and listed by the kagent controller, never by
// anything in another crew.
func (s *Service) crewWorkload(cr store.Crew, con store.Connector, spec Spec) Workload {
	return Workload{Namespace: cr.Namespace, Name: deployName(con.Name), CrewSlug: cr.Slug, Spec: spec, ImageRef: con.ImageRef,
		Purpose: purposeCrew, AlsoFrom: []Peer{{Namespace: s.Config.CallerNamespace, Labels: s.Config.CallerPodLabels}}}
}

// ApplyApproved implements approval.Applier for connector_deploy. It is
// safe to call again: a connector no longer waiting for this approval is
// left alone.
func (s *Service) ApplyApproved(ctx context.Context, a store.Approval) error {
	if a.Kind != policy.ConnectorDeploy || a.State != store.ApprovalApproved || len(a.Calls) != 1 {
		return invalid("approval %s is not an approved connector deploy", a.ID)
	}
	if err := s.deploysOn(); err != nil {
		return err
	}
	id, _ := a.Calls[0].Args["connectorId"].(string)
	image, _ := a.Calls[0].Args["imageRef"].(string)
	con, err := s.Store.GetConnector(ctx, id)
	if err != nil {
		return err
	}
	if con.Status != store.ConnectorInReview || (con.ApprovalID != "" && con.ApprovalID != a.ID) {
		return nil
	}
	fail := func(cause error) error {
		note := "It was approved, but could not be deployed: " + strings.TrimPrefix(cause.Error(), ErrInvalid.Error()+": ")
		_, _ = s.Store.TransitionConnector(ctx, store.ConnectorTransition{ID: con.ID, From: []string{store.ConnectorInReview}, To: store.ConnectorTesting, Note: &note})
		s.Audit.Record(ctx, store.AuditEvent{Type: AuditDeployFailed, ActorID: a.DecidedByID, OnBehalfOfID: a.RequesterID, ApprovalID: a.ID,
			Summary: fmt.Sprintf("Could not deploy the connector %s", con.Name), Detail: map[string]any{"connector": con.ID, "error": cause.Error()}})
		return cause
	}
	// What was approved is exactly what runs.
	if image == "" || image != con.ImageRef || !imageFrom(image, s.Config.DeployImagePrefixes) {
		return fail(invalid("its image changed after the deploy was asked for"))
	}
	spec, err := SpecFromJSON(con.Spec)
	if err != nil {
		return fail(err)
	}
	cr, err := s.Store.GetCrew(ctx, con.CrewID)
	if err != nil {
		return fail(err)
	}
	gc, err := s.GitOpsCrews.Crew(ctx, cr.ID)
	if err != nil {
		return fail(err)
	}
	w := s.crewWorkload(cr, con, spec)
	token, err := newToken()
	if err != nil {
		return fail(err)
	}
	secrets := []client.Object{w.Secret(w.CallerSecret(), token), headerSecret(w, token)}
	if c := spec.Credential; c != nil {
		if s.SecretValue == nil {
			return fail(invalid("credentials can't be read here"))
		}
		value, err := s.SecretValue(ctx, cr.ID, c.Secret)
		if err != nil {
			return fail(fmt.Errorf("open the crew secret %s: %w", c.Secret, err))
		}
		secrets = append(secrets, w.Secret(w.UpstreamSecret(), value))
	}
	files, err := deployFiles(gc, w)
	if err != nil {
		return fail(err)
	}
	// Secrets first: the merge request's objects read them the moment it
	// is merged.
	if err := s.Cluster.Apply(ctx, secrets...); err != nil {
		return fail(fmt.Errorf("write the connector's secrets into %s: %w", cr.Namespace, err))
	}
	branch := fmt.Sprintf("connector/%s-%s", con.Name, strings.TrimPrefix(store.NewID("x"), "x_")[:8])
	title := fmt.Sprintf("Deploy connector %s into crew %s", con.Name, cr.Slug)
	mr, err := s.openMR(ctx, branch, title, deployDescription(a, cr, con, spec, w, gc), files)
	if err != nil {
		return fail(fmt.Errorf("open the merge request: %w", err))
	}
	note := ""
	if _, err := s.Store.TransitionConnector(ctx, store.ConnectorTransition{ID: con.ID, From: []string{store.ConnectorInReview}, To: store.ConnectorApproved,
		ApprovalID: &a.ID, MergeRequestURL: &mr, Note: &note}); err != nil {
		return err
	}
	s.Audit.Record(ctx, store.AuditEvent{Type: AuditDeployOpened, ActorID: a.DecidedByID, OnBehalfOfID: a.RequesterID, ApprovalID: a.ID,
		Summary: fmt.Sprintf("Opened a merge request to deploy the connector %s into crew %s", con.Name, cr.Slug),
		Detail:  map[string]any{"connector": con.ID, "crew": cr.ID, "image": con.ImageRef, "mergeRequestUrl": mr, "namespace": cr.Namespace}})
	return nil
}

// ReverseApproved implements approval.Reverser: a maintainer reversed the
// reviewer's approval, so a merge request takes the connector out again.
func (s *Service) ReverseApproved(ctx context.Context, a store.Approval) error {
	con, err := s.Store.GetConnectorByApproval(ctx, a.ID)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	switch con.Status {
	case store.ConnectorInReview:
		note := "The deploy approval was reversed before it was carried out"
		_, err := s.Store.TransitionConnector(ctx, store.ConnectorTransition{ID: con.ID, From: []string{store.ConnectorInReview}, To: store.ConnectorReversed, Note: &note})
		return err
	case store.ConnectorApproved:
	default:
		return nil
	}
	if err := s.deploysOn(); err != nil {
		return err
	}
	spec, err := SpecFromJSON(con.Spec)
	if err != nil {
		return err
	}
	cr, err := s.Store.GetCrew(ctx, con.CrewID)
	if err != nil {
		return err
	}
	gc, err := s.GitOpsCrews.Crew(ctx, cr.ID)
	if err != nil {
		return err
	}
	w := s.crewWorkload(cr, con, spec)
	dir := connectorDir(gc, con.Name)
	files := map[string]string{path.Join(dir, "kustomization.yaml"): mustYAML(map[string]any{
		"apiVersion": "kustomize.config.k8s.io/v1alpha1", "kind": "Component", "resources": []string{}})}
	branch := fmt.Sprintf("connector/remove-%s-%s", con.Name, strings.TrimPrefix(store.NewID("x"), "x_")[:8])
	title := fmt.Sprintf("Remove connector %s from crew %s", con.Name, cr.Slug)
	desc := fmt.Sprintf(`A crew maintainer (%s) reversed the approval to deploy the connector **%s**, so this takes it out of crew %s again.

The connector's Component now lists nothing; once merged and synced, the GitOps tool prunes its Deployment, Service, NetworkPolicy and RemoteMCPServer. Its Secrets (%s) stay in %s until someone deletes them.

Earlier deploy: %s`, a.DecidedByID, con.Name, cr.Slug, strings.Join([]string{w.CallerSecret(), w.HeaderSecret(), w.UpstreamSecret()}, ", "), cr.Namespace,
		firstNonEmpty(con.MergeRequestURL, "not recorded"))
	mr, err := s.openMR(ctx, branch, title, desc, files)
	if err != nil {
		return fmt.Errorf("open the merge request: %w", err)
	}
	note := "The deploy approval was reversed; a merge request takes the connector out again"
	if _, err := s.Store.TransitionConnector(ctx, store.ConnectorTransition{ID: con.ID, From: []string{store.ConnectorApproved}, To: store.ConnectorReversed,
		MergeRequestURL: &mr, Note: &note}); err != nil {
		return err
	}
	s.Audit.Record(ctx, store.AuditEvent{Type: AuditDeployReversed, ActorID: a.DecidedByID, OnBehalfOfID: a.RequesterID, ApprovalID: a.ID,
		Summary: fmt.Sprintf("Opened a merge request to remove the connector %s from crew %s", con.Name, cr.Slug),
		Detail:  map[string]any{"connector": con.ID, "crew": cr.ID, "mergeRequestUrl": mr}})
	return nil
}

func (s *Service) openMR(ctx context.Context, branch, title, desc string, files map[string]string) (string, error) {
	if err := s.GitOps.CreateBranch(ctx, branch); err != nil {
		return "", err
	}
	if err := s.GitOps.Commit(ctx, branch, title, files); err != nil {
		return "", err
	}
	return s.GitOps.OpenMergeRequest(ctx, branch, title, desc)
}

// headerSecret holds the whole Authorization header the crew's
// RemoteMCPServer sends.
func headerSecret(w Workload, token []byte) *corev1.Secret {
	sec := w.Secret(w.HeaderSecret(), nil)
	sec.Data = map[string][]byte{headerKey: append([]byte("Bearer "), token...)}
	return sec
}

const headerKey = "authorization"

func connectorDir(gc library.Crew, name string) string {
	return path.Join(gc.GitOpsPath, "connectors", name)
}

// deployFiles are the merge request's files: a kustomize Component with
// the connector's Deployment, Service, NetworkPolicy and RemoteMCPServer.
func deployFiles(gc library.Crew, w Workload) (map[string]string, error) {
	server := map[string]any{
		"apiVersion": "api.kagent.dev/v1alpha3", "kind": "RemoteMCPServer",
		"metadata": map[string]any{"name": w.Name, "namespace": w.Namespace, "labels": w.labels()},
		"spec": map[string]any{
			"description": w.Spec.Description, "protocol": w.Spec.Protocol, "url": w.URL(), "timeout": "60s",
			"headersFrom": []any{
				map[string]any{"name": "Authorization", "valueFrom": map[string]any{"type": "Secret", "name": w.HeaderSecret(), "key": headerKey}},
				map[string]any{"name": crew.CrewHeader, "value": w.CrewSlug},
			},
		},
	}
	docs := []struct {
		file string
		obj  any
	}{{"deployment.yaml", w.Deployment()}, {"service.yaml", w.Service()}, {"networkpolicy.yaml", w.NetworkPolicy()}, {"remotemcpserver.yaml", server}}
	dir := connectorDir(gc, w.Spec.Name)
	files := map[string]string{}
	var resources []string
	for _, d := range docs {
		out, err := cleanYAML(d.obj)
		if err != nil {
			return nil, fmt.Errorf("render %s: %w", d.file, err)
		}
		files[path.Join(dir, d.file)] = out
		resources = append(resources, d.file)
	}
	files[path.Join(dir, "kustomization.yaml")] = mustYAML(map[string]any{
		"apiVersion": "kustomize.config.k8s.io/v1alpha1", "kind": "Component", "resources": resources})
	return files, nil
}

// cleanYAML renders an object without the empty status and timestamps a
// typed object carries.
func cleanYAML(obj any) (string, error) {
	raw, err := json.Marshal(obj)
	if err != nil {
		return "", err
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return "", err
	}
	delete(m, "status")
	dropTimestamps(m)
	out, err := yaml.Marshal(m)
	return string(out), err
}

func dropTimestamps(v any) {
	switch t := v.(type) {
	case map[string]any:
		delete(t, "creationTimestamp")
		for _, x := range t {
			dropTimestamps(x)
		}
	case []any:
		for _, x := range t {
			dropTimestamps(x)
		}
	}
}

func mustYAML(v any) string {
	out, err := yaml.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(out)
}

func deployDescription(a store.Approval, cr store.Crew, con store.Connector, spec Spec, w Workload, gc library.Crew) string {
	var tools []string
	for _, t := range spec.Served(false) {
		tools = append(tools, "- `"+t.Name+"`: "+t.Description)
	}
	var writes []string
	for _, t := range spec.Tools {
		if !t.ReadOnly {
			writes = append(writes, t.Name)
		}
	}
	off := "None."
	if len(writes) > 0 {
		off = strings.Join(writes, ", ") + " (writes stay off: `CONNECTOR_ALLOW_WRITES=false`)."
	}
	secrets := []string{w.CallerSecret(), w.HeaderSecret()}
	if spec.Credential != nil {
		secrets = append(secrets, w.UpstreamSecret()+" (a copy of the crew secret "+spec.Credential.Secret+")")
	}
	slices.Sort(tools)
	return fmt.Sprintf(`Requested in Workbench by %s; approved by %s.

**%s**: %s
Project: %s
Image: `+"`%s`"+` (the digest its test copy ran when every tool passed)
Calls: %s

Read-only tools, each tried on the test copy:
%s

Not served: %s

Workbench wrote these Secrets into %s itself, since credentials never go into Git: %s.

Include `+"`%s`"+` under `+"`components:`"+` in the crew's kustomization if it is not already. After merge and sync, check that kagent lists the connector's tools on the RemoteMCPServer %s; its Authorization header comes from a Secret. Granting the tools to a crew bot is a separate change a crew maintainer approves.

Workbench never applies these itself: merging this merge request is the deploy.`,
		a.RequesterID, firstNonEmpty(a.DecidedByID, "the crew's approval reviewer"), con.Name, spec.Description, firstNonEmpty(con.Project, "not recorded"),
		con.ImageRef, strings.Join(spec.Origins(), ", "), strings.Join(tools, "\n"), off, cr.Namespace, strings.Join(secrets, ", "),
		connectorDir(gc, con.Name), w.Name)
}

func words(status string) string { return strings.ReplaceAll(status, "_", " ") }
