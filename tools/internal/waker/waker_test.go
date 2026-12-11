package waker

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

type fake struct {
	mu      sync.Mutex
	nodes   int
	resizes []int
	fail    bool
	pods    []map[string]any // on every node
	deleted []string
	// The cluster's and the pool's status ("" is RUNNING); clusterErr fails
	// the cluster read.
	clusterStatus, poolStatus string
	clusterErr                bool
}

func (f *fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/nodes":
		if r.URL.Query().Get("labelSelector") != "cloud.google.com/gke-nodepool=workload" || r.Header.Get("Authorization") != "Bearer kube" {
			w.WriteHeader(400)
			return
		}
		items := make([]map[string]any, f.nodes)
		for i := range items {
			items[i] = map[string]any{"metadata": map[string]any{"name": "node-" + string(rune('a'+i))}}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"items": items})
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/pods":
		if !strings.HasPrefix(r.URL.Query().Get("fieldSelector"), "spec.nodeName=node-") {
			w.WriteHeader(400)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"items": f.pods})
	case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/api/v1/namespaces/"):
		f.deleted = append(f.deleted, r.URL.Path)
		_, _ = w.Write([]byte(`{}`))
	case r.Method == http.MethodGet && r.URL.Path == "/v1/projects/p/locations/us-central1-a/clusters/c":
		if f.clusterErr {
			w.WriteHeader(500)
			return
		}
		or := func(s string) string {
			if s == "" {
				return "RUNNING"
			}
			return s
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"status": or(f.clusterStatus), "nodePools": []map[string]any{
			{"name": "always-on", "status": "RUNNING"}, {"name": "workload", "status": or(f.poolStatus)}}})
	case r.Method == http.MethodPost && r.URL.Path == "/v1/projects/p/locations/us-central1-a/clusters/c/nodePools/workload:setSize":
		if f.fail {
			w.WriteHeader(400)
			_, _ = w.Write([]byte(`{"error":{"code":400,"status":"FAILED_PRECONDITION","message":"Cluster is running incompatible operation op-1."}}`))
			return
		}
		var body struct{ NodeCount int }
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.resizes = append(f.resizes, body.NodeCount)
		_, _ = w.Write([]byte(`{}`))
	default:
		w.WriteHeader(404)
	}
}

func setup(t *testing.T, nodes int) (*fake, *Waker, *time.Time) {
	f := &fake{nodes: nodes}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	cfg := Config{Project: "p", Location: "us-central1-a", Cluster: "c", Pool: "workload", Nodes: 2, Idle: time.Hour,
		ContainerURL: srv.URL, KubeURL: srv.URL, KubeToken: func() (string, error) { return "kube", nil }}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	w := New(cfg, srv.Client(), srv.Client(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	now := time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)
	w.now = func() time.Time { return now }
	w.last = now
	return f, w, &now
}

func TestPausesAfterAnIdleHourOnly(t *testing.T) {
	f, w, now := setup(t, 2)
	ctx := context.Background()
	*now = now.Add(59 * time.Minute)
	w.Tick(ctx)
	if len(f.resizes) != 0 {
		t.Fatalf("paused early: %v", f.resizes)
	}
	w.Activity(ctx) // traffic resets the clock
	*now = now.Add(59 * time.Minute)
	w.Tick(ctx)
	if len(f.resizes) != 0 {
		t.Fatalf("paused despite traffic: %v", f.resizes)
	}
	*now = now.Add(2 * time.Minute)
	w.Tick(ctx)
	w.Tick(ctx) // debounced
	if len(f.resizes) != 1 || f.resizes[0] != 0 {
		t.Fatalf("resizes %v", f.resizes)
	}
	f.nodes = 0
	*now = now.Add(10 * time.Minute)
	w.Tick(ctx) // already paused
	if len(f.resizes) != 1 {
		t.Fatalf("resized a paused pool: %v", f.resizes)
	}
}

func TestTrafficWakesAPausedPoolOnce(t *testing.T) {
	f, w, now := setup(t, 0)
	ctx := context.Background()
	w.Activity(ctx)
	w.Activity(ctx)
	*now = now.Add(time.Minute)
	w.Activity(ctx)
	if len(f.resizes) != 1 || f.resizes[0] != 2 {
		t.Fatalf("resizes %v", f.resizes)
	}
	*now = now.Add(3 * time.Minute) // still booting after the debounce: ask again
	w.Activity(ctx)
	if len(f.resizes) != 2 {
		t.Fatalf("resizes %v", f.resizes)
	}
}

func TestFailedResizeIsRetried(t *testing.T) {
	f, w, _ := setup(t, 0)
	f.fail = true
	w.Activity(context.Background())
	f.fail = false
	w.Activity(context.Background())
	if len(f.resizes) != 1 || f.resizes[0] != 2 {
		t.Fatalf("resizes %v", f.resizes)
	}
}

func TestStartingAnswers503AndWakes(t *testing.T) {
	f, w, _ := setup(t, 0)
	rec := httptest.NewRecorder()
	w.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/starting", nil))
	if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("X-Workbench-Starting") != "1" || !strings.Contains(rec.Body.String(), "3 to 5 minutes") {
		t.Fatalf("%d %v %s", rec.Code, rec.Header(), rec.Body)
	}
	if len(f.resizes) != 1 {
		t.Fatalf("resizes %v", f.resizes)
	}
	rec = httptest.NewRecorder()
	w.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/activity", nil))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("activity %d", rec.Code)
	}
}

func TestConfigValidate(t *testing.T) {
	for _, c := range []Config{{}, {Project: "p", Location: "l", Cluster: "c", Pool: "x", Nodes: 0, Idle: time.Hour},
		{Project: "p", Location: "l", Cluster: "c", Pool: "x", Nodes: 2, Idle: time.Second}} {
		if err := c.Validate(); err == nil {
			t.Errorf("%+v validated", c)
		}
	}
}

func pod(ns, name, owner string, mirror bool) map[string]any {
	md := map[string]any{"name": name, "namespace": ns}
	if owner != "" {
		md["ownerReferences"] = []map[string]any{{"kind": owner}}
	}
	if mirror {
		md["annotations"] = map[string]string{"kubernetes.io/config.mirror": "x"}
	}
	return map[string]any{"metadata": md}
}

func TestForceDrainsPodsThatHoldUpThePause(t *testing.T) {
	f, w, now := setup(t, 1)
	f.pods = []map[string]any{
		pod("ate-system", "ate-api-server-1", "ReplicaSet", false),
		pod("kube-system", "fluentbit-1", "DaemonSet", false),
		pod("kube-system", "kube-proxy-x", "", true),
	}
	ctx := context.Background()
	*now = now.Add(61 * time.Minute)
	w.Tick(ctx) // asks for 0
	if len(f.resizes) != 1 || f.resizes[0] != 0 {
		t.Fatalf("resizes %v", f.resizes)
	}
	*now = now.Add(time.Minute)
	w.Tick(ctx) // node still there, but give GKE its drain time
	if len(f.deleted) != 0 {
		t.Fatalf("drained too early: %v", f.deleted)
	}
	*now = now.Add(2 * time.Minute)
	w.Tick(ctx)
	if len(f.deleted) != 1 || f.deleted[0] != "/api/v1/namespaces/ate-system/pods/ate-api-server-1" {
		t.Fatalf("deleted %v", f.deleted)
	}
	if len(f.resizes) != 1 {
		t.Fatalf("asked for 0 again while draining: %v", f.resizes)
	}
	// Traffic while draining: the pool is asked back up, and with traffic
	// the waker no longer drains.
	f.deleted = nil
	w.Activity(ctx)
	if len(f.resizes) != 2 || f.resizes[1] != 2 {
		t.Fatalf("resizes %v", f.resizes)
	}
	*now = now.Add(5 * time.Minute)
	w.Tick(ctx)
	if len(f.deleted) != 0 {
		t.Fatalf("drained after traffic: %v", f.deleted)
	}
}

// Traffic that arrives while a pause is still draining must not leave the
// drain stuck (GKE cannot start the pool until the shrink ends), and the
// wake-up is retried without another request once GKE accepts it.
func TestTrafficDuringAStuckPauseFinishesItAndWakes(t *testing.T) {
	f, w, now := setup(t, 1)
	f.pods = []map[string]any{pod("ate-system", "ate-api-server-1", "ReplicaSet", false)}
	ctx := context.Background()
	*now = now.Add(61 * time.Minute)
	w.Tick(ctx) // the shrink to 0 starts
	if len(f.resizes) != 1 || f.resizes[0] != 0 {
		t.Fatalf("resizes %v", f.resizes)
	}
	// A request arrives; GKE refuses the scale-up while the shrink runs.
	f.fail = true
	*now = now.Add(20 * time.Second)
	w.Activity(ctx)
	*now = now.Add(3 * time.Minute)
	w.Tick(ctx)
	if len(f.deleted) != 1 {
		t.Fatalf("the stuck drain was not finished after traffic: %v", f.deleted)
	}
	// The shrink ends; the next tick starts the pool with no new request.
	f.fail, f.nodes = false, 0
	*now = now.Add(time.Minute)
	w.Tick(ctx)
	if len(f.resizes) != 2 || f.resizes[1] != 2 {
		t.Fatalf("the wake-up was not retried: %v", f.resizes)
	}
	// Nodes return; nothing is drained or shrunk while traffic is recent.
	f.nodes, f.deleted = 2, nil
	*now = now.Add(5 * time.Minute)
	w.Tick(ctx)
	if len(f.deleted) != 0 || len(f.resizes) != 2 {
		t.Fatalf("after waking: deleted %v resizes %v", f.deleted, f.resizes)
	}
}

// A deploy hold holds off the pause while current, is renewed by holding
// again, is capped, and expires by itself; idle time then counts from the
// last renewal.
func TestHoldHoldsOffPausesUntilItExpires(t *testing.T) {
	f, w, now := setup(t, 2)
	ctx := context.Background()
	w.Hold(ctx, "run-1", 90*time.Minute)
	*now = now.Add(61 * time.Minute)
	w.Tick(ctx)
	if len(f.resizes) != 0 {
		t.Fatalf("paused during a hold: %v", f.resizes)
	}
	w.Hold(ctx, "run-1", 90*time.Minute) // renewed
	*now = now.Add(89 * time.Minute)
	w.Tick(ctx)
	if len(f.resizes) != 0 || !w.Status(ctx).Held {
		t.Fatalf("paused during a renewed hold: %v", f.resizes)
	}
	*now = now.Add(2 * time.Minute) // the hold has expired; idle 91m
	w.Tick(ctx)
	if len(f.resizes) != 1 || f.resizes[0] != 0 {
		t.Fatalf("no pause after the hold expired: %v", f.resizes)
	}
	if s := w.Status(ctx); s.Held || len(s.Holds) != 0 {
		t.Fatalf("expired hold still listed: %+v", s)
	}
	if until := w.Hold(ctx, "run-2", 10*time.Hour); until != now.Add(MaxHold) {
		t.Fatalf("hold not capped: %v", until)
	}
	if until := w.Hold(ctx, "run-3", 0); until != now.Add(DefaultHold) {
		t.Fatalf("default hold: %v", until)
	}
}

// Releasing a hold restarts the idle period, and one holder's release
// leaves another's hold in place.
func TestReleaseEndsOnlyTheHoldersHold(t *testing.T) {
	f, w, now := setup(t, 2)
	ctx := context.Background()
	w.Hold(ctx, "run-1", 3*time.Hour)
	w.Hold(ctx, "run-2", 3*time.Hour)
	*now = now.Add(2 * time.Hour)
	w.Release(ctx, "run-1")
	w.Tick(ctx)
	if len(f.resizes) != 0 {
		t.Fatalf("paused while run-2 holds: %v", f.resizes)
	}
	*now = now.Add(30 * time.Minute)
	w.Release(ctx, "run-2")
	w.Release(ctx, "never-held") // harmless
	*now = now.Add(59 * time.Minute)
	w.Tick(ctx)
	if len(f.resizes) != 0 {
		t.Fatalf("paused before an idle hour after the release: %v", f.resizes)
	}
	*now = now.Add(2 * time.Minute)
	w.Tick(ctx)
	if len(f.resizes) != 1 || f.resizes[0] != 0 {
		t.Fatalf("resizes %v", f.resizes)
	}
}

// A hold starts a paused pool, retries a wake-up GKE refused while a pause
// was draining, and starts the pool again if it is paused by hand.
func TestHoldWakesThePool(t *testing.T) {
	f, w, now := setup(t, 0)
	ctx := context.Background()
	w.Hold(ctx, "run-1", time.Hour)
	if len(f.resizes) != 1 || f.resizes[0] != 2 {
		t.Fatalf("a hold did not start the paused pool: %v", f.resizes)
	}

	f, w, now = setup(t, 1)
	*now = now.Add(61 * time.Minute)
	w.Tick(ctx) // the shrink starts
	f.fail = true
	*now = now.Add(8 * time.Second)
	w.Hold(ctx, "run-1", 90*time.Minute) // refused while the shrink runs
	f.fail, f.nodes = false, 0
	*now = now.Add(time.Minute)
	w.Tick(ctx)
	if len(f.resizes) != 2 || f.resizes[1] != 2 {
		t.Fatalf("the held wake-up was not retried: %v", f.resizes)
	}

	f.nodes = 2
	*now = now.Add(5 * time.Minute)
	w.Tick(ctx)
	f.nodes = 0 // up.sh pause, by hand, during the hold
	*now = now.Add(5 * time.Minute)
	w.Tick(ctx)
	if len(f.resizes) != 3 || f.resizes[2] != 2 {
		t.Fatalf("a held pool paused by hand was not started: %v", f.resizes)
	}
}

// No pause starts while GKE runs an operation on the cluster or the pool,
// or while the cluster's state cannot be read.
func TestPauseWaitsForARunningClusterOperation(t *testing.T) {
	f, w, now := setup(t, 2)
	ctx := context.Background()
	*now = now.Add(61 * time.Minute)
	f.poolStatus = "RECONCILING"
	w.Tick(ctx)
	f.poolStatus, f.clusterStatus = "", "RECONCILING"
	w.Tick(ctx)
	f.clusterStatus, f.clusterErr = "", true
	w.Tick(ctx)
	if len(f.resizes) != 0 {
		t.Fatalf("paused during a cluster operation: %v", f.resizes)
	}
	f.clusterErr = false
	*now = now.Add(time.Minute)
	w.Tick(ctx)
	if len(f.resizes) != 1 || f.resizes[0] != 0 {
		t.Fatalf("resizes %v", f.resizes)
	}
}

func TestHoldHandler(t *testing.T) {
	f, w, _ := setup(t, 2)
	h := w.HoldHandler()
	do := func(method, target string) (int, HoldStatus) {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(method, target, nil))
		var s HoldStatus
		if rec.Code == http.StatusOK {
			if err := json.NewDecoder(rec.Body).Decode(&s); err != nil {
				t.Fatal(err)
			}
		}
		return rec.Code, s
	}
	if code, s := do(http.MethodPost, "/hold?for=90m&holder=gh-1"); code != 200 || !s.Held || s.Holds["gh-1"].IsZero() || s.Nodes != 2 || s.PoolSize != 2 {
		t.Fatalf("%d %+v", code, s)
	}
	for _, bad := range []string{"/hold?for=soon", "/hold?for=-1m", "/hold?holder=" + strings.Repeat("x", 101)} {
		if code, _ := do(http.MethodPost, bad); code != http.StatusBadRequest {
			t.Errorf("%s: %d", bad, code)
		}
	}
	if code, _ := do(http.MethodPut, "/hold"); code != http.StatusMethodNotAllowed {
		t.Errorf("PUT: %d", code)
	}
	if code, s := do(http.MethodGet, "/hold"); code != 200 || !s.Held {
		t.Fatalf("%d %+v", code, s)
	}
	if code, s := do(http.MethodDelete, "/hold?holder=gh-1"); code != 200 || s.Held {
		t.Fatalf("%d %+v", code, s)
	}
	// The public handler has no hold endpoint.
	rec := httptest.NewRecorder()
	w.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/hold?for=4h", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("hold reachable on the public listener: %d", rec.Code)
	}
	if len(f.resizes) != 0 {
		t.Fatalf("resizes %v", f.resizes)
	}
}
