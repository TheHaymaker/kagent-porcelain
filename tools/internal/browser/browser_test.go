package browser

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/thehaymaker/kagent-porcelain/tools/internal/mcpx"
	"github.com/thehaymaker/kagent-porcelain/tools/internal/mcpx/mcpxtest"
)

func TestParseOriginAndMatch(t *testing.T) {
	p, err := ParseOrigin("https://wb-preview-*.europe-west1.run.app")
	if err != nil {
		t.Fatal(err)
	}
	yes := []string{"https://wb-preview-todo-abc123.europe-west1.run.app/x", "https://WB-PREVIEW-a.europe-west1.run.app:443"}
	no := []string{
		"http://wb-preview-todo.europe-west1.run.app",        // scheme
		"https://wb-preview-a.evil.europe-west1.run.app",     // extra label
		"https://wb-preview-a.europe-west1.run.app.evil.com", // suffix
		"https://other.europe-west1.run.app",                 // prefix
		"https://wb-preview-a.europe-west1.run.app:8443",     // port
	}
	for _, s := range yes {
		u, _ := url.Parse(s)
		if !p.Match(u) {
			t.Errorf("%s should match", s)
		}
	}
	for _, s := range no {
		u, _ := url.Parse(s)
		if p.Match(u) {
			t.Errorf("%s should not match", s)
		}
	}
	for _, bad := range []string{"*", "https://*", "https://*.com", "https://*.*", "ftp://a.b", "https://a.b/path", "https://u@a.b", "a.b"} {
		if _, err := ParseOrigin(bad); err == nil {
			t.Errorf("ParseOrigin(%q) should fail", bad)
		}
	}
}

func TestJWTExpiry(t *testing.T) {
	payload := base64.RawURLEncoding.EncodeToString([]byte(`{"exp":2000000000}`))
	if got := jwtExpiry("x." + payload + ".y"); got.Unix() != 2000000000 {
		t.Fatalf("exp = %v", got)
	}
}

// chromePath finds a Chromium for the browser tests, or skips them.
func chromePath(t *testing.T) string {
	t.Helper()
	for _, p := range []string{os.Getenv("BROWSER_TEST_CHROME"), "/opt/pw-browsers/chromium-1243/chrome-linux64/chrome"} {
		if p == "" {
			continue
		}
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	for _, n := range []string{"chromium", "chromium-browser", "google-chrome", "headless-shell"} {
		if p, err := exec.LookPath(n); err == nil {
			return p
		}
	}
	t.Skip("no Chromium found; set BROWSER_TEST_CHROME to run the browser tests")
	return ""
}

const appHTML = `<!doctype html>
<html><head><title>Cat todos</title></head>
<body>
<h1>Cat todos</h1>
<label for="title">Title</label> <input id="title">
<select id="who" aria-label="Who"><option value="tom">Tom</option><option value="kit">Kit</option></select>
<button id="add">Add task</button>
<ul id="list"></ul>
<p id="status"></p>
<img src="%s/pixel.png">
<script>
document.getElementById('add').addEventListener('click', async () => {
  const t = document.getElementById('title').value;
  if (!t) { document.getElementById('status').innerText = 'Title is required'; return; }
  const r = await fetch('/api/add', {method: 'POST', body: t});
  const li = document.createElement('li');
  li.innerText = (await r.text()) + ' for ' + document.getElementById('who').value;
  setTimeout(() => document.getElementById('list').appendChild(li), 200);
});
</script>
</body></html>`

type testApp struct {
	app, other *httptest.Server
	otherHits  atomic.Int32
	mu         sync.Mutex
	auth       []string
}

func newTestApp(t *testing.T) *testApp {
	ta := &testApp{}
	ta.other = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ta.otherHits.Add(1)
		_, _ = io.WriteString(w, "other")
	}))
	t.Cleanup(ta.other.Close)
	ta.app = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ta.mu.Lock()
		ta.auth = append(ta.auth, r.Header.Get("Authorization"))
		ta.mu.Unlock()
		switch r.URL.Path {
		case "/":
			w.Header().Set("Content-Type", "text/html")
			// The image points at another origin, which must never be reached.
			fmt.Fprintf(w, appHTML, strings.Replace(ta.other.URL, "127.0.0.1", "localhost", 1))
		case "/api/add":
			b, _ := io.ReadAll(r.Body)
			_, _ = w.Write([]byte("saved " + string(b)))
		case "/leave":
			http.Redirect(w, r, ta.other.URL+"/signin", http.StatusFound)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(ta.app.Close)
	return ta
}

func setup(t *testing.T, mods ...func(*Config)) (*testApp, *Manager, *mcp.ClientSession) {
	t.Helper()
	chrome := chromePath(t)
	ta := newTestApp(t)
	p, err := ParseOrigin(ta.app.URL)
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{AllowedOrigins: []OriginPattern{p}, ChromePath: chrome, NoSandbox: true, ArtifactDir: t.TempDir()}
	for _, m := range mods {
		m(&cfg)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	m := NewManager(cfg)
	t.Cleanup(m.Close)
	s := mcpx.NewServer(mcpx.Options{Name: "browser-mcp", MaxRequestBytes: MaxRequestBytes, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	Register(s, m)
	return ta, m, mcpxtest.Connect(t, s, "verifier")
}

func TestToolsAndAnnotations(t *testing.T) {
	m := NewManager(Config{})
	defer m.Close()
	s := mcpx.NewServer(mcpx.Options{Name: "browser-mcp", Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	Register(s, m)
	cs := mcpxtest.Connect(t, s, "")
	tools := mcpxtest.ToolMap(t, cs)
	want := []string{"browser_open_page", "browser_click_element", "browser_fill_field", "browser_read_text",
		"browser_take_screenshot", "browser_wait_for", "browser_set_screen_size", "browser_check_accessibility",
		"browser_close_session"}
	if len(tools) != len(want) {
		t.Fatalf("got %d tools", len(tools))
	}
	for _, n := range want {
		tl, ok := tools[n]
		if !ok {
			t.Fatalf("missing %s", n)
		}
		if h := mcpxtest.HintsOf(tl); h.Destructive || h.OpenWorld {
			t.Errorf("%s hints %+v: the browser never destroys and stays on one origin", n, h)
		}
	}
}

func TestVerifierWalkthrough(t *testing.T) {
	ta, _, cs := setup(t)
	var open OpenResult
	mcpxtest.MustOK(t, cs, "browser_open_page", map[string]any{"url": ta.app.URL + "/"}, &open)
	if open.Session == "" || open.Title != "Cat todos" || open.Status != 200 {
		t.Fatalf("open = %+v", open)
	}
	if len(open.Blocked) == 0 || !strings.Contains(open.Blocked[0], "pixel.png") {
		t.Errorf("the cross-origin image should be reported blocked: %+v", open.Blocked)
	}
	sess := open.Session

	// Validation message on an empty title.
	mcpxtest.MustOK(t, cs, "browser_click_element", map[string]any{"session": sess, "text": "Add task"}, nil)
	var w WaitResult
	mcpxtest.MustOK(t, cs, "browser_wait_for", map[string]any{"session": sess, "text": "Title is required", "timeout_seconds": 5}, &w)
	if !w.Found {
		t.Fatal("validation message not shown")
	}

	mcpxtest.MustOK(t, cs, "browser_fill_field", map[string]any{"session": sess, "label": "Title", "value": "Feed the cat"}, nil)
	mcpxtest.MustOK(t, cs, "browser_fill_field", map[string]any{"session": sess, "label": "Who", "value": "Kit"}, nil)
	var c ClickResult
	mcpxtest.MustOK(t, cs, "browser_click_element", map[string]any{"session": sess, "text": "add task"}, &c)
	if c.Clicked != "Add task" {
		t.Errorf("clicked %q", c.Clicked)
	}
	mcpxtest.MustOK(t, cs, "browser_wait_for", map[string]any{"session": sess, "selector": "#list li", "timeout_seconds": 5}, &w)
	if !w.Found {
		t.Fatal("new task did not appear")
	}
	var txt TextResult
	mcpxtest.MustOK(t, cs, "browser_read_text", map[string]any{"session": sess, "selector": "#list"}, &txt)
	if strings.TrimSpace(txt.Text) != "saved Feed the cat for kit" {
		t.Fatalf("list text = %q", txt.Text)
	}

	var shot Screenshot
	mcpxtest.MustOK(t, cs, "browser_take_screenshot", map[string]any{"session": sess}, &shot)
	png, err := base64.StdEncoding.DecodeString(shot.PNGBase64)
	if err != nil || len(png) < 100 || string(png[1:4]) != "PNG" || !strings.HasPrefix(shot.Ref, "sha256:") {
		t.Fatalf("screenshot: ref %s, %d bytes, err %v", shot.Ref, len(png), err)
	}
	if _, err := os.Stat(shot.Path); err != nil {
		t.Fatalf("artifact copy: %v", err)
	}

	mcpxtest.MustErr(t, cs, "browser_click_element", map[string]any{"session": sess, "text": "Delete everything"}, "could not find")
	mcpxtest.MustErr(t, cs, "browser_click_element", map[string]any{"session": sess, "text": "x", "selector": "#add"}, "exactly one")

	var closed CloseOut
	mcpxtest.MustOK(t, cs, "browser_close_session", map[string]any{"session": sess}, &closed)
	if !closed.Closed {
		t.Fatal("not closed")
	}
	mcpxtest.MustErr(t, cs, "browser_read_text", map[string]any{"session": sess}, "no such browser session")

	if n := ta.otherHits.Load(); n != 0 {
		t.Fatalf("the other origin was reached %d times", n)
	}
}

func TestOriginsAreEnforced(t *testing.T) {
	ta, _, cs := setup(t)
	mcpxtest.MustErr(t, cs, "browser_open_page", map[string]any{"url": ta.other.URL + "/"}, "invalid argument", "not an allowed origin")
	mcpxtest.MustErr(t, cs, "browser_open_page", map[string]any{"url": "file:///etc/passwd"}, "invalid argument")
	mcpxtest.MustErr(t, cs, "browser_open_page", map[string]any{"url": ta.app.URL + "/leave"}, "stopped")
	if n := ta.otherHits.Load(); n != 0 {
		t.Fatalf("the other origin was reached %d times", n)
	}
}

// A first page that fails to open takes its browser with it: the caller
// never got the session id, so it could not close it, and two such failures
// used to fill a two-browser server until the idle reaper ran (M21).
func TestFailedFirstOpenClosesItsBrowser(t *testing.T) {
	ta, m, cs := setup(t, func(c *Config) { c.MaxSessions = 1 })
	for range 2 {
		mcpxtest.MustErr(t, cs, "browser_open_page", map[string]any{"url": ta.app.URL + "/leave"}, "stopped")
		m.mu.Lock()
		n := len(m.sessions)
		m.mu.Unlock()
		if n != 0 {
			t.Fatalf("%d sessions left open after a failed first page", n)
		}
	}
	var open OpenResult
	mcpxtest.MustOK(t, cs, "browser_open_page", map[string]any{"url": ta.app.URL + "/"}, &open)
	// A failed navigation in a session the caller holds leaves it open.
	mcpxtest.MustErr(t, cs, "browser_open_page", map[string]any{"url": ta.app.URL + "/leave", "session": open.Session}, "stopped")
	mcpxtest.MustOK(t, cs, "browser_read_text", map[string]any{"session": open.Session}, nil)
}

func TestIAPTokenGoesOnlyToTheApp(t *testing.T) {
	var auds []string
	ta, _, cs := setup(t, func(c *Config) {
		c.IDToken = func(_ context.Context, aud string) (string, error) {
			auds = append(auds, aud)
			return "test-id-token", nil
		}
	})
	mcpxtest.MustOK(t, cs, "browser_open_page", map[string]any{"url": ta.app.URL + "/"}, nil)
	ta.mu.Lock()
	defer ta.mu.Unlock()
	if len(ta.auth) == 0 || ta.auth[0] != "Bearer test-id-token" {
		t.Fatalf("app saw Authorization %v", ta.auth)
	}
	if len(auds) != 1 || auds[0] != ta.app.URL {
		t.Fatalf("audiences %v (want one cached fetch for %s)", auds, ta.app.URL)
	}
}

func TestRunScript(t *testing.T) {
	ta, m, _ := setup(t)
	out := t.TempDir()
	sc := Script{Steps: []Step{
		{Action: "open", URL: ta.app.URL + "/"},
		{Action: "fill", Label: "Title", Value: "Brush"},
		{Action: "click", Text: "Add task"},
		{Action: "wait_for", Text: "saved Brush", Timeout: 5},
		{Action: "screenshot", Name: "after-add"},
		{Action: "click", Text: "No such button"},
		{Action: "read_text"},
	}}
	res, err := m.RunScript(sc, out)
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != 6 || !res[4].OK || res[5].OK || !strings.Contains(res[5].Error, "could not find") {
		b, _ := json.MarshalIndent(res, "", " ")
		t.Fatalf("results: %s", b)
	}
	if _, err := os.Stat(filepath.Join(out, "after-add.png")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(out, "results.json")); err != nil {
		t.Fatal(err)
	}
}
