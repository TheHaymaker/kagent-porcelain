package main

import (
	"fmt"
	"log/slog"
	"net/http"

	"sigs.k8s.io/controller-runtime/pkg/manager"

	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/config"
	"github.com/thehaymaker/kagent-porcelain/server/internal/ingest"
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
	in := &ingestion{consumer: c, receivers: &ingest.Receivers{Publisher: queue, Log: log}, workers: []manager.Runnable{c}}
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
	return in, err
}
