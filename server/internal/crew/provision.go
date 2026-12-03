package crew

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// Kubernetes is what provisioning needs from the cluster.
type Kubernetes interface {
	// EnsureNamespace creates the namespace if it does not exist and sets
	// the given labels on it.
	EnsureNamespace(ctx context.Context, name string, labels map[string]string) error
	// EnsureServiceAccount creates or updates a Kubernetes service account,
	// annotated with the GCP service account it acts as (Workload Identity)
	// when gcpServiceAccount is set.
	EnsureServiceAccount(ctx context.Context, namespace, name, gcpServiceAccount string) error
	// HasSecret reports whether a secret exists.
	HasSecret(ctx context.Context, namespace, name string) (bool, error)
	// PutSecret creates or replaces a secret.
	PutSecret(ctx context.Context, namespace, name string, data map[string][]byte) error
}

// IAM is what provisioning needs from GCP IAM.
type IAM interface {
	// EnsureServiceAccount creates the service account if it does not exist
	// and returns its email.
	EnsureServiceAccount(ctx context.Context, accountID, displayName string) (string, error)
	// AllowWorkloadIdentity lets the Kubernetes service account
	// namespace/ksa act as the GCP service account.
	AllowWorkloadIdentity(ctx context.Context, email, namespace, ksa string) error
}

// ModelKeys is what provisioning needs from the model gateway (LiteLLM).
type ModelKeys interface {
	// CreateKey issues a virtual key with the given alias and metadata,
	// revoking any earlier key with the same alias first, so a retried run
	// never leaves two keys live.
	CreateKey(ctx context.Context, alias string, metadata map[string]string) (string, error)
}

// Names used inside a crew's namespace.
const (
	// KubeServiceAccount is the crew's Kubernetes service account; its bots run as it.
	KubeServiceAccount = "crew"
	// KeySecret holds the crew's model gateway key under KeySecretField.
	KeySecret      = "litellm-key"
	KeySecretField = "key"
)

// Provisioner gives a crew its namespace, GCP identity and model gateway
// key. Every step is idempotent, so a failed run is fixed by running it
// again. A nil Kube disables provisioning entirely; a nil IAM or Keys skips
// that part.
type Provisioner struct {
	Kube Kubernetes
	IAM  IAM
	Keys ModelKeys
	// Project is the GCP project for service accounts and the Workload
	// Identity pool (<project>.svc.id.goog).
	Project string
}

// ErrNotConfigured is returned when provisioning is disabled.
var ErrNotConfigured = errors.New("crew provisioning is not configured")

// Result is what a provisioning run produced.
type Result struct {
	ServiceAccount string
	KeyRef         string
	Steps          []string
}

// Plan lists, in plain words, what Provision would do for a crew.
func (p *Provisioner) Plan(c store.Crew) []string {
	if p == nil || p.Kube == nil {
		return nil
	}
	steps := []string{"Create namespace " + c.Namespace}
	if p.IAM != nil {
		steps = append(steps, "Create GCP service account "+ServiceAccountEmail(c.Slug, p.Project),
			"Let "+c.Namespace+"/"+KubeServiceAccount+" act as it through Workload Identity")
	}
	steps = append(steps, "Create Kubernetes service account "+c.Namespace+"/"+KubeServiceAccount)
	if p.Keys != nil {
		steps = append(steps, "Issue a model gateway key into "+c.Namespace+"/"+KeySecret+" unless one is there")
	}
	return steps
}

// Provision runs the plan.
func (p *Provisioner) Provision(ctx context.Context, c store.Crew) (Result, error) {
	var r Result
	if p == nil || p.Kube == nil {
		return r, ErrNotConfigured
	}
	labels := map[string]string{"workbench.dev/crew": c.Slug, "workbench.dev/crew-id": c.ID}
	if err := p.Kube.EnsureNamespace(ctx, c.Namespace, labels); err != nil {
		return r, fmt.Errorf("namespace: %w", err)
	}
	r.Steps = append(r.Steps, "Namespace "+c.Namespace+" is ready")
	if p.IAM != nil {
		email, err := p.IAM.EnsureServiceAccount(ctx, ServiceAccountID(c.Slug), "Workbench crew "+c.Name)
		if err != nil {
			return r, fmt.Errorf("GCP service account: %w", err)
		}
		r.ServiceAccount = email
		if err := p.IAM.AllowWorkloadIdentity(ctx, email, c.Namespace, KubeServiceAccount); err != nil {
			return r, fmt.Errorf("Workload Identity binding: %w", err)
		}
		r.Steps = append(r.Steps, "GCP service account "+email+" is bound to "+c.Namespace+"/"+KubeServiceAccount)
	}
	if err := p.Kube.EnsureServiceAccount(ctx, c.Namespace, KubeServiceAccount, r.ServiceAccount); err != nil {
		return r, fmt.Errorf("Kubernetes service account: %w", err)
	}
	r.Steps = append(r.Steps, "Kubernetes service account "+c.Namespace+"/"+KubeServiceAccount+" is ready")
	if p.Keys != nil {
		r.KeyRef = c.Namespace + "/" + KeySecret
		has, err := p.Kube.HasSecret(ctx, c.Namespace, KeySecret)
		if err != nil {
			return r, fmt.Errorf("model gateway key: %w", err)
		}
		if !has {
			key, err := p.Keys.CreateKey(ctx, c.Namespace, map[string]string{"crew_id": c.ID, "crew_slug": c.Slug})
			if err != nil {
				return r, fmt.Errorf("model gateway key: %w", err)
			}
			if err := p.Kube.PutSecret(ctx, c.Namespace, KeySecret, map[string][]byte{KeySecretField: []byte(key)}); err != nil {
				return r, fmt.Errorf("model gateway key secret: %w", err)
			}
			r.Steps = append(r.Steps, "Model gateway key issued into "+r.KeyRef)
		} else {
			r.Steps = append(r.Steps, "Model gateway key already in "+r.KeyRef)
		}
	}
	return r, nil
}

// ServiceAccountID is the GCP account ID for a crew. IDs are 6 to 30
// characters, so long slugs are shortened with a hash to stay unique.
func ServiceAccountID(slug string) string {
	id := "crew-" + slug
	if len(id) <= 30 {
		return id
	}
	sum := sha256.Sum256([]byte(slug))
	short := slug[:16]
	for short[len(short)-1] == '-' {
		short = short[:len(short)-1]
	}
	return "crew-" + short + "-" + hex.EncodeToString(sum[:])[:8]
}

// ServiceAccountEmail is the email ServiceAccountID gets in a project.
func ServiceAccountEmail(slug, project string) string {
	return ServiceAccountID(slug) + "@" + project + ".iam.gserviceaccount.com"
}
