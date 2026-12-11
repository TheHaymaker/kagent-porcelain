// Package waker pauses the cluster's workload node pool when Workbench has
// had no traffic for a while, and starts it again on the next request.
//
// It runs as a sidecar of the web app's nginx, on a small always-on node
// pool. nginx tells it about every API request (activity) and sends it API
// requests the server cannot answer because its nodes are paused (wake).
// Pausing and starting is the GKE node pool's size: zero, or Nodes. Pods
// stay defined and are rescheduled when the nodes come back; PostgreSQL's
// data is on a persistent disk.
//
// A deploy run (deploy/gcp/up.sh) takes a hold on a separate, loopback-only
// listener (HoldHandler): while any hold is current the waker starts no
// pause and keeps the pool up. Holds expire by themselves, so a run that
// dies cannot keep the pool up for good.
package waker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/thehaymaker/kagent-porcelain/tools/internal/httpx"
)

// Config is the waker's configuration.
type Config struct {
	Project, Location, Cluster, Pool string
	Nodes                            int           // nodes when running
	Idle                             time.Duration // pause after this long without traffic
	Debounce                         time.Duration // at most one resize request per this
	// ForceDrainAfter: if the pool still has nodes this long after it was
	// set to 0, delete the pods left on them. GKE's drain honours
	// disruption budgets for up to an hour, and a budget whose pods have
	// nowhere else to go (only this pool runs them) never allows it.
	ForceDrainAfter time.Duration
	ContainerURL    string // default https://container.googleapis.com
	KubeURL         string // default https://kubernetes.default.svc
	KubeToken       func() (string, error)
}

// Validate checks the configuration and fills defaults.
func (c *Config) Validate() error {
	if c.Project == "" || c.Location == "" || c.Cluster == "" || c.Pool == "" {
		return errors.New("waker: project, location, cluster and pool are required")
	}
	if c.Nodes < 1 {
		return errors.New("waker: nodes must be at least 1")
	}
	if c.Idle < time.Minute {
		return errors.New("waker: idle must be at least a minute")
	}
	if c.Debounce == 0 {
		c.Debounce = 2 * time.Minute
	}
	if c.ForceDrainAfter == 0 {
		c.ForceDrainAfter = 2 * time.Minute
	}
	if c.ContainerURL == "" {
		c.ContainerURL = "https://container.googleapis.com"
	}
	if c.KubeURL == "" {
		c.KubeURL = "https://kubernetes.default.svc"
	}
	c.ContainerURL = strings.TrimRight(c.ContainerURL, "/")
	c.KubeURL = strings.TrimRight(c.KubeURL, "/")
	return nil
}

// Hold limits: a hold asked for without a length lasts DefaultHold, and
// none lasts longer than MaxHold (a run renews its hold while it runs).
const (
	DefaultHold = 90 * time.Minute
	MaxHold     = 4 * time.Hour
)

// Waker tracks activity and resizes the pool.
type Waker struct {
	cfg  Config
	gcp  httpx.Doer // Google-authenticated
	kube httpx.Doer // in-cluster API server
	log  *slog.Logger
	now  func() time.Time

	mu         sync.Mutex
	last       time.Time // last activity
	lastResize time.Time
	target     int                  // the size last asked for, -1 if unknown
	pausedAt   time.Time            // when GKE accepted size 0; zero when not pausing
	wantUp     bool                 // a wake-up was asked for and GKE has not accepted it yet
	holds      map[string]time.Time // deploy holds: holder -> expiry
}

// New builds a Waker. cfg must have been validated.
func New(cfg Config, gcp, kube httpx.Doer, log *slog.Logger) *Waker {
	return &Waker{cfg: cfg, gcp: gcp, kube: kube, log: log, now: time.Now, last: time.Now(), target: -1, holds: map[string]time.Time{}}
}

// Hold keeps the pool up and holds off pauses for d (DefaultHold if 0, at
// most MaxHold) on behalf of holder. Holding again renews or shortens the
// holder's hold. It counts as activity, so it also starts a paused pool.
func (w *Waker) Hold(ctx context.Context, holder string, d time.Duration) time.Time {
	if d <= 0 {
		d = DefaultHold
	}
	d = min(d, MaxHold)
	w.mu.Lock()
	until := w.now().Add(d)
	_, renewed := w.holds[holder]
	w.holds[holder] = until
	w.mu.Unlock()
	if !renewed {
		w.log.InfoContext(ctx, "deploy hold taken: no pause until it ends", "holder", holder, "until", until.UTC().Format(time.RFC3339))
	}
	w.Activity(ctx)
	return until
}

// Release ends holder's hold. The idle period counts from now, so the pool
// is not paused the moment a long run ends.
func (w *Waker) Release(ctx context.Context, holder string) {
	w.mu.Lock()
	_, ok := w.holds[holder]
	delete(w.holds, holder)
	w.last = w.now()
	w.mu.Unlock()
	if ok {
		w.log.InfoContext(ctx, "deploy hold released", "holder", holder)
	}
}

// held drops expired holds and reports whether one is current. w.mu is held.
func (w *Waker) held(ctx context.Context) bool {
	now := w.now()
	for h, until := range w.holds {
		if !now.Before(until) {
			delete(w.holds, h)
			w.log.InfoContext(ctx, "deploy hold expired", "holder", h)
		}
	}
	return len(w.holds) > 0
}

// Activity records a request and starts the pool if it is paused.
func (w *Waker) Activity(ctx context.Context) {
	w.mu.Lock()
	w.last = w.now()
	w.mu.Unlock()
	n, err := w.Nodes(ctx)
	if err != nil {
		w.log.WarnContext(ctx, "count nodes", "error", err)
		return
	}
	w.mu.Lock()
	pausing := !w.pausedAt.IsZero()
	w.mu.Unlock()
	// Paused, or still draining towards a pause: ask for the full size. While
	// GKE finishes the earlier resize this is refused, and retried on the
	// next request.
	if n == 0 || pausing {
		w.mu.Lock()
		w.wantUp = true
		w.mu.Unlock()
		w.resize(ctx, w.cfg.Nodes, "a request arrived while paused")
	}
}

// Tick runs every minute. It finishes a pause under way, retries a wake-up
// GKE has not accepted yet, and pauses the pool after Idle without traffic.
func (w *Waker) Tick(ctx context.Context) {
	nodes, err := w.nodeNames(ctx)
	if err != nil {
		w.log.WarnContext(ctx, "count nodes", "error", err)
		return
	}
	w.mu.Lock()
	idle := w.now().Sub(w.last)
	held := w.held(ctx)
	pausedAt := w.pausedAt
	if len(nodes) == 0 {
		w.pausedAt = time.Time{}
	}
	// A deploy hold wants the pool up: start it if paused or pausing.
	if held && (len(nodes) == 0 || !pausedAt.IsZero()) {
		w.wantUp = true
	}
	wantUp := w.wantUp
	w.mu.Unlock()

	// A pause under way is finished even if traffic arrived since: GKE runs
	// one operation at a time, so the pool cannot start again until the
	// shrink is done, and a drain held by disruption budgets can take an hour.
	if !pausedAt.IsZero() && len(nodes) > 0 && w.now().Sub(pausedAt) >= w.cfg.ForceDrainAfter {
		w.forceDrain(ctx, nodes)
	}
	// A wake-up GKE refused (another operation was running) is retried here,
	// without waiting for the next request.
	if wantUp {
		w.resize(ctx, w.cfg.Nodes, "retrying a wake-up")
		return
	}
	if idle < w.cfg.Idle || len(nodes) == 0 || !pausedAt.IsZero() {
		return
	}
	if held {
		w.log.InfoContext(ctx, "pause held off by a deploy hold", "pool", w.cfg.Pool, "idle", idle.Round(time.Minute).String())
		return
	}
	// GKE runs one operation at a time: a pause started during another
	// (an upgrade, a resize by hand) would wait behind it, and the wake-up
	// behind both. Try again on a later tick.
	if busy, err := w.clusterBusy(ctx); err != nil || busy != "" {
		if err != nil {
			w.log.WarnContext(ctx, "pause waits: cannot read the cluster's state", "pool", w.cfg.Pool, "error", err)
		} else {
			w.log.InfoContext(ctx, "pause waits for a running cluster operation", "pool", w.cfg.Pool, "state", busy)
		}
		return
	}
	w.resize(ctx, 0, fmt.Sprintf("no traffic for %s", idle.Round(time.Minute)))
}

// clusterBusy reports the cluster or the pool in a state that means a GKE
// operation is running on it (e.g. "pool workload RECONCILING"), or "".
func (w *Waker) clusterBusy(ctx context.Context) (string, error) {
	u := fmt.Sprintf("%s/v1/projects/%s/locations/%s/clusters/%s", w.cfg.ContainerURL,
		url.PathEscape(w.cfg.Project), url.PathEscape(w.cfg.Location), url.PathEscape(w.cfg.Cluster))
	var c struct {
		Status    string `json:"status"`
		NodePools []struct {
			Name   string `json:"name"`
			Status string `json:"status"`
		} `json:"nodePools"`
	}
	if _, err := httpx.Do(ctx, w.gcp, httpx.Request{Method: http.MethodGet, URL: u}, &c); err != nil {
		return "", err
	}
	busy := func(s string) bool { return s == "PROVISIONING" || s == "RECONCILING" || s == "STOPPING" }
	if busy(c.Status) {
		return "cluster " + c.Status, nil
	}
	for _, p := range c.NodePools {
		if p.Name == w.cfg.Pool && busy(p.Status) {
			return "pool " + p.Name + " " + p.Status, nil
		}
	}
	return "", nil
}

// forceDrain deletes the pods still on the pool's nodes, except DaemonSet
// and static pods. Deleting, unlike evicting, is not held up by disruption
// budgets; the pods' controllers recreate them, Pending until the pool
// returns.
func (w *Waker) forceDrain(ctx context.Context, nodes []string) {
	deleted := 0
	for _, node := range nodes {
		q := url.Values{"fieldSelector": {"spec.nodeName=" + node}}
		var list struct {
			Items []struct {
				Metadata struct {
					Name            string            `json:"name"`
					Namespace       string            `json:"namespace"`
					Annotations     map[string]string `json:"annotations"`
					OwnerReferences []struct {
						Kind string `json:"kind"`
					} `json:"ownerReferences"`
				} `json:"metadata"`
			} `json:"items"`
		}
		if err := w.kubeJSON(ctx, http.MethodGet, "/api/v1/pods?"+q.Encode(), &list); err != nil {
			w.log.WarnContext(ctx, "list pods to drain", "node", node, "error", err)
			continue
		}
		for _, p := range list.Items {
			if _, static := p.Metadata.Annotations["kubernetes.io/config.mirror"]; static {
				continue
			}
			daemon := false
			for _, o := range p.Metadata.OwnerReferences {
				daemon = daemon || o.Kind == "DaemonSet"
			}
			if daemon {
				continue
			}
			path := "/api/v1/namespaces/" + url.PathEscape(p.Metadata.Namespace) + "/pods/" + url.PathEscape(p.Metadata.Name)
			if err := w.kubeJSON(ctx, http.MethodDelete, path, nil); err != nil {
				w.log.WarnContext(ctx, "delete pod to drain", "pod", p.Metadata.Namespace+"/"+p.Metadata.Name, "error", err)
				continue
			}
			deleted++
		}
	}
	if deleted > 0 {
		w.log.InfoContext(ctx, "drained pods that held up the pause", "pool", w.cfg.Pool, "pods", deleted)
	}
}

// resize asks GKE for size nodes, at most once per Debounce for the same size.
func (w *Waker) resize(ctx context.Context, size int, why string) {
	w.mu.Lock()
	if w.target == size && w.now().Sub(w.lastResize) < w.cfg.Debounce {
		w.mu.Unlock()
		return
	}
	w.target, w.lastResize = size, w.now()
	w.mu.Unlock()
	u := fmt.Sprintf("%s/v1/projects/%s/locations/%s/clusters/%s/nodePools/%s:setSize", w.cfg.ContainerURL,
		url.PathEscape(w.cfg.Project), url.PathEscape(w.cfg.Location), url.PathEscape(w.cfg.Cluster), url.PathEscape(w.cfg.Pool))
	_, err := httpx.Do(ctx, w.gcp, httpx.Request{Method: http.MethodPost, URL: u, Body: map[string]any{"nodeCount": size}}, nil)
	if err != nil {
		// Another operation on the cluster (often the previous resize) blocks
		// this one; the next request or tick tries again.
		w.mu.Lock()
		w.target = -1
		w.mu.Unlock()
		if strings.Contains(err.Error(), "incompatible operation") {
			// GKE runs one operation at a time; the earlier resize (draining
			// nodes) is still going. Not an error: try again later.
			w.log.InfoContext(ctx, "resize waits for a running cluster operation", "pool", w.cfg.Pool, "size", size)
			return
		}
		w.log.WarnContext(ctx, "resize node pool", "pool", w.cfg.Pool, "size", size, "error", err)
		return
	}
	w.mu.Lock()
	if size == 0 {
		w.pausedAt = w.now()
	} else {
		w.pausedAt, w.wantUp = time.Time{}, false
	}
	w.mu.Unlock()
	w.log.InfoContext(ctx, "resized node pool", "pool", w.cfg.Pool, "size", size, "why", why)
}

// Nodes counts the pool's nodes that Kubernetes knows about.
func (w *Waker) Nodes(ctx context.Context) (int, error) {
	names, err := w.nodeNames(ctx)
	return len(names), err
}

func (w *Waker) nodeNames(ctx context.Context) ([]string, error) {
	q := url.Values{"labelSelector": {"cloud.google.com/gke-nodepool=" + w.cfg.Pool}}
	var list struct {
		Items []struct {
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
		} `json:"items"`
	}
	if err := w.kubeJSON(ctx, http.MethodGet, "/api/v1/nodes?"+q.Encode(), &list); err != nil {
		return nil, fmt.Errorf("listing nodes: %w", err)
	}
	names := make([]string, 0, len(list.Items))
	for _, n := range list.Items {
		names = append(names, n.Metadata.Name)
	}
	return names, nil
}

// kubeJSON calls the Kubernetes API with the pod's service account token.
func (w *Waker) kubeJSON(ctx context.Context, method, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, w.cfg.KubeURL+path, nil)
	if err != nil {
		return err
	}
	if w.cfg.KubeToken != nil {
		tok, err := w.cfg.KubeToken()
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := w.kube.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		if resp.StatusCode == http.StatusNotFound && method == http.MethodDelete {
			return nil // already gone
		}
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// Handler serves the endpoints nginx calls:
//
//	/activity  every API request (a mirror): record it, start the pool if paused
//	/starting  an API request the server could not answer: start the pool if
//	           paused, and answer 503 with a message the web app shows
//	/healthz
func (w *Waker) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/activity", func(rw http.ResponseWriter, r *http.Request) {
		w.Activity(r.Context())
		rw.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/starting", func(rw http.ResponseWriter, r *http.Request) {
		w.Activity(r.Context())
		n, _ := w.Nodes(r.Context())
		msg := "Workbench is starting up. This takes about 3 to 5 minutes; this page will continue on its own."
		if n > 0 {
			msg = "Workbench is starting up and will be ready in a moment."
		}
		rw.Header().Set("Content-Type", "application/json")
		rw.Header().Set("Retry-After", "20")
		rw.Header().Set("X-Workbench-Starting", "1")
		rw.WriteHeader(http.StatusServiceUnavailable)
		_ = json.NewEncoder(rw).Encode(map[string]string{"code": "unavailable", "message": msg})
	})
	mux.HandleFunc("/healthz", func(rw http.ResponseWriter, _ *http.Request) { _, _ = rw.Write([]byte("ok\n")) })
	return mux
}

// HoldStatus is the waker's view, as GET /hold answers it.
type HoldStatus struct {
	Holds    map[string]time.Time `json:"holds"` // holder -> expiry
	Held     bool                 `json:"held"`
	Nodes    int                  `json:"nodes"`    // the pool's nodes Kubernetes knows about
	PoolSize int                  `json:"poolSize"` // nodes when running
	Pausing  bool                 `json:"pausing"`  // a shrink to 0 is under way
	WakingUp bool                 `json:"wakingUp"` // a wake-up GKE has not accepted yet
	IdleFor  string               `json:"idleFor"`
	Error    string               `json:"error,omitempty"`
}

// Status reports holds, the pool and the waker's state.
func (w *Waker) Status(ctx context.Context) HoldStatus {
	n, err := w.Nodes(ctx)
	w.mu.Lock()
	defer w.mu.Unlock()
	s := HoldStatus{Holds: map[string]time.Time{}, Held: w.held(ctx), Nodes: n, PoolSize: w.cfg.Nodes,
		Pausing: !w.pausedAt.IsZero(), WakingUp: w.wantUp, IdleFor: w.now().Sub(w.last).Round(time.Second).String()}
	for h, until := range w.holds {
		s.Holds[h] = until.UTC()
	}
	if err != nil {
		s.Error = err.Error()
	}
	return s
}

// HoldHandler serves deploy holds. It is for a separate listener on
// loopback (a port-forward from deploy/gcp/up.sh), never the Service:
//
//	GET    /hold                    the waker's view (HoldStatus)
//	POST   /hold?for=90m&holder=x   take or renew x's hold
//	DELETE /hold?holder=x           release x's hold
func (w *Waker) HoldHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/hold", func(rw http.ResponseWriter, r *http.Request) {
		holder := r.URL.Query().Get("holder")
		if holder == "" {
			holder = "unnamed"
		}
		if len(holder) > 100 {
			http.Error(rw, "holder is too long", http.StatusBadRequest)
			return
		}
		switch r.Method {
		case http.MethodGet:
		case http.MethodPost:
			var d time.Duration
			if f := r.URL.Query().Get("for"); f != "" {
				var err error
				if d, err = time.ParseDuration(f); err != nil || d <= 0 {
					http.Error(rw, "for: want a positive duration such as 90m", http.StatusBadRequest)
					return
				}
			}
			w.Hold(r.Context(), holder, d)
		case http.MethodDelete:
			w.Release(r.Context(), holder)
		default:
			http.Error(rw, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		rw.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(rw).Encode(w.Status(r.Context()))
	})
	return mux
}

// Run ticks every interval until ctx ends.
func (w *Waker) Run(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			w.Tick(ctx)
		}
	}
}
