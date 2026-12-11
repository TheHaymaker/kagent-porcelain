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
	// GetSecret returns a secret's data; found is false when it does not exist.
	GetSecret(ctx context.Context, namespace, name string) (data map[string][]byte, found bool, err error)
	// PutSecret creates or replaces a secret.
	PutSecret(ctx context.Context, namespace, name string, data map[string][]byte) error
	// EnsureModelConfig creates or replaces a kagent ModelConfig's spec and
	// sets the given labels on it.
	EnsureModelConfig(ctx context.Context, namespace, name string, spec map[string]any, labels map[string]string) error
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
	// CreateKey issues a virtual key with the given alias, metadata and
	// budget, revoking any earlier key with the same alias first, so a
	// retried run never leaves two keys live.
	CreateKey(ctx context.Context, alias string, metadata map[string]string, budget KeyBudget) (string, error)
	// SetBudget sets an existing key's budget. It returns ErrUnknownKey when
	// the gateway does not know the key (its database was replaced, say).
	SetBudget(ctx context.Context, key string, budget KeyBudget) error
}

// ErrUnknownKey is returned by ModelKeys.SetBudget for a key the gateway
// does not know.
var ErrUnknownKey = errors.New("the model gateway does not know this key")

// KeyBudget is what a crew's key may spend at the gateway in a calendar
// month (UTC), the period Workbench's Usage page and crew budgets use. The
// gateway refuses a call once the key's spend reaches the cap, before it
// reaches a provider, so a runaway bot stops at its crew's budget.
type KeyBudget struct {
	// Capped is false for a key the gateway never refuses for spend.
	Capped bool
	// MonthlyCents is the cap when Capped; zero refuses every paid call.
	MonthlyCents int64
}

// String describes the budget for provisioning steps and logs.
func (b KeyBudget) String() string {
	if !b.Capped {
		return "no budget"
	}
	return fmt.Sprintf("a budget of $%.2f a month", float64(b.MonthlyCents)/100)
}

// GatewayModel is the ModelConfig a crew's agents use. It calls the model
// gateway's OpenAI-compatible API with the crew's key, so every call is
// attributed to the crew, metered, and stopped at its budget (ADR 0019,
// phase 0).
type GatewayModel struct {
	// Name is the ModelConfig's name in the crew's namespace. The bot
	// templates (agents/bots) name workbench-gemini.
	Name string
	// BaseURL is the gateway's OpenAI-compatible root as agents reach it,
	// such as http://model-gateway.workbench-system.svc.cluster.local:4000/v1.
	BaseURL string
	// Model is a gateway model alias, such as gemini-2.5-flash.
	Model string
}

// Spec is the ModelConfig's spec.
func (m GatewayModel) Spec() map[string]any {
	return map[string]any{
		"provider":        "OpenAI",
		"model":           m.Model,
		"apiKeySecret":    KeySecret,
		"apiKeySecretKey": KeySecretField,
		"openAI":          map[string]any{"baseUrl": m.BaseURL},
	}
}

// ModelConfigLabels mark a ModelConfig as Workbench's, calling the gateway.
// up.sh features-check reads workbench.dev/metering.
var ModelConfigLabels = map[string]string{"app.kubernetes.io/managed-by": "workbench", "workbench.dev/metering": "gateway"}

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
	// Model, when set with Keys, is the ModelConfig written into every
	// crew's namespace.
	Model *GatewayModel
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
		steps = append(steps, "Issue a model gateway key into "+c.Namespace+"/"+KeySecret+" unless one is there, and set its budget")
		if p.Model != nil {
			steps = append(steps, "Point ModelConfig "+c.Namespace+"/"+p.Model.Name+" at the model gateway with that key")
		}
	}
	return steps
}

// Provision runs the plan. budget is the crew's key budget.
func (p *Provisioner) Provision(ctx context.Context, c store.Crew, budget KeyBudget) (Result, error) {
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
	steps, err := p.SyncGateway(ctx, c, budget)
	r.Steps = append(r.Steps, steps...)
	if err != nil {
		return r, err
	}
	if p.Keys != nil {
		r.KeyRef = c.Namespace + "/" + KeySecret
	}
	return r, nil
}

// SyncGateway brings a crew's model gateway key and ModelConfig in line:
// a key in the crew's namespace (issued if missing, or if the gateway no
// longer knows it) with the given budget, and the ModelConfig pointing at
// the gateway with it. It is idempotent; the reconciler runs it for every
// crew. An archived crew's key only has its budget set, and nothing is
// created for it.
func (p *Provisioner) SyncGateway(ctx context.Context, c store.Crew, budget KeyBudget) ([]string, error) {
	if p == nil || p.Kube == nil || p.Keys == nil {
		return nil, nil
	}
	var steps []string
	ref := c.Namespace + "/" + KeySecret
	data, found, err := p.Kube.GetSecret(ctx, c.Namespace, KeySecret)
	if err != nil {
		return steps, fmt.Errorf("model gateway key: %w", err)
	}
	key := string(data[KeySecretField])
	if found && key != "" {
		err := p.Keys.SetBudget(ctx, key, budget)
		switch {
		case err == nil:
			steps = append(steps, "Model gateway key in "+ref+" has "+budget.String())
		case errors.Is(err, ErrUnknownKey):
			key = ""
		default:
			return steps, fmt.Errorf("model gateway key budget: %w", err)
		}
	}
	if key == "" && !c.Archived {
		key, err = p.Keys.CreateKey(ctx, c.Namespace, map[string]string{"crew_id": c.ID, "crew_slug": c.Slug}, budget)
		if err != nil {
			return steps, fmt.Errorf("model gateway key: %w", err)
		}
		if err := p.Kube.PutSecret(ctx, c.Namespace, KeySecret, map[string][]byte{KeySecretField: []byte(key)}); err != nil {
			return steps, fmt.Errorf("model gateway key secret: %w", err)
		}
		steps = append(steps, "Model gateway key issued into "+ref+" with "+budget.String())
	}
	if p.Model != nil && !c.Archived {
		if err := p.Kube.EnsureModelConfig(ctx, c.Namespace, p.Model.Name, p.Model.Spec(), ModelConfigLabels); err != nil {
			return steps, fmt.Errorf("ModelConfig %s: %w", p.Model.Name, err)
		}
		steps = append(steps, "ModelConfig "+c.Namespace+"/"+p.Model.Name+" calls "+p.Model.Model+" through the model gateway")
	}
	return steps, nil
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
