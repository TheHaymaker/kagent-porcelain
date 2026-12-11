package integration

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
)

// fakeGitLab is enough of GitLab's API for integrations.
type fakeGitLab struct {
	*httptest.Server
	mu       sync.Mutex
	token    string
	project  string // path_with_namespace
	refuse   bool   // refuse adding hooks (not a Maintainer)
	hooks    map[string]map[string]any
	tested   []string
	nextHook int
}

func newFakeGitLab(t *testing.T, token, project string) *fakeGitLab {
	f := &fakeGitLab{token: token, project: project, hooks: map[string]map[string]any{}, nextHook: 100}
	f.Server = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeGitLab) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Header.Get("PRIVATE-TOKEN") != f.token {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"message":"401 Unauthorized"}`))
		return
	}
	rest, ok := strings.CutPrefix(r.URL.EscapedPath(), "/api/v4/projects/")
	if !ok {
		http.NotFound(w, r)
		return
	}
	parts := strings.Split(rest, "/")
	proj, _ := url.PathUnescape(parts[0])
	if proj != f.project {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"message":"404 Project Not Found"}`))
		return
	}
	switch {
	case len(parts) == 1 && r.Method == http.MethodGet:
		_ = json.NewEncoder(w).Encode(map[string]any{"id": 42, "path_with_namespace": f.project, "web_url": "https://x/" + f.project})
	case len(parts) == 2 && parts[1] == "hooks" && r.Method == http.MethodPost:
		if f.refuse {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"403 Forbidden"}`))
			return
		}
		var h map[string]any
		_ = json.NewDecoder(r.Body).Decode(&h)
		f.nextHook++
		id := fmt.Sprint(f.nextHook)
		f.hooks[id] = h
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"id": f.nextHook})
	case len(parts) == 3 && parts[1] == "hooks":
		if _, ok := f.hooks[parts[2]]; !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		switch r.Method {
		case http.MethodPut:
			var h map[string]any
			_ = json.NewDecoder(r.Body).Decode(&h)
			f.hooks[parts[2]] = h
			_, _ = w.Write([]byte(`{}`))
		case http.MethodDelete:
			delete(f.hooks, parts[2])
			w.WriteHeader(http.StatusNoContent)
		}
	case len(parts) == 5 && parts[1] == "hooks" && parts[3] == "test" && r.Method == http.MethodPost:
		f.tested = append(f.tested, parts[2]+"/"+parts[4])
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"message":"201 Created"}`))
	default:
		http.NotFound(w, r)
	}
}

func (f *fakeGitLab) hook(id string) map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.hooks[id]
}

// fakeJira is enough of Jira's API for integrations: Cloud (basic) when
// user is set, Data Center (bearer) otherwise.
type fakeJira struct {
	*httptest.Server
	mu       sync.Mutex
	user     string
	token    string
	project  string
	admin    bool
	webhooks map[string]map[string]any
	searches []string
	issues   string // JSON array returned by searches
}

func newFakeJira(t *testing.T, user, token, project string) *fakeJira {
	f := &fakeJira{user: user, token: token, project: project, webhooks: map[string]map[string]any{}, issues: "[]"}
	f.Server = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeJira) authorized(r *http.Request) bool {
	h := r.Header.Get("Authorization")
	if f.user != "" {
		return h == "Basic "+base64.StdEncoding.EncodeToString([]byte(f.user+":"+f.token))
	}
	return h == "Bearer "+f.token
}

func (f *fakeJira) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.authorized(r) {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	p := strings.TrimPrefix(r.URL.Path, "/jira") // a Data Center context path
	switch {
	case p == "/rest/api/2/myself":
		_, _ = w.Write([]byte(`{"displayName":"Ops Bot","emailAddress":"ops@example.com"}`))
	case p == "/rest/api/2/project/"+f.project:
		_, _ = w.Write([]byte(`{"key":"` + f.project + `","name":"Operations"}`))
	case strings.HasPrefix(p, "/rest/api/2/project/"):
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"errorMessages":["No project could be found"]}`))
	case p == "/rest/webhooks/1.0/webhook" && r.Method == http.MethodPost:
		if !f.admin {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"errorMessages":["You are not an administrator"]}`))
			return
		}
		var h map[string]any
		_ = json.NewDecoder(r.Body).Decode(&h)
		id := fmt.Sprint(len(f.webhooks) + 7)
		f.webhooks[id] = h
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"self":"` + f.URL + `/rest/webhooks/1.0/webhook/` + id + `"}`))
	case strings.HasPrefix(p, "/rest/webhooks/1.0/webhook/"):
		id := strings.TrimPrefix(p, "/rest/webhooks/1.0/webhook/")
		if _, ok := f.webhooks[id]; !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		switch r.Method {
		case http.MethodPut:
			var h map[string]any
			_ = json.NewDecoder(r.Body).Decode(&h)
			f.webhooks[id] = h
			_, _ = w.Write([]byte(`{}`))
		case http.MethodDelete:
			delete(f.webhooks, id)
			w.WriteHeader(http.StatusNoContent)
		}
	case p == "/rest/api/3/search/jql" || p == "/rest/api/2/search":
		f.searches = append(f.searches, p+"?"+r.URL.Query().Get("jql"))
		_, _ = w.Write([]byte(`{"issues":` + f.issues + `,"startAt":0,"total":1}`))
	default:
		http.NotFound(w, r)
	}
}
