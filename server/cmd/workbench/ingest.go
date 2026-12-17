package main

import (
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strings"

	"sigs.k8s.io/controller-runtime/pkg/manager"

	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/config"
	"github.com/thehaymaker/kagent-porcelain/server/internal/ingest"
	"github.com/thehaymaker/kagent-porcelain/server/internal/integration"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
	"github.com/thehaymaker/kagent-porcelain/server/internal/writeback"
)

// ingestion is what work ingestion adds to the server: the consumer (which
// the API replays through), the webhook receivers on the hooks listener, and
// the background workers.
type ingestion struct {
	consumer  *ingest.Consumer
	receivers *ingest.Receivers
	workers   []manager.Runnable
	// queue is where receivers and pollers publish.
	queue ingest.Publisher
	// integrationKey derives integrations' webhook secrets (ADR 0017); nil
	// when ingest.integrationKeyFile is not set.
	integrationKey []byte
}

// setupIngest builds ingestion from the configuration; nil when it is off.
// run makes bots the BotStarter when they run; until then routed work is
// logged and stays routed, to be replayed once bots run.
func setupIngest(cfg *config.Config, db *store.Store, rec audit.Recorder, google func() *http.Client, log *slog.Logger) (*ingestion, error) {
	ic := cfg.Ingest
	if ic == nil {
		return nil, nil
	}
	var queue interface {
		ingest.Publisher
		ingest.Subscriber
	}
	if ic.Queue == "pubsub" {
		queue = &ingest.PubSub{Config: *ic.PubSub, Client: google(), Log: log}
	} else {
		log.Warn("ingestion uses the in-memory queue: work in flight is lost on restart")
		queue = &ingest.Memory{Log: log}
	}
	c := &ingest.Consumer{Store: db, Starter: ingest.LogStarter{Log: log}, Audit: rec, Queue: queue, MaxAttempts: ic.MaxAttempts, Log: log}
	if ic.WakerURL != "" {
		c.Waker = ingest.HTTPWaker{URL: ic.WakerURL}
	}
	if ic.RoutingRulesFile != "" {
		rules, err := ingest.LoadRules(ic.RoutingRulesFile)
		if err != nil {
			return nil, fmt.Errorf("ingest.routingRulesFile: %w", err)
		}
		c.SetRules(rules)
		log.Info("routing rules loaded", "rules", len(rules.Rules), "version", rules.Version)
	} else {
		log.Warn("no routing rules: every work item stays unrouted")
	}
	// The dispatcher starts queued work (bulk starts, imported issues) at
	// most ingest.DefaultMaxSessions sessions at a time per integration.
	in := &ingestion{consumer: c, receivers: &ingest.Receivers{Publisher: queue, Log: log}, workers: []manager.Runnable{c, ingest.Dispatcher{Consumer: c}},
		queue: queue}
	r := in.receivers
	var err error
	secret := func(field, path string) []byte {
		if err != nil || path == "" {
			return nil
		}
		var b []byte
		if b, err = readSecret(path); err != nil {
			err = fmt.Errorf("ingest.%s: %w", field, err)
		}
		return b
	}
	if g := ic.GitLab; g != nil {
		r.GitLabToken = secret("gitlab.tokenFile", g.TokenFile)
	}
	if cm := ic.CloudMonitoring; cm != nil {
		r.CloudMonitoringToken, r.CloudMonitoringUser = secret("cloudMonitoring.tokenFile", cm.TokenFile), cm.Username
	}
	if g := ic.Grafana; g != nil {
		r.GrafanaSecret, r.GrafanaToken = secret("grafana.secretFile", g.SecretFile), secret("grafana.tokenFile", g.TokenFile)
	}
	if j := ic.Jira; j != nil {
		r.JiraSecret = secret("jira.secretFile", j.SecretFile)
		if j.PollJQL != "" {
			in.workers = append(in.workers, &ingest.JiraPoller{JQL: j.PollJQL, Interval: j.PollInterval.D(), Publisher: queue, Log: log,
				Search: ingest.JiraREST{BaseURL: j.BaseURL, Email: j.Email, Token: writeback.FileSecret(j.TokenFile)}})
		}
	}
	if err == nil && ic.IntegrationKeyFile != "" {
		if in.integrationKey, err = ingest.LoadIntegrationKey(ic.IntegrationKeyFile); err != nil {
			err = fmt.Errorf("ingest.integrationKeyFile: %w", err)
		}
		r.IntegrationKey = in.integrationKey
	}
	return in, err
}

// setupIntegrations builds the integrations service (ADR 0017) and adds its
// Jira poller to the ingestion workers; nil when integrations are off.
func setupIntegrations(cfg *config.Config, in *ingestion, db *store.Store, rec audit.Recorder, log *slog.Logger) (*integration.Service, error) {
	ic := cfg.Integrations
	if ic == nil {
		return nil, nil
	}
	if in == nil || len(in.integrationKey) == 0 {
		return nil, fmt.Errorf("integrations need ingest with ingest.integrationKeyFile")
	}
	sealer, err := integration.LoadSealer(ic.CredentialKeyFile)
	if err != nil {
		return nil, fmt.Errorf("integrations.credentialKeyFile: %w", err)
	}
	if ic.AllowInsecure {
		log.Warn("integrations.allowInsecure is on: Workbench may call http and private addresses (tests only)")
	}
	svc := &integration.Service{Store: db, Audit: rec, PublicURL: ic.PublicURL, IntegrationKey: in.integrationKey, Sealer: sealer,
		Guard: integration.Guard{AllowedHosts: ic.AllowedHosts, AllowInsecure: ic.AllowInsecure}, Publisher: in.queue, Log: log}
	if gc := ic.GitLabConnect; gc != nil {
		b, err := os.ReadFile(gc.ClientSecretFile)
		if err != nil {
			return nil, fmt.Errorf("integrations.gitlabConnect.clientSecretFile: %w", err)
		}
		secret := strings.TrimSpace(string(b))
		if secret == "" {
			return nil, fmt.Errorf("integrations.gitlabConnect.clientSecretFile is empty")
		}
		// The crew secret writer (the API server) is set once it exists.
		svc.GitLabConnect = &integration.GitLabConnect{BaseURL: gc.BaseURL, ClientID: gc.ClientID, ClientSecret: secret,
			RedirectURL: strings.TrimRight(cfg.PublicURL, "/") + integration.CallbackPath}
		log.Info("the Setup card's Connect button is on", "gitlab", gc.BaseURL)
	}
	in.workers = append(in.workers, &integration.Pollers{Service: svc, Publisher: in.queue, Log: log})
	// Linked repositories keep their own routing rules (P5.16): the
	// consumer routes by them, and the syncer re-reads them.
	in.consumer.RepoRules = svc
	// A /review-panel comment through an integration names its asker by
	// what GitLab says, asked with the integration's own credential (N1).
	in.consumer.Authors = svc
	in.workers = append(in.workers, &integration.RepoRoutingSyncer{Service: svc, Log: log})
	return svc, nil
}
