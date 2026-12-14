package crew

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

// fakeLiteLLM answers POSTs with what answer returns for the path and body.
func fakeLiteLLM(t *testing.T, answer func(path string, body map[string]any) (int, any)) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		status, out := answer(r.URL.Path, body)
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(out)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// A crew narrows the organisation's model list for its bots; it cannot add
// to it, the default always stays, and its gateway key follows (P0.11).
func TestAllowedModels(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	c := r.create(t)

	// Without an organisation list nothing is restricted or narrowed.
	if got, err := r.svc.AllowedModels(ctx, c.ID); err != nil || got != nil {
		t.Fatalf("no list: %v %v", got, err)
	}
	if err := r.svc.ModelAllowed(ctx, c.ID, "anything"); err != nil {
		t.Fatalf("no list: %v", err)
	}
	if _, err := r.svc.SetAllowedModels(ctx, bob, c.ID, []string{"gemini-4-neon"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("narrowing without a list: %v", err)
	}

	r.svc.Models = []string{"gemini-4-neon", "gemini-3.5-flash-lite", "gpt-oss-120b"}
	r.svc.DefaultModel = "gemini-3.8-flash"
	all := []string{"gemini-3.5-flash-lite", "gemini-3.8-flash", "gemini-4-neon", "gpt-oss-120b"}
	if got, _ := r.svc.AllowedModels(ctx, c.ID); !slices.Equal(got, all) {
		t.Fatalf("a crew that set nothing allows the whole list and the default: %v", got)
	}
	if err := r.svc.ModelAllowed(ctx, c.ID, "claude-opus-5-5"); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "organisation's model list") {
		t.Fatalf("a model off the organisation's list: %v", err)
	}
	// The reconciler holds the key to the list.
	if failed := r.svc.SyncGateways(ctx); failed != 0 {
		t.Fatal(failed)
	}
	if got := r.keys.KeyModels("crew-payments"); !slices.Equal(got, all) {
		t.Fatalf("the crew's key may call %v, want %v", got, all)
	}

	if _, err := r.svc.SetAllowedModels(ctx, alice, c.ID, []string{"gpt-oss-120b"}); !errors.Is(err, ErrPermission) {
		t.Fatalf("a member narrowed the models: %v", err)
	}
	if _, err := r.svc.SetAllowedModels(ctx, bob, c.ID, []string{"gpt-oss-120b", "claude-opus-5-5"}); !errors.Is(err, ErrWidens) {
		t.Fatalf("a model the organisation's list lacks: %v", err)
	}
	got, err := r.svc.SetAllowedModels(ctx, bob, c.ID, []string{"gpt-oss-120b", "gpt-oss-120b", " gemini-3.8-flash "})
	if err != nil || !slices.Equal(got.Ceiling.AllowedModels, []string{"gpt-oss-120b"}) {
		t.Fatalf("%+v %v", got.Ceiling, err)
	}
	narrowed := []string{"gemini-3.8-flash", "gpt-oss-120b"}
	if got, _ := r.svc.AllowedModels(ctx, c.ID); !slices.Equal(got, narrowed) {
		t.Fatalf("narrowed: %v", got)
	}
	if got := r.keys.KeyModels("crew-payments"); !slices.Equal(got, narrowed) {
		t.Fatalf("the key follows at once: %v", got)
	}
	if err := r.svc.ModelAllowed(ctx, c.ID, "gemini-4-neon"); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "this crew does not allow") {
		t.Fatalf("a model the crew took away: %v", err)
	}
	for _, ok := range []string{"", "gemini-3.8-flash", "gpt-oss-120b"} {
		if err := r.svc.ModelAllowed(ctx, c.ID, ok); err != nil {
			t.Fatalf("%q: %v", ok, err)
		}
	}
	if !slices.Contains(r.rec.Types(), EventModelsSet) {
		t.Fatal("the change is audited")
	}

	// The ceiling form does not know the models: it keeps them.
	if _, err := r.svc.SetCeiling(ctx, bob, c.ID, Ceiling{AskEveryCall: true}); err != nil {
		t.Fatal(err)
	}
	if got, _ := r.svc.AllowedModels(ctx, c.ID); !slices.Equal(got, narrowed) {
		t.Fatalf("setting the rest of the ceiling reset the models: %v", got)
	}
	// Only the default: an empty stored list would mean every model.
	if _, err := r.svc.SetAllowedModels(ctx, bob, c.ID, []string{"gemini-3.8-flash"}); err != nil {
		t.Fatal(err)
	}
	if got, _ := r.svc.AllowedModels(ctx, c.ID); !slices.Equal(got, []string{"gemini-3.8-flash"}) {
		t.Fatalf("only the default: %v", got)
	}
	// A model taken off the organisation's list is no longer allowed.
	if _, err := r.svc.SetAllowedModels(ctx, bob, c.ID, []string{"gpt-oss-120b", "gemini-4-neon"}); err != nil {
		t.Fatal(err)
	}
	r.svc.Models = []string{"gemini-4-neon"}
	if got, _ := r.svc.AllowedModels(ctx, c.ID); !slices.Equal(got, []string{"gemini-3.8-flash", "gemini-4-neon"}) {
		t.Fatalf("after the organisation's list shrank: %v", got)
	}
	// Empty allows the whole list again.
	if _, err := r.svc.SetAllowedModels(ctx, platform, c.ID, nil); err != nil {
		t.Fatal(err)
	}
	if got, _ := r.svc.AllowedModels(ctx, c.ID); !slices.Equal(got, []string{"gemini-3.8-flash", "gemini-4-neon"}) {
		t.Fatalf("reset: %v", got)
	}
}

// The gateway is told which models a key may call with /key/update.
func TestLiteLLMSetModels(t *testing.T) {
	var got map[string]any
	gw := fakeLiteLLM(t, func(path string, body map[string]any) (int, any) {
		got = body
		if body["key"] == "sk-gone" {
			return 404, map[string]any{"error": "not found"}
		}
		return 200, map[string]any{}
	})
	l := LiteLLM{URL: gw, MasterKey: "sk-master"}
	if err := l.SetModels(context.Background(), "sk-1", []string{"a", "b"}); err != nil {
		t.Fatal(err)
	}
	if ms, _ := got["models"].([]any); len(ms) != 2 || got["key"] != "sk-1" {
		t.Fatalf("%v", got)
	}
	if err := l.SetModels(context.Background(), "sk-1", nil); err != nil {
		t.Fatal(err)
	}
	if ms, ok := got["models"].([]any); !ok || len(ms) != 0 {
		t.Fatalf("none is LiteLLM's empty list (any model), not null: %v", got)
	}
	if err := l.SetModels(context.Background(), "sk-gone", nil); !errors.Is(err, ErrUnknownKey) {
		t.Fatalf("%v", err)
	}
}
