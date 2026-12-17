// Package config is Workbench's own configuration, kept beside kagent's
// controller configuration rather than inside it, so kagent's file stays
// exactly what kagent documents.
package config

import (
	"fmt"
	"net"
	"net/url"
	"os"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/util/validation"
	"sigs.k8s.io/yaml"

	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/authz"
	"github.com/thehaymaker/kagent-porcelain/server/internal/connector"
	"github.com/thehaymaker/kagent-porcelain/server/internal/duration"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/ingest"
	"github.com/thehaymaker/kagent-porcelain/server/internal/ledger"
	"github.com/thehaymaker/kagent-porcelain/server/internal/library"
	"github.com/thehaymaker/kagent-porcelain/server/internal/policy"
	"github.com/thehaymaker/kagent-porcelain/server/internal/preview"
	"github.com/thehaymaker/kagent-porcelain/server/internal/registry"
	"github.com/thehaymaker/kagent-porcelain/server/internal/writeback"
)

// Config is the Workbench configuration file.
type Config struct {
	// PublicURL is the web app's address, for links in email and push.
	PublicURL string `json:"publicUrl"`
	// PublicExposure declares the web app reachable from the internet. Test
	// issuers (keys read from a file) are then refused (ADR 0005).
	PublicExposure bool `json:"publicExposure,omitempty"`
	Identity       struct {
		Issuers []identity.Issuer `json:"issuers"`
		// InternalKeyFile holds at least 32 random bytes for delegation tokens.
		InternalKeyFile string `json:"internalKeyFile"`
	} `json:"identity"`
	Authorization authz.Config `json:"authorization"`
	// Approvals is the approval policy. Omitted, the strict default applies
	// with DefaultApproverGroup.
	Approvals            *policy.Policy `json:"approvals,omitempty"`
	DefaultApproverGroup string         `json:"defaultApproverGroup"`
	Hooks                struct {
		// BindAddress is the internal listener for kagent push and gateway usage.
		BindAddress string `json:"bindAddress"`
		// CallbackURL is the push URL kagent should call, as kagent reaches it.
		CallbackURL string `json:"callbackUrl"`
		// PushIssuer is kagent's push.issuer.
		PushIssuer      string `json:"pushIssuer"`
		UsageSecretFile string `json:"usageSecretFile"`
	} `json:"hooks"`
	Production struct {
		// Deployer is "cloudrun" or "log" (development only).
		Deployer string                  `json:"deployer"`
		CloudRun registry.CloudRunConfig `json:"cloudRun"`
	} `json:"production"`
	Audit struct {
		BigQuery *audit.BigQueryConfig `json:"bigQuery,omitempty"`
	} `json:"audit"`
	Notifications struct {
		SMTP *struct {
			Addr string `json:"addr"`
			From string `json:"from"`
		} `json:"smtp,omitempty"`
		Teams *struct {
			URL        string `json:"url"`
			SecretFile string `json:"secretFile"`
		} `json:"teams,omitempty"`
		FCMProject string `json:"fcmProject,omitempty"`
	} `json:"notifications"`
	RedeliverInterval duration.Duration `json:"redeliverInterval"`
	// Crews configures crew provisioning (ADR 0007). Omitted, crews still
	// work as records, but stay pending: nothing is created in the cluster,
	// GCP or the model gateway.
	Crews CrewsConfig `json:"crews,omitempty"`
	// Work configures the work ledger (ADR 0008). It runs without any of
	// this; PhaseAgents enables the builder phase template.
	Work struct {
		// PhaseAgents names the template's agents as namespace/name.
		PhaseAgents ledger.PhaseAgents `json:"phaseAgents"`
		// ReportAgent (namespace/name) runs scheduled reports (P3.2).
		// Empty means workbench-analyst in the namespace of the agent a
		// report was scheduled from.
		ReportAgent string `json:"reportAgent,omitempty"`
		// MaxAttempts bounds automatic retries per task (default 3).
		MaxAttempts int `json:"maxAttempts,omitempty"`
		// SweepInterval is how often running tasks are read back from
		// kagent, in case a push notification was lost (default 30s).
		SweepInterval duration.Duration `json:"sweepInterval,omitempty"`
		// EvidenceBucket is the Cloud Storage bucket browser-mcp keeps
		// checks' screenshots in (P2.9); EvidenceService reads them from it
		// with the server's credentials. Empty leaves GetEvidence
		// Unavailable.
		EvidenceBucket string `json:"evidenceBucket,omitempty"`
	} `json:"work"`
	// Ingest turns on work ingestion from GitLab, Jira, alerts and Teams
	// (ADR 0009). Omitted, it is off.
	Ingest *ingest.Config `json:"ingest,omitempty"`
	// WriteBack lets bots reply where their work came from. Each source is
	// optional.
	WriteBack writeback.Config `json:"writeBack,omitempty"`
	// Messaging carries conversations over chat channels (ADR 0015). Omitted,
	// no channel is served.
	Messaging Messaging `json:"messaging,omitempty"`
	// Preview is the preview proxy (requirement 32), which lets Workbench
	// frame apps' test versions. Omitted, previews open in a new tab only.
	Preview *Preview `json:"preview,omitempty"`
	// Library is the definitions registry (ADR 0012); omitted, it is off.
	Library *library.Config `json:"library,omitempty"`
	// Lessons configures the learning loop (ADR 0011). Omitted, lessons
	// still work, recalled by text search and never merged by a model.
	Lessons Lessons `json:"lessons,omitempty"`
	// Images lets the Designer make pictures through the gateway's paid
	// image model (plan P0.14). Omitted, no agent can make images.
	Images *Images `json:"images,omitempty"`
	// Bots configures bot runs (ADR 0010). Omitted, bots can be defined
	// through BotService but none of them runs.
	Bots *BotsConfig `json:"bots,omitempty"`
	// Integrations lets people connect Jira, GitLab and alert sources from
	// inside the app (ADR 0017). Omitted, IntegrationService answers
	// Unimplemented. It needs ingest.integrationKeyFile.
	Integrations *IntegrationsConfig `json:"integrations,omitempty"`
	// Connectors runs test copies of the connectors crews build (P4.5).
	// Omitted, the connector tools are left out.
	Connectors *connector.Config `json:"connectors,omitempty"`
}

// IntegrationsConfig configures integrations.
type IntegrationsConfig struct {
	// PublicURL is how sources reach /hooks/ingest; default publicUrl.
	PublicURL string `json:"publicUrl,omitempty"`
	// CredentialKeyFile holds the 32-byte key (raw, hex or base64) that
	// encrypts the credentials people give. Only the server reads it.
	CredentialKeyFile string `json:"credentialKeyFile"`
	// AllowedHosts narrows the hosts Workbench calls with a credential
	// (globs: *.atlassian.net, gitlab.com). Empty: any public host.
	AllowedHosts []string `json:"allowedHosts,omitempty"`
	// AllowInsecure lets Workbench call http and private addresses. For
	// tests only; refused with publicExposure.
	AllowInsecure bool `json:"allowInsecure,omitempty"`
	// GitLabConnect turns on the Setup card's Connect button for GitLab
	// projects (ADR 0022). Omitted, setup runs are done by hand.
	GitLabConnect *GitLabConnectConfig `json:"gitlabConnect,omitempty"`
	// SetupBrowser turns on the Setup card's guided browser for GitLab
	// hosts without Connect (ADR 0022, phase 2): one browser pod per run,
	// in its own namespace. It needs crews.kubernetes, and the namespace's
	// NetworkPolicy (deploy/helm) in place before it is turned on.
	SetupBrowser *SetupBrowserConfig `json:"setupBrowser,omitempty"`
}

// SetupBrowserConfig returns integrations.setupBrowser, nil when
// integrations or the browser are off.
func (c *IntegrationsConfig) SetupBrowserConfig() *SetupBrowserConfig {
	if c == nil {
		return nil
	}
	return c.SetupBrowser
}

// SetupBrowserConfig is where setup browser pods run.
type SetupBrowserConfig struct {
	// Namespace the pods run in; default workbench-setup. The server's
	// service account needs to create, get, list and delete pods and
	// secrets there.
	Namespace string `json:"namespace,omitempty"`
	// Image is the setup-browser image, pinned by digest or tag.
	Image string `json:"image"`
	// SignInHosts are the company's sign-in hosts (single sign-on) the
	// browser may also reach, as host names or *.name; the GitLab host is
	// always allowed.
	SignInHosts []string `json:"signInHosts,omitempty"`
	// EgressProxy is the setup egress proxy every browser request goes
	// through, as host:port; default setup-egress.<namespace>.svc:3128,
	// the Service the chart makes. The server looks the name up when it
	// starts a browser, so the browser pod needs no DNS.
	EgressProxy string `json:"egressProxy,omitempty"`
	// Headless runs the browser without its virtual screen, as a headless
	// browser. It is off by default and is only for trying whether a bot
	// check (GitLab.com's Cloudflare check) passes a headless browser;
	// headless Chrome tells pages it is automated, and bot checks refused
	// it before the virtual screen came in.
	Headless bool `json:"headless,omitempty"`
}

// GitLabConnectConfig is Workbench's OAuth application on a GitLab host,
// registered with the redirect <publicUrl>/integrations/setup/gitlab/callback
// and the api scope.
type GitLabConnectConfig struct {
	// BaseURL is the GitLab host; default https://gitlab.com.
	BaseURL string `json:"baseUrl,omitempty"`
	// ClientID is the application's ID.
	ClientID string `json:"clientId"`
	// ClientSecretFile holds the application's secret. Only the server
	// reads it.
	ClientSecretFile string `json:"clientSecretFile"`
}

// CrewsConfig says which of a crew's resources Workbench provisions.
type CrewsConfig struct {
	// Kubernetes creates each crew's namespace (crew-<slug>), service
	// account and key secret with the server's in-cluster credentials.
	Kubernetes bool `json:"kubernetes,omitempty"`
	// GCPProject, if set, gives each crew a GCP service account in this
	// project, bound to its Kubernetes service account by Workload Identity.
	GCPProject string `json:"gcpProject,omitempty"`
	// LiteLLM, if set, issues each crew a virtual key on the model gateway,
	// with the crew's budget as the key's monthly budget, so the gateway
	// refuses the crew's calls once the budget is spent.
	LiteLLM *CrewsLiteLLM `json:"liteLLM,omitempty"`
	// DefaultMonthlyBudgetCents caps the gateway key of a crew that has no
	// budget of its own. Zero (the default) leaves such crews uncapped.
	DefaultMonthlyBudgetCents int64 `json:"defaultMonthlyBudgetCents,omitempty"`
	// SyncInterval is how often every crew's key budget and ModelConfig,
	// and its copies of the bot pack's prerequisites, are brought back in
	// line (default 10m).
	SyncInterval duration.Duration `json:"syncInterval,omitempty"`
	// BotPrerequisites, if set, copies what the bot pack (agents/bots)
	// needs from the platform namespace into every crew's namespace.
	BotPrerequisites *CrewsBotPrerequisites `json:"botPrerequisites,omitempty"`
	// CreatedCrewBudgetCents is the monthly budget of a crew Workbench
	// creates when someone presses Create for a crew a routing rule names
	// (P1.24); an admin raises it on the crew page. Default
	// DefaultCreatedCrewBudgetCents ($20). The environment variable
	// WORKBENCH_CREATED_CREW_BUDGET_CENTS, when set, overrides it.
	CreatedCrewBudgetCents int64 `json:"createdCrewBudgetCents,omitempty"`
	// BotAgents, unless false, has the server apply each bot's kagent Agent
	// (and its AgentTemplate and the prompts ConfigMap) in its crew's
	// namespace as bots are created, changed, paused, resumed or retired,
	// and on every SyncInterval (P1.29). On by default with Kubernetes.
	BotAgents *bool `json:"botAgents,omitempty"`
	// SeedDefaults, unless false, has the server create the default crews
	// and bots (agents/crews/defaults.yaml, P1.25) that are missing when it
	// starts: the Platform crew and its bots, and each person's "My work"
	// crew at their first sign-in. It never changes ones that exist. On by
	// default with Kubernetes; true seeds without it too.
	SeedDefaults *bool `json:"seedDefaults,omitempty"`
	// CredentialProvider is Substrate's credential provider, whose policy
	// must list every crew's namespace before its bots' model calls get
	// their key. With crews.kubernetes it is on unless disabled.
	CredentialProvider CrewsCredentialProvider `json:"credentialProvider,omitempty"`
}

// DefaultCreatedCrewBudgetCents is CreatedCrewBudgetCents's default: $20 a
// month.
const DefaultCreatedCrewBudgetCents = 2000

// CreatedCrewBudgetEnv overrides crews.createdCrewBudgetCents.
const CreatedCrewBudgetEnv = "WORKBENCH_CREATED_CREW_BUDGET_CENTS"

// CreatedCrewBudget is the budget of a crew Workbench creates: the
// environment variable, else the setting, else the default.
func (c CrewsConfig) CreatedCrewBudget(getenv func(string) string) (int64, error) {
	if v := strings.TrimSpace(getenv(CreatedCrewBudgetEnv)); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n <= 0 {
			return 0, fmt.Errorf("%s must be a whole number of cents above zero, not %q", CreatedCrewBudgetEnv, v)
		}
		return n, nil
	}
	if c.CreatedCrewBudgetCents > 0 {
		return c.CreatedCrewBudgetCents, nil
	}
	return DefaultCreatedCrewBudgetCents, nil
}

// CrewsCredentialProvider names Substrate's credential provider (defaults:
// ConfigMap k8s-credential-provider-namespace-policy and Deployment
// k8s-credential-provider in ate-system). Provisioning adds each crew's
// namespace to the policy and restarts the provider when it changed; with
// no such ConfigMap (no Substrate) it does nothing.
type CrewsCredentialProvider struct {
	Disabled   bool   `json:"disabled,omitempty"`
	Namespace  string `json:"namespace,omitempty"`
	ConfigMap  string `json:"configMap,omitempty"`
	Deployment string `json:"deployment,omitempty"`
	// Keep are atespaces always allowed their own namespace (default:
	// crews.botPrerequisites.from, else kagent).
	Keep []string `json:"keep,omitempty"`
}

// CrewsBotPrerequisites are the platform objects copied into every crew's
// namespace so the bot pack can run there (P1.18): the Harness its Agents
// name and the WorkerPool that Harness runs on, and the RemoteMCPServers
// its templates bind.
type CrewsBotPrerequisites struct {
	// From is the namespace holding them: kagent's, where up.sh creates
	// the tool servers' RemoteMCPServers.
	From string `json:"from"`
	// Harness defaults to kagent-default.
	Harness string `json:"harness,omitempty"`
	// Servers are copied into every crew, and reported while the platform
	// lacks one (default workbench-api, gitlab-mcp, build-mcp).
	Servers []string `json:"servers,omitempty"`
	// OptionalServers are copied only when the platform has them (default
	// cloudrun-mcp, jira-mcp).
	OptionalServers []string `json:"optionalServers,omitempty"`
	// WorkerPoolReplicas, if set, is each crew's WorkerPool's replicas;
	// otherwise the platform pool's.
	WorkerPoolReplicas *int32 `json:"workerPoolReplicas,omitempty"`
}

// CrewsLiteLLM is the model gateway crews' keys are issued on.
type CrewsLiteLLM struct {
	URL           string `json:"url"`
	MasterKeyFile string `json:"masterKeyFile"`
	// AgentModel, if set, is the gateway model alias written into a
	// ModelConfig in every crew's namespace (ADR 0019, phase 0): provider
	// OpenAI, the gateway's OpenAI-compatible API, the crew's key. Its
	// bots' calls are then metered and stop at the crew's budget.
	AgentModel string `json:"agentModel,omitempty"`
	// AgentURL is the gateway's OpenAI-compatible root as agents reach it
	// (default: url + "/v1").
	AgentURL string `json:"agentUrl,omitempty"`
	// ModelConfigName names that ModelConfig (default workbench-gemini, the
	// name the bot templates in agents/bots use).
	ModelConfigName string `json:"modelConfigName,omitempty"`
	// Models is the organisation's model list (ADR 0019 decision 2; plan
	// P0.10): the gateway aliases bots are offered, each priced in the
	// gateway's configuration so a crew's budget stops it. Every crew's
	// namespace gets a ModelConfig for each, calling the gateway with the
	// crew's key. Empty: the bot form offers every chat model the gateway
	// serves, less hiddenModels. It needs agentModel.
	Models []string `json:"models,omitempty"`
	// HiddenModels are gateway aliases the bot form does not offer: ones
	// the gateway lists but the provider refuses (no quota, not served in
	// this project). A bot already set to one keeps it and shows it as not
	// served. Take an alias off the list to offer it again.
	HiddenModels []string `json:"hiddenModels,omitempty"`
}

// Preview configures the preview proxy.
type Preview struct {
	// BindAddress is the proxy's own listener; default ":8092". The web
	// app's nginx sends the preview host's requests to it.
	BindAddress string `json:"bindAddress,omitempty"`
	// Origin is where browsers reach the proxy: an origin of its own, never
	// publicUrl's. With {app} as the host's first label each app gets its
	// own host (https://{app}.preview.example.com), which keeps apps'
	// cookies and storage apart; without it every app shares one host and a
	// browser shows one app's preview at a time.
	Origin string `json:"origin"`
	// FrameAncestors are the origins that may frame a preview; default
	// publicUrl's origin.
	FrameAncestors []string `json:"frameAncestors,omitempty"`
	// ServicePrefix is what precedes an app's name in the name of its test
	// version's Cloud Run service; default "wb-preview-", as cloudrun-mcp
	// names them. The proxy fetches only that service's address, and with
	// the proxy on no other address can be recorded as an app's preview.
	ServicePrefix string `json:"servicePrefix,omitempty"`
	// IDToken is how the proxy passes the test versions' sign-in (IAP), as
	// the server's own service account. "jwt" sends a JWT signed as that
	// account for the one test version (the account needs
	// roles/iam.serviceAccountTokenCreator on itself); it is the default
	// unless audience is set. "metadata" sends a Google ID token from the
	// metadata server, which IAP accepts only with audience set to its
	// OAuth client ID. "none" sends nothing.
	IDToken string `json:"idToken,omitempty"`
	// Audience is the audience of the "metadata" ID token: the OAuth client
	// ID IAP is set up with. Setting it selects "metadata". An app reads the
	// header this token arrives in and the token is good for every test
	// version that client fronts, so prefer "jwt".
	Audience string `json:"audience,omitempty"`
	// SessionTTL is how long an opened preview keeps working; default 8h.
	SessionTTL duration.Duration `json:"sessionTtl,omitempty"`
}

func (c *Config) validatePreview(add func(string, ...any)) {
	p := c.Preview
	if p == nil {
		return
	}
	if p.BindAddress == "" {
		p.BindAddress = ":8092"
	}
	if p.BindAddress == c.Hooks.BindAddress || c.Messaging.Teams != nil && p.BindAddress == c.Messaging.BindAddress {
		add("preview.bindAddress must be a listener of its own")
	}
	switch p.IDToken {
	case "", "none":
	case "jwt":
		if p.Audience != "" {
			add("preview.audience goes with preview.idToken metadata, not jwt")
		}
	case "metadata":
		if p.Audience == "" {
			add("preview.idToken metadata needs preview.audience (the OAuth client ID IAP is set up with)")
		}
	default:
		add("preview.idToken must be jwt, metadata or none")
	}
	o, err := preview.ParseOrigin(p.Origin)
	if err != nil {
		add("preview.origin: %v", err)
		return
	}
	pub, err := url.Parse(c.PublicURL)
	if err != nil || pub.Host == "" {
		if len(p.FrameAncestors) == 0 {
			add("preview needs publicUrl or preview.frameAncestors: the origins that may frame a preview")
		}
		return
	}
	here := pub.Scheme + "://" + pub.Host
	if _, same := o.AppFromHost(pub.Host); same || strings.EqualFold(o.For(""), here) {
		add("preview.origin must not be publicUrl's origin: a framed app could then read the person's sign-in")
	}
	if len(p.FrameAncestors) == 0 {
		p.FrameAncestors = []string{here}
	}
}

// Messaging configures the channel-neutral chat layer and its channels.
type Messaging struct {
	// BindAddress is the listener for channel webhooks (the Teams bot's
	// messaging endpoint). Unlike the hooks listener it is reached from the
	// channel's cloud, through the web app's public host (ADR 0015).
	BindAddress string `json:"bindAddress,omitempty"`
	// DefaultAgent (namespace/name) answers new channel conversations.
	DefaultAgent string `json:"defaultAgent,omitempty"`
	// StreamInterval is how often a growing reply is redrawn in place; zero
	// posts each reply once, when the agent stops or shows a card.
	StreamInterval duration.Duration `json:"streamInterval,omitempty"`
	Teams          *TeamsBot         `json:"teams,omitempty"`
}

// TeamsBot configures the Microsoft Teams channel: an Azure Bot whose
// messaging endpoint is https://<public host>/bot/teams/messages.
type TeamsBot struct {
	// AppID is the bot's Microsoft App ID; Bot Framework tokens must name it
	// as their audience.
	AppID string `json:"appId"`
	// AppPasswordFile holds the app's client secret, for replying through
	// the Bot Connector.
	AppPasswordFile string `json:"appPasswordFile"`
	// AppTenant is the bot's home tenant for a single-tenant app registration.
	// Empty means a multi-tenant registration (botframework.com).
	AppTenant string `json:"appTenant,omitempty"`
	// Tenants are the Entra tenants whose people may use the bot. Activities
	// from any other tenant are dropped.
	Tenants []string `json:"tenants"`
	// LinkedIssuer is the linked identity issuer Teams users resolve through;
	// {tenant} is replaced. Defaults to
	// https://login.microsoftonline.com/{tenant}/v2.0, which must then be a
	// "linked" issuer under identity.issuers for every tenant.
	LinkedIssuer string `json:"linkedIssuer,omitempty"`
	// OpenIDMetadataURL and Issuers override the Bot Framework's (for a
	// sovereign cloud). Rarely needed.
	OpenIDMetadataURL string   `json:"openIdMetadataUrl,omitempty"`
	Issuers           []string `json:"issuers,omitempty"`
	// ServiceHosts are the Bot Connector hosts replies may go to.
	ServiceHosts []string `json:"serviceHosts,omitempty"`
	// NotifySecretFile, when set, also accepts notify.Webhook posts (from
	// another process) on the hooks listener at /hooks/teams/notify.
	NotifySecretFile string `json:"notifySecretFile,omitempty"`
}

// Lessons configures the learning loop.
type Lessons struct {
	// Gateway is the model gateway's OpenAI-compatible API, used for
	// embeddings and for the cheap model that consolidates lessons.
	Gateway *struct {
		// URL is the API root, e.g. http://model-gateway:4000/v1.
		URL string `json:"url"`
		// APIKeyFile holds the gateway's virtual key for Workbench, if any.
		APIKeyFile     string `json:"apiKeyFile,omitempty"`
		EmbeddingModel string `json:"embeddingModel,omitempty"`
		ChatModel      string `json:"chatModel,omitempty"`
	} `json:"gateway,omitempty"`
	// ConsolidateInterval is how often duplicates are merged and recurring
	// lessons drafted into skills. Default one hour.
	ConsolidateInterval duration.Duration `json:"consolidateInterval,omitempty"`
	// PromoteAfter is how many sessions a lesson must recur in before a
	// skill is drafted from it. Default 3.
	PromoteAfter int `json:"promoteAfter,omitempty"`
	// Similarity is the cosine similarity above which consolidation asks
	// the model whether two lessons are duplicates. Default 0.85.
	Similarity float64 `json:"similarity,omitempty"`
}

// Images configures the Designer's image tool. The monthly spend cap lives
// in the gateway (the image-spend team's budget), not here: the key named
// here belongs to that team, and the gateway refuses every image call
// once the team's budget for the month is spent.
type Images struct {
	// Gateway is the model gateway's OpenAI-compatible API root, e.g.
	// http://model-gateway.workbench-system:4000/v1.
	Gateway string `json:"gateway"`
	// APIKeyFile holds the image-spend team's virtual key.
	APIKeyFile string `json:"apiKeyFile"`
	// Model is the gateway alias of the image model.
	Model string `json:"model"`
	// PriceUSD is what one image costs, shown to the requester.
	PriceUSD float64 `json:"priceUsd"`
	// Agents are the "namespace/name" agents whose sessions may make
	// images. The Designer runs inside the Concierge's sessions, so both
	// are listed there.
	Agents []string `json:"agents"`
}

// BotsConfig turns on bot runs and gives heartbeat watchers the read-only
// credentials they need. Credentials live here, never in a bot definition.
type BotsConfig struct {
	// Run lets active bots start sessions, keeps their schedules in kagent,
	// and records their runs.
	Run bool `json:"run"`
	// HeartbeatTick is how often due heartbeats are looked for; default 30s.
	HeartbeatTick duration.Duration `json:"heartbeatTick,omitempty"`
	// TrackInterval is how often finished runs and schedule executions are
	// recorded; default 1m.
	TrackInterval duration.Duration `json:"trackInterval,omitempty"`
	GitLab        *struct {
		BaseURL   string `json:"baseUrl"`
		TokenFile string `json:"tokenFile"`
	} `json:"gitlab,omitempty"`
	Jira *struct {
		BaseURL   string `json:"baseUrl"`
		Email     string `json:"email"`
		TokenFile string `json:"tokenFile"`
	} `json:"jira,omitempty"`
}

// Load reads and validates a configuration file.
func Load(path string) (*Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var c Config
	if err := yaml.UnmarshalStrict(b, &c); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &c, c.Validate()
}

// Policy returns the configured or default approval policy.
func (c *Config) Policy() policy.Policy {
	if c.Approvals != nil {
		return *c.Approvals
	}
	return policy.Default(c.DefaultApproverGroup)
}

// ApproverGroups lists every group named by the policy.
func (c *Config) ApproverGroups() []string {
	var out []string
	for _, k := range c.Policy().Kinds {
		out = append(out, k.ApproverGroups...)
	}
	return out
}

// DefaultLinkedIssuer is the Microsoft issuer Teams users link through.
const DefaultLinkedIssuer = "https://login.microsoftonline.com/{tenant}/v2.0"

func (c *Config) validateMessaging(add func(string, ...any)) {
	m := &c.Messaging
	t := m.Teams
	if t == nil {
		return
	}
	if m.BindAddress == "" {
		m.BindAddress = ":8091"
	}
	if m.BindAddress == c.Hooks.BindAddress {
		add("messaging.bindAddress must differ from hooks.bindAddress: the hooks listener is never public")
	}
	if ns, name, ok := strings.Cut(m.DefaultAgent, "/"); !ok || ns == "" || name == "" {
		add("messaging.defaultAgent must be namespace/name")
	}
	if t.AppID == "" || t.AppPasswordFile == "" {
		add("messaging.teams.appId and appPasswordFile are required")
	}
	if len(t.Tenants) == 0 {
		add("messaging.teams.tenants: list the Entra tenants whose people may use the bot")
	}
	if c.Notifications.Teams != nil {
		add("notifications.teams posts to an external bot; with messaging.teams the built-in bot delivers Teams notifications. Remove one")
	}
	if t.LinkedIssuer == "" {
		t.LinkedIssuer = DefaultLinkedIssuer
	}
	for _, tenant := range t.Tenants {
		want := strings.ReplaceAll(t.LinkedIssuer, "{tenant}", tenant)
		found := false
		for _, is := range c.Identity.Issuers {
			if is.Kind == identity.Linked && strings.TrimRight(is.URL, "/") == strings.TrimRight(want, "/") {
				found = true
			}
		}
		if !found {
			add("messaging.teams: tenant %s needs a linked issuer %s under identity.issuers, or nobody there can link an account", tenant, want)
		}
	}
}

func (c *Config) validateIntegrations(add func(string, ...any)) {
	in := c.Integrations
	if in == nil {
		return
	}
	if in.CredentialKeyFile == "" {
		add("integrations.credentialKeyFile is required")
	}
	if c.Ingest == nil || c.Ingest.IntegrationKeyFile == "" {
		add("integrations need ingest.integrationKeyFile: the receivers check each integration's webhook secret with it")
	}
	if in.PublicURL == "" {
		in.PublicURL = c.PublicURL
	}
	// http only for tests, or for a deployment nobody outside reaches
	// (localhost behind a port-forward), where no source could post anyway.
	u, err := url.Parse(in.PublicURL)
	local := err == nil && (u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1")
	if err != nil || u.Host == "" || u.RawQuery != "" || !(u.Scheme == "https" || u.Scheme == "http" && (in.AllowInsecure || local)) {
		add("integrations.publicUrl (or publicUrl) must be the https address sources reach Workbench at")
	}
	if in.AllowInsecure && c.PublicExposure {
		add("integrations.allowInsecure is for tests; it is refused with publicExposure")
	}
	if gc := in.GitLabConnect; gc != nil {
		if gc.BaseURL == "" {
			gc.BaseURL = "https://gitlab.com"
		}
		gc.BaseURL = strings.TrimRight(gc.BaseURL, "/")
		b, err := url.Parse(gc.BaseURL)
		if err != nil || b.Host == "" || b.Path != "" || b.RawQuery != "" || !(b.Scheme == "https" || b.Scheme == "http" && in.AllowInsecure) {
			add("integrations.gitlabConnect.baseUrl must be the https address of the GitLab host, e.g. https://gitlab.com")
		}
		if gc.ClientID == "" || gc.ClientSecretFile == "" {
			add("integrations.gitlabConnect needs clientId and clientSecretFile")
		}
		if c.PublicURL == "" {
			add("integrations.gitlabConnect needs publicUrl: GitLab sends people back to the web app there")
		}
	}
	if sb := in.SetupBrowser; sb != nil {
		if sb.Namespace == "" {
			sb.Namespace = "workbench-setup"
		}
		if errs := validation.IsDNS1123Label(sb.Namespace); len(errs) > 0 {
			add("integrations.setupBrowser.namespace %q is not a namespace name", sb.Namespace)
		}
		if sb.Image == "" || strings.ContainsAny(sb.Image, " \t") {
			add("integrations.setupBrowser needs image: the setup-browser image")
		}
		if !c.Crews.Kubernetes {
			add("integrations.setupBrowser needs crews.kubernetes: the browser runs in the cluster")
		}
		if sb.EgressProxy == "" {
			sb.EgressProxy = "setup-egress." + sb.Namespace + ".svc:3128"
		}
		if host, port, err := net.SplitHostPort(sb.EgressProxy); err != nil || host == "" || port == "" {
			add("integrations.setupBrowser.egressProxy %q must be host:port, e.g. setup-egress.workbench-setup.svc:3128", sb.EgressProxy)
		}
		for _, h := range sb.SignInHosts {
			if !validSignInHost(h) {
				add("integrations.setupBrowser.signInHosts: %q must be a lower-case host name or *.name, e.g. sso.example.com", h)
			}
		}
	}
	for _, h := range in.AllowedHosts {
		if _, err := path.Match(h, "x"); err != nil || h == "" || strings.ContainsAny(h, "/: ") || h != strings.ToLower(h) {
			add("integrations.allowedHosts: %q must be a lower-case host name or glob, e.g. *.atlassian.net", h)
		}
	}
}

// Validate checks the configuration.
// bucketName is a Cloud Storage bucket name without dots: lowercase
// letters, digits, dashes and underscores, 3 to 63 long.
var bucketName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{1,61}[a-z0-9]$`)

func (c *Config) Validate() error {
	var errs []string
	add := func(f string, a ...any) { errs = append(errs, fmt.Sprintf(f, a...)) }
	if len(c.Identity.Issuers) == 0 {
		add("identity.issuers: at least one issuer is required")
	}
	if c.PublicExposure {
		for _, is := range c.Identity.Issuers {
			if is.JWKSFile != "" {
				add("identity.issuers: %s reads its keys from a file, which only test issuers do; remove it or set publicExposure: false", is.URL)
			}
		}
	}
	if c.Identity.InternalKeyFile == "" {
		add("identity.internalKeyFile is required")
	}
	if c.Approvals == nil && c.DefaultApproverGroup == "" {
		add("set approvals or defaultApproverGroup")
	}
	if err := c.Policy().Validate(); err != nil {
		add("%v", err)
	}
	if len(c.Authorization.PlatformGroups) == 0 || len(c.Authorization.AgentNamespaces) == 0 {
		add("authorization.platformGroups and authorization.agentNamespaces are required")
	}
	if c.Hooks.BindAddress == "" {
		c.Hooks.BindAddress = ":8090"
	}
	if c.Hooks.CallbackURL != "" {
		if u, err := url.Parse(c.Hooks.CallbackURL); err != nil || !strings.HasSuffix(u.Path, "/hooks/a2a") {
			add("hooks.callbackUrl must be an absolute URL ending in /hooks/a2a")
		}
		if c.Hooks.PushIssuer == "" {
			add("hooks.pushIssuer is required with hooks.callbackUrl: push notifications are always verified")
		}
	}
	switch c.Production.Deployer {
	case "cloudrun":
		if c.Production.CloudRun.Project == "" || c.Production.CloudRun.Region == "" {
			add("production.cloudRun.project and region are required")
		}
	case "log", "":
		c.Production.Deployer = "log"
	default:
		add("production.deployer must be cloudrun or log")
	}
	if !c.Crews.Kubernetes && (c.Crews.GCPProject != "" || c.Crews.LiteLLM != nil) {
		add("crews.gcpProject and crews.liteLLM need crews.kubernetes: the crew's identity and key live in its namespace")
	}
	if l := c.Crews.LiteLLM; l != nil && (l.URL == "" || l.MasterKeyFile == "") {
		add("crews.liteLLM.url and crews.liteLLM.masterKeyFile are required")
	}
	if l := c.Crews.LiteLLM; l != nil && len(l.Models) > 0 {
		if l.AgentModel == "" {
			add("crews.liteLLM.models needs crews.liteLLM.agentModel, the model a bot without one runs on")
		}
		if slices.Contains(l.Models, "") {
			add("crews.liteLLM.models: a model alias cannot be empty")
		}
	}
	if c.Crews.DefaultMonthlyBudgetCents < 0 {
		add("crews.defaultMonthlyBudgetCents cannot be negative")
	}
	if c.Crews.CreatedCrewBudgetCents < 0 {
		add("crews.createdCrewBudgetCents cannot be negative")
	}
	if b := c.Crews.BotPrerequisites; b != nil {
		if !c.Crews.Kubernetes {
			add("crews.botPrerequisites needs crews.kubernetes: the copies live in each crew's namespace")
		}
		if b.From == "" || strings.HasPrefix(b.From, "crew-") {
			add("crews.botPrerequisites.from is required: the platform namespace (kagent's), not a crew's")
		}
		if b.WorkerPoolReplicas != nil && *b.WorkerPoolReplicas < 0 {
			add("crews.botPrerequisites.workerPoolReplicas cannot be negative")
		}
	}
	pa := c.Work.PhaseAgents
	for name, agent := range map[string]string{"planner": pa.Planner, "builder": pa.Builder, "tester": pa.Tester, "reviewer": pa.Reviewer, "verifier": pa.Verifier} {
		if ns, n, ok := strings.Cut(agent, "/"); agent != "" && (!ok || ns == "" || n == "") {
			add("work.phaseAgents.%s must be namespace/name", name)
		}
	}
	if ns, n, ok := strings.Cut(c.Work.ReportAgent, "/"); c.Work.ReportAgent != "" && (!ok || ns == "" || n == "") {
		add("work.reportAgent must be namespace/name")
	}
	if (pa.Planner == "") != (pa.Builder == "") {
		add("work.phaseAgents needs both planner and builder, or neither")
	}
	if c.Work.MaxAttempts < 0 {
		add("work.maxAttempts must not be negative")
	}
	if b := c.Work.EvidenceBucket; b != "" && !bucketName.MatchString(b) {
		add("work.evidenceBucket must be a Cloud Storage bucket name, not %q", b)
	}
	if c.Ingest != nil {
		errs = append(errs, c.Ingest.Validate()...)
	}
	errs = append(errs, c.WriteBack.Validate()...)
	c.validateMessaging(add)
	c.validatePreview(add)
	if c.Connectors != nil {
		if err := c.Connectors.Validate(); err != nil {
			errs = append(errs, err.Error())
		}
		if !c.Crews.Kubernetes {
			add("connectors needs crews.kubernetes: test copies run in the cluster")
		}
	}
	if c.Library != nil {
		errs = append(errs, c.Library.Validate()...)
	}
	if g := c.Lessons.Gateway; g != nil {
		if u, err := url.Parse(g.URL); err != nil || u.Scheme == "" || u.Host == "" {
			add("lessons.gateway.url must be an absolute URL")
		}
		if g.EmbeddingModel == "" && g.ChatModel == "" {
			add("lessons.gateway needs embeddingModel, chatModel or both")
		}
	}
	if im := c.Images; im != nil {
		if u, err := url.Parse(im.Gateway); err != nil || u.Scheme == "" || u.Host == "" {
			add("images.gateway must be an absolute URL")
		}
		if im.APIKeyFile == "" || im.Model == "" {
			add("images needs apiKeyFile and model")
		}
		if im.PriceUSD <= 0 || im.PriceUSD > 1 {
			add("images.priceUsd must be above 0 and at most 1")
		}
		if len(im.Agents) == 0 {
			add("images.agents must name at least one agent")
		}
		for _, a := range im.Agents {
			if ns, name, ok := strings.Cut(a, "/"); !ok || ns == "" || name == "" {
				add("images.agents: %q must be namespace/name", a)
			}
		}
	}
	if c.Lessons.PromoteAfter < 0 || c.Lessons.Similarity < 0 || c.Lessons.Similarity > 1 {
		add("lessons.promoteAfter must be positive and lessons.similarity between 0 and 1")
	}
	if c.Lessons.ConsolidateInterval == 0 {
		c.Lessons.ConsolidateInterval = duration.Duration(time.Hour)
	}
	if b := c.Bots; b != nil {
		if g := b.GitLab; g != nil && (!strings.HasPrefix(g.BaseURL, "https://") || g.TokenFile == "") {
			add("bots.gitlab needs an https baseUrl and a tokenFile")
		}
		if j := b.Jira; j != nil && (!strings.HasPrefix(j.BaseURL, "https://") || j.Email == "" || j.TokenFile == "") {
			add("bots.jira needs an https baseUrl, email and tokenFile")
		}
	}
	c.validateIntegrations(add)
	if c.RedeliverInterval == 0 {
		c.RedeliverInterval = duration.Duration(5 * time.Second)
	}
	if len(errs) > 0 {
		return fmt.Errorf("workbench config:\n  %s", strings.Join(errs, "\n  "))
	}
	return nil
}

// validSignInHost is a host name the setup browser accepts: name.tld or
// *.name.tld, no IP address, port or path.
func validSignInHost(h string) bool {
	n := strings.TrimPrefix(h, "*.")
	if n == "" || n != strings.ToLower(n) || !strings.Contains(n, ".") || net.ParseIP(n) != nil {
		return false
	}
	return len(validation.IsDNS1123Subdomain(n)) == 0
}
