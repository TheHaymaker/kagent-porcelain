// Command workbench-ingest runs only the work-ingestion webhook receivers
// (ADR 0009) on the always-on node pool, so a delivery that arrives while
// the workload pool is paused is still accepted: it is authenticated,
// normalised and published to Pub/Sub, and the waker is told to start the
// pool. The Workbench server's consumer picks the item up once it runs.
//
// It reads the ingest section of the server's own workbench.yaml, so both
// agree on sources and secrets, and needs no database. It serves only
// /hooks/ingest/* and /healthz; the hooks listener's other paths stay inside
// the cluster.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"golang.org/x/oauth2/google"
	"sigs.k8s.io/yaml"

	"github.com/thehaymaker/kagent-porcelain/server/internal/ingest"
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	if err := run(log); err != nil {
		log.Error("workbench-ingest", "error", err)
		os.Exit(1)
	}
}

func run(log *slog.Logger) error {
	path := flag.String("workbench-config", envOr("WORKBENCH_CONFIG", "/etc/workbench/workbench.yaml"), "Workbench configuration file")
	listen := flag.String("listen", envOr("LISTEN_ADDR", ":8090"), "address to serve the receivers on")
	waker := flag.String("waker-url", os.Getenv("WAKER_URL"), "waker activity endpoint; default: the configuration's ingest.wakerUrl")
	flag.Parse()

	ic, err := loadIngest(*path)
	if err != nil {
		return err
	}
	if *waker == "" {
		*waker = ic.WakerURL
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	client, err := google.DefaultClient(ctx, "https://www.googleapis.com/auth/pubsub")
	if err != nil {
		return fmt.Errorf("google credentials: %w", err)
	}
	var pub ingest.Publisher = &ingest.PubSub{Config: *ic.PubSub, Client: client, Log: log}
	if *waker != "" {
		pub = wakingPublisher{Publisher: pub, Waker: ingest.HTTPWaker{URL: *waker}, Log: log}
	}
	r, err := receivers(ic, pub, log)
	if err != nil {
		return err
	}
	mux := http.NewServeMux()
	r.Mount(mux)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok\n")) })

	srv := &http.Server{Addr: *listen, Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		shut, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = srv.Shutdown(shut)
	}()
	log.Info("ingest receivers listening", "addr", *listen, "topic", ic.PubSub.Topic, "waker", *waker != "")
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// loadIngest reads the ingest section only: the rest of the server's
// configuration (identity, hooks, ...) is not this process's business.
func loadIngest(path string) (*ingest.Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var doc struct {
		Ingest *ingest.Config `json:"ingest"`
	}
	if err := yaml.Unmarshal(b, &doc); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	ic := doc.Ingest
	if ic == nil {
		return nil, fmt.Errorf("%s: no ingest section", path)
	}
	if errs := ic.Validate(); len(errs) > 0 {
		return nil, fmt.Errorf("%s: %s", path, strings.Join(errs, "; "))
	}
	if ic.Queue != "pubsub" {
		return nil, fmt.Errorf("%s: ingest.queue must be pubsub: an in-memory queue here would never reach the server", path)
	}
	return ic, nil
}

// receivers builds the receivers exactly as the server does, from the
// same secret files.
func receivers(ic *ingest.Config, pub ingest.Publisher, log *slog.Logger) (*ingest.Receivers, error) {
	r := &ingest.Receivers{Publisher: pub, Log: log}
	var err error
	secret := func(field, path string) []byte {
		if err != nil || path == "" {
			return nil
		}
		b, e := os.ReadFile(path)
		if e != nil {
			err = fmt.Errorf("ingest.%s: %w", field, e)
			return nil
		}
		return []byte(strings.TrimSpace(string(b)))
	}
	if g := ic.GitLab; g != nil {
		r.GitLabToken = secret("gitlab.tokenFile", g.TokenFile)
	}
	if j := ic.Jira; j != nil {
		r.JiraSecret = secret("jira.secretFile", j.SecretFile)
	}
	if cm := ic.CloudMonitoring; cm != nil {
		r.CloudMonitoringToken, r.CloudMonitoringUser = secret("cloudMonitoring.tokenFile", cm.TokenFile), cm.Username
	}
	if g := ic.Grafana; g != nil {
		r.GrafanaSecret, r.GrafanaToken = secret("grafana.secretFile", g.SecretFile), secret("grafana.tokenFile", g.TokenFile)
	}
	// Integrations' own addresses (ADR 0017): their secrets are derived
	// from this key, so no database is needed to check them.
	if err == nil && ic.IntegrationKeyFile != "" {
		if r.IntegrationKey, err = ingest.LoadIntegrationKey(ic.IntegrationKeyFile); err != nil {
			err = fmt.Errorf("ingest.integrationKeyFile: %w", err)
		}
	}
	return r, err
}

// wakingPublisher starts the paused workload pool after each publish, so the
// server comes up to consume what was queued. A failed wake is logged, not
// returned: the item is safely queued, and the next web request or delivery
// wakes the pool too.
type wakingPublisher struct {
	ingest.Publisher
	Waker ingest.Waker
	Log   *slog.Logger
}

func (p wakingPublisher) Publish(ctx context.Context, w ingest.WorkItem) error {
	if err := p.Publisher.Publish(ctx, w); err != nil {
		return err
	}
	if err := p.Waker.Wake(ctx); err != nil {
		p.Log.WarnContext(ctx, "waker unreachable; the item stays queued", "error", err)
	}
	return nil
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}
