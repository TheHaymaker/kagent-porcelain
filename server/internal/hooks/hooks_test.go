package hooks

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/lestrrat-go/jwx/jwa"
	"github.com/lestrrat-go/jwx/jwk"
	"github.com/lestrrat-go/jwx/jwt"

	"github.com/thehaymaker/kagent-porcelain/server/internal/approval"
	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/hitl"
	"github.com/thehaymaker/kagent-porcelain/server/internal/kagent"
	"github.com/thehaymaker/kagent-porcelain/server/internal/notify"
	"github.com/thehaymaker/kagent-porcelain/server/internal/policy"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
	"github.com/thehaymaker/kagent-porcelain/server/internal/testdb"
	"github.com/thehaymaker/kagent-porcelain/server/internal/usage"
)

type k struct{}

func (k) Session(_ context.Context, _, id string) (kagent.SessionInfo, error) {
	return kagent.SessionInfo{ID: id, Agent: "workbench/builder", Creator: "alice"}, nil
}
func (k) Task(_ context.Context, _, _, id string) (kagent.Task, error) {
	return kagent.Task{ID: id, ContextID: "ctx", State: hitl.StateCompleted}, nil
}
func (k) PausedTasks(context.Context, string, string, string) ([]kagent.Task, error) { return nil, nil }
func (k) Send(context.Context, string, string, string, hitl.Message) error           { return nil }
func (k) Watch(context.Context, string, string, string, string) error                { return nil }

type n struct{ got []notify.Notice }

func (x *n) Notify(_ context.Context, _ []string, no notify.Notice) { x.got = append(x.got, no) }

type observed struct{ got []string }

func (o *observed) ObserveSession(_ context.Context, session, task string) error {
	o.got = append(o.got, session+"/"+task)
	return nil
}

const callback = "http://workbench-hooks.workbench.svc:8090/hooks/a2a"

func TestPush(t *testing.T) {
	s := testdb.New(t)
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	key, _ := jwk.New(priv)
	_ = key.Set(jwk.KeyIDKey, "k")
	pk, _ := jwk.New(pub)
	_ = pk.Set(jwk.KeyIDKey, "k")
	_ = pk.Set(jwk.AlgorithmKey, jwa.EdDSA)
	set := jwk.NewSet()
	set.Add(pk)
	notes := &n{}
	work := &observed{}
	h := &Handler{Work: work,
		Approvals: &approval.Service{Store: s, Policy: policy.Default("a"), Kagent: k{}, Audit: &audit.Memory{}, Notify: notes},
		PushKeys:  func(context.Context) (jwk.Set, error) { return set, nil }, PushIssuer: "https://kagent.example", PushURL: callback,
	}
	sign := func(aud, task string) string {
		tok := jwt.New()
		_ = tok.Set(jwt.IssuerKey, "https://kagent.example")
		_ = tok.Set(jwt.AudienceKey, aud)
		_ = tok.Set(jwt.IssuedAtKey, time.Now())
		_ = tok.Set(jwt.ExpirationKey, time.Now().Add(5*time.Minute))
		_ = tok.Set("taskId", task)
		b, _ := jwt.Sign(tok, jwa.EdDSA, key)
		return string(b)
	}
	body := []byte(`{"statusUpdate":{"taskId":"t1","contextId":"ctx","status":{"state":"TASK_STATE_COMPLETED"}}}`)
	post := func(token string) int {
		req := httptest.NewRequest(http.MethodPost, PushPath, bytes.NewReader(body))
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		rec := httptest.NewRecorder()
		h.ServeMux().ServeHTTP(rec, req)
		return rec.Code
	}
	if c := post(""); c != http.StatusUnauthorized {
		t.Fatalf("unsigned: %d", c)
	}
	if c := post(sign("http://elsewhere/hooks/a2a", "t1")); c != http.StatusUnauthorized {
		t.Fatalf("wrong audience: %d", c)
	}
	if c := post(sign(callback, "t2")); c != http.StatusUnauthorized {
		t.Fatalf("token for another task: %d", c)
	}
	if c := post(sign(callback, "t1")); c != http.StatusNoContent {
		t.Fatalf("valid: %d", c)
	}
	if len(notes.got) != 1 || notes.got[0].Kind != notify.TaskFinished {
		t.Fatalf("finished task must notify: %+v", notes.got)
	}
	if len(work.got) != 1 || work.got[0] != "ctx/t1" {
		t.Fatalf("only the verified push reaches the work ledger: %v", work.got)
	}
}

func TestUsage(t *testing.T) {
	s := testdb.New(t)
	ctx := context.Background()
	_ = s.WatchSession(ctx, store.WatchedSession{SessionID: "ctx", Agent: "a", RequesterID: "alice"})
	h := &Handler{Approvals: &approval.Service{Store: s}, Meter: &usage.Meter{Store: s}, UsageSecret: []byte("secret")}
	body := []byte(`[{"sessionId":"ctx","model":"claude","inputTokens":10,"outputTokens":5,"costMicros":2500,"requestId":"r1","crewId":"crew_x"}]`)
	req := httptest.NewRequest(http.MethodPost, UsagePath, bytes.NewReader(body))
	req.Header.Set(UsageSignatureHeader, notify.Sign([]byte("wrong"), body))
	rec := httptest.NewRecorder()
	h.ServeMux().ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatal("bad signature")
	}
	req = httptest.NewRequest(http.MethodPost, UsagePath, bytes.NewReader(body))
	req.Header.Set(UsageSignatureHeader, notify.Sign([]byte("secret"), body))
	rec = httptest.NewRecorder()
	h.ServeMux().ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	spent, _ := s.SpentMicros(ctx, []string{"alice"}, time.Now().Add(-time.Hour))
	if spent != 2500 {
		t.Fatalf("usage must be attributed to the session's requester: %d", spent)
	}
	if crew, _ := s.CrewSpentMicros(ctx, "crew_x", time.Now().Add(-time.Hour)); crew != 2500 {
		t.Fatalf("usage made with a crew's key counts against the crew: %d", crew)
	}
}

// One report the meter can never accept (a key that names no person or crew,
// such as Workbench's own lessons key) must not take the rest of its batch
// with it: the reporter drops a refused batch whole.
func TestUsageBatchSkipsUnattributable(t *testing.T) {
	s := testdb.New(t)
	ctx := context.Background()
	_ = s.WatchSession(ctx, store.WatchedSession{SessionID: "build", Agent: "a", RequesterID: "alice"})
	app, err := s.CreateApp(ctx, store.App{Name: "gift-list", OwnerID: "alice", SessionID: "build"})
	if err != nil {
		t.Fatal(err)
	}
	h := &Handler{Approvals: &approval.Service{Store: s}, Meter: &usage.Meter{Store: s}, UsageSecret: []byte("secret")}
	post := func(body string) int {
		req := httptest.NewRequest(http.MethodPost, UsagePath, strings.NewReader(body))
		req.Header.Set(UsageSignatureHeader, notify.Sign([]byte("secret"), []byte(body)))
		rec := httptest.NewRecorder()
		h.ServeMux().ServeHTTP(rec, req)
		return rec.Code
	}
	if c := post(`[{"model":"embed","costMicros":10,"requestId":"lessons-1"},` +
		`{"sessionId":"build","model":"m","costMicros":3000,"requestId":"build-1"}]`); c != http.StatusNoContent {
		t.Fatalf("a batch with one unattributable report: %d", c)
	}
	if spent, _ := s.SpentMicros(ctx, []string{"alice"}, time.Now().Add(-time.Hour)); spent != 3000 {
		t.Fatalf("the attributable report must be recorded: %d", spent)
	}
	byApp, _ := s.AppSpentMicros(ctx, []string{app.ID}, time.Now().Add(-time.Hour))
	if byApp[app.ID] != 3000 {
		t.Fatalf("usage in an app's build conversation is the app's: %v", byApp)
	}
	if c := post(`[{"model":"embed","costMicros":10,"requestId":"lessons-2","keyAlias":"stray"}]`); c != http.StatusBadRequest {
		t.Fatalf("a batch with nothing attributable is refused: %d", c)
	}
	// Workbench's own gateway keys (lessons, the platform agents) name
	// Workbench itself as the person (up.sh gateway sets person_id), so
	// their calls are metered too.
	if c := post(`[{"personId":"workbench-system","model":"embed","costMicros":10,"requestId":"lessons-3","keyAlias":"workbench:lessons"}]`); c != http.StatusNoContent {
		t.Fatalf("Workbench's own usage: %d", c)
	}
	if spent, _ := s.SpentMicros(ctx, []string{"workbench-system"}, time.Now().Add(-time.Hour)); spent != 10 {
		t.Fatalf("Workbench's own usage is recorded: %d", spent)
	}
}

// The gateway's Python reporter (agents/model-gateway/workbench_usage.py)
// signs this vector in its own tests; the handler must accept it as sent.
func TestUsageSignedByTheGatewayReporter(t *testing.T) {
	raw, err := os.ReadFile("../../../agents/model-gateway/testdata/usage-signature-vector.json")
	if err != nil {
		t.Fatal(err)
	}
	var vec struct{ Secret, Body, Signature string }
	if err := json.Unmarshal(raw, &vec); err != nil {
		t.Fatal(err)
	}
	if got := notify.Sign([]byte(vec.Secret), []byte(vec.Body)); got != vec.Signature {
		t.Fatalf("Go and Python sign differently: %s vs %s", got, vec.Signature)
	}
	s := testdb.New(t)
	ctx := context.Background()
	h := &Handler{Approvals: &approval.Service{Store: s}, Meter: &usage.Meter{Store: s}, UsageSecret: []byte(vec.Secret)}
	post := func(sig string) int {
		req := httptest.NewRequest(http.MethodPost, UsagePath, bytes.NewReader([]byte(vec.Body)))
		req.Header.Set(UsageSignatureHeader, sig)
		rec := httptest.NewRecorder()
		h.ServeMux().ServeHTTP(rec, req)
		return rec.Code
	}
	if c := post(vec.Signature[:len(vec.Signature)-1] + "0"); c != http.StatusUnauthorized {
		t.Fatalf("altered signature: %d", c)
	}
	if c := post(vec.Signature); c != http.StatusNoContent {
		t.Fatalf("vector refused: %d", c)
	}
	if c := post(vec.Signature); c != http.StatusNoContent {
		t.Fatalf("a retried batch is accepted and not counted twice: %d", c)
	}
	since := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	if spent, _ := s.SpentMicros(ctx, []string{"alice"}, since); spent != 27150 {
		t.Fatalf("the person's call: %d", spent)
	}
	var crew, bot string
	var cost int64
	if err := s.Pool().QueryRow(ctx, `SELECT crew_id, bot_id, sum(cost_micros) FROM usage_record WHERE crew_id <> '' GROUP BY 1, 2`).Scan(&crew, &bot, &cost); err != nil {
		t.Fatal(err)
	}
	if crew != "crew_payments" || bot != "bot_reviewer" || cost != 925 {
		t.Fatalf("the bot's call is the crew's: %s %s %d", crew, bot, cost)
	}
}

type mounted struct{ hit bool }

func (m *mounted) Mount(mux *http.ServeMux) {
	mux.HandleFunc("POST /hooks/ingest/test", func(w http.ResponseWriter, _ *http.Request) { m.hit = true; w.WriteHeader(http.StatusAccepted) })
}

func TestIngestRoutesAreMounted(t *testing.T) {
	m := &mounted{}
	h := &Handler{Ingest: m}
	rec := httptest.NewRecorder()
	h.ServeMux().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/hooks/ingest/test", nil))
	if rec.Code != http.StatusAccepted || !m.hit {
		t.Fatalf("ingest route: %d", rec.Code)
	}
}

// A usage row keeps the surface the reporter names, if it is one Workbench
// knows; a bot's call without one is "bot" (P0.12).
func TestUsageSurface(t *testing.T) {
	s := testdb.New(t)
	ctx := context.Background()
	h := &Handler{Approvals: &approval.Service{Store: s}, Meter: &usage.Meter{Store: s}, UsageSecret: []byte("secret")}
	body := []byte(`[{"personId":"alice","sessionId":"s1","model":"m","costMicros":1,"requestId":"r1","surface":"mcp"},
		{"personId":"alice","sessionId":"s2","model":"m","costMicros":1,"requestId":"r2","surface":"<script>"},
		{"crewId":"crew_x","botId":"bot_1","sessionId":"s3","model":"m","costMicros":1,"requestId":"r3"}]`)
	req := httptest.NewRequest(http.MethodPost, UsagePath, bytes.NewReader(body))
	req.Header.Set(UsageSignatureHeader, notify.Sign([]byte("secret"), body))
	rec := httptest.NewRecorder()
	h.ServeMux().ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	got := map[string]string{}
	for _, who := range []struct{ crew, person string }{{"", "alice"}, {"crew_x", ""}} {
		rows, err := s.UsageSessions(ctx, who.crew, who.person, time.Now().Add(-time.Hour), 10)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rows {
			got[r.SessionID] = r.Surface
		}
	}
	if got["s1"] != "mcp" || got["s2"] != "" || got["s3"] != "bot" {
		t.Fatalf("%v", got)
	}
}
