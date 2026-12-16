package connector

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/library"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// Audit event types.
const (
	AuditTestCopy   = "connector.test_copy"
	AuditToolCalled = "connector.tool_called"
)

// Check outcomes, as library_tool_check has them.
const (
	OutcomePassed         = "passed"
	OutcomeFailed         = "failed"
	OutcomeSecretRejected = "secret_rejected"
)

// purposeTestCopy labels a test copy's objects.
const purposeTestCopy = "test-copy"

// maxArgsBytes bounds a test call's arguments.
const maxArgsBytes = 8 << 10

var (
	// ErrNotFound: no such connector, or one the caller may not see.
	ErrNotFound = errors.New("not found")
	// ErrConflict: the connector is in a state that refuses the request.
	ErrConflict = errors.New("conflict")
)

// Service runs test copies and records what their tools return.
type Service struct {
	Store   *store.Store
	Cluster Cluster
	Caller  Caller
	Config  Config
	Audit   audit.Recorder
	// SecretValue opens a crew's stored secret, for the copy of it the
	// connector reads. It returns store.ErrNotFound when there is none.
	SecretValue func(ctx context.Context, crewID, name string) ([]byte, error)
	// Role is the caller's role in a crew, "" for none.
	Role func(ctx context.Context, personID string, groups []string, crewID string) (string, error)
	// IsPlatform says whether groups make a platform engineer.
	IsPlatform func(groups []string) bool
	// Approvals, GitOps and GitOpsCrews carry a tested connector into its
	// crew (deploy.go). Without them deploys are off.
	Approvals   Approvals
	GitOps      library.GitOps
	GitOpsCrews GitOpsCrews
	Log         *slog.Logger
	// poll is how often a starting test copy is looked at; tests shorten it.
	poll time.Duration
}

// TestCopyInput asks for a test copy of a connector.
type TestCopyInput struct {
	CrewID string
	// Project is the connector's GitLab project, for the record and the
	// approver.
	Project string
	// ImageRef is the image CI built, tagged with its commit or pinned by
	// digest. Leave it out to name the build by Commit and Build instead.
	ImageRef string
	// Commit is the full SHA CI built; with Build (BuildDefault or
	// BuildMergeRequest) it names the image the project's CI pushed.
	Commit string
	Build  string
	// Spec is the project's connector.yaml.
	Spec string
}

// ToolState is one tool and what its last test call returned.
type ToolState struct {
	Name     string `json:"name"`
	ReadOnly bool   `json:"readOnly"`
	// Served: a test copy serves it. A write tool is not served until a
	// deploy with writes is approved.
	Served  bool   `json:"served"`
	Outcome string `json:"outcome,omitempty"`
	Summary string `json:"summary,omitempty"`
	// Current: the result is for the image the connector has now.
	Current bool `json:"current,omitempty"`
}

// View is a connector as the agent and the person see it.
type View struct {
	ID      string `json:"connectorId"`
	CrewID  string `json:"crewId"`
	Name    string `json:"name"`
	Project string `json:"project,omitempty"`
	// ImageSource is the image asked for; ImageRef the digest it runs as,
	// which every result and deploy names.
	ImageSource string `json:"imageSource"`
	ImageRef    string `json:"imageRef,omitempty"`
	Status      string `json:"status"`
	// Ready: the test copy is up and answers.
	Ready bool `json:"ready"`
	// Starting says why it is not ready yet, in Kubernetes' words.
	Starting string      `json:"starting,omitempty"`
	Tools    []ToolState `json:"tools"`
	// Problems are differences between connector.yaml and what the test
	// copy serves; each must be fixed before a deploy can be asked for.
	Problems []string `json:"problems,omitempty"`
	// Tested: every tool the test copy serves passed against this image.
	Tested          bool   `json:"tested"`
	MergeRequestURL string `json:"mergeRequestUrl,omitempty"`
	Note            string `json:"note,omitempty"`
}

func (s *Service) log() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.Default()
}

func (s *Service) role(ctx context.Context, c identity.Caller, crewID string) (string, error) {
	if s.IsPlatform != nil && s.IsPlatform(c.Groups) {
		return store.CrewRoleMaint, nil
	}
	if s.Role == nil || c.ID == "" {
		return "", nil
	}
	return s.Role(ctx, c.ID, c.Groups, crewID)
}

// member refuses anyone outside the crew as if the crew were not there.
func (s *Service) member(ctx context.Context, c identity.Caller, crewID string) error {
	r, err := s.role(ctx, c, crewID)
	if err != nil {
		return err
	}
	if r == "" {
		return ErrNotFound
	}
	return nil
}

// get returns a connector the caller's crew owns.
func (s *Service) get(ctx context.Context, c identity.Caller, id string) (store.Connector, Spec, error) {
	con, err := s.Store.GetConnector(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return con, Spec{}, ErrNotFound
	}
	if err != nil {
		return con, Spec{}, err
	}
	if err := s.member(ctx, c, con.CrewID); err != nil {
		return con, Spec{}, err
	}
	spec, err := SpecFromJSON(con.Spec)
	return con, spec, err
}

// workload is a connector's test copy.
func (s *Service) workload(cr store.Crew, con store.Connector, spec Spec) Workload {
	return Workload{Namespace: s.Config.DraftNamespace, Name: testCopyName(cr.Slug, con.Name, con.ID), CrewSlug: cr.Slug, Spec: spec,
		ImageRef: con.ImageSource, Purpose: purposeTestCopy, IngressNamespace: s.Config.CallerNamespace, IngressLabels: s.Config.CallerPodLabels}
}

// TestCopy runs a test copy of a crew's connector, or moves the one it has
// to a new image or connector.yaml. A connector waiting for or holding a
// deploy approval keeps its test copy as it is. Writes are always off in a
// test copy.
func (s *Service) TestCopy(ctx context.Context, c identity.Caller, in TestCopyInput) (View, error) {
	if err := s.member(ctx, c, in.CrewID); err != nil {
		return View{}, err
	}
	cr, err := s.Store.GetCrew(ctx, in.CrewID)
	if err != nil {
		return View{}, err
	}
	spec, err := ParseSpec(in.Spec)
	if err != nil {
		return View{}, err
	}
	ref := strings.TrimSpace(in.ImageRef)
	if ref == "" {
		if ref, err = s.Config.buildImage(in.Project, in.Commit, in.Build); err != nil {
			return View{}, err
		}
	}
	if !imageFrom(ref, s.Config.TestImagePrefixes) {
		return View{}, invalid("image %q must be the connector's own CI build, tagged with its full commit SHA or pinned by digest (…@sha256:<64 hex>), under %s",
			clip(ref, 120), strings.Join(s.Config.TestImagePrefixes, " or "))
	}
	var credential []byte
	if cred := spec.Credential; cred != nil {
		if !s.Config.CredentialsForUnreviewedBuilds && !imageFrom(ref, s.Config.DeployImagePrefixes) {
			return View{}, invalid("%s needs the crew's %s credential, so its test copy runs only a build of the project's default branch, never a merge request's: merge it first, then test the default branch's build",
				spec.Name, cred.Secret)
		}
		if s.SecretValue == nil {
			return View{}, invalid("credentials can't be read here, so a connector that needs one can't be tested yet")
		}
		credential, err = s.SecretValue(ctx, cr.ID, cred.Secret)
		if errors.Is(err, store.ErrNotFound) {
			return View{}, invalid("the crew has no secret called %s yet: the system's owner stores it with the secure form on the crew's page, never in chat", cred.Secret)
		}
		if err != nil {
			return View{}, fmt.Errorf("open the crew secret %s: %w", cred.Secret, err)
		}
	}
	id := store.NewID("con")
	if have, err := s.Store.GetConnectorByName(ctx, cr.ID, spec.Name); err == nil {
		id = have.ID
	}
	con := store.Connector{ID: id, CrewID: cr.ID, Name: spec.Name, Project: clip(strings.TrimSpace(in.Project), 200), ImageSource: ref,
		Spec: spec.JSON(), RequesterID: c.ID}
	if _, pinned, _ := splitImage(ref); pinned {
		con.ImageRef = ref
	}
	w := s.workload(cr, con, spec)
	con.TestURL = w.URL()
	saved, err := s.Store.PutConnectorTestCopy(ctx, con)
	if errors.Is(err, store.ErrConflict) {
		return View{}, fmt.Errorf("%w: %s is waiting for, or has, a deploy approval; its test copy stays as it was approved", ErrConflict, spec.Name)
	}
	if err != nil {
		return View{}, err
	}
	token, err := s.Cluster.SecretValue(ctx, w.Namespace, w.CallerSecret(), tokenKey)
	if err != nil {
		return View{}, err
	}
	if len(token) == 0 {
		if token, err = newToken(); err != nil {
			return View{}, err
		}
	}
	objs := []client.Object{w.Secret(w.CallerSecret(), token)}
	if spec.Credential != nil {
		objs = append(objs, w.Secret(w.UpstreamSecret(), credential))
	}
	objs = append(objs, w.NetworkPolicy(), w.Service(), w.Deployment())
	if err := s.Cluster.Apply(ctx, objs...); err != nil {
		return View{}, fmt.Errorf("start the test copy: %w", err)
	}
	s.Audit.Record(ctx, store.AuditEvent{Type: AuditTestCopy, ActorID: c.ID, Surface: c.Surface,
		Summary: fmt.Sprintf("Started a test copy of the connector %s", spec.Name),
		Detail:  map[string]any{"connector": saved.ID, "crew": cr.ID, "image": ref, "project": saved.Project, "origins": spec.Origins()}})
	return s.view(ctx, cr, saved, spec, s.Config.ReadyTimeout)
}

// Get returns a connector with its test copy's state and its checks.
func (s *Service) Get(ctx context.Context, c identity.Caller, id string) (View, error) {
	con, spec, err := s.get(ctx, c, id)
	if err != nil {
		return View{}, err
	}
	cr, err := s.Store.GetCrew(ctx, con.CrewID)
	if err != nil {
		return View{}, err
	}
	return s.view(ctx, cr, s.settle(ctx, con), spec, 0)
}

// view waits up to wait for the test copy, then describes the connector.
func (s *Service) view(ctx context.Context, cr store.Crew, con store.Connector, spec Spec, wait time.Duration) (View, error) {
	v := View{ID: con.ID, CrewID: con.CrewID, Name: con.Name, Project: con.Project, ImageSource: con.ImageSource, Status: con.Status,
		MergeRequestURL: con.MergeRequestURL, Note: con.Note}
	w := s.workload(cr, con, spec)
	ready, why, err := s.waitReady(ctx, w, wait)
	if err != nil {
		v.Starting = "the test copy is not running"
	}
	v.Ready, v.Starting = ready, firstNonEmpty(v.Starting, why)
	served := spec.Served(false)
	if ready && con.Status == store.ConnectorTesting {
		if con, err = s.resolve(ctx, w, con); err != nil {
			v.Problems = append(v.Problems, err.Error())
		}
	}
	v.ImageRef = con.ImageRef
	if ready {
		v.Problems = append(v.Problems, s.compareTools(ctx, w, served)...)
	}
	checks, err := s.Store.ConnectorChecks(ctx, con.ID)
	if err != nil {
		return v, err
	}
	byTool := map[string]store.ConnectorCheck{}
	for _, ch := range checks {
		byTool[ch.Tool] = ch
	}
	v.Tested = len(v.Problems) == 0 && con.ImageRef != ""
	for _, t := range spec.Tools {
		st := ToolState{Name: t.Name, ReadOnly: t.ReadOnly, Served: t.ReadOnly}
		if ch, ok := byTool[t.Name]; ok {
			st.Outcome, st.Summary, st.Current = ch.Outcome, ch.Summary, ch.ImageRef == con.ImageRef
		}
		if st.Served && !(st.Current && st.Outcome == OutcomePassed) {
			v.Tested = false
		}
		v.Tools = append(v.Tools, st)
	}
	return v, nil
}

// resolve records the digest a ready test copy runs. It must be the
// image's own build: from the same repository, and the very digest when one
// was asked for.
func (s *Service) resolve(ctx context.Context, w Workload, con store.Connector) (store.Connector, error) {
	running, err := s.Cluster.RunningImage(ctx, w.Namespace, w.Name)
	if err != nil || running == "" {
		return con, errors.New("the test copy's image could not be read yet; look again in a moment")
	}
	if !pinnedFrom(running, con.ImageSource) {
		return con, fmt.Errorf("the test copy runs %s, which is not %s", clip(running, 160), con.ImageSource)
	}
	got, err := s.Store.ResolveConnectorImage(ctx, con.ID, con.ImageSource, running)
	if err != nil {
		return con, fmt.Errorf("the test copy's image could not be recorded: %w", err)
	}
	return got, nil
}

func (s *Service) waitReady(ctx context.Context, w Workload, wait time.Duration) (bool, string, error) {
	poll := s.poll
	if poll <= 0 {
		poll = 2 * time.Second
	}
	deadline := time.Now().Add(wait)
	for {
		ready, why, err := s.Cluster.Ready(ctx, w.Namespace, w.Name)
		if ready || time.Now().After(deadline) {
			return ready, why, err
		}
		select {
		case <-ctx.Done():
			return false, why, nil
		case <-time.After(poll):
		}
	}
}

// compareTools says how the test copy's tools differ from connector.yaml.
func (s *Service) compareTools(ctx context.Context, w Workload, want []Tool) []string {
	token, err := s.Cluster.SecretValue(ctx, w.Namespace, w.CallerSecret(), tokenKey)
	if err != nil || len(token) == 0 {
		return []string{"the test copy's caller token could not be read"}
	}
	got, err := s.Caller.ListTools(ctx, w.URL(), string(token))
	if err != nil {
		return []string{"the test copy did not list its tools: " + summary(err.Error())}
	}
	var problems []string
	for _, t := range want {
		if !slices.Contains(got, t.Name) {
			problems = append(problems, fmt.Sprintf("connector.yaml lists %s, but the test copy does not serve it", t.Name))
		}
	}
	for _, name := range got {
		if !slices.ContainsFunc(want, func(t Tool) bool { return t.Name == name }) {
			problems = append(problems, fmt.Sprintf("the test copy serves %s, which connector.yaml does not list as a read-only tool", name))
		}
	}
	return problems
}

// TryResult is one tool call on a test copy.
type TryResult struct {
	Tool    string `json:"tool"`
	Outcome string `json:"outcome"`
	// Result is what the tool answered, for the person to see in chat.
	Result    string `json:"result"`
	LatencyMS int    `json:"latencyMs"`
	// Tested: every tool the test copy serves has now passed.
	Tested bool `json:"tested"`
}

// Try calls one tool of a connector's test copy and records what came back.
func (s *Service) Try(ctx context.Context, c identity.Caller, id, tool string, args map[string]any) (TryResult, error) {
	con, spec, err := s.get(ctx, c, id)
	if err != nil {
		return TryResult{}, err
	}
	if con.Status != store.ConnectorTesting {
		return TryResult{}, fmt.Errorf("%w: %s is %s; start a new test copy to try it again", ErrConflict, con.Name, strings.ReplaceAll(con.Status, "_", " "))
	}
	t, ok := spec.Tool(tool)
	if !ok {
		return TryResult{}, invalid("%s has no tool %s", con.Name, tool)
	}
	if !t.ReadOnly {
		return TryResult{}, invalid("%s writes, and a test copy serves only read-only tools: writes stay off until a deploy with writes is approved", tool)
	}
	if args == nil {
		args = map[string]any{}
	}
	if b, err := json.Marshal(args); err != nil || len(b) > maxArgsBytes {
		return TryResult{}, invalid("the arguments must be a JSON object of at most %d KB", maxArgsBytes>>10)
	}
	cr, err := s.Store.GetCrew(ctx, con.CrewID)
	if err != nil {
		return TryResult{}, err
	}
	w := s.workload(cr, con, spec)
	ready, why, err := s.waitReady(ctx, w, s.Config.ReadyTimeout)
	if err != nil || !ready {
		if err == nil && why != "" {
			return TryResult{}, fmt.Errorf("%w: the test copy of %s is still starting (%s); try the tool again in a minute, or read connector_status first", ErrConflict, con.Name, why)
		}
		return TryResult{}, fmt.Errorf("%w: the test copy of %s is not running (%s); start it again with connector_test_copy", ErrConflict, con.Name,
			firstNonEmpty(why, "not running"))
	}
	// Results count only for the build they ran against.
	if con, err = s.resolve(ctx, w, con); err != nil {
		return TryResult{}, fmt.Errorf("%w: %s", ErrConflict, err)
	}
	token, err := s.Cluster.SecretValue(ctx, w.Namespace, w.CallerSecret(), tokenKey)
	if err != nil || len(token) == 0 {
		return TryResult{}, errors.New("the test copy's caller token could not be read")
	}
	res, err := s.Caller.CallTool(ctx, w.URL(), string(token), tool, args)
	out := TryResult{Tool: tool, LatencyMS: int(res.Latency / time.Millisecond)}
	switch {
	case err != nil:
		out.Outcome, out.Result = OutcomeFailed, "The call did not complete: "+summary(err.Error())
	case res.IsError && strings.Contains(res.Text, "refused the connector's credential"):
		out.Outcome, out.Result = OutcomeSecretRejected, res.Text
	case res.IsError:
		out.Outcome, out.Result = OutcomeFailed, res.Text
	default:
		out.Outcome, out.Result = OutcomePassed, res.Text
	}
	if err := s.Store.PutConnectorCheck(ctx, store.ConnectorCheck{ConnectorID: con.ID, Tool: tool, ImageRef: con.ImageRef, Outcome: out.Outcome,
		Summary: summary(out.Result), LatencyMS: max(out.LatencyMS, 0), CheckedBy: c.ID}); err != nil {
		return out, err
	}
	s.Audit.Record(ctx, store.AuditEvent{Type: AuditToolCalled, ActorID: c.ID, Surface: c.Surface,
		Summary: fmt.Sprintf("Tried %s on the test copy of %s: %s", tool, con.Name, out.Outcome),
		// The arguments' names only: their values can be the person's data.
		Detail: map[string]any{"connector": con.ID, "tool": tool, "outcome": out.Outcome, "image": con.ImageRef, "arguments": keys(args)}})
	if v, err := s.view(ctx, cr, con, spec, 0); err == nil {
		out.Tested = v.Tested
	}
	return out, nil
}

func keys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

func newToken() ([]byte, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return nil, err
	}
	return []byte(base64.RawURLEncoding.EncodeToString(b[:])), nil
}

func firstNonEmpty(v ...string) string {
	for _, s := range v {
		if s != "" {
			return s
		}
	}
	return ""
}
