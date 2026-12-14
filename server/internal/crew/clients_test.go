package crew

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

func TestKubeProvisioning(t *testing.T) {
	ctx := context.Background()
	cl := fake.NewClientBuilder().Build()
	model := &GatewayModel{Name: "workbench-gemini", BaseURL: "http://model-gateway.workbench-system.svc.cluster.local:4000/v1", Model: "gemini-2.5-flash"}
	p := &Provisioner{Kube: Kube{Client: cl}, IAM: &FakeIAM{Project: "p"}, Keys: &FakeKeys{}, Project: "p", Model: model}
	c := store.Crew{ID: "crew_1", Slug: "payments", Name: "Payments", Namespace: "crew-payments"}
	// A ModelConfig of the same name that called Vertex AI directly, as
	// crews set up by hand before phase 0 had.
	direct := &unstructured.Unstructured{Object: map[string]any{"spec": map[string]any{"provider": "Gemini", "model": "gemini-2.5-flash",
		"apiKeySecret": "workbench-gemini", "apiKeySecretKey": "GOOGLE_API_KEY", "gemini": map[string]any{"baseUrl": "https://aiplatform.googleapis.com"}}}}
	direct.SetGroupVersionKind(ModelConfigGVK)
	direct.SetNamespace("crew-payments")
	direct.SetName("workbench-gemini")
	direct.SetLabels(map[string]string{"team": "payments"})
	if err := cl.Create(ctx, direct); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := p.Provision(ctx, c, KeyBudget{Capped: true, MonthlyCents: 5000}); err != nil {
			t.Fatal(err)
		}
	}
	ns := &corev1.Namespace{}
	if err := cl.Get(ctx, client.ObjectKey{Name: "crew-payments"}, ns); err != nil || ns.Labels["workbench.dev/crew-id"] != "crew_1" {
		t.Fatalf("%v %+v", err, ns.Labels)
	}
	sa := &corev1.ServiceAccount{}
	if err := cl.Get(ctx, client.ObjectKey{Namespace: "crew-payments", Name: "crew"}, sa); err != nil ||
		sa.Annotations[WorkloadIdentityAnnotation] != "crew-payments@p.iam.gserviceaccount.com" {
		t.Fatalf("%v %+v", err, sa.Annotations)
	}
	sec := &corev1.Secret{}
	if err := cl.Get(ctx, client.ObjectKey{Namespace: "crew-payments", Name: KeySecret}, sec); err != nil || !strings.HasPrefix(string(sec.Data[KeySecretField]), "sk-fake-") {
		t.Fatalf("%v", err)
	}
	if p.Keys.(*FakeKeys).Issued != 1 {
		t.Fatal("a second run must not issue another key")
	}
	if b, _ := p.Keys.(*FakeKeys).Budget("crew-payments"); b != (KeyBudget{Capped: true, MonthlyCents: 5000}) {
		t.Fatalf("key budget %+v", b)
	}
	mc := &unstructured.Unstructured{}
	mc.SetGroupVersionKind(ModelConfigGVK)
	if err := cl.Get(ctx, client.ObjectKey{Namespace: "crew-payments", Name: "workbench-gemini"}, mc); err != nil {
		t.Fatal(err)
	}
	spec, _, _ := unstructured.NestedMap(mc.Object, "spec")
	base, _, _ := unstructured.NestedString(spec, "openAI", "baseUrl")
	if spec["provider"] != "OpenAI" || spec["apiKeySecret"] != KeySecret || spec["apiKeySecretKey"] != KeySecretField ||
		base != model.BaseURL || spec["gemini"] != nil {
		t.Fatalf("the crew's ModelConfig must call the gateway with the crew's key: %+v", spec)
	}
	if l := mc.GetLabels(); l["workbench.dev/metering"] != "gateway" || l["team"] != "payments" {
		t.Fatalf("labels %+v", l)
	}
	if len(p.Plan(c)) != 6 {
		t.Fatal(p.Plan(c))
	}

	// The gateway lost its keys (its database was replaced): the next sync
	// issues a new one into the same secret.
	p.Keys.(*FakeKeys).Forget()
	if _, err := p.SyncGateway(ctx, c, KeyBudget{}); err != nil {
		t.Fatal(err)
	}
	if b, ok := p.Keys.(*FakeKeys).Budget("crew-payments"); !ok || b.Capped {
		t.Fatalf("reissued key %+v %v", b, ok)
	}
	if err := cl.Get(ctx, client.ObjectKey{Namespace: "crew-payments", Name: KeySecret}, sec); err != nil ||
		string(sec.Data[KeySecretField]) != p.Keys.(*FakeKeys).Live["crew-payments"] {
		t.Fatal("the secret must hold the reissued key")
	}

	// An archived crew gets nothing new.
	p.Keys.(*FakeKeys).Forget()
	gone := store.Crew{ID: "crew_2", Slug: "gone", Name: "Gone", Namespace: "crew-gone", Archived: true}
	if steps, err := p.SyncGateway(ctx, gone, KeyBudget{Capped: true}); err != nil || len(steps) != 0 || p.Keys.(*FakeKeys).Issued != 2 {
		t.Fatal(steps, err)
	}
}

func TestGCPIAM(t *testing.T) {
	var mu sync.Mutex
	var calls []string
	var setBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		calls = append(calls, r.URL.Path)
		switch {
		case strings.HasSuffix(r.URL.Path, "/serviceAccounts"):
			w.WriteHeader(http.StatusConflict) // already exists
		case strings.HasSuffix(r.URL.Path, ":getIamPolicy"):
			_, _ = w.Write([]byte(`{"etag":"abc","bindings":[{"role":"roles/viewer","members":["user:x"]}]}`))
		case strings.HasSuffix(r.URL.Path, ":setIamPolicy"):
			_ = json.NewDecoder(r.Body).Decode(&setBody)
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()
	g := GCPIAM{Client: srv.Client(), Project: "p", BaseURL: srv.URL}
	email, err := g.EnsureServiceAccount(context.Background(), "crew-payments", "Payments")
	if err != nil || email != "crew-payments@p.iam.gserviceaccount.com" {
		t.Fatal(email, err)
	}
	if err := g.AllowWorkloadIdentity(context.Background(), email, "crew-payments", "crew"); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(setBody)
	if !strings.Contains(string(b), `"etag":"abc"`) || !strings.Contains(string(b), "serviceAccount:p.svc.id.goog[crew-payments/crew]") ||
		!strings.Contains(string(b), "user:x") {
		t.Fatalf("set policy keeps existing bindings and the etag: %s", b)
	}
}

func TestLiteLLM(t *testing.T) {
	var paths []string
	var bodies []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		if r.Header.Get("Authorization") != "Bearer master" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		bodies = append(bodies, body)
		switch r.URL.Path {
		case "/key/delete":
			w.WriteHeader(http.StatusNotFound)
		case "/key/update":
			if body["key"] != "sk-123" {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_, _ = w.Write([]byte(`{}`))
		default:
			meta, _ := body["metadata"].(map[string]any)
			if body["key_alias"] != "crew-payments" || meta["crew_id"] != "crew_1" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			_, _ = w.Write([]byte(`{"key":"sk-123"}`))
		}
	}))
	defer srv.Close()
	ctx := context.Background()
	l := LiteLLM{Client: srv.Client(), URL: srv.URL, MasterKey: "master"}
	key, err := l.CreateKey(ctx, "crew-payments", map[string]string{"crew_id": "crew_1"}, KeyBudget{Capped: true, MonthlyCents: 2550})
	if err != nil || key != "sk-123" || strings.Join(paths, ",") != "/key/delete,/key/generate" {
		t.Fatal(key, err, paths)
	}
	if gen := bodies[1]; gen["max_budget"] != 25.5 || gen["budget_duration"] != "1mo" {
		t.Fatalf("generate carries the budget in dollars, reset monthly: %v", gen)
	}
	if err := l.SetBudget(ctx, "sk-123", KeyBudget{}); err != nil {
		t.Fatal(err)
	}
	if upd := bodies[2]; upd["max_budget"] != nil || upd["budget_duration"] != "1mo" {
		t.Fatalf("no budget is max_budget null: %v", upd)
	}
	if v, ok := bodies[2]["max_budget"]; !ok || v != nil {
		t.Fatal("max_budget must be sent as null to remove a cap")
	}
	if err := l.SetBudget(ctx, "sk-unknown", KeyBudget{Capped: true}); !errors.Is(err, ErrUnknownKey) {
		t.Fatal(err)
	}
	l.MasterKey = "wrong"
	if _, err := l.CreateKey(ctx, "crew-payments", nil, KeyBudget{}); err == nil {
		t.Fatal("unauthorized must fail")
	}
	if err := l.SetBudget(ctx, "sk-123", KeyBudget{}); err == nil || errors.Is(err, ErrUnknownKey) {
		t.Fatal("unauthorized is not an unknown key", err)
	}
}

// ChatModels lists the gateway's chat models once a minute, with the
// master key, leaving out models a bot cannot converse with.
func TestLiteLLMChatModels(t *testing.T) {
	var calls int
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		mu.Unlock()
		if r.Method != http.MethodGet || r.URL.Path != "/model/info" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "Bearer master" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"data":[
			{"model_name":"gemini-2.5-pro","model_info":{"mode":"chat"}},
			{"model_name":"claude-sonnet","model_info":{"mode":"chat"}},
			{"model_name":"gemini-2.5-pro","model_info":{"mode":"chat"}},
			{"model_name":"text-embedding-005","model_info":{"mode":"embedding"}},
			{"model_name":"imagen","model_info":{"mode":"image_generation"}},
			{"model_name":"whisper","model_info":{"mode":"audio_transcription"}},
			{"model_name":"tts","model_info":{"mode":"audio_speech"}},
			{"model_name":"ranker","model_info":{"mode":"rerank"}},
			{"model_name":"gpt-oss-120b","model_info":{"mode":"completion"}},
			{"model_name":"llama","model_info":{}}
		]}`))
	}))
	defer srv.Close()
	ctx := context.Background()
	l := NewLiteLLM(srv.Client(), srv.URL+"/", "master")
	now := time.Unix(1000, 0)
	l.models.now = func() time.Time { return now }
	want := "claude-sonnet,gemini-2.5-pro,gpt-oss-120b,llama"
	got, err := l.ChatModels(ctx)
	if err != nil || strings.Join(got, ",") != want {
		t.Fatal(got, err)
	}
	now = now.Add(30 * time.Second)
	if got, err = l.ChatModels(ctx); err != nil || strings.Join(got, ",") != want || calls != 1 {
		t.Fatalf("within a minute the list is cached: %v %v, %d calls", got, err, calls)
	}
	now = now.Add(31 * time.Second)
	if _, err = l.ChatModels(ctx); err != nil || calls != 2 {
		t.Fatalf("after a minute the gateway is read again: %v, %d calls", err, calls)
	}

	bad := NewLiteLLM(srv.Client(), srv.URL, "wrong")
	if _, err := bad.ChatModels(ctx); err == nil || strings.Contains(err.Error(), "wrong") {
		t.Fatalf("a refused key is an error that does not name the key: %v", err)
	}
	if ModelFamily("gemini-2.5-pro") != "gemini" || ModelFamily("Claude-Sonnet") != "claude" || ModelFamily("gpt-oss-120b") != "gpt-oss" ||
		ModelFamily("llama") != "other" {
		t.Fatal("families")
	}
}

// The bot service's calls (P1.29): a ConfigMap is created, then updated
// only where it differs with other labels kept, and an Agent is deleted,
// a second time without error.
func TestKubeConfigMapsAndDeletes(t *testing.T) {
	ctx := context.Background()
	k := Kube{Client: fake.NewClientBuilder().Build()}
	if err := k.EnsureConfigMap(ctx, "crew-a", "prompts", map[string]string{"a.md": "one"}, map[string]string{"app.kubernetes.io/part-of": "workbench"}); err != nil {
		t.Fatal(err)
	}
	cm := &corev1.ConfigMap{}
	if err := k.Client.Get(ctx, client.ObjectKey{Namespace: "crew-a", Name: "prompts"}, cm); err != nil {
		t.Fatal(err)
	}
	cm.Labels["team"] = "a"
	if err := k.Client.Update(ctx, cm); err != nil {
		t.Fatal(err)
	}
	if err := k.EnsureConfigMap(ctx, "crew-a", "prompts", map[string]string{"a.md": "two"}, map[string]string{"app.kubernetes.io/part-of": "workbench"}); err != nil {
		t.Fatal(err)
	}
	data, labels, found, err := k.GetConfigMap(ctx, "crew-a", "prompts")
	if err != nil || !found || data["a.md"] != "two" || labels["team"] != "a" || labels["app.kubernetes.io/part-of"] != "workbench" {
		t.Fatalf("%v %v %v %v", data, labels, found, err)
	}
	if _, _, found, err := k.GetConfigMap(ctx, "crew-a", "none"); found || err != nil {
		t.Fatalf("%v %v", found, err)
	}

	agent := schema.GroupVersionKind{Group: "api.kagent.dev", Version: "v1alpha3", Kind: "Agent"}
	if err := k.EnsureObject(ctx, agent, "crew-a", "triage", map[string]any{"harnessRef": map[string]any{"name": "kagent-default"}}, nil); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := k.DeleteObject(ctx, agent, "crew-a", "triage"); err != nil {
			t.Fatal(err)
		}
	}
	if _, found, err := k.GetObject(ctx, agent, "crew-a", "triage"); found || err != nil {
		t.Fatalf("%v %v", found, err)
	}
}

func TestModelConfigName(t *testing.T) {
	for in, want := range map[string]string{
		"claude-x":              "workbench-model-claude-x",
		"vertex_ai/Gemini 3":    "workbench-model-vertex-ai-gemini-3",
		strings.Repeat("a", 80): "",
	} {
		got := ModelConfigName(in)
		if want != "" && got != want {
			t.Errorf("%q: %q", in, got)
		}
		if len(got) > 63 {
			t.Errorf("%q: %d characters", in, len(got))
		}
	}
}
