package crew

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"sync"

	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// FakeKube is an in-memory Kubernetes, for tests and local development.
type FakeKube struct {
	mu              sync.Mutex
	Namespaces      map[string]map[string]string
	ServiceAccounts map[string]string // namespace/name → GCP service account
	Secrets         map[string]map[string][]byte
	// ModelConfigs maps namespace/name to a ModelConfig's spec.
	ModelConfigs map[string]map[string]any
	// Objects maps Kind/namespace/name to other custom objects: Harnesses,
	// RemoteMCPServers, WorkerPools, Agents, AgentTemplates.
	Objects map[string]Object
	// ConfigMaps maps namespace/name to a ConfigMap.
	ConfigMaps map[string]ConfigMap
	// Fail, if set, fails every call.
	Fail error
}

func (f *FakeKube) init() {
	if f.Namespaces == nil {
		f.Namespaces, f.ServiceAccounts, f.Secrets = map[string]map[string]string{}, map[string]string{}, map[string]map[string][]byte{}
	}
	if f.ModelConfigs == nil {
		f.ModelConfigs = map[string]map[string]any{}
	}
	if f.Objects == nil {
		f.Objects = map[string]Object{}
	}
	if f.ConfigMaps == nil {
		f.ConfigMaps = map[string]ConfigMap{}
	}
}

// ConfigMap is a fake ConfigMap.
type ConfigMap struct {
	Data   map[string]string
	Labels map[string]string
}

// DeleteObject implements the bot service's cluster.
func (f *FakeKube) DeleteObject(_ context.Context, gvk schema.GroupVersionKind, namespace, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.init()
	if f.Fail != nil {
		return f.Fail
	}
	delete(f.Objects, objectKey(gvk, namespace, name))
	return nil
}

// GetConfigMap implements the bot service's cluster.
func (f *FakeKube) GetConfigMap(_ context.Context, namespace, name string) (map[string]string, map[string]string, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.init()
	if f.Fail != nil {
		return nil, nil, false, f.Fail
	}
	cm, ok := f.ConfigMaps[namespace+"/"+name]
	return maps.Clone(cm.Data), maps.Clone(cm.Labels), ok, nil
}

// EnsureConfigMap implements the bot service's cluster.
func (f *FakeKube) EnsureConfigMap(_ context.Context, namespace, name string, data, labels map[string]string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.init()
	if f.Fail != nil {
		return f.Fail
	}
	if _, ok := f.Namespaces[namespace]; !ok {
		return fmt.Errorf("namespace %s not found", namespace)
	}
	key := namespace + "/" + name
	merged := maps.Clone(f.ConfigMaps[key].Labels)
	if merged == nil {
		merged = map[string]string{}
	}
	maps.Copy(merged, labels)
	f.ConfigMaps[key] = ConfigMap{Data: maps.Clone(data), Labels: merged}
	return nil
}

func objectKey(gvk schema.GroupVersionKind, namespace, name string) string {
	return gvk.Kind + "/" + namespace + "/" + name
}

// Object returns a custom object, for tests.
func (f *FakeKube) Object(gvk schema.GroupVersionKind, namespace, name string) (Object, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.init()
	o, ok := f.Objects[objectKey(gvk, namespace, name)]
	return o, ok
}

// PutObject stores a custom object as it is, as kubectl apply would.
func (f *FakeKube) PutObject(gvk schema.GroupVersionKind, namespace, name string, o Object) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.init()
	f.Objects[objectKey(gvk, namespace, name)] = Object{Spec: runtime.DeepCopyJSON(o.Spec), Labels: maps.Clone(o.Labels)}
}

// GetObject implements Kubernetes.
func (f *FakeKube) GetObject(_ context.Context, gvk schema.GroupVersionKind, namespace, name string) (Object, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.init()
	if f.Fail != nil {
		return Object{}, false, f.Fail
	}
	o, ok := f.Objects[objectKey(gvk, namespace, name)]
	if !ok && gvk == ModelConfigGVK {
		// EnsureModelConfig keeps ModelConfigs apart.
		if spec, found := f.ModelConfigs[namespace+"/"+name]; found {
			return Object{Spec: runtime.DeepCopyJSON(spec), Labels: maps.Clone(ModelConfigLabels)}, true, nil
		}
	}
	if !ok {
		return Object{}, false, nil
	}
	return Object{Spec: runtime.DeepCopyJSON(o.Spec), Labels: maps.Clone(o.Labels)}, true, nil
}

// EnsureObject implements Kubernetes.
func (f *FakeKube) EnsureObject(_ context.Context, gvk schema.GroupVersionKind, namespace, name string, spec map[string]any, labels map[string]string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.init()
	if f.Fail != nil {
		return f.Fail
	}
	if _, ok := f.Namespaces[namespace]; !ok {
		return fmt.Errorf("namespace %s not found", namespace)
	}
	key := objectKey(gvk, namespace, name)
	merged := maps.Clone(f.Objects[key].Labels)
	if merged == nil {
		merged = map[string]string{}
	}
	maps.Copy(merged, labels)
	f.Objects[key] = Object{Spec: runtime.DeepCopyJSON(spec), Labels: merged}
	return nil
}

// EnsureNamespace implements Kubernetes.
func (f *FakeKube) EnsureNamespace(_ context.Context, name string, labels map[string]string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.init()
	if f.Fail != nil {
		return f.Fail
	}
	f.Namespaces[name] = maps.Clone(labels)
	return nil
}

// EnsureServiceAccount implements Kubernetes.
func (f *FakeKube) EnsureServiceAccount(_ context.Context, namespace, name, gsa string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.init()
	if f.Fail != nil {
		return f.Fail
	}
	if _, ok := f.Namespaces[namespace]; !ok {
		return fmt.Errorf("namespace %s not found", namespace)
	}
	f.ServiceAccounts[namespace+"/"+name] = gsa
	return nil
}

// GetSecret implements Kubernetes.
func (f *FakeKube) GetSecret(_ context.Context, namespace, name string) (map[string][]byte, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.init()
	if f.Fail != nil {
		return nil, false, f.Fail
	}
	data, ok := f.Secrets[namespace+"/"+name]
	return maps.Clone(data), ok, nil
}

// EnsureModelConfig implements Kubernetes.
func (f *FakeKube) EnsureModelConfig(_ context.Context, namespace, name string, spec map[string]any, _ map[string]string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.init()
	if f.Fail != nil {
		return f.Fail
	}
	f.ModelConfigs[namespace+"/"+name] = maps.Clone(spec)
	return nil
}

// PutSecret implements Kubernetes.
func (f *FakeKube) PutSecret(_ context.Context, namespace, name string, data map[string][]byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.init()
	if f.Fail != nil {
		return f.Fail
	}
	f.Secrets[namespace+"/"+name] = data
	return nil
}

// FakeIAM is an in-memory GCP IAM.
type FakeIAM struct {
	mu       sync.Mutex
	Project  string
	Accounts map[string]bool
	// Bindings maps a service account email to its Workload Identity members.
	Bindings map[string][]string
}

// EnsureServiceAccount implements IAM.
func (f *FakeIAM) EnsureServiceAccount(_ context.Context, id, _ string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.Accounts == nil {
		f.Accounts, f.Bindings = map[string]bool{}, map[string][]string{}
	}
	email := id + "@" + f.Project + ".iam.gserviceaccount.com"
	f.Accounts[email] = true
	return email, nil
}

// AllowWorkloadIdentity implements IAM.
func (f *FakeIAM) AllowWorkloadIdentity(_ context.Context, email, namespace, ksa string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.Accounts[email] {
		return fmt.Errorf("service account %s not found", email)
	}
	m := "serviceAccount:" + f.Project + ".svc.id.goog[" + namespace + "/" + ksa + "]"
	for _, x := range f.Bindings[email] {
		if x == m {
			return nil
		}
	}
	f.Bindings[email] = append(f.Bindings[email], m)
	return nil
}

// FakeKeys is an in-memory model gateway.
type FakeKeys struct {
	mu sync.Mutex
	// Live maps an alias to its current key; Issued counts keys issued.
	Live   map[string]string
	Issued int
	// Budgets maps a live key to its budget.
	Budgets map[string]KeyBudget
	// Models maps a live key to the aliases it may call; none is any.
	Models map[string][]string
}

// SetModels implements ModelLimits.
func (f *FakeKeys) SetModels(_ context.Context, key string, models []string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.init()
	if _, ok := f.Budgets[key]; !ok {
		return ErrUnknownKey
	}
	if f.Models == nil {
		f.Models = map[string][]string{}
	}
	f.Models[key] = slices.Clone(models)
	return nil
}

// KeyModels are the aliases the key with the given alias may call.
func (f *FakeKeys) KeyModels(alias string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.Models[f.Live[alias]]
}

func (f *FakeKeys) init() {
	if f.Live == nil {
		f.Live, f.Budgets = map[string]string{}, map[string]KeyBudget{}
	}
}

// CreateKey implements ModelKeys.
func (f *FakeKeys) CreateKey(_ context.Context, alias string, _ map[string]string, budget KeyBudget) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.init()
	if old, ok := f.Live[alias]; ok {
		delete(f.Budgets, old)
	}
	f.Issued++
	key := fmt.Sprintf("sk-fake-%s-%d", alias, f.Issued)
	f.Live[alias] = key
	f.Budgets[key] = budget
	return key, nil
}

// SetBudget implements ModelKeys.
func (f *FakeKeys) SetBudget(_ context.Context, key string, budget KeyBudget) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.init()
	if _, ok := f.Budgets[key]; !ok {
		return ErrUnknownKey
	}
	f.Budgets[key] = budget
	return nil
}

// Budget returns the budget of an alias's live key.
func (f *FakeKeys) Budget(alias string) (KeyBudget, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.init()
	b, ok := f.Budgets[f.Live[alias]]
	return b, ok
}

// Forget drops every key, as a gateway whose database was replaced would.
func (f *FakeKeys) Forget() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Live, f.Budgets = nil, nil
}
