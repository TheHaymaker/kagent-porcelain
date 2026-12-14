package crew

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"
)

// CredentialAccess lets each crew's agents use their own namespace's
// Secrets through Substrate's credential provider. A crew's ModelConfig
// names its gateway key (crew-<slug>/litellm-key), which Substrate's egress
// gateway adds to the agent's model calls; the provider hands a Secret only
// to an atespace its namespace policy allows, and kagent's install sets that
// policy to the kagent atespace alone. Without an entry, every model call of
// the crew's bots is refused with HTTP 403 ("atespace not permitted for
// namespace").
//
// deploy/gcp/up.sh crew_credential_policy does the same at deploy (and
// after kagent install puts the chart's policy back); provisioning does it
// for a crew made at runtime, and the reconciler for every crew.
type CredentialAccess interface {
	// Allow makes sure each namespace's atespace may use that namespace's
	// Secrets, and reports whether the policy changed. It returns
	// ErrNoCredentialProvider when Substrate is not installed.
	Allow(ctx context.Context, namespaces []string) (bool, error)
}

// ErrNoCredentialProvider means the credential provider's policy ConfigMap
// does not exist: Substrate is not installed, and there is nothing to allow.
var ErrNoCredentialProvider = errors.New("Substrate's credential provider is not installed")

// Defaults for KubeCredentialAccess: what Substrate's install names.
const (
	DefaultCredentialNamespace  = "ate-system"
	DefaultCredentialConfigMap  = "k8s-credential-provider-namespace-policy"
	DefaultCredentialDeployment = "k8s-credential-provider"
	// CredentialPolicyKey is the ConfigMap key holding the policy.
	CredentialPolicyKey = "namespace-policy.yaml"
	// RestartedAtAnnotation is what kubectl rollout restart sets.
	RestartedAtAnnotation = "kubectl.kubernetes.io/restartedAt"
)

// KubeCredentialAccess implements CredentialAccess on the credential
// provider's ConfigMap. It only adds: the policy is every entry already
// there (kagent's, any made by hand) plus one per namespace it is asked
// about, {"atespace": ns, "allowedNamespaces": [ns]}, sorted by atespace and
// written as compact JSON with sorted keys, as up.sh writes it. When it adds
// an entry it patches the ConfigMap and restarts the provider (which reads
// the policy at start) the way kubectl rollout restart does; otherwise it
// changes nothing.
//
// The server's service account needs get and patch on that one ConfigMap
// and patch on that one Deployment in Namespace, and nothing else there
// (deploy/helm/workbench/templates/crews-rbac.yaml).
type KubeCredentialAccess struct {
	Client     client.Client
	Namespace  string
	ConfigMap  string
	Deployment string
	// Keep are atespaces always allowed their own namespace: kagent's.
	Keep []string
	Now  func() time.Time
}

func (k KubeCredentialAccess) names() (string, string, string) {
	ns, cm, dep := k.Namespace, k.ConfigMap, k.Deployment
	if ns == "" {
		ns = DefaultCredentialNamespace
	}
	if cm == "" {
		cm = DefaultCredentialConfigMap
	}
	if dep == "" {
		dep = DefaultCredentialDeployment
	}
	return ns, cm, dep
}

// Allow implements CredentialAccess.
func (k KubeCredentialAccess) Allow(ctx context.Context, namespaces []string) (bool, error) {
	ns, name, dep := k.names()
	cm := &corev1.ConfigMap{}
	err := k.Client.Get(ctx, client.ObjectKey{Namespace: ns, Name: name}, cm)
	if apierrors.IsNotFound(err) {
		return false, ErrNoCredentialProvider
	}
	if err != nil {
		return false, fmt.Errorf("read %s/%s: %w", ns, name, err)
	}
	cur := cm.Data[CredentialPolicyKey]
	want, changed, err := CredentialPolicy(cur, append(slices.Clone(k.Keep), namespaces...))
	if err != nil {
		return false, fmt.Errorf("%s/%s: %w", ns, name, err)
	}
	if !changed {
		return false, nil
	}
	patch, err := json.Marshal(map[string]any{"data": map[string]string{CredentialPolicyKey: want}})
	if err != nil {
		return false, err
	}
	if err := k.Client.Patch(ctx, cm, client.RawPatch(types.MergePatchType, patch)); err != nil {
		return false, fmt.Errorf("patch %s/%s: %w", ns, name, err)
	}
	now := time.Now
	if k.Now != nil {
		now = k.Now
	}
	restart, err := json.Marshal(map[string]any{"spec": map[string]any{"template": map[string]any{"metadata": map[string]any{
		"annotations": map[string]string{RestartedAtAnnotation: now().UTC().Format(time.RFC3339)}}}}})
	if err != nil {
		return true, err
	}
	d := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: dep}}
	if err := k.Client.Patch(ctx, d, client.RawPatch(types.StrategicMergePatchType, restart)); err != nil {
		return true, fmt.Errorf("the policy changed, but restarting %s/%s failed (it reads the policy at start): %w", ns, dep, err)
	}
	return true, nil
}

// CredentialPolicy is the credential provider's policy text cur with an
// entry for each namespace that has none, each allowed only its own
// namespace, and whether anything was added. Entries already there are
// kept as they are. The text is "policies: " and the entries as compact
// JSON (valid YAML), sorted by atespace with sorted keys, and a newline,
// exactly as deploy/gcp/up.sh crew_credential_policy writes it.
func CredentialPolicy(cur string, namespaces []string) (string, bool, error) {
	var doc struct {
		Policies []map[string]any `json:"policies"`
	}
	if strings.TrimSpace(cur) != "" {
		if err := yaml.Unmarshal([]byte(cur), &doc); err != nil {
			return "", false, fmt.Errorf("the credential provider's policy is not YAML: %w", err)
		}
	}
	have := map[string]bool{}
	for _, p := range doc.Policies {
		if a, ok := p["atespace"].(string); ok {
			have[a] = true
		}
	}
	changed := false
	for _, n := range namespaces {
		n = strings.TrimSpace(n)
		if n == "" || have[n] {
			continue
		}
		have[n], changed = true, true
		doc.Policies = append(doc.Policies, map[string]any{"atespace": n, "allowedNamespaces": []any{n}})
	}
	slices.SortStableFunc(doc.Policies, func(a, b map[string]any) int {
		as, _ := a["atespace"].(string)
		bs, _ := b["atespace"].(string)
		return strings.Compare(as, bs)
	})
	if doc.Policies == nil {
		doc.Policies = []map[string]any{}
	}
	b, err := json.Marshal(doc.Policies)
	if err != nil {
		return "", false, err
	}
	return "policies: " + string(b) + "\n", changed, nil
}
