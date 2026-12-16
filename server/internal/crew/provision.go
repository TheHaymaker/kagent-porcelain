package crew

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"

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
	// GetObject returns a namespaced custom object (a kagent Harness or
	// RemoteMCPServer, a Substrate WorkerPool); found is false when it does
	// not exist.
	GetObject(ctx context.Context, gvk schema.GroupVersionKind, namespace, name string) (obj Object, found bool, err error)
	// EnsureObject creates a namespaced custom object or replaces its spec,
	// and sets the given labels on it; other labels are kept.
	EnsureObject(ctx context.Context, gvk schema.GroupVersionKind, namespace, name string, spec map[string]any, labels map[string]string) error
}

// Object is the part of a custom object provisioning reads.
type Object struct {
	Spec   map[string]any
	Labels map[string]string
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

// ModelLimits is the part of a model gateway that limits a key to some
// model aliases (ADR 0019 decision 5). A ModelKeys that also implements it
// has each crew's key held to the crew's allowed models.
type ModelLimits interface {
	// SetModels limits an existing key to the given aliases; none means
	// the key may call any model. It returns ErrUnknownKey like SetBudget.
	SetModels(ctx context.Context, key string, models []string) error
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

// Provisioner gives a crew its namespace, GCP identity, model gateway
// key and what the bot pack needs in the namespace. Every step is
// idempotent, so a failed run is fixed by running it again. A nil Kube
// disables provisioning entirely; a nil IAM, Keys or Bots skips that part.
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
	// Models are the organisation's model list (crews.liteLLM.models, plan
	// P0.10): gateway aliases every crew gets a ModelConfig for
	// (ModelConfigName), calling the gateway with the crew's key, besides
	// Model's own. Empty: only Model's, and others as bots name them.
	Models []string
	// Bots, when set, copies into every crew's namespace what the bot pack
	// (agents/bots) needs there besides Model.
	Bots *BotPrerequisites
	// Credentials, when set, lets each crew's agents use their namespace's
	// Secrets (the gateway key) through Substrate's credential provider.
	Credentials CredentialAccess
}

// BotPrerequisites are the platform objects the bot pack (agents/bots)
// refers to by local name, which every crew's namespace gets a copy of
// (P1.18): the Harness its Agents name, the Substrate WorkerPool that
// Harness runs on (kagent resolves a Harness's workerPoolRef in the
// Harness's own namespace), and the RemoteMCPServers its templates bind.
//
// A copied RemoteMCPServer keeps the platform one's spec, so it calls the
// same in-cluster service by its cluster-wide DNS name and asks for the
// same Actor JWT audience (the server's own name, whatever the namespace).
// Crews' agents reach the tools the way platform agents do: actor traffic
// leaves through Substrate's egress gateway in ate-system, which admits
// worker pods from any namespace, and kagent adds every bound server's
// origin to the actor's egress. No EgressPolicy or NetworkPolicy is needed.
type BotPrerequisites struct {
	// From is the namespace holding the platform's objects: kagent's.
	From string
	// Harness is the Harness the bot Agents name (DefaultBotHarness).
	Harness string
	// Servers are the RemoteMCPServers every crew gets. One the platform
	// lacks is reported (ErrPlatformIncomplete) until it exists.
	Servers []string
	// OptionalServers are copied only when the platform has them.
	OptionalServers []string
	// WorkerPoolReplicas, if set, replaces the platform WorkerPool's
	// replicas in each crew's copy: every crew's pool runs its own warm
	// worker pods.
	WorkerPoolReplicas *int32
}

// Defaults for BotPrerequisites: what agents/bots names.
const DefaultBotHarness = "kagent-default"

var (
	DefaultBotServers         = []string{"workbench-api", "gitlab-mcp", "build-mcp"}
	DefaultOptionalBotServers = []string{"cloudrun-mcp", "jira-mcp", "bigquery-mcp"}
)

// The custom objects provisioning copies. They are handled as unstructured
// data, so the server's client needs neither kagent's nor Substrate's types.
var (
	HarnessGVK         = schema.GroupVersionKind{Group: "api.kagent.dev", Version: "v1alpha3", Kind: "Harness"}
	RemoteMCPServerGVK = schema.GroupVersionKind{Group: "api.kagent.dev", Version: "v1alpha3", Kind: "RemoteMCPServer"}
	WorkerPoolGVK      = schema.GroupVersionKind{Group: "ate.dev", Version: "v1", Kind: "WorkerPool"}
)

// ErrPlatformIncomplete is returned by SyncBots when the platform namespace
// lacks a Harness, WorkerPool or required RemoteMCPServer: there is
// nothing to copy yet. Provisioning goes on without it, and the reconciler
// copies it once it exists.
var ErrPlatformIncomplete = errors.New("the platform namespace lacks some of the bot pack's prerequisites")

// DiscoveryLabel is kagent's opt-out of the controller's own tool listing
// for a RemoteMCPServer. A server that needs the calling Actor's token
// (workbench-api) sets it, since the controller has no such token and would
// fail with Unauthorized; agents still list the tools at run time.
const DiscoveryLabel = "kagent.dev/discovery"

// discoveryLabel is the platform server's discovery opt-out, for its crew
// copy: without it the copy fails discovery the same way.
func discoveryLabel(labels map[string]string) map[string]string {
	if v, ok := labels[DiscoveryLabel]; ok {
		return map[string]string{DiscoveryLabel: v}
	}
	return nil
}

// CopyLabels mark an object Workbench copied from the platform namespace.
// An object of the same name without them was made by hand, and is kept.
func CopyLabels(from string) map[string]string {
	return map[string]string{"app.kubernetes.io/managed-by": "workbench", "workbench.dev/copied-from": from}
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
			if len(p.Models) > 0 {
				steps = append(steps, "Write a ModelConfig for each model on the organisation's list ("+strings.Join(p.Models, ", ")+"), with that key")
			}
		}
	}
	if p.Credentials != nil {
		steps = append(steps, "Let "+c.Namespace+"'s agents use its Secrets through Substrate's credential provider, restarting the provider if its policy changes")
	}
	if b := p.Bots; b != nil {
		servers := strings.Join(b.Servers, ", ")
		if len(b.OptionalServers) > 0 {
			servers += " and, where the platform has them, " + strings.Join(b.OptionalServers, ", ")
		}
		steps = append(steps, "Copy Harness "+b.Harness+" and its WorkerPool from "+b.From+" into "+c.Namespace+", the pool labelled for "+c.Namespace+" so kagent places its Agents there",
			"Copy RemoteMCPServers "+servers+" from "+b.From+" into "+c.Namespace)
	}
	return steps
}

// Provision runs the plan. budget is the crew's key budget; keyModels are
// the gateway aliases its key may call (none: any).
func (p *Provisioner) Provision(ctx context.Context, c store.Crew, budget KeyBudget, keyModels ...string) (Result, error) {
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
	steps, err := p.SyncGateway(ctx, c, budget, keyModels...)
	r.Steps = append(r.Steps, steps...)
	if err != nil {
		return r, err
	}
	if p.Keys != nil {
		r.KeyRef = c.Namespace + "/" + KeySecret
	}
	r.Steps = append(r.Steps, p.SyncCredentials(ctx, []string{c.Namespace})...)
	steps, err = p.SyncBots(ctx, c)
	r.Steps = append(r.Steps, steps...)
	if errors.Is(err, ErrPlatformIncomplete) {
		r.Steps = append(r.Steps, "Not yet: "+err.Error()+"; the reconciler copies them once they exist")
	} else if err != nil {
		return r, fmt.Errorf("bot prerequisites: %w", err)
	}
	return r, nil
}

// SyncCredentials lets the namespaces' agents use their own Secrets through
// Substrate's credential provider (CredentialAccess). It never fails a
// provisioning run: a crew whose policy entry could not be written still
// exists, its bots' model calls are refused until the entry is there, and
// the step says so (deploy/gcp/up.sh crew-credentials writes it too).
func (p *Provisioner) SyncCredentials(ctx context.Context, namespaces []string) []string {
	if p == nil || p.Credentials == nil || len(namespaces) == 0 {
		return nil
	}
	which := strings.Join(namespaces, ", ")
	changed, err := p.Credentials.Allow(ctx, namespaces)
	switch {
	case errors.Is(err, ErrNoCredentialProvider):
		return []string{"Credential provider policy skipped: Substrate is not installed"}
	case err != nil:
		return []string{"Not yet: the credential provider's policy does not list " + which + " (" + err.Error() +
			"); its bots' model calls are refused until it does. The reconciler retries, or run up.sh crew-credentials"}
	case changed:
		return []string{"Credential provider policy now lets " + which + " use its own Secrets; the provider was restarted"}
	}
	return []string{"Credential provider policy already lets " + which + " use its own Secrets"}
}

// SyncBots copies the bot pack's prerequisites (BotPrerequisites) from the
// platform namespace into a crew's, creating or updating each copy. It is
// idempotent; the reconciler runs it for every provisioned crew. An
// object in the crew's namespace that Workbench did not copy is kept as it
// is. Nothing is created for an archived crew, and nothing is removed:
// a server the platform drops stays in crews that have it.
func (p *Provisioner) SyncBots(ctx context.Context, c store.Crew) ([]string, error) {
	if p == nil || p.Kube == nil || p.Bots == nil || c.Archived || c.Namespace == p.Bots.From {
		return nil, nil
	}
	b := p.Bots
	var steps, missing []string
	copyObject := func(gvk schema.GroupVersionKind, name string, spec map[string]any, extra map[string]string) error {
		have, found, err := p.Kube.GetObject(ctx, gvk, c.Namespace, name)
		if err != nil {
			return fmt.Errorf("%s %s: %w", gvk.Kind, name, err)
		}
		if found && have.Labels["app.kubernetes.io/managed-by"] != "workbench" {
			steps = append(steps, gvk.Kind+" "+c.Namespace+"/"+name+" was made by hand; kept as it is")
			return nil
		}
		labels := CopyLabels(b.From)
		maps.Copy(labels, extra)
		if err := p.Kube.EnsureObject(ctx, gvk, c.Namespace, name, spec, labels); err != nil {
			return fmt.Errorf("%s %s: %w", gvk.Kind, name, err)
		}
		steps = append(steps, gvk.Kind+" "+c.Namespace+"/"+name+" is a copy of "+b.From+"/"+name)
		return nil
	}

	harness, found, err := p.Kube.GetObject(ctx, HarnessGVK, b.From, b.Harness)
	switch {
	case err != nil:
		return steps, fmt.Errorf("Harness %s/%s: %w", b.From, b.Harness, err)
	case !found:
		missing = append(missing, "Harness "+b.Harness)
	default:
		// The Harness is copied only with its WorkerPool: without one in
		// the crew's namespace kagent cannot place the bots' actors, and the
		// bots phase should say the Harness is missing rather than apply
		// Agents that never become Ready.
		pool, _, _ := unstructured.NestedString(harness.Spec, "substrate", "workerPoolRef", "name")
		ok := true
		if pool != "" {
			wp, found, err := p.Kube.GetObject(ctx, WorkerPoolGVK, b.From, pool)
			if err != nil {
				return steps, fmt.Errorf("WorkerPool %s/%s: %w", b.From, pool, err)
			}
			if !found {
				missing, ok = append(missing, "WorkerPool "+pool+" (Harness "+b.Harness+" runs on it)"), false
			} else if err := copyObject(WorkerPoolGVK, pool, workerPoolCopy(wp.Spec, b.WorkerPoolReplicas), WorkerPoolLabels(c.Namespace, pool)); err != nil {
				return steps, err
			}
		}
		if ok {
			if err := copyObject(HarnessGVK, b.Harness, runtime.DeepCopyJSON(harness.Spec), nil); err != nil {
				return steps, err
			}
		}
	}

	for _, s := range []struct {
		names    []string
		optional bool
	}{{b.Servers, false}, {b.OptionalServers, true}} {
		for _, name := range s.names {
			srv, found, err := p.Kube.GetObject(ctx, RemoteMCPServerGVK, b.From, name)
			switch {
			case err != nil:
				return steps, fmt.Errorf("RemoteMCPServer %s/%s: %w", b.From, name, err)
			case !found && s.optional:
				steps = append(steps, "RemoteMCPServer "+name+" skipped: "+b.From+" has none")
			case !found:
				missing = append(missing, "RemoteMCPServer "+name)
			default:
				if err := copyObject(RemoteMCPServerGVK, name, WithCrewHeader(runtime.DeepCopyJSON(srv.Spec), c.Slug), discoveryLabel(srv.Labels)); err != nil {
					return steps, err
				}
			}
		}
	}
	if len(missing) > 0 {
		return steps, fmt.Errorf("%w: %s has no %s", ErrPlatformIncomplete, b.From, strings.Join(missing, ", "))
	}
	return steps, nil
}

// CrewHeader is the request header a crew's copy of each RemoteMCPServer
// sends with every tool call its agents make: the crew's slug. The tool
// servers (tools/internal/mcpx) read it to say whom a bot works for, e.g.
// the footer of a GitLab comment; it is for attribution, never
// authorization.
const CrewHeader = "X-Workbench-Crew"

// WithCrewHeader sets CrewHeader to the crew's slug in a RemoteMCPServer
// spec's headersFrom, as a literal value (kagent forwards literal headers to
// the server; only Secret-backed ones go through the egress gateway),
// replacing any value the platform's server had for it. spec is changed in
// place and returned.
func WithCrewHeader(spec map[string]any, slug string) map[string]any {
	if spec == nil || slug == "" {
		return spec
	}
	var headers []any
	if have, ok := spec["headersFrom"].([]any); ok {
		for _, h := range have {
			if m, ok := h.(map[string]any); ok {
				if n, _ := m["name"].(string); strings.EqualFold(n, CrewHeader) {
					continue
				}
			}
			headers = append(headers, h)
		}
	}
	spec["headersFrom"] = append(headers, map[string]any{"name": CrewHeader, "value": slug})
	return spec
}

// The labels kagent's ActorTemplates select workers by. kagent compiles an
// Agent's ActorTemplate with a worker selector of exactly these two labels,
// naming the Harness's WorkerPool and the Agent's namespace; Substrate gives
// each worker its WorkerPool's metadata labels (not its pod template's) and
// matches the selector against them. kagent's chart sets them on the
// platform pool; a copy that lacks them, or keeps the platform's namespace,
// has workers no template in the crew's namespace selects, so no golden
// snapshot is ever built and every Agent stays ActorTemplatePending.
const (
	WorkerPoolNameLabel      = "kagent.dev/worker-pool-name"
	WorkerPoolNamespaceLabel = "kagent.dev/worker-pool-namespace"
)

// WorkerPoolLabels are the selector labels a WorkerPool named pool in
// namespace must carry for kagent's Agents there to run on it.
func WorkerPoolLabels(namespace, pool string) map[string]string {
	return map[string]string{WorkerPoolNameLabel: pool, WorkerPoolNamespaceLabel: namespace}
}

// workerPoolCopy is a crew's copy of the platform WorkerPool's spec. Its
// pods run as the ServiceAccount Substrate's controller creates in the
// crew's namespace (ateworker): one the platform pool names exists only in
// the platform namespace.
func workerPoolCopy(spec map[string]any, replicas *int32) map[string]any {
	out := runtime.DeepCopyJSON(spec)
	if t, ok := out["template"].(map[string]any); ok {
		delete(t, "serviceAccountName")
	}
	if replicas != nil {
		out["replicas"] = int64(*replicas)
	}
	return out
}

// SyncGateway brings a crew's model gateway key and ModelConfig in line:
// a key in the crew's namespace (issued if missing, or if the gateway no
// longer knows it) with the given budget, and the ModelConfig pointing at
// the gateway with it. It is idempotent; the reconciler runs it for every
// crew. An archived crew's key only has its budget set, and nothing is
// created for it.
func (p *Provisioner) SyncGateway(ctx context.Context, c store.Crew, budget KeyBudget, models ...string) ([]string, error) {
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
	if limits, ok := p.Keys.(ModelLimits); ok && key != "" {
		// An archived crew's key spends nothing; its models do not matter.
		if err := limits.SetModels(ctx, key, models); err != nil {
			return steps, fmt.Errorf("model gateway key models: %w", err)
		}
		if len(models) > 0 {
			steps = append(steps, "Model gateway key in "+ref+" may call "+strings.Join(models, ", "))
		}
	}
	if p.Model != nil && !c.Archived {
		if err := p.Kube.EnsureModelConfig(ctx, c.Namespace, p.Model.Name, p.Model.Spec(), ModelConfigLabels); err != nil {
			return steps, fmt.Errorf("ModelConfig %s: %w", p.Model.Name, err)
		}
		steps = append(steps, "ModelConfig "+c.Namespace+"/"+p.Model.Name+" calls "+p.Model.Model+" through the model gateway")
		for _, alias := range p.Models {
			if alias == "" || alias == p.Model.Model {
				continue
			}
			name, err := p.ModelConfigFor(ctx, c.Namespace, alias)
			if err != nil {
				return steps, err
			}
			steps = append(steps, "ModelConfig "+c.Namespace+"/"+name+" calls "+alias+" through the model gateway")
		}
	}
	return steps, nil
}

// ModelConfigFor is the ModelConfig in a crew's namespace that calls the
// model gateway with the crew's key for a gateway model alias: the crew's
// own (Model.Name) for an empty alias or the agents' model, otherwise one
// named after the alias (ModelConfigName), which it creates or updates. A
// bot with spec.model runs on it (P1.29). Without a gateway it returns
// ErrNoGateway.
func (p *Provisioner) ModelConfigFor(ctx context.Context, namespace, alias string) (string, error) {
	if p == nil || p.Kube == nil || p.Model == nil {
		return "", ErrNoGateway
	}
	if alias == "" || alias == p.Model.Model {
		return p.Model.Name, nil
	}
	m := GatewayModel{Name: ModelConfigName(alias), BaseURL: p.Model.BaseURL, Model: alias}
	if err := p.Kube.EnsureModelConfig(ctx, namespace, m.Name, m.Spec(), ModelConfigLabels); err != nil {
		return "", fmt.Errorf("ModelConfig %s: %w", m.Name, err)
	}
	return m.Name, nil
}

// ErrNoGateway: no model gateway is configured, so a bot cannot pick a
// model of its own.
var ErrNoGateway = errors.New("no model gateway is configured (crews.liteLLM.agentModel)")

// ModelConfigName is the name of the ModelConfig that calls a gateway model
// alias: workbench-model-<alias>, lowercased, with anything but letters,
// digits, dots and dashes made a dash, and shortened with a hash past 63
// characters.
func ModelConfigName(alias string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(alias) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '.' || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	name := "workbench-model-" + strings.Trim(b.String(), "-.")
	if len(name) <= 63 {
		return name
	}
	sum := sha256.Sum256([]byte(alias))
	return strings.TrimRight(name[:54], "-.") + "-" + hex.EncodeToString(sum[:])[:8]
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
