package crew

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

func TestKubeProvisioning(t *testing.T) {
	ctx := context.Background()
	cl := fake.NewClientBuilder().Build()
	p := &Provisioner{Kube: Kube{Client: cl}, IAM: &FakeIAM{Project: "p"}, Keys: &FakeKeys{}, Project: "p"}
	c := store.Crew{ID: "crew_1", Slug: "payments", Name: "Payments", Namespace: "crew-payments"}
	for range 2 {
		if _, err := p.Provision(ctx, c); err != nil {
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
	if len(p.Plan(c)) != 5 {
		t.Fatal(p.Plan(c))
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
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		if r.Header.Get("Authorization") != "Bearer master" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.URL.Path == "/key/delete" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var body struct {
			Alias    string            `json:"key_alias"`
			Metadata map[string]string `json:"metadata"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body.Alias != "crew-payments" || body.Metadata["crew_id"] != "crew_1" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_, _ = w.Write([]byte(`{"key":"sk-123"}`))
	}))
	defer srv.Close()
	l := LiteLLM{Client: srv.Client(), URL: srv.URL, MasterKey: "master"}
	key, err := l.CreateKey(context.Background(), "crew-payments", map[string]string{"crew_id": "crew_1"})
	if err != nil || key != "sk-123" || strings.Join(paths, ",") != "/key/delete,/key/generate" {
		t.Fatal(key, err, paths)
	}
	l.MasterKey = "wrong"
	if _, err := l.CreateKey(context.Background(), "crew-payments", nil); err == nil {
		t.Fatal("unauthorized must fail")
	}
}
