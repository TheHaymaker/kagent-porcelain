package crew

import (
	"context"
	"fmt"
	"maps"
	"sync"
)

// FakeKube is an in-memory Kubernetes, for tests and local development.
type FakeKube struct {
	mu              sync.Mutex
	Namespaces      map[string]map[string]string
	ServiceAccounts map[string]string // namespace/name → GCP service account
	Secrets         map[string]map[string][]byte
	// Fail, if set, fails every call.
	Fail error
}

func (f *FakeKube) init() {
	if f.Namespaces == nil {
		f.Namespaces, f.ServiceAccounts, f.Secrets = map[string]map[string]string{}, map[string]string{}, map[string]map[string][]byte{}
	}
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

// HasSecret implements Kubernetes.
func (f *FakeKube) HasSecret(_ context.Context, namespace, name string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.init()
	_, ok := f.Secrets[namespace+"/"+name]
	return ok, f.Fail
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
}

// CreateKey implements ModelKeys.
func (f *FakeKeys) CreateKey(_ context.Context, alias string, _ map[string]string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.Live == nil {
		f.Live = map[string]string{}
	}
	f.Issued++
	key := fmt.Sprintf("sk-fake-%s-%d", alias, f.Issued)
	f.Live[alias] = key
	return key, nil
}
