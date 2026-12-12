package integration

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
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
	public   bool             // anonymous reads allowed
	issues   []map[string]any // open issues, oldest first
	pages    []string         // the issue list pages asked for
	noPaging bool             // leave out X-Next-Page, as some proxies do
	notes    []string         // issue notes posted, as "<iid>: <body>"
	scopes   []string         // the token's scopes; nil refuses the lookup
	access   int              // project_access level on the project
	group    int              // group_access level on the project
	member   int              // level in members/all when permissions are empty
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
	anonymous := r.Header.Get("PRIVATE-TOKEN") == "" && f.public && r.Method == http.MethodGet
	if r.Header.Get("PRIVATE-TOKEN") != f.token && !anonymous {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"message":"401 Unauthorized"}`))
		return
	}
	switch r.URL.EscapedPath() {
	case "/api/v4/personal_access_tokens/self":
		if f.scopes == nil {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"403 Forbidden"}`))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"scopes": f.scopes})
		return
	case "/api/v4/user":
		_ = json.NewEncoder(w).Encode(map[string]any{"id": 7})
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
		perm := map[string]any{"project_access": nil, "group_access": nil}
		if f.access > 0 {
			perm["project_access"] = map[string]any{"access_level": f.access}
		}
		if f.group > 0 {
			perm["group_access"] = map[string]any{"access_level": f.group}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"id": 42, "path_with_namespace": f.project, "web_url": "https://x/" + f.project,
			"permissions": perm})
	case len(parts) == 4 && parts[1] == "members" && parts[2] == "all" && parts[3] == "7" && r.Method == http.MethodGet:
		if f.member == 0 {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"access_level": f.member})
	case len(parts) == 2 && parts[1] == "issues" && r.Method == http.MethodGet:
		q := r.URL.Query()
		if q.Get("state") != "opened" || q.Get("per_page") != "100" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		page, _ := strconv.Atoi(q.Get("page"))
		f.pages = append(f.pages, q.Get("page"))
		lo, hi := min((page-1)*100, len(f.issues)), min(page*100, len(f.issues))
		if !f.noPaging {
			next := ""
			if hi < len(f.issues) {
				next = strconv.Itoa(page + 1)
			}
			w.Header().Set("X-Next-Page", next)
		}
		_ = json.NewEncoder(w).Encode(append([]map[string]any{}, f.issues[lo:hi]...))
	case len(parts) == 4 && parts[1] == "issues" && parts[3] == "notes" && r.Method == http.MethodPost:
		var n map[string]any
		_ = json.NewDecoder(r.Body).Decode(&n)
		f.notes = append(f.notes, fmt.Sprintf("%s: %v", parts[2], n["body"]))
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"id": 900 + len(f.notes)})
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

// addIssues adds n open issues, numbered on from those there.
func (f *fakeGitLab) addIssues(n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for range n {
		iid := len(f.issues) + 1
		f.issues = append(f.issues, map[string]any{"iid": iid, "title": fmt.Sprintf("Issue %d", iid), "description": "Do the thing.",
			"state": "opened", "labels": []string{"feature"}, "web_url": fmt.Sprintf("https://x/%s/-/issues/%d", f.project, iid),
			"updated_at": "2026-12-01T10:00:00.000Z", "author": map[string]any{"username": "dana", "name": "Dana"}})
	}
}

func (f *fakeGitLab) postedNotes() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.notes)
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
