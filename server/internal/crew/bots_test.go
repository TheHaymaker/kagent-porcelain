package crew

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// platformObjects puts into the fake kagent namespace what up.sh and
// kagent's chart create there: the default Harness on its WorkerPool, and
// the tool servers' RemoteMCPServers (no jira-mcp: Jira is not configured).
func platformObjects(k *FakeKube, servers ...string) {
	k.PutObject(HarnessGVK, "kagent", "kagent-default", Object{Spec: map[string]any{
		"kagent":    map[string]any{},
		"substrate": map[string]any{"workerPoolRef": map[string]any{"name": "kagent-default"}, "snapshotPolicy": map[string]any{"location": "gs://snapshots/kagent/"}},
	}})
	// kagent's chart labels its pool for kagent's worker selector, naming
	// the pool's own namespace.
	k.PutObject(WorkerPoolGVK, "kagent", "kagent-default", Object{Spec: map[string]any{
		"replicas": int64(2), "workerImage": "ateworker@sha256:00",
		"template":       map[string]any{"serviceAccountName": "kagent-worker", "nodeSelector": map[string]any{"pool": "workload"}},
		"sandboxClasses": []any{map[string]any{"name": "gvisor"}},
	}, Labels: map[string]string{"app.kubernetes.io/managed-by": "Helm",
		"kagent.dev/worker-pool-name": "kagent-default", "kagent.dev/worker-pool-namespace": "kagent"}})
	for _, s := range servers {
		k.PutObject(RemoteMCPServerGVK, "kagent", s, Object{Spec: map[string]any{
			"protocol": "STREAMABLE_HTTP", "url": "http://" + s + ".workbench-tools.svc.cluster.local:8080/mcp"}})
	}
}

func botPrerequisites() *BotPrerequisites {
	return &BotPrerequisites{From: "kagent", Harness: DefaultBotHarness, Servers: DefaultBotServers, OptionalServers: DefaultOptionalBotServers}
}

// P1.18: a crew's namespace gets copies of what the bot pack names, so the
// bots phase can apply the pack there.
func TestBotPrerequisitesCopied(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	platformObjects(r.kube, "workbench-api", "gitlab-mcp", "build-mcp", "cloudrun-mcp")
	// workbench-api needs the Actor's token, so kagent's controller does not
	// list its tools (deploy/smoke/smoke.yaml.tmpl); its copies say so too.
	api, _ := r.kube.Object(RemoteMCPServerGVK, "kagent", "workbench-api")
	api.Labels = map[string]string{DiscoveryLabel: "disabled"}
	r.kube.PutObject(RemoteMCPServerGVK, "kagent", "workbench-api", api)
	r.svc.Provisioner.Bots = botPrerequisites()
	one := int32(1)
	r.svc.Provisioner.Bots.WorkerPoolReplicas = &one
	// A gitlab-mcp the crew made by hand stays theirs.
	r.kube.PutObject(RemoteMCPServerGVK, "crew-payments", "gitlab-mcp", Object{Spec: map[string]any{"url": "http://own-gitlab/mcp"}})

	c := r.create(t)
	if c.ProvisionState != store.CrewReady {
		t.Fatalf("%+v", c)
	}
	h, ok := r.kube.Object(HarnessGVK, "crew-payments", "kagent-default")
	if !ok || h.Labels["app.kubernetes.io/managed-by"] != "workbench" || h.Labels["workbench.dev/copied-from"] != "kagent" {
		t.Fatalf("Harness %+v", h)
	}
	if pool, _, _ := unstructured.NestedString(h.Spec, "substrate", "workerPoolRef", "name"); pool != "kagent-default" {
		t.Fatalf("the Harness keeps its pool's name: %+v", h.Spec)
	}
	wp, ok := r.kube.Object(WorkerPoolGVK, "crew-payments", "kagent-default")
	if !ok {
		t.Fatal("the Harness's WorkerPool is copied with it")
	}
	if _, has := wp.Spec["template"].(map[string]any)["serviceAccountName"]; has || wp.Spec["replicas"] != int64(1) ||
		wp.Spec["workerImage"] != "ateworker@sha256:00" {
		t.Fatalf("WorkerPool copy %+v", wp.Spec)
	}
	// kagent's ActorTemplates in crew-payments select workers labelled
	// with that namespace; without it no golden snapshot is ever built.
	if wp.Labels["kagent.dev/worker-pool-name"] != "kagent-default" || wp.Labels["kagent.dev/worker-pool-namespace"] != "crew-payments" ||
		wp.Labels["app.kubernetes.io/managed-by"] != "workbench" {
		t.Fatalf("WorkerPool copy labels %+v", wp.Labels)
	}
	for _, s := range []string{"workbench-api", "build-mcp", "cloudrun-mcp"} {
		got, ok := r.kube.Object(RemoteMCPServerGVK, "crew-payments", s)
		if !ok || got.Spec["url"] != "http://"+s+".workbench-tools.svc.cluster.local:8080/mcp" {
			t.Fatalf("%s: %+v", s, got)
		}
		if want := map[string]string{"workbench-api": "disabled"}[s]; got.Labels[DiscoveryLabel] != want {
			t.Fatalf("%s: discovery label %q, want %q", s, got.Labels[DiscoveryLabel], want)
		}
		// Each copy tells its tool server which crew calls (P1.30), so a
		// GitLab comment's footer names the crew instead of "unknown".
		if h, _ := got.Spec["headersFrom"].([]any); len(h) != 1 || h[0].(map[string]any)["name"] != CrewHeader || h[0].(map[string]any)["value"] != c.Slug {
			t.Fatalf("%s: the crew header: %+v", s, got.Spec)
		}
	}
	if got, _ := r.kube.Object(RemoteMCPServerGVK, "crew-payments", "gitlab-mcp"); got.Spec["url"] != "http://own-gitlab/mcp" {
		t.Fatalf("a hand-made server is kept: %+v", got)
	}
	if _, ok := r.kube.Object(RemoteMCPServerGVK, "crew-payments", "jira-mcp"); ok {
		t.Fatal("jira-mcp is optional: not copied while the platform has none")
	}
	if failed := r.svc.SyncGateways(ctx); failed != 0 {
		t.Fatal("in line", failed)
	}

	// Jira arrives on the platform: the reconciler's next pass copies it.
	platformObjects(r.kube, "jira-mcp")
	if failed := r.svc.SyncGateways(ctx); failed != 0 {
		t.Fatal(failed)
	}
	if _, ok := r.kube.Object(RemoteMCPServerGVK, "crew-payments", "jira-mcp"); !ok {
		t.Fatal("jira-mcp copied once the platform has it")
	}

	// An archived crew gets nothing new.
	if _, err := r.svc.Archive(ctx, platform, c.ID); err != nil {
		t.Fatal(err)
	}
	c.Archived = true
	if steps, err := r.svc.Provisioner.SyncBots(ctx, c); err != nil || len(steps) != 0 {
		t.Fatal(steps, err)
	}
}

// A copy made before the pool was labelled for its namespace (P1.18 as
// first shipped: its Agents stayed ActorTemplatePending) is relabelled by
// the reconciler's next pass.
func TestBotWorkerPoolRelabelled(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	platformObjects(r.kube, "workbench-api", "gitlab-mcp", "build-mcp")
	r.svc.Provisioner.Bots = botPrerequisites()
	c := r.create(t)
	key := objectKey(WorkerPoolGVK, "crew-payments", "kagent-default")
	old := r.kube.Objects[key]
	old.Labels = CopyLabels("kagent")
	old.Labels["kagent.dev/worker-pool-namespace"] = "kagent"
	r.kube.Objects[key] = old

	if _, err := r.svc.Provisioner.SyncBots(ctx, c); err != nil {
		t.Fatal(err)
	}
	wp, _ := r.kube.Object(WorkerPoolGVK, "crew-payments", "kagent-default")
	if wp.Labels["kagent.dev/worker-pool-namespace"] != "crew-payments" || wp.Labels["kagent.dev/worker-pool-name"] != "kagent-default" {
		t.Fatalf("relabelled %+v", wp.Labels)
	}
}

// A platform without a required prerequisite does not fail the crew; the
// reconciler reports it and copies it once it exists. A Harness whose
// WorkerPool is missing is not copied either.
func TestBotPrerequisitesIncomplete(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	platformObjects(r.kube, "workbench-api", "gitlab-mcp")
	delete(r.kube.Objects, objectKey(WorkerPoolGVK, "kagent", "kagent-default"))
	r.svc.Provisioner.Bots = botPrerequisites()

	c, steps, err := r.svc.Create(ctx, platform, NewCrew{Slug: "payments", Name: "Payments"})
	if err != nil || c.ProvisionState != store.CrewReady {
		t.Fatalf("%v %+v", err, c)
	}
	if !slices.ContainsFunc(steps, func(s string) bool {
		return strings.HasPrefix(s, "Not yet:") && strings.Contains(s, "RemoteMCPServer build-mcp") && strings.Contains(s, "WorkerPool kagent-default")
	}) {
		t.Fatal(steps)
	}
	if _, ok := r.kube.Object(HarnessGVK, "crew-payments", "kagent-default"); ok {
		t.Fatal("no Harness without its WorkerPool")
	}
	if _, ok := r.kube.Object(RemoteMCPServerGVK, "crew-payments", "gitlab-mcp"); !ok {
		t.Fatal("what the platform has is copied")
	}
	if failed := r.svc.SyncGateways(ctx); failed != 1 {
		t.Fatal("the reconciler reports the crew", failed)
	}
	if _, err := r.svc.Provisioner.SyncBots(ctx, c); !errors.Is(err, ErrPlatformIncomplete) {
		t.Fatal(err)
	}

	platformObjects(r.kube, "build-mcp")
	if failed := r.svc.SyncGateways(ctx); failed != 0 {
		t.Fatal(failed)
	}
	if _, ok := r.kube.Object(HarnessGVK, "crew-payments", "kagent-default"); !ok {
		t.Fatal("Harness copied once its pool exists")
	}

	// A cluster error is a provisioning failure.
	r.kube.Fail = errors.New("forbidden")
	if _, err := r.svc.Provisioner.SyncBots(ctx, c); err == nil || errors.Is(err, ErrPlatformIncomplete) {
		t.Fatal(err)
	}
}

// The controller-runtime client: copies are created, updated when the
// platform changes, and keep labels others set.
func TestKubeCopiesObjects(t *testing.T) {
	ctx := context.Background()
	cl := fake.NewClientBuilder().Build()
	put := func(gvk schema.GroupVersionKind, ns, name string, spec map[string]any) {
		u := &unstructured.Unstructured{Object: map[string]any{"spec": spec}}
		u.SetGroupVersionKind(gvk)
		u.SetNamespace(ns)
		u.SetName(name)
		if err := cl.Create(ctx, u); err != nil {
			t.Fatal(err)
		}
	}
	put(HarnessGVK, "kagent", "kagent-default", map[string]any{"kagent": map[string]any{},
		"substrate": map[string]any{"workerPoolRef": map[string]any{"name": "kagent-default"}}})
	put(WorkerPoolGVK, "kagent", "kagent-default", map[string]any{"replicas": int64(1), "workerImage": "w@sha256:00"})
	for _, s := range []string{"workbench-api", "gitlab-mcp", "build-mcp"} {
		put(RemoteMCPServerGVK, "kagent", s, map[string]any{"url": "http://" + s + ".workbench-tools.svc.cluster.local:8080/mcp"})
	}
	p := &Provisioner{Kube: Kube{Client: cl}, Bots: botPrerequisites()}
	c := store.Crew{ID: "crew_1", Slug: "payments", Name: "Payments", Namespace: "crew-payments"}
	if _, err := p.Provision(ctx, c, KeyBudget{}); err != nil {
		t.Fatal(err)
	}
	get := func(gvk schema.GroupVersionKind, name string) *unstructured.Unstructured {
		u := &unstructured.Unstructured{}
		u.SetGroupVersionKind(gvk)
		if err := cl.Get(ctx, client.ObjectKey{Namespace: "crew-payments", Name: name}, u); err != nil {
			t.Fatalf("%s %s: %v", gvk.Kind, name, err)
		}
		return u
	}
	for _, s := range []string{"workbench-api", "gitlab-mcp", "build-mcp"} {
		if url, _, _ := unstructured.NestedString(get(RemoteMCPServerGVK, s).Object, "spec", "url"); !strings.Contains(url, s+".workbench-tools.svc") {
			t.Fatal(s, url)
		}
	}
	get(HarnessGVK, "kagent-default")
	wp := get(WorkerPoolGVK, "kagent-default")
	wp.SetLabels(map[string]string{"app.kubernetes.io/managed-by": "workbench", "team": "payments"})
	if err := cl.Update(ctx, wp); err != nil {
		t.Fatal(err)
	}

	// The platform's pool moves to a new worker image.
	pool := &unstructured.Unstructured{}
	pool.SetGroupVersionKind(WorkerPoolGVK)
	_ = cl.Get(ctx, client.ObjectKey{Namespace: "kagent", Name: "kagent-default"}, pool)
	_ = unstructured.SetNestedField(pool.Object, "w@sha256:11", "spec", "workerImage")
	if err := cl.Update(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if _, err := p.SyncBots(ctx, c); err != nil {
		t.Fatal(err)
	}
	wp = get(WorkerPoolGVK, "kagent-default")
	if img, _, _ := unstructured.NestedString(wp.Object, "spec", "workerImage"); img != "w@sha256:11" || wp.GetLabels()["team"] != "payments" {
		t.Fatalf("%s %+v", img, wp.GetLabels())
	}
	// The selector labels kagent's ActorTemplates need come back too.
	if l := wp.GetLabels(); l["kagent.dev/worker-pool-namespace"] != "crew-payments" || l["kagent.dev/worker-pool-name"] != "kagent-default" {
		t.Fatalf("selector labels %+v", l)
	}
}

// The crew header joins the platform server's headers, replacing a value
// it had for it, and keeps the rest (workbench-api's Authorization
// placeholder).
func TestWithCrewHeader(t *testing.T) {
	spec := map[string]any{"url": "http://workbench/mcp", "headersFrom": []any{
		map[string]any{"name": "Authorization", "value": "Bearer kagent-credential-injected"},
		map[string]any{"name": "x-workbench-crew", "value": "platform"},
	}}
	got := WithCrewHeader(spec, "payments")["headersFrom"].([]any)
	if len(got) != 2 || got[0].(map[string]any)["name"] != "Authorization" ||
		got[1].(map[string]any)["name"] != CrewHeader || got[1].(map[string]any)["value"] != "payments" {
		t.Fatalf("%+v", got)
	}
	if again := WithCrewHeader(spec, "payments")["headersFrom"].([]any); len(again) != 2 {
		t.Fatalf("idempotent: %+v", again)
	}
	if WithCrewHeader(nil, "payments") != nil {
		t.Fatal("nil spec")
	}
}
