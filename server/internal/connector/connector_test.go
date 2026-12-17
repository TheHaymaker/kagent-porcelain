package connector

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"

	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
	"github.com/thehaymaker/kagent-porcelain/server/internal/testdb"
)

const (
	testPrefix = "us-central1-docker.pkg.dev/proj/workbench-mr/"
	digest     = "@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	digest2    = "@sha256:fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210"
	commit     = "0123456789abcdef0123456789abcdef01234567"
)

const censusSpec = `
name: census
description: Population and income figures from the Census Data API.
egress:
  - origin: https://api.census.gov
credential:
  secret: census-key
  header: X-Api-Key
tools:
  - name: get_population
    description: Population of a place.
    readOnly: true
  - name: list_datasets
    description: The datasets the API offers.
    readOnly: true
  - name: save_note
    description: Writes a note.
`

// fakeCaller answers like a test copy would.
type fakeCaller struct {
	mu     sync.Mutex
	tools  []string
	answer map[string]Result
	err    error
	token  string
	calls  []string
}

func (f *fakeCaller) ListTools(_ context.Context, _ string, token string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.token = token
	return f.tools, nil
}

func (f *fakeCaller) CallTool(_ context.Context, url, token, tool string, _ map[string]any) (Result, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.token = token
	f.calls = append(f.calls, url+" "+tool)
	if f.err != nil {
		return Result{}, f.err
	}
	return f.answer[tool], nil
}

type fixture struct {
	svc     *Service
	cluster *MemoryCluster
	caller  *fakeCaller
	rec     *audit.Memory
	crew    store.Crew
	member  identity.Caller
	other   identity.Caller
	secrets map[string]string
	// roles and crewSecrets cover crews other than research.
	roles       map[string]map[string]string
	crewSecrets map[string]map[string]string
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	ctx := context.Background()
	s := testdb.New(t)
	cr, err := s.CreateCrew(ctx, store.Crew{Slug: "research", Name: "Research", Namespace: "crew-research", CreatedBy: "pat"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{cluster: &MemoryCluster{}, caller: &fakeCaller{tools: []string{"get_population", "list_datasets"},
		answer: map[string]Result{"get_population": {Text: `{"name":"Iowa","population":3207004}`, Latency: 40 * time.Millisecond}}},
		rec: &audit.Memory{}, crew: cr, member: identity.Caller{ID: "ava"}, other: identity.Caller{ID: "zed"},
		secrets: map[string]string{"census-key": "k-123"}, roles: map[string]map[string]string{}, crewSecrets: map[string]map[string]string{}}
	f.svc = &Service{Store: s, Cluster: f.cluster, Caller: f.caller, Audit: f.rec, poll: time.Millisecond,
		Config: Config{DraftNamespace: "workbench-connector-drafts", TestImagePrefixes: []string{testPrefix},
			DeployImagePrefixes: []string{"us-central1-docker.pkg.dev/proj/workbench/"}, CallerNamespace: "kagent",
			CallerPodLabels: map[string]string{"app.kubernetes.io/name": "workbench"}, ReadyTimeout: 20 * time.Millisecond,
			CredentialsForUnreviewedBuilds: true},
		SecretValue: func(_ context.Context, crewID, name string) ([]byte, error) {
			if v, ok := f.secrets[name]; ok && crewID == cr.ID {
				return []byte(v), nil
			}
			if v, ok := f.crewSecrets[crewID][name]; ok {
				return []byte(v), nil
			}
			return nil, store.ErrNotFound
		},
		Role: func(_ context.Context, person string, _ []string, crewID string) (string, error) {
			if person == "ava" && crewID == cr.ID {
				return store.CrewRoleMember, nil
			}
			return f.roles[crewID][person], nil
		},
	}
	if err := f.svc.Config.Validate(); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *fixture) testCopy(t *testing.T, image string) View {
	t.Helper()
	v, err := f.svc.TestCopy(context.Background(), f.member, TestCopyInput{CrewID: f.crew.ID, Project: "research/census-mcp", ImageRef: image, Spec: censusSpec})
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestTestCopyRunsApartWithWritesOff(t *testing.T) {
	f := newFixture(t)
	v := f.testCopy(t, testPrefix+"census-mcp"+digest)
	if !v.Ready || v.Status != store.ConnectorTesting || len(v.Problems) != 0 || v.Tested {
		t.Fatalf("view: %+v", v)
	}
	ns := "workbench-connector-drafts"
	name := testCopyName("con", "census", v.ID)
	d, ok := f.cluster.Get("Deployment", ns, name).(*appsv1.Deployment)
	if !ok {
		t.Fatalf("no deployment %s in %v", name, f.cluster.Objects)
	}
	env := map[string]string{}
	for _, e := range d.Spec.Template.Spec.Containers[0].Env {
		env[e.Name] = e.Value
	}
	if env["CONNECTOR_ALLOW_WRITES"] != "false" || env["UPSTREAM_AUTH_HEADER"] != "X-Api-Key" || env["UPSTREAM_BASE_URL"] != "https://api.census.gov" {
		t.Fatalf("env: %v", env)
	}
	if strings.Contains(strings.Join(mapValues(env), " "), "k-123") {
		t.Fatal("the credential is in the environment")
	}
	up, ok := f.cluster.Get("Secret", ns, name+"-upstream").(*corev1.Secret)
	if !ok || string(up.Data["token"]) != "k-123" {
		t.Fatalf("upstream secret: %+v", up)
	}
	caller, ok := f.cluster.Get("Secret", ns, name+"-caller").(*corev1.Secret)
	if !ok || len(caller.Data["token"]) < 32 || f.caller.token != string(caller.Data["token"]) {
		t.Fatalf("caller token: %+v, used %q", caller, f.caller.token)
	}
	np, ok := f.cluster.Get("NetworkPolicy", ns, name).(*networkingv1.NetworkPolicy)
	if !ok || np.Spec.Ingress[0].From[0].NamespaceSelector == nil {
		t.Fatalf("network policy: %+v", np)
	}
	for _, o := range f.cluster.Objects {
		if strings.HasPrefix(o.GetNamespace(), "crew-") {
			t.Fatalf("wrote into a crew namespace: %s", o.GetName())
		}
	}
	if len(f.rec.Events) != 1 || f.rec.Events[0].Type != AuditTestCopy {
		t.Fatalf("audit: %+v", f.rec.Events)
	}

	// A second test copy keeps the same caller token and connector.
	again := f.testCopy(t, testPrefix+"census-mcp"+digest)
	if again.ID != v.ID {
		t.Fatalf("new connector %s for %s", again.ID, v.ID)
	}
	if c2 := f.cluster.Get("Secret", ns, name+"-caller").(*corev1.Secret); string(c2.Data["token"]) != string(caller.Data["token"]) {
		t.Fatal("the caller token changed")
	}
}

func mapValues(m map[string]string) []string {
	var out []string
	for _, v := range m {
		out = append(out, v)
	}
	return out
}

func TestTestCopyRefuses(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	in := TestCopyInput{CrewID: f.crew.ID, ImageRef: testPrefix + "census-mcp" + digest, Spec: censusSpec}
	if _, err := f.svc.TestCopy(ctx, f.other, in); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "crew the person is in") {
		t.Fatalf("outsider using the crew's secret: %v", err)
	}
	for _, image := range []string{
		testPrefix + "census-mcp:latest",
		"docker.io/evil/census" + digest,
		testPrefix + "a/b" + digest,
		testPrefix + "census-mcp:v1" + digest,
	} {
		bad := in
		bad.ImageRef = image
		if _, err := f.svc.TestCopy(ctx, f.member, bad); !errors.Is(err, ErrInvalid) {
			t.Fatalf("%s: %v", image, err)
		}
	}
	delete(f.secrets, "census-key")
	if _, err := f.svc.TestCopy(ctx, f.member, in); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "secure form") {
		t.Fatalf("no secret: %v", err)
	}
	if len(f.cluster.Objects) != 0 {
		t.Fatalf("applied objects for a refused request: %v", f.cluster.Objects)
	}
}

func TestTestCopyReportsToolsThatDiffer(t *testing.T) {
	f := newFixture(t)
	f.caller.tools = []string{"get_population", "save_note"}
	v := f.testCopy(t, testPrefix+"census-mcp"+digest)
	got := strings.Join(v.Problems, "\n")
	if !strings.Contains(got, "lists list_datasets") || !strings.Contains(got, "serves save_note") {
		t.Fatalf("problems: %v", v.Problems)
	}
}

func TestTestCopyNotReady(t *testing.T) {
	f := newFixture(t)
	f.cluster.NotReady = map[string]string{}
	name := ""
	// The name depends on the ID, so mark every name not ready.
	f.svc.Cluster = notReady{f.cluster, "ImagePullBackOff"}
	v := f.testCopy(t, testPrefix+"census-mcp"+digest)
	if v.Ready || v.Starting != "ImagePullBackOff" {
		t.Fatalf("view: %+v %s", v, name)
	}
	if _, err := f.svc.Try(context.Background(), f.member, v.ID, "get_population", nil); !errors.Is(err, ErrConflict) {
		t.Fatalf("try on a copy that isn't ready: %v", err)
	}
}

type notReady struct {
	*MemoryCluster
	why string
}

func (n notReady) Ready(context.Context, string, string) (bool, string, error) {
	return false, n.why, nil
}

func TestTryRecordsEachTool(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	v := f.testCopy(t, testPrefix+"census-mcp"+digest)

	r, err := f.svc.Try(ctx, f.member, v.ID, "get_population", map[string]any{"state": "19"})
	if err != nil || r.Outcome != OutcomePassed || !strings.Contains(r.Result, "3207004") || r.Tested {
		t.Fatalf("%+v %v", r, err)
	}
	f.caller.answer["list_datasets"] = Result{IsError: true, Text: "The other system refused the connector's credential (HTTP 401). Check the census-key secret."}
	if r, _ := f.svc.Try(ctx, f.member, v.ID, "list_datasets", nil); r.Outcome != OutcomeSecretRejected {
		t.Fatalf("refused credential: %+v", r)
	}
	f.caller.answer["list_datasets"] = Result{Text: "acs5, dec"}
	if r, _ := f.svc.Try(ctx, f.member, v.ID, "list_datasets", nil); r.Outcome != OutcomePassed || !r.Tested {
		t.Fatalf("second tool: %+v", r)
	}
	got, err := f.svc.Get(ctx, f.member, v.ID)
	if err != nil || !got.Tested {
		t.Fatalf("get: %+v %v", got, err)
	}

	// Writes stay off and outsiders see nothing.
	if _, err := f.svc.Try(ctx, f.member, v.ID, "save_note", nil); !errors.Is(err, ErrInvalid) {
		t.Fatalf("write tool: %v", err)
	}
	if _, err := f.svc.Try(ctx, f.other, v.ID, "get_population", nil); !errors.Is(err, ErrNotFound) {
		t.Fatalf("outsider: %v", err)
	}
	if _, err := f.svc.Try(ctx, f.member, v.ID, "get_population", map[string]any{"q": strings.Repeat("x", maxArgsBytes)}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("big args: %v", err)
	}

	// The audit keeps the argument names, not their values.
	for _, e := range f.rec.Events {
		if e.Type == AuditToolCalled && strings.Contains(strings.Join(e.Detail["arguments"].([]string), ","), "19") {
			t.Fatalf("argument value in the audit: %+v", e.Detail)
		}
	}

	// A new image clears the checks: they were made against the old one.
	v2 := f.testCopy(t, testPrefix+"census-mcp"+digest2)
	if v2.Tested || v2.Tools[0].Outcome != "" {
		t.Fatalf("checks survived a new image: %+v", v2.Tools)
	}
}

func TestTryFailedCall(t *testing.T) {
	f := newFixture(t)
	v := f.testCopy(t, testPrefix+"census-mcp"+digest)
	f.caller.err = errors.New("connection refused\nmore detail")
	r, err := f.svc.Try(context.Background(), f.member, v.ID, "get_population", nil)
	if err != nil || r.Outcome != OutcomeFailed || strings.Contains(r.Result, "more detail") {
		t.Fatalf("%+v %v", r, err)
	}
}

// openData is censusSpec without a credential.
var openData = strings.Replace(strings.Replace(censusSpec, "name: census\n", "name: open-data\n", 1), "credential:\n  secret: census-key\n  header: X-Api-Key\n", "", 1)

func TestTestCopyNeedsACrewOnlyForACredential(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	// The credential is a crew secret, so its test copy names the crew.
	if _, err := f.svc.TestCopy(ctx, f.member, TestCopyInput{ImageRef: testPrefix + "census-mcp" + digest, Spec: censusSpec}); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "crew secrets") {
		t.Fatalf("credential without a crew: %v", err)
	}
	// Without one, the connector belongs to its maker and no crew.
	v, err := f.svc.TestCopy(ctx, f.member, TestCopyInput{ImageRef: testPrefix + "open-data" + digest, Spec: openData})
	if err != nil {
		t.Fatal(err)
	}
	if v.OwnerID != "ava" || v.TestCrew != "" || v.Shared || len(v.Crews) != 0 {
		t.Fatalf("view: %+v", v)
	}
	if f.cluster.Get("Deployment", "workbench-connector-drafts", testCopyName("con", "open-data", v.ID)) == nil {
		t.Fatalf("no test copy in %v", f.cluster.Objects)
	}
	// The credential's crew is kept: a later test copy needn't name it.
	c, err := f.svc.TestCopy(ctx, f.member, TestCopyInput{CrewID: f.crew.ID, ImageRef: testPrefix + "census-mcp" + digest, Spec: censusSpec})
	if err != nil || c.TestCrew != "research" {
		t.Fatalf("census: %+v %v", c, err)
	}
	if again, err := f.svc.TestCopy(ctx, f.member, TestCopyInput{ImageRef: testPrefix + "census-mcp" + digest2, Spec: censusSpec}); err != nil || again.ID != c.ID || again.TestCrew != "research" {
		t.Fatalf("again: %+v %v", again, err)
	}

	// Someone else neither sees nor tests an unshared connector, and their
	// own connector of the same name is theirs.
	if _, err := f.svc.Get(ctx, f.other, v.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("outsider read: %v", err)
	}
	theirs, err := f.svc.TestCopy(ctx, f.other, TestCopyInput{ImageRef: testPrefix + "open-data" + digest, Spec: openData})
	if err != nil || theirs.ID == v.ID || theirs.OwnerID != "zed" {
		t.Fatalf("their own: %+v %v", theirs, err)
	}
}

func TestLegacyCrewConnectorKeepsItsTestCopy(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	v := f.testCopy(t, testPrefix+"census-mcp"+digest)
	// A connector made before connectors left crews still names its crew.
	if _, err := f.svc.Store.Pool().Exec(ctx, `UPDATE connector SET crew_id = $1 WHERE id = $2`, f.crew.ID, v.ID); err != nil {
		t.Fatal(err)
	}
	again := f.testCopy(t, testPrefix+"census-mcp"+digest)
	if again.ID != v.ID {
		t.Fatalf("new connector %s for %s", again.ID, v.ID)
	}
	if f.cluster.Get("Deployment", "workbench-connector-drafts", testCopyName("research", "census", v.ID)) == nil {
		t.Fatalf("the crew's test copy name changed: %v", f.cluster.Objects)
	}
}

func TestTestCopyFromCommitTag(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	v := f.testCopy(t, testPrefix+"census-mcp:"+commit)
	if v.ImageRef != testPrefix+"census-mcp@"+Digest || v.ImageSource != testPrefix+"census-mcp:"+commit {
		t.Fatalf("view: %+v", v)
	}
	for _, tool := range []string{"get_population", "list_datasets"} {
		f.caller.answer[tool] = Result{Text: "ok"}
		if r, err := f.svc.Try(ctx, f.member, v.ID, tool, nil); err != nil || r.Outcome != OutcomePassed {
			t.Fatalf("%s: %+v %v", tool, r, err)
		}
	}
	if got, _ := f.svc.Get(ctx, f.member, v.ID); !got.Tested {
		t.Fatalf("not tested: %+v", got)
	}
	// The same commit rebuilt runs as another digest: the results were for
	// the old build.
	name := testCopyName("con", "census", v.ID)
	f.cluster.Images = map[string]string{name: testPrefix + "census-mcp" + digest2}
	got, err := f.svc.Get(ctx, f.member, v.ID)
	if err != nil || got.Tested || got.ImageRef != testPrefix+"census-mcp"+digest2 || got.Tools[0].Outcome != "" {
		t.Fatalf("after a rebuild: %+v %v", got, err)
	}
	// Calling test copy again with the same tag keeps the new results.
	if _, err := f.svc.Try(ctx, f.member, v.ID, "get_population", nil); err != nil {
		t.Fatal(err)
	}
	if again := f.testCopy(t, testPrefix+"census-mcp:"+commit); again.Tools[0].Outcome != OutcomePassed {
		t.Fatalf("results lost: %+v", again.Tools)
	}
}

func TestTryRefusesAnotherImage(t *testing.T) {
	f := newFixture(t)
	v := f.testCopy(t, testPrefix+"census-mcp"+digest)
	f.cluster.Images = map[string]string{testCopyName("con", "census", v.ID): testPrefix + "census-mcp" + digest2}
	if _, err := f.svc.Try(context.Background(), f.member, v.ID, "get_population", nil); !errors.Is(err, ErrConflict) {
		t.Fatalf("try on another image: %v", err)
	}
}

func TestCredentialNeedsDefaultBranchBuild(t *testing.T) {
	f := newFixture(t)
	f.svc.Config.CredentialsForUnreviewedBuilds = false
	ctx := context.Background()
	in := TestCopyInput{CrewID: f.crew.ID, ImageRef: testPrefix + "census-mcp" + digest, Spec: censusSpec}
	if _, err := f.svc.TestCopy(ctx, f.member, in); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "default branch") {
		t.Fatalf("merge request build with a credential: %v", err)
	}
	// Reviewed code may hold it.
	in.ImageRef = "us-central1-docker.pkg.dev/proj/workbench/census-mcp" + digest
	f.svc.Config.TestImagePrefixes = append(f.svc.Config.TestImagePrefixes, "us-central1-docker.pkg.dev/proj/workbench/")
	if _, err := f.svc.TestCopy(ctx, f.member, in); err != nil {
		t.Fatal(err)
	}
	// A connector with no credential tests from its merge request's build.
	in.ImageRef = testPrefix + "open-data" + digest
	in.Spec = openData
	if _, err := f.svc.TestCopy(ctx, f.member, in); err != nil {
		t.Fatal(err)
	}
}
