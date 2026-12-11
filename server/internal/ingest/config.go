package ingest

import (
	"net/url"
	"strings"

	"github.com/thehaymaker/kagent-porcelain/server/internal/duration"
)

// Config turns ingestion on. Every source is optional; a source without its
// secret is not mounted. Secrets are files (mounted Kubernetes Secrets).
type Config struct {
	// RoutingRulesFile is the reviewed rules file (deploy/routing/rules.yaml,
	// mounted from a ConfigMap). Without it every item is left unrouted.
	RoutingRulesFile string `json:"routingRulesFile,omitempty"`
	// Queue is "memory" (the default; development only, loses work on
	// restart) or "pubsub".
	Queue  string        `json:"queue,omitempty"`
	PubSub *PubSubConfig `json:"pubsub,omitempty"`
	// WakerURL is the waker's activity endpoint, called before a bot starts.
	// Empty means the workload pool never pauses.
	WakerURL string `json:"wakerUrl,omitempty"`
	// MaxAttempts before an item that cannot be started is marked failed.
	MaxAttempts int `json:"maxAttempts,omitempty"`
	// IntegrationKeyFile holds the key each integration's webhook secret is
	// derived from (ADR 0017), at least 32 bytes. With it, the receivers
	// also serve /hooks/ingest/<source>/<id>.<generation>.
	IntegrationKeyFile string `json:"integrationKeyFile,omitempty"`

	GitLab *struct {
		TokenFile string `json:"tokenFile"`
	} `json:"gitlab,omitempty"`
	Jira *struct {
		// SecretFile holds the webhook's HMAC secret.
		SecretFile string `json:"secretFile"`
		// The poll backstop runs when PollJQL is set; it needs the REST
		// API's address and an account.
		PollJQL      string            `json:"pollJql,omitempty"`
		PollInterval duration.Duration `json:"pollInterval,omitempty"`
		BaseURL      string            `json:"baseUrl,omitempty"`
		Email        string            `json:"email,omitempty"`
		TokenFile    string            `json:"tokenFile,omitempty"`
	} `json:"jira,omitempty"`
	CloudMonitoring *struct {
		TokenFile string `json:"tokenFile"`
		// Username, when set, is required with basic authentication.
		Username string `json:"username,omitempty"`
	} `json:"cloudMonitoring,omitempty"`
	Grafana *struct {
		// SecretFile is the contact point's HMAC secret; TokenFile its
		// Authorization credentials. Set at least one.
		SecretFile string `json:"secretFile,omitempty"`
		TokenFile  string `json:"tokenFile,omitempty"`
	} `json:"grafana,omitempty"`
}

// Validate checks the configuration and fills defaults. It returns problems
// as lines for the configuration's own error.
func (c *Config) Validate() []string {
	var errs []string
	add := func(s string) { errs = append(errs, "ingest."+s) }
	switch c.Queue {
	case "":
		c.Queue = "memory"
	case "memory":
	case "pubsub":
		if p := c.PubSub; p == nil || p.Project == "" || p.Topic == "" || p.Subscription == "" {
			add("pubsub: project, topic and subscription are required with queue: pubsub")
		}
	default:
		add("queue must be memory or pubsub")
	}
	if c.WakerURL != "" && !absURL(c.WakerURL) {
		add("wakerUrl must be an absolute URL")
	}
	if c.GitLab != nil && c.GitLab.TokenFile == "" {
		add("gitlab.tokenFile is required")
	}
	if j := c.Jira; j != nil {
		if j.SecretFile == "" {
			add("jira.secretFile is required")
		}
		if j.PollJQL != "" && (!absURL(j.BaseURL) || j.Email == "" || j.TokenFile == "") {
			add("jira: baseUrl, email and tokenFile are required with pollJql")
		}
	}
	if c.CloudMonitoring != nil && c.CloudMonitoring.TokenFile == "" {
		add("cloudMonitoring.tokenFile is required")
	}
	if g := c.Grafana; g != nil && g.SecretFile == "" && g.TokenFile == "" {
		add("grafana: secretFile or tokenFile is required")
	}
	return errs
}

func absURL(s string) bool {
	u, err := url.Parse(s)
	return err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Host != "" && !strings.ContainsAny(s, " \n")
}
