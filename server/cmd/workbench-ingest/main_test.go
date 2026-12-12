package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thehaymaker/kagent-porcelain/server/internal/ingest"
)

func writeConfig(t *testing.T, dir, body string) string {
	t.Helper()
	p := filepath.Join(dir, "workbench.yaml")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLoadIngestNeedsPubSub(t *testing.T) {
	dir := t.TempDir()
	if _, err := loadIngest(writeConfig(t, dir, "publicUrl: x\n")); err == nil {
		t.Fatal("no ingest section: want an error")
	}
	if _, err := loadIngest(writeConfig(t, dir, "ingest:\n  queue: memory\n")); err == nil {
		t.Fatal("memory queue: want an error")
	}
	ic, err := loadIngest(writeConfig(t, dir, `
publicUrl: https://example.com
identity: {issuers: []}
ingest:
  queue: pubsub
  pubsub: {project: p, topic: t, subscription: s}
`))
	if err != nil || ic.PubSub.Topic != "t" {
		t.Fatalf("got %+v, %v", ic, err)
	}
}

type recordPub struct{ n int }

func (r *recordPub) Publish(context.Context, ingest.WorkItem) error { r.n++; return nil }

type failWaker struct{ calls int }

func (f *failWaker) Wake(context.Context) error { f.calls++; return errors.New("down") }

func TestReceiversPublishAndWake(t *testing.T) {
	dir := t.TempDir()
	tok := filepath.Join(dir, "gitlab-token")
	if err := os.WriteFile(tok, []byte("s3cret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ic := &ingest.Config{Queue: "pubsub"}
	ic.GitLab = &struct {
		TokenFile string `json:"tokenFile"`
	}{TokenFile: tok}
	pub, wk := &recordPub{}, &failWaker{}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	r, err := receivers(ic, wakingPublisher{Publisher: pub, Waker: wk, Log: log}, log)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	r.Mount(mux)
	body := `{"object_kind":"pipeline","object_attributes":{"id":7,"status":"failed","ref":"main"},"project":{"id":1,"path_with_namespace":"g/p","web_url":"https://gitlab.example.com/g/p"}}`
	req := httptest.NewRequest(http.MethodPost, ingest.GitLabPath, strings.NewReader(body))
	req.Header.Set("X-Gitlab-Token", "s3cret")
	req.Header.Set("X-Gitlab-Event", "Pipeline Hook")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted || pub.n != 1 || wk.calls != 1 {
		t.Fatalf("status %d, published %d, woke %d: %s", rec.Code, pub.n, wk.calls, rec.Body)
	}

	// The hooks listener's other paths are not served here.
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/hooks/usage", strings.NewReader("{}")))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("/hooks/usage: status %d, want 404", rec.Code)
	}
}

func TestMissingSecretFails(t *testing.T) {
	ic, err := loadIngest(writeConfig(t, t.TempDir(), `
ingest:
  queue: pubsub
  pubsub: {project: p, topic: t, subscription: s}
  jira: {secretFile: /nonexistent/jira-secret}
`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := receivers(ic, &recordPub{}, slog.Default()); err == nil {
		t.Fatal("want an error for a missing secret file")
	}
}

// An integration's address is served from the integration key alone, with
// the secret the server derives, and the item names the integration.
func TestIntegrationAddresses(t *testing.T) {
	dir := t.TempDir()
	keyFile := filepath.Join(dir, "integration-key")
	key := "0123456789abcdef0123456789abcdef0123456789abcdef"
	if err := os.WriteFile(keyFile, []byte(key+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ic := &ingest.Config{Queue: "pubsub", IntegrationKeyFile: keyFile}
	var got []ingest.WorkItem
	pub := publishFunc(func(_ context.Context, w ingest.WorkItem) error { got = append(got, w); return nil })
	r, err := receivers(ic, pub, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	r.Mount(mux)
	body := `{"object_kind":"pipeline","object_attributes":{"id":7,"status":"failed","ref":"main"},"project":{"id":1,"path_with_namespace":"g/p"}}`
	hk := ingest.HookKey("int_abc", 3)
	for token, want := range map[string]int{"nope": http.StatusUnauthorized, ingest.HookSecret([]byte(key), "gitlab", hk): http.StatusAccepted} {
		req := httptest.NewRequest(http.MethodPost, ingest.HookPath("gitlab", hk), strings.NewReader(body))
		req.Header.Set("X-Gitlab-Token", token)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("token %q: %d, want %d", token, rec.Code, want)
		}
	}
	if len(got) != 1 || got[0].IntegrationID != "int_abc" || got[0].IntegrationGeneration != 3 {
		t.Fatalf("%+v", got)
	}

	_ = os.WriteFile(keyFile, []byte("short"), 0o600)
	if _, err := receivers(ic, pub, slog.Default()); err == nil {
		t.Fatal("a short integration key was accepted")
	}
}

type publishFunc func(context.Context, ingest.WorkItem) error

func (f publishFunc) Publish(ctx context.Context, w ingest.WorkItem) error { return f(ctx, w) }
