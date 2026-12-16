package connector

import (
	"context"
	"errors"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"

	"github.com/thehaymaker/kagent-porcelain/server/internal/approval"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/library"
	"github.com/thehaymaker/kagent-porcelain/server/internal/notify"
	"github.com/thehaymaker/kagent-porcelain/server/internal/policy"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

const deployPrefix = "us-central1-docker.pkg.dev/proj/workbench/"

var bob = identity.Caller{ID: "bob"}

type quietNotify struct{}

func (quietNotify) Notify(context.Context, []string, notify.Notice) {}

type gitopsCrews struct{ s *store.Store }

func (g gitopsCrews) Crew(ctx context.Context, id string) (library.Crew, error) {
	c, err := g.s.GetCrew(ctx, id)
	return library.Crew{ID: c.ID, Namespace: c.Namespace, GitOpsPath: "crews/" + c.Slug}, err
}

type deployFixture struct {
	*fixture
	approvals *approval.Service
	gitops    *library.MemoryGitOps
}

// In the crew: ava makes connectors, bob maintains it.
func newDeployFixture(t *testing.T) deployFixture {
	t.Helper()
	f := newFixture(t)
	ctx := context.Background()
	s := f.svc.Store
	for _, p := range []store.Person{{ID: "ava"}, {ID: "bob"}} {
		if err := s.UpsertPerson(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	for _, m := range []store.CrewMember{{Kind: store.CrewMemberPerson, Subject: "ava", Role: store.CrewRoleMember, AddedBy: "pat"},
		{Kind: store.CrewMemberPerson, Subject: "bob", Role: store.CrewRoleMaint, AddedBy: "pat"}} {
		if err := s.AddCrewMember(ctx, f.crew.ID, m); err != nil {
			t.Fatal(err)
		}
	}
	d := deployFixture{fixture: f, gitops: &library.MemoryGitOps{}}
	d.approvals = &approval.Service{Store: s, Policy: policy.Default("approvers"), Audit: f.rec, Notify: quietNotify{},
		Appliers: map[policy.Kind]approval.Applier{policy.ConnectorDeploy: f.svc}}
	f.svc.Approvals, f.svc.GitOps, f.svc.GitOpsCrews = d.approvals, d.gitops, gitopsCrews{s}
	f.svc.Config.TestImagePrefixes = append(f.svc.Config.TestImagePrefixes, deployPrefix)
	return d
}

// tested runs a test copy of a default-branch build and tries every tool.
func (d deployFixture) tested(t *testing.T) View {
	t.Helper()
	v := d.testCopy(t, deployPrefix+"census-mcp"+digest)
	for _, tool := range []string{"get_population", "list_datasets"} {
		if _, err := d.svc.Try(context.Background(), d.member, v.ID, tool, nil); err != nil {
			t.Fatal(err)
		}
	}
	return v
}

func TestDeployWaitsForSomeoneOtherThanTheMaker(t *testing.T) {
	d := newDeployFixture(t)
	ctx := context.Background()
	v := d.testCopy(t, deployPrefix+"census-mcp"+digest)
	if _, err := d.svc.RequestDeploy(ctx, d.member, DeployInput{ConnectorID: v.ID}); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "name the crew") {
		t.Fatalf("deploy without a crew: %v", err)
	}
	if _, err := d.svc.RequestDeploy(ctx, d.member, DeployInput{ConnectorID: v.ID, CrewID: d.crew.ID}); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "get_population") {
		t.Fatalf("deploy before every tool passed: %v", err)
	}
	d.tested(t)
	// Unshared, an outsider cannot see it at all.
	if _, err := d.svc.RequestDeploy(ctx, d.other, DeployInput{ConnectorID: v.ID, CrewID: d.crew.ID}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("an outsider asked: %v", err)
	}
	got, err := d.svc.RequestDeploy(ctx, d.member, DeployInput{ConnectorID: v.ID, CrewID: d.crew.ID, SessionID: "ses_1", Agent: "workbench/connector-builder"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Crews) != 1 || got.Crews[0].Status != store.ConnectorInReview || got.Crews[0].Crew != "research" {
		t.Fatalf("crews %+v", got.Crews)
	}
	if _, err := d.svc.RequestDeploy(ctx, d.member, DeployInput{ConnectorID: v.ID, CrewID: d.crew.ID}); !errors.Is(err, ErrConflict) {
		t.Fatalf("asked twice: %v", err)
	}
	cd, _ := d.svc.Store.GetConnectorDeploy(ctx, v.ID, d.crew.ID)
	a, err := d.svc.Store.GetApproval(ctx, cd.ApprovalID)
	if err != nil || a.Kind != policy.ConnectorDeploy || a.State != store.ApprovalPending {
		t.Fatalf("approval: %+v %v", a, err)
	}
	// Nothing reaches the crew while it waits.
	if len(d.gitops.MergeRequests) != 0 {
		t.Fatalf("merge request before approval: %+v", d.gitops.MergeRequests)
	}
	for _, o := range d.cluster.Objects {
		if o.GetNamespace() == "crew-research" {
			t.Fatalf("wrote %s into the crew before approval", o.GetName())
		}
	}
	// The maker can't approve their own deploy.
	if _, err := d.approvals.Decide(ctx, d.member, approval.Decision{ApprovalID: a.ID, Approved: true}); err == nil {
		t.Fatal("the maker approved their own deploy")
	}
	if c, _ := d.svc.Store.GetConnectorDeploy(ctx, v.ID, d.crew.ID); c.Status != store.ConnectorInReview {
		t.Fatalf("after the maker's try: %s", c.Status)
	}
	// The maker may test a new build while it waits: the crew's copy keeps
	// the build its approval names.
	if _, err := d.svc.TestCopy(ctx, d.member, TestCopyInput{CrewID: d.crew.ID, ImageRef: deployPrefix + "census-mcp" + digest2, Spec: censusSpec}); err != nil {
		t.Fatalf("test copy while in review: %v", err)
	}

	// A maintainer approves: Secrets go into the crew, the rest into a
	// merge request.
	if _, err := d.approvals.Decide(ctx, bob, approval.Decision{ApprovalID: a.ID, Approved: true}); err != nil {
		t.Fatal(err)
	}
	cd, _ = d.svc.Store.GetConnectorDeploy(ctx, v.ID, d.crew.ID)
	if cd.Status != store.ConnectorApproved || cd.MergeRequestURL == "" || cd.ImageRef != deployPrefix+"census-mcp"+digest || len(d.gitops.MergeRequests) != 1 {
		t.Fatalf("after approval: %+v, MRs %+v", cd, d.gitops.MergeRequests)
	}
	files := d.gitops.Branches[d.gitops.MergeRequests[0].Branch]
	dir := "crews/research/connectors/census/"
	for _, f := range []string{"kustomization.yaml", "deployment.yaml", "service.yaml", "networkpolicy.yaml", "remotemcpserver.yaml"} {
		if files[dir+f] == "" {
			t.Fatalf("no %s in %v", f, keysOf(files))
		}
	}
	dep := files[dir+"deployment.yaml"]
	if !strings.Contains(dep, "census-mcp"+digest) || !strings.Contains(dep, "namespace: crew-research") || !strings.Contains(dep, `value: "false"`) {
		t.Fatalf("deployment:\n%s", dep)
	}
	if rs := files[dir+"remotemcpserver.yaml"]; !strings.Contains(rs, "name: mcp-census-caller-header") || !strings.Contains(rs, "X-Workbench-Crew") {
		t.Fatalf("remote MCP server:\n%s", rs)
	}
	header, ok := d.cluster.Get("Secret", "crew-research", "mcp-census-caller-header").(*corev1.Secret)
	if !ok || !strings.HasPrefix(string(header.Data["authorization"]), "Bearer ") {
		t.Fatalf("header secret: %+v", header)
	}
	if up, ok := d.cluster.Get("Secret", "crew-research", "mcp-census-upstream").(*corev1.Secret); !ok || string(up.Data["token"]) != "k-123" {
		t.Fatalf("upstream secret: %+v", up)
	}
	for _, body := range files {
		if strings.Contains(body, "k-123") || strings.Contains(body, strings.TrimPrefix(string(header.Data["authorization"]), "Bearer ")) {
			t.Fatal("a credential is in Git")
		}
	}

	// Reversing it opens a merge request that takes it out.
	a, _ = d.svc.Store.GetApproval(ctx, a.ID)
	if err := d.svc.ReverseApproved(ctx, a); err != nil {
		t.Fatal(err)
	}
	cd, _ = d.svc.Store.GetConnectorDeploy(ctx, v.ID, d.crew.ID)
	if cd.Status != store.ConnectorReversed || len(d.gitops.MergeRequests) != 2 {
		t.Fatalf("after reversal: %+v", cd)
	}
	if k := d.gitops.Branches[d.gitops.MergeRequests[1].Branch][dir+"kustomization.yaml"]; !strings.Contains(k, "resources: []") {
		t.Fatalf("removal kustomization:\n%s", k)
	}
}

func TestDeployNeedsADefaultBranchBuild(t *testing.T) {
	d := newDeployFixture(t)
	v := d.testCopy(t, testPrefix+"census-mcp"+digest)
	for _, tool := range []string{"get_population", "list_datasets"} {
		if _, err := d.svc.Try(context.Background(), d.member, v.ID, tool, nil); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := d.svc.RequestDeploy(context.Background(), d.member, DeployInput{ConnectorID: v.ID, CrewID: d.crew.ID}); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "default_branch") {
		t.Fatalf("merge request build: %v", err)
	}
}

func TestRefusedDeployStartsOver(t *testing.T) {
	d := newDeployFixture(t)
	ctx := context.Background()
	v := d.tested(t)
	if _, err := d.svc.RequestDeploy(ctx, d.member, DeployInput{ConnectorID: v.ID, CrewID: d.crew.ID}); err != nil {
		t.Fatal(err)
	}
	dep, _ := d.svc.Store.GetConnectorDeploy(ctx, v.ID, d.crew.ID)
	if _, err := d.approvals.Decide(ctx, bob, approval.Decision{ApprovalID: dep.ApprovalID, Approved: false, Reason: "Not this quarter"}); err != nil {
		t.Fatal(err)
	}
	got, err := d.svc.Get(ctx, d.member, v.ID)
	if err != nil || len(got.Crews) != 1 || got.Crews[0].Status != store.ConnectorRefused || !strings.Contains(got.Crews[0].Note, "Not this quarter") {
		t.Fatalf("after refusal: %+v %v", got, err)
	}
	if len(d.gitops.MergeRequests) != 0 {
		t.Fatal("a refused deploy opened a merge request")
	}
	again := d.testCopy(t, deployPrefix+"census-mcp"+digest)
	if again.Status != store.ConnectorTesting {
		t.Fatalf("new test copy: %s", again.Status)
	}
	// The crew may ask again.
	if retry, err := d.svc.RequestDeploy(ctx, d.member, DeployInput{ConnectorID: v.ID, CrewID: d.crew.ID}); err != nil || retry.Crews[0].Status != store.ConnectorInReview {
		t.Fatalf("asked again: %+v %v", retry, err)
	}
}

func TestDeploysOffWithoutGitOps(t *testing.T) {
	f := newFixture(t)
	v := f.testCopy(t, testPrefix+"census-mcp"+digest)
	if _, err := f.svc.RequestDeploy(context.Background(), f.member, DeployInput{ConnectorID: v.ID, CrewID: f.crew.ID}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("deploys off: %v", err)
	}
}

// A shared connector is added by a second crew with that crew's own
// approval and its own credential; its maker's crew isn't involved.
func TestSharedConnectorAddedByAnotherCrew(t *testing.T) {
	d := newDeployFixture(t)
	ctx := context.Background()
	s := d.svc.Store
	ops, err := s.CreateCrew(ctx, store.Crew{Slug: "ops", Name: "Ops", Namespace: "crew-ops", CreatedBy: "pat"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []store.Person{{ID: "zed"}, {ID: "max"}} {
		if err := s.UpsertPerson(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	for _, m := range []store.CrewMember{{Kind: store.CrewMemberPerson, Subject: "zed", Role: store.CrewRoleMember, AddedBy: "pat"},
		{Kind: store.CrewMemberPerson, Subject: "max", Role: store.CrewRoleMaint, AddedBy: "pat"}} {
		if err := s.AddCrewMember(ctx, ops.ID, m); err != nil {
			t.Fatal(err)
		}
	}
	d.roles[ops.ID] = map[string]string{"zed": store.CrewRoleMember, "max": store.CrewRoleMaint}
	v := d.tested(t)

	// Unshared, it is the maker's alone.
	if _, err := d.svc.RequestDeploy(ctx, d.other, DeployInput{ConnectorID: v.ID, CrewID: ops.ID}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unshared: %v", err)
	}
	if _, err := d.svc.Share(ctx, d.other, v.ID, true); !errors.Is(err, ErrNotFound) {
		t.Fatalf("someone else shared it: %v", err)
	}
	shared, err := d.svc.Share(ctx, d.member, v.ID, true)
	if err != nil || !shared.Shared {
		t.Fatalf("share: %+v %v", shared, err)
	}
	list, err := d.svc.List(ctx, d.other, []string{ops.ID}, "census")
	if err != nil || len(list) != 1 || list[0].Mine || !list[0].Shared || !list[0].Tested || list[0].NeedsCredential != "census-key" {
		t.Fatalf("list: %+v %v", list, err)
	}
	// Shared, it still goes only into crews the asker is in.
	if _, err := d.svc.RequestDeploy(ctx, d.other, DeployInput{ConnectorID: v.ID, CrewID: d.crew.ID}); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "crew's own people") {
		t.Fatalf("added to someone else's crew: %v", err)
	}
	// Others add it as it is; only its maker tests it.
	if _, err := d.svc.Try(ctx, d.other, v.ID, "get_population", nil); !errors.Is(err, ErrConflict) {
		t.Fatalf("someone else tried it: %v", err)
	}

	// The crew needs its own copy of the credential.
	if _, err := d.svc.RequestDeploy(ctx, d.other, DeployInput{ConnectorID: v.ID, CrewID: ops.ID}); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "no secret called census-key") {
		t.Fatalf("no secret: %v", err)
	}
	d.crewSecrets[ops.ID] = map[string]string{"census-key": "k-ops"}
	got, err := d.svc.RequestDeploy(ctx, d.other, DeployInput{ConnectorID: v.ID, CrewID: ops.ID})
	if err != nil || len(got.Crews) != 1 || got.Crews[0].Crew != "ops" {
		t.Fatalf("ops asked: %+v %v", got, err)
	}
	if _, err := d.svc.RequestDeploy(ctx, d.member, DeployInput{ConnectorID: v.ID, CrewID: d.crew.ID}); err != nil {
		t.Fatal(err)
	}
	// Its maker sees both crews; anyone else only their own.
	if mine, _ := d.svc.Get(ctx, d.member, v.ID); len(mine.Crews) != 2 {
		t.Fatalf("maker's view: %+v", mine.Crews)
	}
	if theirs, _ := d.svc.Get(ctx, d.other, v.ID); len(theirs.Crews) != 1 || theirs.Crews[0].Crew != "ops" {
		t.Fatalf("ops's view: %+v", theirs.Crews)
	}

	// Ops's maintainer approves ops's copy, with ops's credential.
	dep, _ := s.GetConnectorDeploy(ctx, v.ID, ops.ID)
	a, err := s.GetApproval(ctx, dep.ApprovalID)
	if err != nil || len(a.Calls) != 1 || a.Calls[0].Args["crewId"] != ops.ID {
		t.Fatalf("approval: %+v %v", a, err)
	}
	if _, err := d.approvals.Decide(ctx, identity.Caller{ID: "max"}, approval.Decision{ApprovalID: a.ID, Approved: true}); err != nil {
		t.Fatal(err)
	}
	if dep, _ = s.GetConnectorDeploy(ctx, v.ID, ops.ID); dep.Status != store.ConnectorApproved {
		t.Fatalf("ops's copy: %+v", dep)
	}
	if up, ok := d.cluster.Get("Secret", "crew-ops", "mcp-census-upstream").(*corev1.Secret); !ok || string(up.Data["token"]) != "k-ops" {
		t.Fatalf("ops's upstream secret: %+v", up)
	}
	if research, _ := s.GetConnectorDeploy(ctx, v.ID, d.crew.ID); research.Status != store.ConnectorInReview {
		t.Fatalf("research's copy moved: %+v", research)
	}
	if len(d.gitops.MergeRequests) != 1 || d.gitops.Branches[d.gitops.MergeRequests[0].Branch]["crews/ops/connectors/census/deployment.yaml"] == "" {
		t.Fatalf("merge requests: %+v", d.gitops.MergeRequests)
	}

	// Sharing stops; ops keeps its copy, and nobody new can ask.
	if _, err := d.svc.Share(ctx, d.member, v.ID, false); err != nil {
		t.Fatal(err)
	}
	if theirs, err := d.svc.Get(ctx, d.other, v.ID); err != nil || len(theirs.Crews) != 1 {
		t.Fatalf("ops after unsharing: %+v %v", theirs, err)
	}
}

func keysOf(m map[string]string) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}
