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
	// CrewID is the crew whose stored secret the test copy uses: needed
	// only for a connector with a credential, since credentials are crew
	// secrets. A connector itself belongs to no crew.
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

// CrewCopy is one crew's copy of a connector, as someone who may see that
// crew sees it.
type CrewCopy struct {
	CrewID string `json:"crewId"`
	Crew   string `json:"crew"`
	// Status: in_review (waiting for the crew's approval), approved (its
	// merge request is open or merged), refused or reversed.
	Status          string `json:"status"`
	ImageRef        string `json:"imageRef"`
	MergeRequestURL string `json:"mergeRequestUrl,omitempty"`
	Note            string `json:"note,omitempty"`
}

// View is a connector as the agent and the person see it.
type View struct {
	ID      string `json:"connectorId"`
	OwnerID string `json:"ownerId"`
	Name    string `json:"name"`
	Project string `json:"project,omitempty"`
	// Shared: anyone may find it and ask to add it to one of their crews.
	Shared bool `json:"shared"`
	// TestCrew is the crew whose secret the test copy uses, if it needs one.
	TestCrew string `json:"testCrew,omitempty"`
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
	// copy serves; each must be fixed before a crew can add it.
	Problems []string `json:"problems,omitempty"`
	// Tested: every tool the test copy serves passed against this image.
	Tested bool `json:"tested"`
	// Crews are the crews that added it or asked to: all of them for its
	// maker, only the viewer's own for anyone else.
	Crews []CrewCopy `json:"crews"`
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
	if s.Role == nil || c.ID == "" || crewID == "" {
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

func (s *Service) platform(c identity.Caller) bool {
	return s.IsPlatform != nil && s.IsPlatform(c.Groups)
}

// mayEdit: the connector's maker tests it, and so does a platform engineer;
// a crew's members keep testing a connector it had before connectors were
// shared.
func (s *Service) mayEdit(ctx context.Context, c identity.Caller, con store.Connector) (bool, error) {
	if (c.ID != "" && c.ID == con.OwnerID) || s.platform(c) {
		return true, nil
	}
	if con.CrewID == "" {
		return false, nil
	}
	r, err := s.role(ctx, c, con.CrewID)
	return r != "", err
}

// mayView: whoever may test it, anyone once it is shared, and the members
// of a crew that added it or asked to.
func (s *Service) mayView(ctx context.Context, c identity.Caller, con store.Connector, deploys []store.ConnectorDeploy) (bool, error) {
	if ok, err := s.mayEdit(ctx, c, con); ok || err != nil {
		return ok, err
	}
	if con.Shared {
		return true, nil
	}
	for _, d := range deploys {
		if r, err := s.role(ctx, c, d.CrewID); err != nil || r != "" {
			return r != "", err
		}
	}
	return false, nil
}

// get returns a connector the caller may see, with its crews' copies.
func (s *Service) get(ctx context.Context, c identity.Caller, id string) (store.Connector, Spec, []store.ConnectorDeploy, error) {
	con, err := s.Store.GetConnector(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return con, Spec{}, nil, ErrNotFound
	}
	if err != nil {
		return con, Spec{}, nil, err
	}
	deploys, err := s.Store.ConnectorDeploys(ctx, con.ID)
	if err != nil {
		return con, Spec{}, nil, err
	}
	if ok, err := s.mayView(ctx, c, con, deploys); err != nil || !ok {
		return con, Spec{}, nil, firstErr(err, ErrNotFound)
	}
	spec, err := SpecFromJSON(con.Spec)
	return con, spec, deploys, err
}

// edit returns a connector the caller may test.
func (s *Service) edit(ctx context.Context, c identity.Caller, id string) (store.Connector, Spec, []store.ConnectorDeploy, error) {
	con, spec, deploys, err := s.get(ctx, c, id)
	if err != nil {
		return con, spec, deploys, err
	}
	if ok, err := s.mayEdit(ctx, c, con); err != nil || !ok {
		return con, spec, deploys, firstErr(err, fmt.Errorf("%w: only %s's maker tests it; ask them, or add it to your crew as it is", ErrConflict, con.Name))
	}
	return con, spec, deploys, nil
}

func firstErr(errs ...error) error {
	for _, e := range errs {
		if e != nil {
			return e
		}
	}
	return nil
}

// crewSlug is a crew's short name, "" for none or one that is gone.
func (s *Service) crewSlug(ctx context.Context, id string) string {
	if id == "" {
		return ""
	}
	cr, err := s.Store.GetCrew(ctx, id)
	if err != nil {
		return ""
	}
	return cr.Slug
}

// workload is a connector's test copy. A connector a crew had before
// connectors were shared keeps its crew's name on it, so its running copy
// keeps its name too.
func (s *Service) workload(ctx context.Context, con store.Connector, spec Spec) Workload {
	prefix := "con"
	if slug := s.crewSlug(ctx, con.CrewID); slug != "" {
		prefix = slug
	}
	return Workload{Namespace: s.Config.DraftNamespace, Name: testCopyName(prefix, con.Name, con.ID), CrewSlug: s.crewSlug(ctx, con.TestCrewID), Spec: spec,
		ImageRef: con.ImageSource, Purpose: purposeTestCopy, IngressNamespace: s.Config.CallerNamespace, IngressLabels: s.Config.CallerPodLabels}
}

// TestCopy runs a test copy of a connector its caller builds, or moves the
// one it has to a new image or connector.yaml. No crew is needed, except
// the crew whose stored secret a connector with a credential uses. Crews
// that added the connector keep running the build they asked for. Writes
// are always off in a test copy.
func (s *Service) TestCopy(ctx context.Context, c identity.Caller, in TestCopyInput) (View, error) {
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
	have, found, err := s.find(ctx, c, spec.Name, in.CrewID)
	if err != nil {
		return View{}, err
	}
	con := store.Connector{ID: store.NewID("con"), OwnerID: c.ID, Name: spec.Name, Project: clip(strings.TrimSpace(in.Project), 200), ImageSource: ref,
		Spec: spec.JSON(), RequesterID: c.ID}
	if found {
		con.ID, con.OwnerID, con.CrewID = have.ID, have.OwnerID, have.CrewID
	}
	var credential []byte
	if cred := spec.Credential; cred != nil {
		if !s.Config.CredentialsForUnreviewedBuilds && !imageFrom(ref, s.Config.DeployImagePrefixes) {
			return View{}, invalid("%s needs the %s credential, so its test copy runs only a build of the project's default branch, never a merge request's: merge it first, then test the default branch's build",
				spec.Name, cred.Secret)
		}
		if s.SecretValue == nil {
			return View{}, invalid("credentials can't be read here, so a connector that needs one can't be tested yet")
		}
		con.TestCrewID = firstNonEmpty(strings.TrimSpace(in.CrewID), have.TestCrewID, have.CrewID)
		if con.TestCrewID == "" {
			return View{}, invalid("%s needs the %s credential, and credentials are kept as crew secrets: ask the person which of their crews holds it, or will, and pass that crew; the connector itself still belongs to no crew",
				spec.Name, cred.Secret)
		}
		if err := s.member(ctx, c, con.TestCrewID); err != nil {
			return View{}, invalid("the test copy can use only the secret of a crew the person is in")
		}
		credential, err = s.SecretValue(ctx, con.TestCrewID, cred.Secret)
		if errors.Is(err, store.ErrNotFound) {
			return View{}, invalid("crew %s has no secret called %s yet: the system's owner stores it with the secure form on the crew's page, never in chat",
				firstNonEmpty(s.crewSlug(ctx, con.TestCrewID), con.TestCrewID), cred.Secret)
		}
		if err != nil {
			return View{}, fmt.Errorf("open the crew secret %s: %w", cred.Secret, err)
		}
	}
	if _, pinned, _ := splitImage(ref); pinned {
		con.ImageRef = ref
	}
	w := s.workload(ctx, con, spec)
	con.TestURL = w.URL()
	saved, err := s.Store.PutConnectorTestCopy(ctx, con)
	if errors.Is(err, store.ErrConflict) {
		return View{}, fmt.Errorf("%w: a test copy of %s was started at the same moment; read it with connector_status", ErrConflict, spec.Name)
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
		Detail: map[string]any{"connector": saved.ID, "owner": saved.OwnerID, "secretFromCrew": saved.TestCrewID, "image": ref, "project": saved.Project,
			"origins": spec.Origins()}})
	deploys, err := s.Store.ConnectorDeploys(ctx, saved.ID)
	if err != nil {
		return View{}, err
	}
	return s.view(ctx, c, saved, spec, deploys, s.Config.ReadyTimeout)
}

// find is the caller's connector of that name: their own, else one the
// crew given had before connectors were shared, if they may test it.
func (s *Service) find(ctx context.Context, c identity.Caller, name, crewID string) (store.Connector, bool, error) {
	have, err := s.Store.FindConnector(ctx, c.ID, name)
	if err == nil {
		return have, true, nil
	}
	if !errors.Is(err, store.ErrNotFound) {
		return have, false, err
	}
	if crewID = strings.TrimSpace(crewID); crewID == "" {
		return store.Connector{}, false, nil
	}
	list, err := s.Store.ListConnectors(ctx, store.ConnectorFilter{CrewIDs: []string{crewID}, Name: name})
	if err != nil {
		return store.Connector{}, false, err
	}
	for _, con := range list {
		if con.CrewID != crewID {
			continue
		}
		if ok, err := s.mayEdit(ctx, c, con); err != nil || ok {
			return con, ok, err
		}
	}
	return store.Connector{}, false, nil
}

// Get returns a connector with its test copy's state, its checks and the
// crews' copies.
func (s *Service) Get(ctx context.Context, c identity.Caller, id string) (View, error) {
	con, spec, deploys, err := s.get(ctx, c, id)
	if err != nil {
		return View{}, err
	}
	for i := range deploys {
		deploys[i] = s.settle(ctx, deploys[i])
	}
	return s.view(ctx, c, con, spec, deploys, 0)
}

// view waits up to wait for the test copy, then describes the connector.
func (s *Service) view(ctx context.Context, c identity.Caller, con store.Connector, spec Spec, deploys []store.ConnectorDeploy, wait time.Duration) (View, error) {
	v := View{ID: con.ID, OwnerID: con.OwnerID, Name: con.Name, Project: con.Project, Shared: con.Shared, TestCrew: s.crewSlug(ctx, con.TestCrewID),
		ImageSource: con.ImageSource, Status: con.Status, Crews: []CrewCopy{}}
	all, err := s.mayEdit(ctx, c, con)
	if err != nil {
		return v, err
	}
	for _, d := range deploys {
		if !all {
			if r, err := s.role(ctx, c, d.CrewID); err != nil || r == "" {
				continue
			}
		}
		v.Crews = append(v.Crews, CrewCopy{CrewID: d.CrewID, Crew: firstNonEmpty(s.crewSlug(ctx, d.CrewID), d.CrewID), Status: d.Status, ImageRef: d.ImageRef,
			MergeRequestURL: d.MergeRequestURL, Note: d.Note})
	}
	w := s.workload(ctx, con, spec)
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
	v.Tools, v.Tested = toolStates(spec, con, checks)
	v.Tested = v.Tested && len(v.Problems) == 0
	return v, nil
}

// toolStates lists each tool with its last result, and whether every tool
// a test copy serves passed on the connector's current image.
func toolStates(spec Spec, con store.Connector, checks []store.ConnectorCheck) ([]ToolState, bool) {
	byTool := map[string]store.ConnectorCheck{}
	for _, ch := range checks {
		byTool[ch.Tool] = ch
	}
	tested := con.ImageRef != ""
	var out []ToolState
	for _, t := range spec.Tools {
		st := ToolState{Name: t.Name, ReadOnly: t.ReadOnly, Served: t.ReadOnly}
		if ch, ok := byTool[t.Name]; ok {
			st.Outcome, st.Summary, st.Current = ch.Outcome, ch.Summary, ch.ImageRef == con.ImageRef
		}
		if st.Served && !(st.Current && st.Outcome == OutcomePassed) {
			tested = false
		}
		out = append(out, st)
	}
	return out, tested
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
	con, spec, deploys, err := s.edit(ctx, c, id)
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
	w := s.workload(ctx, con, spec)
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
	if v, err := s.view(ctx, c, con, spec, deploys, 0); err == nil {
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
