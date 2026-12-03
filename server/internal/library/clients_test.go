package library

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestArtifactsAreDeterministic(t *testing.T) {
	files := map[string]string{"b/c.md": "c", "a.md": "a"}
	a1, err := BuildArtifact(files, map[string]string{"k": "v"})
	if err != nil {
		t.Fatal(err)
	}
	a2, _ := BuildArtifact(map[string]string{"a.md": "a", "b/c.md": "c"}, map[string]string{"k": "v"})
	if a1.Digest != a2.Digest || !strings.HasPrefix(a1.Digest, "sha256:") {
		t.Fatalf("digests differ: %s %s", a1.Digest, a2.Digest)
	}
	a3, _ := BuildArtifact(map[string]string{"a.md": "A", "b/c.md": "c"}, nil)
	if a3.Digest == a1.Digest {
		t.Fatal("different content, same digest")
	}
	var m struct {
		Config struct{ Digest string }
		Layers []struct{ Digest, MediaType string }
	}
	_ = json.Unmarshal(a1.Manifest, &m)
	if m.Config.Digest != a1.Config.Digest || m.Layers[0].Digest != a1.Layers[0].Digest || m.Layers[0].MediaType != MediaLayer {
		t.Fatalf("manifest: %s", a1.Manifest)
	}
	got := layerFiles(t, a1.Layers[0].Data)
	if got["a.md"] != "a" || got["b/c.md"] != "c" {
		t.Fatalf("layer: %v", got)
	}
}

// fakeRegistry implements the parts of the OCI distribution API Push uses.
type fakeRegistry struct {
	mu        sync.Mutex
	blobs     map[string][]byte
	manifests map[string][]byte
	auth      []string
}

func (f *fakeRegistry) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.auth = append(f.auth, r.Header.Get("Authorization"))
	p := r.URL.Path
	switch {
	case r.Method == http.MethodHead && strings.Contains(p, "/blobs/"):
		if _, ok := f.blobs[p[strings.LastIndex(p, "/")+1:]]; ok {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	case r.Method == http.MethodPost && strings.HasSuffix(p, "/blobs/uploads/"):
		w.Header().Set("Location", strings.TrimSuffix(p, "/")+"/upload-1?state=x")
		w.WriteHeader(http.StatusAccepted)
	case r.Method == http.MethodPut && strings.Contains(p, "/blobs/uploads/"):
		b, _ := io.ReadAll(r.Body)
		if r.URL.Query().Get("state") != "x" {
			http.Error(w, "lost state", http.StatusBadRequest)
			return
		}
		f.blobs[r.URL.Query().Get("digest")] = b
		w.WriteHeader(http.StatusCreated)
	case r.Method == http.MethodPut && strings.Contains(p, "/manifests/"):
		if r.Header.Get("Content-Type") != MediaManifest {
			http.Error(w, "media type", http.StatusBadRequest)
			return
		}
		b, _ := io.ReadAll(r.Body)
		f.manifests[p] = b
		w.Header().Set("Docker-Content-Digest", digestOf(b))
		w.WriteHeader(http.StatusCreated)
	default:
		http.Error(w, "unexpected "+r.Method+" "+p, http.StatusNotFound)
	}
}

func TestRegistryPush(t *testing.T) {
	reg := &fakeRegistry{blobs: map[string][]byte{}, manifests: map[string][]byte{}}
	srv := httptest.NewServer(reg)
	defer srv.Close()
	a, _ := BuildArtifact(map[string]string{"SKILL.md": "x"}, nil)
	host := strings.TrimPrefix(srv.URL, "http://")
	r := &Registry{Client: srv.Client(), PlainHTTP: true}
	d, err := r.Push(context.Background(), host+"/acme/library/skill/lib_1", "1.0.0", a)
	if err != nil {
		t.Fatal(err)
	}
	if d != a.Digest || string(reg.manifests["/v2/acme/library/skill/lib_1/manifests/1.0.0"]) != string(a.Manifest) {
		t.Fatalf("pushed %s, manifests %v", d, reg.manifests)
	}
	if string(reg.blobs[a.Layers[0].Digest]) != string(a.Layers[0].Data) || reg.blobs[a.Config.Digest] == nil {
		t.Fatal("blobs not uploaded")
	}
	// A second push skips blobs the registry has.
	n := len(reg.auth)
	if _, err := r.Push(context.Background(), host+"/acme/library/skill/lib_1", "1.0.0", a); err != nil {
		t.Fatal(err)
	}
	if len(reg.auth)-n != 3 {
		t.Fatalf("expected two HEADs and one manifest PUT, got %d requests", len(reg.auth)-n)
	}
	if _, err := r.Push(context.Background(), "no-slash", "t", a); err == nil {
		t.Fatal("bad repository accepted")
	}
}

func TestGitLabOpensAMergeRequest(t *testing.T) {
	var calls []string
	var commit map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("PRIVATE-TOKEN") != "glpat-test" {
			http.Error(w, "unauthorised", http.StatusUnauthorized)
			return
		}
		calls = append(calls, r.Method+" "+r.URL.EscapedPath())
		switch {
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/repository/branches"):
			if r.URL.Query().Get("ref") != "main" || r.URL.Query().Get("branch") != "library/x" {
				http.Error(w, "bad branch", http.StatusBadRequest)
			}
		case r.Method == http.MethodHead && strings.Contains(r.URL.Path, "/repository/files/"):
			if strings.Contains(r.URL.Path, "existing.yaml") {
				return
			}
			w.WriteHeader(http.StatusNotFound)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/repository/commits"):
			_ = json.NewDecoder(r.Body).Decode(&commit)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/merge_requests"):
			_, _ = w.Write([]byte(`{"web_url":"https://gitlab.example.com/platform/crews-gitops/-/merge_requests/7"}`))
		default:
			http.Error(w, "unexpected", http.StatusNotFound)
		}
	}))
	defer srv.Close()
	g := &GitLab{BaseURL: srv.URL, Project: "platform/crews-gitops", Token: []byte("glpat-test"), Client: srv.Client()}
	ctx := context.Background()
	if err := g.CreateBranch(ctx, "library/x"); err != nil {
		t.Fatal(err)
	}
	if err := g.Commit(ctx, "library/x", "Install x", map[string]string{"crews/p/new.yaml": "a", "crews/p/existing.yaml": "b"}); err != nil {
		t.Fatal(err)
	}
	u, err := g.OpenMergeRequest(ctx, "library/x", "Install x", "why")
	if err != nil || !strings.HasSuffix(u, "/merge_requests/7") {
		t.Fatalf("%v %s", err, u)
	}
	actions, _ := commit["actions"].([]any)
	if len(actions) != 2 || actions[0].(map[string]any)["action"] != "update" || actions[1].(map[string]any)["action"] != "create" {
		t.Fatalf("actions: %v", actions)
	}
	if !strings.Contains(calls[0], "/projects/platform%2Fcrews-gitops/") {
		t.Fatalf("project not escaped: %v", calls)
	}
	g.Token = []byte("wrong")
	if err := g.CreateBranch(ctx, "library/x"); err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("auth failure: %v", err)
	}
}
