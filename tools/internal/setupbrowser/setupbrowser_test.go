package setupbrowser

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestParseHostAndAllows(t *testing.T) {
	hs, err := ParseHosts([]string{"gitlab.com", "*.gitlab-static.net", "Login.Example.com"})
	if err != nil {
		t.Fatal(err)
	}
	yes := []string{"https://gitlab.com/users/sign_in", "https://assets.gitlab-static.net/x.js",
		"https://login.example.com:443/", "wss://gitlab.com/-/cable", "https://GITLAB.COM/"}
	no := []string{"http://gitlab.com/", "https://gitlab.com.evil.net/", "https://evilgitlab.com/",
		"https://gitlab-static.net/", "https://gitlab.com:8443/", "https://u@gitlab.com/", "https://other.example.com/",
		"https://169.254.169.254/", "file:///etc/passwd"}
	for _, s := range yes {
		u, _ := url.Parse(s)
		if !hs.Allows(u) {
			t.Errorf("%s should be allowed", s)
		}
	}
	for _, s := range no {
		u, _ := url.Parse(s)
		if hs.Allows(u) {
			t.Errorf("%s should be refused", s)
		}
	}
	for _, bad := range []string{"", "*", "*.com", "com", "10.0.0.1", "localhost", "a.cluster.local", "metadata.google.internal",
		"gitlab.com:443", "https://gitlab.com", "*.*.com", "a..b"} {
		if _, err := ParseHost(bad); err == nil {
			t.Errorf("ParseHost(%q) should fail", bad)
		}
	}
	if got := hs.bypass(); got != "gitlab.com;*.gitlab-static.net;login.example.com" {
		t.Errorf("bypass = %q", got)
	}
}

func TestShownURLDropsQuery(t *testing.T) {
	if got := shownURL("https://gitlab.com/oauth/callback?code=secret#frag"); got != "https://gitlab.com/oauth/callback" {
		t.Errorf("shownURL = %q", got)
	}
}

func TestSecretPatterns(t *testing.T) {
	if err := checkPatterns(DefaultSecretPatterns); err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile(strings.Join(DefaultSecretPatterns, "|"))
	if !re.MatchString("glpat-" + strings.Repeat("a1B_", 6)) {
		t.Error("a GitLab token should match")
	}
	if re.MatchString("glpat-short") {
		t.Error("a short word should not match")
	}
	if err := checkPatterns([]string{"("}); err == nil {
		t.Error("a bad pattern should fail")
	}
}

func TestConfigValidate(t *testing.T) {
	hs, _ := ParseHosts([]string{"gitlab.com"})
	start, _ := url.Parse("https://gitlab.com/users/sign_in")
	c := Config{StartURL: start, Hosts: hs}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	if c.Width != 1280 || c.Quality != 60 || len(c.SecretPatterns) == 0 {
		t.Errorf("defaults not filled: %+v", c)
	}
	other, _ := url.Parse("https://github.com/")
	c2 := Config{StartURL: other, Hosts: hs}
	if err := c2.Validate(); err == nil {
		t.Error("a start URL off the hosts should fail")
	}
}

func TestInputValidate(t *testing.T) {
	ok := []InputEvent{
		{Kind: "mouse", Type: "down", X: 10, Y: 10, Button: "left", Clicks: 1},
		{Kind: "mouse", Type: "move", X: 1280, Y: 800},
		{Kind: "wheel", X: 5, Y: 5, DeltaY: 120},
		{Kind: "key", Type: "down", Key: "a", Code: "KeyA", KeyCode: 65, Text: "a"},
		{Kind: "key", Type: "up", Key: "Enter", KeyCode: 13},
		{Kind: "text", Text: "pasted words"},
	}
	for _, e := range ok {
		if err := e.Validate(1280, 800); err != nil {
			t.Errorf("%+v: %v", e, err)
		}
	}
	bad := []InputEvent{
		{Kind: "mouse", Type: "down", X: -1, Y: 10},
		{Kind: "mouse", Type: "down", X: 10, Y: 900},
		{Kind: "mouse", Type: "drag", X: 1, Y: 1},
		{Kind: "mouse", Type: "down", X: 1, Y: 1, Button: "back"},
		{Kind: "wheel", X: 1, Y: 1, DeltaY: 1e6},
		{Kind: "key", Type: "press", Key: "a"},
		{Kind: "key", Type: "down", Key: strings.Repeat("a", 40)},
		{Kind: "text", Text: ""},
		{Kind: "text", Text: strings.Repeat("a", MaxInputText+1)},
		{Kind: "touch"},
		{Kind: "key", Type: "down", Modifiers: 16},
	}
	for _, e := range bad {
		if err := e.Validate(1280, 800); err == nil {
			t.Errorf("%+v should fail", e)
		}
	}
}

func TestHubKeepsStatesDropsFrames(t *testing.T) {
	h := newHub()
	ch, stop := h.subscribe(Event{Type: "state", State: &State{Driver: DriverAgent}})
	defer stop()
	for i := range 50 {
		h.publish(Event{Type: "frame", Frame: &Frame{Seq: int64(i)}})
	}
	h.publish(Event{Type: "state", State: &State{Driver: DriverPerson}})
	var last Event
	n := 0
	for len(ch) > 0 {
		last = <-ch
		n++
	}
	if n > 8 {
		t.Errorf("queued %d events; want at most 8", n)
	}
	if last.Type != "state" || last.State.Driver != DriverPerson {
		t.Errorf("the newest state was lost: %+v", last)
	}
	// A new stream gets the state, then the newest frame.
	ch2, stop2 := h.subscribe(Event{Type: "state", State: &State{}})
	defer stop2()
	if e := <-ch2; e.Type != "state" {
		t.Errorf("first event = %s", e.Type)
	}
	if e := <-ch2; e.Type != "frame" || e.Frame.Seq != 49 {
		t.Errorf("second event = %+v", e)
	}
	h.close()
	if _, ok := <-ch; ok {
		// drain whatever is left, then it must be closed
		for range ch {
		}
	}
}

// fake is a Controller without a browser.
type fake struct {
	mu     sync.Mutex
	st     State
	inputs []InputEvent
	closed bool
	hub    *hub
}

func newFake() *fake { return &fake{st: State{Driver: DriverAgent, Host: "gitlab.com"}, hub: newHub()} }

func (f *fake) State() State { f.mu.Lock(); defer f.mu.Unlock(); return f.st }
func (f *fake) Subscribe() (<-chan Event, func()) {
	st := f.State()
	return f.hub.subscribe(Event{Type: "state", State: &st})
}
func (f *fake) SetDriver(d Driver, p string) (State, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if d != DriverAgent && d != DriverPerson {
		return State{}, errors.New("unknown driver")
	}
	f.st.Driver, f.st.Prompt = d, p
	return f.st, nil
}
func (f *fake) Input(_ context.Context, e InputEvent) error {
	if err := e.Validate(1280, 800); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.st.Driver != DriverPerson {
		return ErrNotYourTurn
	}
	f.inputs = append(f.inputs, e)
	return nil
}
func (f *fake) Close() { f.mu.Lock(); f.closed = true; f.mu.Unlock(); f.hub.close() }

const testKey = "0123456789abcdef0123456789abcdef"

func do(t *testing.T, srv *httptest.Server, method, path, key, body string) *http.Response {
	t.Helper()
	req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { res.Body.Close() })
	return res
}

func TestAPIAuthAndControl(t *testing.T) {
	f := newFake()
	srv := httptest.NewServer((&API{C: f, RelayKey: testKey}).Handler())
	defer srv.Close()

	if r := do(t, srv, "GET", "/healthz", "", ""); r.StatusCode != 200 {
		t.Errorf("healthz = %d", r.StatusCode)
	}
	for _, key := range []string{"", "wrong", testKey + "x"} {
		if r := do(t, srv, "GET", "/v1/state", key, ""); r.StatusCode != 401 {
			t.Errorf("key %q: state = %d, want 401", key, r.StatusCode)
		}
	}
	click := `{"kind":"mouse","type":"down","x":10,"y":10,"button":"left","clicks":1}`
	if r := do(t, srv, "POST", "/v1/input", testKey, click); r.StatusCode != http.StatusConflict {
		t.Errorf("input while the agent drives = %d, want 409", r.StatusCode)
	}
	if r := do(t, srv, "POST", "/v1/control", testKey, `{"driver":"person","prompt":"Your turn: sign in"}`); r.StatusCode != 200 {
		t.Fatalf("control = %d", r.StatusCode)
	}
	if r := do(t, srv, "POST", "/v1/input", testKey, click); r.StatusCode != http.StatusNoContent {
		t.Errorf("input = %d", r.StatusCode)
	}
	if r := do(t, srv, "POST", "/v1/input", testKey, `{"kind":"mouse","type":"down","x":-5,"y":1}`); r.StatusCode != 400 {
		t.Errorf("bad input = %d", r.StatusCode)
	}
	if r := do(t, srv, "POST", "/v1/input", testKey, `{"kind":"text","text":"x","extra":1}`); r.StatusCode != 400 {
		t.Errorf("unknown field = %d", r.StatusCode)
	}
	if r := do(t, srv, "POST", "/v1/control", testKey, `{"driver":"robot"}`); r.StatusCode != 400 {
		t.Errorf("bad driver = %d", r.StatusCode)
	}
	if len(f.inputs) != 1 {
		t.Errorf("inputs = %d", len(f.inputs))
	}
	if r := do(t, srv, "POST", "/v1/stop", testKey, ""); r.StatusCode != http.StatusNoContent || !f.closed {
		t.Errorf("stop = %d closed=%v", r.StatusCode, f.closed)
	}
}

func TestAPIRefusesShortKey(t *testing.T) {
	srv := httptest.NewServer((&API{C: newFake(), RelayKey: "short"}).Handler())
	defer srv.Close()
	if r := do(t, srv, "GET", "/v1/state", "short", ""); r.StatusCode != 401 {
		t.Errorf("a short relay key must never pass: %d", r.StatusCode)
	}
}

func TestAPIEvents(t *testing.T) {
	f := newFake()
	srv := httptest.NewServer((&API{C: f, RelayKey: testKey}).Handler())
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", srv.URL+"/v1/events", nil)
	req.Header.Set("Authorization", "Bearer "+testKey)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if ct := res.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("content type %q", ct)
	}
	go func() {
		time.Sleep(50 * time.Millisecond)
		f.hub.publish(Event{Type: "frame", Frame: &Frame{Seq: 1, JPEG: []byte{0xff, 0xd8}, Width: 1280, Height: 800}})
	}()
	sc := bufio.NewScanner(res.Body)
	var got []Event
	for sc.Scan() && len(got) < 2 {
		line := sc.Text()
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		var ev Event
		if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &ev); err != nil {
			t.Fatal(err)
		}
		got = append(got, ev)
	}
	if len(got) != 2 || got[0].Type != "state" || got[0].State.Host != "gitlab.com" || got[1].Type != "frame" || len(got[1].Frame.JPEG) != 2 {
		t.Fatalf("events = %+v", got)
	}
}
