package crew

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// What kagent's install leaves: the kagent atespace alone.
const kagentPolicy = "policies:\n- atespace: kagent\n  allowedNamespaces:\n  - kagent\n"

func credentialCluster(t *testing.T, policy string, withConfigMap bool) (client.Client, *int) {
	t.Helper()
	sch := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(sch); err != nil {
		t.Fatal(err)
	}
	objs := []client.Object{&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Namespace: DefaultCredentialNamespace, Name: DefaultCredentialDeployment}}}
	if withConfigMap {
		objs = append(objs, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: DefaultCredentialNamespace, Name: DefaultCredentialConfigMap},
			Data: map[string]string{CredentialPolicyKey: policy}})
	}
	patches := 0
	c := fake.NewClientBuilder().WithScheme(sch).WithObjects(objs...).WithInterceptorFuncs(interceptor.Funcs{
		Patch: func(ctx context.Context, cl client.WithWatch, obj client.Object, p client.Patch, opts ...client.PatchOption) error {
			patches++
			return cl.Patch(ctx, obj, p, opts...)
		}}).Build()
	return c, &patches
}

func policyText(t *testing.T, c client.Client) string {
	t.Helper()
	cm := &corev1.ConfigMap{}
	if err := c.Get(context.Background(), client.ObjectKey{Namespace: DefaultCredentialNamespace, Name: DefaultCredentialConfigMap}, cm); err != nil {
		t.Fatal(err)
	}
	return cm.Data[CredentialPolicyKey]
}

func restartedAt(t *testing.T, c client.Client) string {
	t.Helper()
	d := &appsv1.Deployment{}
	if err := c.Get(context.Background(), client.ObjectKey{Namespace: DefaultCredentialNamespace, Name: DefaultCredentialDeployment}, d); err != nil {
		t.Fatal(err)
	}
	return d.Spec.Template.Annotations[RestartedAtAnnotation]
}

// Provisioning a crew at runtime adds its namespace to the credential
// provider's policy, keeping kagent's entry, in up.sh's JSON shape, and
// restarts the provider; with nothing to add it changes nothing.
func TestCredentialPolicyAddedOnlyOnChange(t *testing.T) {
	ctx := context.Background()
	kube, patches := credentialCluster(t, kagentPolicy, true)
	now := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	access := KubeCredentialAccess{Client: kube, Keep: []string{"kagent"}, Now: func() time.Time { return now }}
	p := &Provisioner{Kube: &FakeKube{}, Credentials: access}

	res, err := p.Provision(ctx, store.Crew{ID: "c1", Slug: "platform", Name: "Platform", Namespace: "crew-platform"}, KeyBudget{})
	if err != nil {
		t.Fatal(err)
	}
	want := `policies: [{"allowedNamespaces":["crew-platform"],"atespace":"crew-platform"},{"allowedNamespaces":["kagent"],"atespace":"kagent"}]` + "\n"
	if got := policyText(t, kube); got != want {
		t.Fatalf("policy\n got %q\nwant %q", got, want)
	}
	if restartedAt(t, kube) != "2026-12-12T10:00:00Z" || *patches != 2 {
		t.Fatalf("restart %q, %d patches", restartedAt(t, kube), *patches)
	}
	if !strings.Contains(strings.Join(res.Steps, "\n"), "now lets crew-platform use its own Secrets; the provider was restarted") {
		t.Fatalf("%v", res.Steps)
	}

	// Again, and with an existing crew: nothing to add, no patch, no restart.
	now = now.Add(time.Hour)
	changed, err := access.Allow(ctx, []string{"crew-platform", "kagent"})
	if err != nil || changed || *patches != 2 || restartedAt(t, kube) != "2026-12-12T10:00:00Z" {
		t.Fatalf("changed %v err %v patches %d", changed, err, *patches)
	}

	// A second crew is added beside the first; entries made by hand stay.
	kube, patches = credentialCluster(t, `policies: [{"atespace":"kagent","allowedNamespaces":["kagent"]},{"atespace":"crew-x","allowedNamespaces":["crew-x","shared"]}]`, true)
	access.Client = kube
	if changed, err := access.Allow(ctx, []string{"crew-apps"}); err != nil || !changed || *patches != 2 {
		t.Fatalf("changed %v err %v patches %d", changed, err, *patches)
	}
	want = `policies: [{"allowedNamespaces":["crew-apps"],"atespace":"crew-apps"},{"allowedNamespaces":["crew-x","shared"],"atespace":"crew-x"},{"allowedNamespaces":["kagent"],"atespace":"kagent"}]` + "\n"
	if got := policyText(t, kube); got != want {
		t.Fatalf("policy\n got %q\nwant %q", got, want)
	}

	// kagent is put back if a policy lost it.
	if text, changed, _ := CredentialPolicy(`policies: []`, []string{"kagent"}); !changed || !strings.Contains(text, `"atespace":"kagent"`) {
		t.Fatal(text)
	}
}

// Without Substrate (no policy ConfigMap) provisioning skips the step.
func TestCredentialPolicyWithoutSubstrate(t *testing.T) {
	ctx := context.Background()
	kube, patches := credentialCluster(t, "", false)
	access := KubeCredentialAccess{Client: kube, Keep: []string{"kagent"}}
	if _, err := access.Allow(ctx, []string{"crew-apps"}); !errors.Is(err, ErrNoCredentialProvider) || *patches != 0 {
		t.Fatalf("%v %d", err, *patches)
	}
	p := &Provisioner{Kube: &FakeKube{}, Credentials: access}
	res, err := p.Provision(ctx, store.Crew{ID: "c1", Slug: "apps", Name: "Apps", Namespace: "crew-apps"}, KeyBudget{})
	if err != nil || !strings.Contains(strings.Join(res.Steps, "\n"), "skipped: Substrate is not installed") {
		t.Fatalf("%v %v", res.Steps, err)
	}
}
