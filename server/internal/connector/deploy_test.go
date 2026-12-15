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
	if _, err := d.svc.RequestDeploy(ctx, d.member, DeployInput{ConnectorID: v.ID}); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "get_population") {
		t.Fatalf("deploy before every tool passed: %v", err)
	}
	d.tested(t)
	if _, err := d.svc.RequestDeploy(ctx, d.other, DeployInput{ConnectorID: v.ID}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("an outsider asked: %v", err)
	}
	got, err := d.svc.RequestDeploy(ctx, d.member, DeployInput{ConnectorID: v.ID, SessionID: "ses_1", Agent: "workbench/connector-builder"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != store.ConnectorInReview {
		t.Fatalf("status %s", got.Status)
	}
	con, _ := d.svc.Store.GetConnector(ctx, v.ID)
	a, err := d.svc.Store.GetApproval(ctx, con.ApprovalID)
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
	if c, _ := d.svc.Store.GetConnector(ctx, v.ID); c.Status != store.ConnectorInReview {
		t.Fatalf("after the maker's try: %s", c.Status)
	}
	// A new test copy can't move it while it waits.
	if _, err := d.svc.TestCopy(ctx, d.member, TestCopyInput{CrewID: d.crew.ID, ImageRef: deployPrefix + "census-mcp" + digest2, Spec: censusSpec}); !errors.Is(err, ErrConflict) {
		t.Fatalf("test copy while in review: %v", err)
	}

	// A maintainer approves: Secrets go into the crew, the rest into a
	// merge request.
	if _, err := d.approvals.Decide(ctx, bob, approval.Decision{ApprovalID: a.ID, Approved: true}); err != nil {
		t.Fatal(err)
	}
	con, _ = d.svc.Store.GetConnector(ctx, v.ID)
	if con.Status != store.ConnectorApproved || con.MergeRequestURL == "" || len(d.gitops.MergeRequests) != 1 {
		t.Fatalf("after approval: %+v, MRs %+v", con, d.gitops.MergeRequests)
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
	con, _ = d.svc.Store.GetConnector(ctx, v.ID)
	if con.Status != store.ConnectorReversed || len(d.gitops.MergeRequests) != 2 {
		t.Fatalf("after reversal: %+v", con)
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
	if _, err := d.svc.RequestDeploy(context.Background(), d.member, DeployInput{ConnectorID: v.ID}); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "default_branch") {
		t.Fatalf("merge request build: %v", err)
	}
}

func TestRefusedDeployStartsOver(t *testing.T) {
	d := newDeployFixture(t)
	ctx := context.Background()
	v := d.tested(t)
	if _, err := d.svc.RequestDeploy(ctx, d.member, DeployInput{ConnectorID: v.ID}); err != nil {
		t.Fatal(err)
	}
	con, _ := d.svc.Store.GetConnector(ctx, v.ID)
	if _, err := d.approvals.Decide(ctx, bob, approval.Decision{ApprovalID: con.ApprovalID, Approved: false, Reason: "Not this quarter"}); err != nil {
		t.Fatal(err)
	}
	got, err := d.svc.Get(ctx, d.member, v.ID)
	if err != nil || got.Status != store.ConnectorRefused || !strings.Contains(got.Note, "Not this quarter") {
		t.Fatalf("after refusal: %+v %v", got, err)
	}
	if len(d.gitops.MergeRequests) != 0 {
		t.Fatal("a refused deploy opened a merge request")
	}
	again := d.testCopy(t, deployPrefix+"census-mcp"+digest)
	if again.Status != store.ConnectorTesting {
		t.Fatalf("new test copy: %s", again.Status)
	}
}

func TestDeploysOffWithoutGitOps(t *testing.T) {
	f := newFixture(t)
	v := f.testCopy(t, testPrefix+"census-mcp"+digest)
	if _, err := f.svc.RequestDeploy(context.Background(), f.member, DeployInput{ConnectorID: v.ID}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("deploys off: %v", err)
	}
}

func keysOf(m map[string]string) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}
