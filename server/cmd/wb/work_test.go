package main

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// fakeMCP is a /mcp with the person-facing work tools, recording how it
// was called.
type fakeMCP struct {
	url      string
	idToken  string
	auth     []string
	surfaces []string
	calls    []map[string]any
}

type anyArgs = map[string]any

func newFakeMCP(t *testing.T) *fakeMCP {
	t.Helper()
	f := &fakeMCP{idToken: fakeJWT(map[string]any{"sub": "alice", "exp": time.Now().Add(time.Hour).Unix()})}
	server := mcp.NewServer(&mcp.Implementation{Name: "workbench"}, nil)
	add := func(name string, answer func(anyArgs) (anyArgs, error)) {
		mcp.AddTool(server, &mcp.Tool{Name: name}, func(_ context.Context, _ *mcp.CallToolRequest, in anyArgs) (*mcp.CallToolResult, anyArgs, error) {
			in["tool"] = name
			f.calls = append(f.calls, in)
			out, err := answer(in)
			return nil, out, err
		})
	}
	add("list_work_items", func(anyArgs) (anyArgs, error) {
		return anyArgs{"more": true, "items": []anyArgs{{"id": "wi_1", "title": "Fix the login page", "source": "gitlab", "kind": "issue",
			"status": "unrouted", "crew": "apps", "received": "2026-12-01T10:00:00Z"}}}, nil
	})
	add("start_bot", func(in anyArgs) (anyArgs, error) {
		if in["workItemId"] == "wi_theirs" {
			return nil, errors.New("no such work item in your crews; list them with list_work_items")
		}
		return anyArgs{"workItemId": in["workItemId"], "status": "started", "bot": "triage"}, nil
	})
	add("read_board", func(anyArgs) (anyArgs, error) {
		return anyArgs{"crew": "apps", "goals": []anyArgs{{"id": "goal_1", "title": "Sort the backlog", "status": "open"}},
			"tasks": []anyArgs{{"id": "task_1", "title": "Sort the backlog", "status": "ready", "assignee": "bot:triage"}}}, nil
	})
	add("create_goal", func(in anyArgs) (anyArgs, error) {
		return anyArgs{"crew": "apps", "goal": anyArgs{"id": "goal_2", "title": in["title"], "status": "open"}, "tasks": []anyArgs{}}, nil
	})
	h := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, &mcp.StreamableHTTPOptions{Stateless: true})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/mcp" {
			http.NotFound(w, r)
			return
		}
		if tok := r.Header.Get("Authorization"); !strings.HasPrefix(tok, "Bearer good") && tok != "Bearer "+f.idToken {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		f.auth = append(f.auth, r.Header.Get("Authorization"))
		f.surfaces = append(f.surfaces, r.Header.Get(surfaceHeader))
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	f.url = srv.URL
	return f
}

func (f *fakeMCP) last() map[string]any { return f.calls[len(f.calls)-1] }

type workEnv struct {
	app *app
	out *bytes.Buffer
	env map[string]string
}

func newWorkEnv(t *testing.T) *workEnv {
	e := &workEnv{out: &bytes.Buffer{}, env: map[string]string{}}
	e.app = newApp(strings.NewReader(""), e.out, &bytes.Buffer{})
	e.app.dir = t.TempDir()
	e.app.env = func(k string) string { return e.env[k] }
	return e
}

func (e *workEnv) run(args ...string) (string, error) {
	e.out.Reset()
	e.app.server, e.app.transport, e.app.jsonOut = "", "", false
	err := e.app.run(context.Background(), args)
	return e.out.String(), err
}

// TestWorkCommandsWithAToken: with WB_TOKEN the work commands need no
// sign-in, send the token and wb's surface, and pass flags as arguments.
func TestWorkCommandsWithAToken(t *testing.T) {
	f := newFakeMCP(t)
	e := newWorkEnv(t)
	// A crew remembered from a sign-in is not sent with a token: the token
	// says its own crews.
	if err := writeJSON(e.app.dir, settingsFile, Settings{Crew: "data"}); err != nil {
		t.Fatal(err)
	}
	e.env[tokenEnv], e.env[serverEnv] = "good-wbk_key", f.url

	out, err := e.run("items", "list", "--status", "unrouted")
	if err != nil || !strings.Contains(out, "wi_1") || !strings.Contains(out, "Fix the login page") || !strings.Contains(out, "There are more") {
		t.Fatalf("%q %v", out, err)
	}
	if c := f.last(); c["tool"] != "list_work_items" || c["status"] != "unrouted" || c["crew"] != nil {
		t.Fatalf("%v", c)
	}
	out, err = e.run("items", "start", "wi_1", "--bot", "triage")
	if err != nil || !strings.Contains(out, "wi_1 is started with triage.") {
		t.Fatalf("%q %v", out, err)
	}
	if c := f.last(); c["tool"] != "start_bot" || c["workItemId"] != "wi_1" || c["bot"] != "triage" {
		t.Fatalf("%v", c)
	}
	if _, err := e.run("items", "start", "wi_theirs"); err == nil || !strings.Contains(err.Error(), "no such work item in your crews") {
		t.Fatalf("a refusal is reported in the server's words: %v", err)
	}
	out, err = e.run("board")
	if err != nil || !strings.Contains(out, "goal_1") || !strings.Contains(out, "task_1") || !strings.Contains(out, "bot:triage") {
		t.Fatalf("%q %v", out, err)
	}
	if c := f.last(); c["tool"] != "read_board" || c["crew"] != nil {
		t.Fatalf("%v", c)
	}
	out, err = e.run("goals", "create", "--title", "Ship the report", "--bot", "triage", "--item", "wi_1", "--auto-start", "--crew", "apps")
	if err != nil || !strings.Contains(out, "Created goal goal_2 in apps.") {
		t.Fatalf("%q %v", out, err)
	}
	if c := f.last(); c["title"] != "Ship the report" || c["plan"] != "bot" || c["bot"] != "triage" || c["workItemId"] != "wi_1" ||
		c["autoStart"] != true || c["crew"] != "apps" {
		t.Fatalf("%v", c)
	}
	if _, err := e.run("goals", "create"); err == nil || len(f.calls) != 5 {
		t.Fatalf("a goal needs a title before anything is sent: %v", err)
	}
	out, err = e.run("--json", "board", "--goal", "goal_1")
	if err != nil || !strings.HasPrefix(out, `{"crew":"apps"`) {
		t.Fatalf("%q %v", out, err)
	}
	for i := range f.auth {
		if f.auth[i] != "Bearer good-wbk_key" || f.surfaces[i] != surfaceCLI {
			t.Fatalf("every request carries the token and wb's surface: %q %q", f.auth[i], f.surfaces[i])
		}
	}

	e.env[tokenEnv] = "revoked"
	if _, err := e.run("items", "list"); err == nil || !strings.Contains(err.Error(), "revoked or expired") {
		t.Fatalf("%v", err)
	}
	e.env[serverEnv] = ""
	if _, err := e.run("items", "list"); err == nil || !strings.Contains(err.Error(), "no server configured") {
		t.Fatalf("%v", err)
	}
}

// TestWorkCommandsSignedIn: without WB_TOKEN the commands use the stored
// sign-in and the crew chosen at `wb auth login --crew`.
func TestWorkCommandsSignedIn(t *testing.T) {
	f := newFakeMCP(t)
	e := newWorkEnv(t)
	if _, err := e.run("--server", f.url, "board"); !errors.Is(err, errNotSignedIn) {
		t.Fatalf("%v", err)
	}
	s := Settings{Server: f.url, Issuer: "https://issuer.test", ClientID: "wb-cli", Crew: "apps"}
	if err := writeJSON(e.app.dir, settingsFile, s); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(e.app.dir, tokensFile, Tokens{IDToken: f.idToken, Issuer: s.Issuer, ClientID: s.ClientID}); err != nil {
		t.Fatal(err)
	}
	if out, err := e.run("board"); err != nil || !strings.Contains(out, "goal_1") {
		t.Fatalf("%q %v", out, err)
	}
	if c := f.last(); c["crew"] != "apps" || f.auth[0] != "Bearer "+f.idToken {
		t.Fatalf("%v %v", c, f.auth)
	}
	if _, err := e.run("board", "--crew", "data"); err != nil || f.last()["crew"] != "data" {
		t.Fatalf("the flag wins: %v %v", err, f.last())
	}
}
