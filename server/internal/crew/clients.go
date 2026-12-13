package crew

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// Kube implements Kubernetes with a controller-runtime client. The
// server's Kubernetes service account needs create, get and update on
// namespaces, and on service accounts, secrets, kagent ModelConfigs,
// Harnesses and RemoteMCPServers and Substrate WorkerPools in crew-*
// namespaces, and get on the last three in the platform namespace; for the
// bots' Agents (P1.29), get, create and update on ConfigMaps and get,
// create, update and delete on kagent Agents and AgentTemplates
// (deploy/helm/workbench/templates/crews-rbac.yaml).
type Kube struct {
	Client client.Client
}

// WorkloadIdentityAnnotation tells GKE which GCP service account a
// Kubernetes service account acts as.
const WorkloadIdentityAnnotation = "iam.gke.io/gcp-service-account"

// EnsureNamespace implements Kubernetes.
func (k Kube) EnsureNamespace(ctx context.Context, name string, labels map[string]string) error {
	ns := &corev1.Namespace{}
	err := k.Client.Get(ctx, client.ObjectKey{Name: name}, ns)
	if apierrors.IsNotFound(err) {
		return k.Client.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: name, Labels: labels}})
	}
	if err != nil {
		return err
	}
	if ns.Labels == nil {
		ns.Labels = map[string]string{}
	}
	changed := false
	for key, v := range labels {
		if ns.Labels[key] != v {
			ns.Labels[key], changed = v, true
		}
	}
	if !changed {
		return nil
	}
	return k.Client.Update(ctx, ns)
}

// EnsureServiceAccount implements Kubernetes.
func (k Kube) EnsureServiceAccount(ctx context.Context, namespace, name, gcpServiceAccount string) error {
	sa := &corev1.ServiceAccount{}
	err := k.Client.Get(ctx, client.ObjectKey{Namespace: namespace, Name: name}, sa)
	if apierrors.IsNotFound(err) {
		sa = &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name}}
		if gcpServiceAccount != "" {
			sa.Annotations = map[string]string{WorkloadIdentityAnnotation: gcpServiceAccount}
		}
		return k.Client.Create(ctx, sa)
	}
	if err != nil {
		return err
	}
	if gcpServiceAccount == "" || sa.Annotations[WorkloadIdentityAnnotation] == gcpServiceAccount {
		return nil
	}
	if sa.Annotations == nil {
		sa.Annotations = map[string]string{}
	}
	sa.Annotations[WorkloadIdentityAnnotation] = gcpServiceAccount
	return k.Client.Update(ctx, sa)
}

// subset reports whether every field of want is in have with the same value.
func subset(want, have map[string]any) bool {
	for k, w := range want {
		h, ok := have[k]
		if !ok {
			return false
		}
		wm, wIsMap := w.(map[string]any)
		hm, hIsMap := h.(map[string]any)
		switch {
		case wIsMap && hIsMap:
			if !subset(wm, hm) {
				return false
			}
		case wIsMap || hIsMap:
			return false
		case !equality.Semantic.DeepEqual(w, h):
			return false
		}
	}
	return true
}

// GetSecret implements Kubernetes.
func (k Kube) GetSecret(ctx context.Context, namespace, name string) (map[string][]byte, bool, error) {
	sec := &corev1.Secret{}
	err := k.Client.Get(ctx, client.ObjectKey{Namespace: namespace, Name: name}, sec)
	if apierrors.IsNotFound(err) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return sec.Data, true, nil
}

// ModelConfigGVK is kagent's ModelConfig. It is handled as unstructured
// data, so the server's client needs no kagent types in its scheme.
var ModelConfigGVK = schema.GroupVersionKind{Group: "api.kagent.dev", Version: "v1alpha3", Kind: "ModelConfig"}

// EnsureModelConfig implements Kubernetes. The spec is replaced whole, so a
// ModelConfig of the same name that called a provider directly is pointed
// at the gateway; other labels and annotations are kept.
func (k Kube) EnsureModelConfig(ctx context.Context, namespace, name string, spec map[string]any, labels map[string]string) error {
	return k.EnsureObject(ctx, ModelConfigGVK, namespace, name, spec, labels)
}

// GetObject implements Kubernetes.
func (k Kube) GetObject(ctx context.Context, gvk schema.GroupVersionKind, namespace, name string) (Object, bool, error) {
	u := &unstructured.Unstructured{}
	u.SetGroupVersionKind(gvk)
	err := k.Client.Get(ctx, client.ObjectKey{Namespace: namespace, Name: name}, u)
	if apierrors.IsNotFound(err) {
		return Object{}, false, nil
	}
	if err != nil {
		return Object{}, false, err
	}
	spec, _, _ := unstructured.NestedMap(u.Object, "spec")
	return Object{Spec: spec, Labels: u.GetLabels()}, true, nil
}

// EnsureObject implements Kubernetes. The spec is replaced whole when it
// differs; other labels and annotations are kept.
func (k Kube) EnsureObject(ctx context.Context, gvk schema.GroupVersionKind, namespace, name string, spec map[string]any, labels map[string]string) error {
	u := &unstructured.Unstructured{}
	u.SetGroupVersionKind(gvk)
	err := k.Client.Get(ctx, client.ObjectKey{Namespace: namespace, Name: name}, u)
	if apierrors.IsNotFound(err) {
		u = &unstructured.Unstructured{Object: map[string]any{"spec": runtime.DeepCopyJSON(spec)}}
		u.SetGroupVersionKind(gvk)
		u.SetNamespace(namespace)
		u.SetName(name)
		u.SetLabels(maps.Clone(labels))
		return k.Client.Create(ctx, u)
	}
	if err != nil {
		return err
	}
	have, _, _ := unstructured.NestedMap(u.Object, "spec")
	merged := u.GetLabels()
	if merged == nil {
		merged = map[string]string{}
	}
	// Compare only the fields Workbench sets: the API server adds defaults.
	changed := !subset(spec, have)
	for key, v := range labels {
		if merged[key] != v {
			merged[key], changed = v, true
		}
	}
	if !changed {
		return nil
	}
	u.Object["spec"] = runtime.DeepCopyJSON(spec)
	u.SetLabels(merged)
	return k.Client.Update(ctx, u)
}

// DeleteObject deletes a namespaced custom object; one already gone is not
// an error. The bot service uses it only for Agents and AgentTemplates the
// server labelled as its own (P1.29).
func (k Kube) DeleteObject(ctx context.Context, gvk schema.GroupVersionKind, namespace, name string) error {
	u := &unstructured.Unstructured{}
	u.SetGroupVersionKind(gvk)
	u.SetNamespace(namespace)
	u.SetName(name)
	return client.IgnoreNotFound(k.Client.Delete(ctx, u))
}

// GetConfigMap returns a ConfigMap's data and labels; found is false when
// it does not exist.
func (k Kube) GetConfigMap(ctx context.Context, namespace, name string) (map[string]string, map[string]string, bool, error) {
	cm := &corev1.ConfigMap{}
	err := k.Client.Get(ctx, client.ObjectKey{Namespace: namespace, Name: name}, cm)
	if apierrors.IsNotFound(err) {
		return nil, nil, false, nil
	}
	if err != nil {
		return nil, nil, false, err
	}
	return cm.Data, cm.Labels, true, nil
}

// EnsureConfigMap creates a ConfigMap or replaces its data when it differs,
// and sets the given labels on it; other labels and annotations are kept.
func (k Kube) EnsureConfigMap(ctx context.Context, namespace, name string, data, labels map[string]string) error {
	cm := &corev1.ConfigMap{}
	err := k.Client.Get(ctx, client.ObjectKey{Namespace: namespace, Name: name}, cm)
	if apierrors.IsNotFound(err) {
		return k.Client.Create(ctx, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name, Labels: maps.Clone(labels)},
			Data: maps.Clone(data)})
	}
	if err != nil {
		return err
	}
	changed := !maps.Equal(cm.Data, data)
	if cm.Labels == nil {
		cm.Labels = map[string]string{}
	}
	for key, v := range labels {
		if cm.Labels[key] != v {
			cm.Labels[key], changed = v, true
		}
	}
	if !changed {
		return nil
	}
	cm.Data = maps.Clone(data)
	return k.Client.Update(ctx, cm)
}

// PutSecret implements Kubernetes.
func (k Kube) PutSecret(ctx context.Context, namespace, name string, data map[string][]byte) error {
	sec := &corev1.Secret{}
	err := k.Client.Get(ctx, client.ObjectKey{Namespace: namespace, Name: name}, sec)
	if apierrors.IsNotFound(err) {
		return k.Client.Create(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name}, Data: data})
	}
	if err != nil {
		return err
	}
	sec.Data = data
	return k.Client.Update(ctx, sec)
}

// GCPIAM implements IAM over the IAM REST API
// (https://iam.googleapis.com/v1). Client must carry credentials with
// iam.serviceAccounts.create, getIamPolicy and setIamPolicy in Project.
type GCPIAM struct {
	Client  *http.Client
	Project string
	// BaseURL is replaced in tests.
	BaseURL string
}

func (g GCPIAM) base() string {
	if g.BaseURL != "" {
		return strings.TrimRight(g.BaseURL, "/")
	}
	return "https://iam.googleapis.com/v1"
}

// EnsureServiceAccount implements IAM: POST projects/{p}/serviceAccounts,
// treating 409 (already exists) as success.
func (g GCPIAM) EnsureServiceAccount(ctx context.Context, accountID, displayName string) (string, error) {
	email := accountID + "@" + g.Project + ".iam.gserviceaccount.com"
	body := map[string]any{"accountId": accountID, "serviceAccount": map[string]any{"displayName": displayName}}
	status, _, err := doJSON(ctx, g.Client, http.MethodPost, g.base()+"/projects/"+url.PathEscape(g.Project)+"/serviceAccounts", nil, body)
	if err != nil && status != http.StatusConflict {
		return "", err
	}
	return email, nil
}

// AllowWorkloadIdentity implements IAM: read the service account's IAM
// policy and, if missing, add roles/iam.workloadIdentityUser for
// serviceAccount:{project}.svc.id.goog[{namespace}/{ksa}], keeping the etag
// so a concurrent change is not overwritten.
func (g GCPIAM) AllowWorkloadIdentity(ctx context.Context, email, namespace, ksa string) error {
	resource := g.base() + "/projects/" + url.PathEscape(g.Project) + "/serviceAccounts/" + url.PathEscape(email)
	_, raw, err := doJSON(ctx, g.Client, http.MethodPost, resource+":getIamPolicy", nil, map[string]any{})
	if err != nil {
		return err
	}
	var pol struct {
		Bindings []struct {
			Role    string   `json:"role"`
			Members []string `json:"members"`
		} `json:"bindings"`
		Etag    string `json:"etag,omitempty"`
		Version int    `json:"version,omitempty"`
	}
	if err := json.Unmarshal(raw, &pol); err != nil {
		return fmt.Errorf("read IAM policy: %w", err)
	}
	const role = "roles/iam.workloadIdentityUser"
	member := "serviceAccount:" + g.Project + ".svc.id.goog[" + namespace + "/" + ksa + "]"
	found := false
	for i, b := range pol.Bindings {
		if b.Role != role {
			continue
		}
		found = true
		if slices.Contains(b.Members, member) {
			return nil
		}
		pol.Bindings[i].Members = append(pol.Bindings[i].Members, member)
	}
	if !found {
		pol.Bindings = append(pol.Bindings, struct {
			Role    string   `json:"role"`
			Members []string `json:"members"`
		}{Role: role, Members: []string{member}})
	}
	_, _, err = doJSON(ctx, g.Client, http.MethodPost, resource+":setIamPolicy", nil, map[string]any{"policy": pol})
	return err
}

// LiteLLM implements ModelKeys over LiteLLM's key management API
// (/key/delete, /key/generate, /key/update) with the proxy's master key,
// and lists the gateway's chat models (/model/info).
type LiteLLM struct {
	Client    *http.Client
	URL       string
	MasterKey string
	// models caches ChatModels; NewLiteLLM sets it. Without it every call
	// reads the gateway.
	models *modelCache
}

// NewLiteLLM returns a LiteLLM whose ChatModels answers from a cache for
// ModelCacheTTL.
func NewLiteLLM(c *http.Client, url, masterKey string) LiteLLM {
	return LiteLLM{Client: c, URL: url, MasterKey: masterKey, models: &modelCache{now: time.Now}}
}

// ModelCacheTTL is how long ChatModels keeps the gateway's model list.
const ModelCacheTTL = 60 * time.Second

type modelCache struct {
	mu      sync.Mutex
	now     func() time.Time
	names   []string
	fetched time.Time
}

// nonChatModes are LiteLLM model_info.mode values a bot cannot converse
// with. Chat, completion and an unset mode are kept.
var nonChatModes = map[string]bool{"embedding": true, "image_generation": true, "audio_transcription": true,
	"audio_speech": true, "rerank": true}

// ChatModels returns the model aliases the gateway serves for chat, sorted
// and without duplicates, read from /model/info with the master key. A
// failed read is not cached.
func (l LiteLLM) ChatModels(ctx context.Context) ([]string, error) {
	c := l.models
	if c == nil {
		return l.readChatModels(ctx)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.fetched.IsZero() && c.now().Sub(c.fetched) < ModelCacheTTL {
		return slices.Clone(c.names), nil
	}
	names, err := l.readChatModels(ctx)
	if err != nil {
		return nil, err
	}
	c.names, c.fetched = names, c.now()
	return slices.Clone(names), nil
}

func (l LiteLLM) readChatModels(ctx context.Context) ([]string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(l.URL, "/")+"/model/info", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+l.MasterKey)
	hc := l.Client
	if hc == nil {
		hc = http.DefaultClient
	}
	resp, err := hc.Do(req)
	if err != nil {
		// The error names the URL, never the key.
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return nil, fmt.Errorf("GET /model/info: %s", resp.Status)
	}
	var out struct {
		Data []struct {
			ModelName string `json:"model_name"`
			ModelInfo struct {
				Mode string `json:"mode"`
			} `json:"model_info"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&out); err != nil {
		return nil, fmt.Errorf("read /model/info: %w", err)
	}
	names := []string{}
	for _, m := range out.Data {
		if m.ModelName == "" || nonChatModes[strings.ToLower(m.ModelInfo.Mode)] {
			continue
		}
		names = append(names, m.ModelName)
	}
	slices.Sort(names)
	return slices.Compact(names), nil
}

// ModelFamily names a gateway model alias's family from the alias: gemini,
// claude, gpt-oss or other.
func ModelFamily(name string) string {
	n := strings.ToLower(name)
	for _, f := range []string{"gemini", "claude", "gpt-oss"} {
		if strings.Contains(n, f) {
			return f
		}
	}
	return "other"
}

// BudgetDuration resets a key's spend on the first of each calendar month
// (LiteLLM's "1mo" lands on calendar boundaries, UTC unless the gateway is
// configured otherwise), the month Workbench's budgets count.
const BudgetDuration = "1mo"

// budgetFields are a key's budget as LiteLLM's key API takes it: max_budget
// in US dollars, or null for none.
func budgetFields(b KeyBudget) map[string]any {
	f := map[string]any{"max_budget": nil, "budget_duration": BudgetDuration}
	if b.Capped {
		f["max_budget"] = float64(max(b.MonthlyCents, 0)) / 100
	}
	return f
}

// CreateKey implements ModelKeys. The key's metadata carries the crew ID,
// which the gateway's usage callback reports as crewId, so spend made with
// it counts against the crew's budget.
func (l LiteLLM) CreateKey(ctx context.Context, alias string, metadata map[string]string, budget KeyBudget) (string, error) {
	auth := map[string]string{"Authorization": "Bearer " + l.MasterKey}
	base := strings.TrimRight(l.URL, "/")
	status, _, err := doJSON(ctx, l.Client, http.MethodPost, base+"/key/delete", auth, map[string]any{"key_aliases": []string{alias}})
	if err != nil && status != http.StatusNotFound && status != http.StatusBadRequest {
		return "", fmt.Errorf("revoke earlier key: %w", err)
	}
	body := budgetFields(budget)
	body["key_alias"], body["metadata"] = alias, metadata
	_, raw, err := doJSON(ctx, l.Client, http.MethodPost, base+"/key/generate", auth, body)
	if err != nil {
		return "", err
	}
	var out struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(raw, &out); err != nil || out.Key == "" {
		return "", fmt.Errorf("LiteLLM returned no key")
	}
	return out.Key, nil
}

// SetBudget implements ModelKeys with /key/update. LiteLLM keeps the key's
// spend so far, so a budget lowered below it refuses the next call.
func (l LiteLLM) SetBudget(ctx context.Context, key string, budget KeyBudget) error {
	auth := map[string]string{"Authorization": "Bearer " + l.MasterKey}
	body := budgetFields(budget)
	body["key"] = key
	status, _, err := doJSON(ctx, l.Client, http.MethodPost, strings.TrimRight(l.URL, "/")+"/key/update", auth, body)
	if status == http.StatusNotFound {
		return ErrUnknownKey
	}
	return err
}

// SetModels implements ModelLimits with /key/update: the key may call only
// these model aliases, or any when there are none (LiteLLM's empty list).
func (l LiteLLM) SetModels(ctx context.Context, key string, models []string) error {
	auth := map[string]string{"Authorization": "Bearer " + l.MasterKey}
	if models == nil {
		models = []string{}
	}
	status, _, err := doJSON(ctx, l.Client, http.MethodPost, strings.TrimRight(l.URL, "/")+"/key/update", auth,
		map[string]any{"key": key, "models": models})
	if status == http.StatusNotFound {
		return ErrUnknownKey
	}
	return err
}

func doJSON(ctx context.Context, c *http.Client, method, u string, headers map[string]string, body any) (int, []byte, error) {
	if c == nil {
		c = http.DefaultClient
	}
	b, err := json.Marshal(body)
	if err != nil {
		return 0, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, method, u, bytes.NewReader(b))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := c.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode/100 != 2 {
		// Never echo the body of a key endpoint; it may hold a key.
		return resp.StatusCode, nil, fmt.Errorf("%s %s: %s", method, req.URL.Path, resp.Status)
	}
	return resp.StatusCode, raw, nil
}
