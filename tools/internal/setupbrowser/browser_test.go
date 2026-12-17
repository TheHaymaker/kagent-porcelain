package setupbrowser

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// chromePath finds a Chromium for the browser tests, or skips them.
func chromePath(t *testing.T) string {
	t.Helper()
	if p := os.Getenv("BROWSER_TEST_CHROME"); p != "" {
		return p
	}
	for _, n := range []string{"chromium", "chromium-browser", "google-chrome", "headless-shell"} {
		if p, err := exec.LookPath(n); err == nil {
			return p
		}
	}
	t.Skip("no Chromium found; set BROWSER_TEST_CHROME to run the browser tests")
	return ""
}

var testToken = "glpat-" + strings.Repeat("Ab3_", 6)

const testPage = `<!doctype html><html><head><title>Access tokens</title></head><body>
<label for="name">Token name</label> <input id="name">
<input id="pw" type="password" value="hunter2">
<div id="out"></div>
<img src="https://not-allowed.example/pixel.png">
<iframe src="https://not-a-page.example/"></iframe>
</body></html>`

func startTest(t *testing.T) *Browser {
	t.Helper()
	chrome := chromePath(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, testPage)
	}))
	t.Cleanup(srv.Close)
	start, _ := url.Parse(srv.URL + "/tokens")
	hs, _ := ParseHosts([]string{"gitlab.com"})
	// BROWSER_TEST_DISPLAY (an X display, such as Xvfb's) runs the
	// tests with a window, as the setup browser runs in the cluster.
	b, err := Start(Config{StartURL: start, Hosts: hs, ChromePath: chrome, NoSandbox: true, Width: 800, Height: 600,
		Display: os.Getenv("BROWSER_TEST_DISPLAY"), testOrigin: srv.URL}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.Close)
	return b
}

func waitFor(t *testing.T, what string, f func() bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for !f() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func TestBrowserStreamsAndRefusesOtherHosts(t *testing.T) {
	b := startTest(t)
	ch, stop := b.Subscribe()
	defer stop()
	deadline := time.After(15 * time.Second)
	gotFrame := false
	for !gotFrame {
		select {
		case ev := <-ch:
			if ev.Type == "frame" && len(ev.Frame.JPEG) > 0 && ev.Frame.Width == 800 {
				gotFrame = true
			}
		case <-deadline:
			t.Fatal("no frame arrived")
		}
	}
	// The refused frame is shown; the refused picture is refused quietly.
	waitFor(t, "the refused page", func() bool { return b.State().Blocked == "not-a-page.example" })
	time.Sleep(500 * time.Millisecond)
	if got := b.State().Blocked; got != "not-a-page.example" {
		t.Errorf("Blocked = %q: only refused pages should be shown", got)
	}
	var loaded bool
	if err := b.eval(context.Background(), `document.querySelector('img').naturalWidth > 0`, &loaded); err != nil || loaded {
		t.Errorf("the picture from a refused host loaded (%v, %v)", loaded, err)
	}
	st := b.State()
	if !strings.HasSuffix(st.URL, "/tokens") || st.Host != "127.0.0.1" || st.Secure {
		t.Errorf("state = %+v", st)
	}
	if err := b.Navigate("https://example.org/"); err == nil {
		t.Error("navigating off the hosts should fail")
	}
}

func TestBrowserDoesntSayItIsAutomated(t *testing.T) {
	b := startTest(t)
	waitFor(t, "the page", func() bool {
		ok, _ := Eval[bool](context.Background(), b, `!!document.getElementById('name')`)
		return ok
	})
	webdriver, err := Eval[bool](context.Background(), b, "navigator.webdriver === true")
	if err != nil {
		t.Fatal(err)
	}
	if webdriver {
		t.Error("navigator.webdriver is true: bot checks refuse the browser")
	}
	if os.Getenv("BROWSER_TEST_DISPLAY") != "" {
		size, err := Eval[string](context.Background(), b, "innerWidth + 'x' + innerHeight")
		if err != nil {
			t.Fatal(err)
		}
		if size != "800x600" {
			t.Errorf("with a window the page is %s, not the panel's 800x600", size)
		}
		ua, err := Eval[string](context.Background(), b, "navigator.userAgent")
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(ua, "Headless") {
			t.Errorf("with a window the browser still says it is headless: %s", ua)
		}
	}
}

func TestBrowserInputOnlyOnThePersonsTurn(t *testing.T) {
	b := startTest(t)
	ctx := context.Background()
	waitFor(t, "the page", func() bool {
		ok, _ := Eval[bool](ctx, b, `!!document.getElementById('name')`)
		return ok
	})
	type box struct{ X, Y float64 }
	r, err := Eval[box](ctx, b, `(() => { const r = document.getElementById('name').getBoundingClientRect(); return {X: r.x + r.width/2, Y: r.y + r.height/2}; })()`)
	if err != nil {
		t.Fatal(err)
	}
	click := InputEvent{Kind: "mouse", Type: "down", X: r.X, Y: r.Y, Button: "left", Clicks: 1}
	if err := b.Input(ctx, click); !errors.Is(err, ErrNotYourTurn) {
		t.Fatalf("input on the agent's turn: %v", err)
	}
	if _, err := b.SetDriver(DriverPerson, "Your turn"); err != nil {
		t.Fatal(err)
	}
	waitCtx, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	if err := b.AgentTurn(waitCtx); err == nil {
		t.Error("the agent should wait while the person drives")
	}
	cancel()
	for _, e := range []InputEvent{click, {Kind: "mouse", Type: "up", X: r.X, Y: r.Y, Button: "left", Clicks: 1},
		{Kind: "key", Type: "down", Key: "w", Code: "KeyW", KeyCode: 87, Text: "w"}, {Kind: "key", Type: "up", Key: "w", Code: "KeyW", KeyCode: 87},
		{Kind: "text", Text: "b-ci"}} {
		if err := b.Input(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	v, err := Eval[string](ctx, b, `document.getElementById('name').value`)
	if err != nil || v != "wb-ci" {
		t.Errorf("value = %q, %v", v, err)
	}
	if _, err := b.SetDriver(DriverAgent, ""); err != nil {
		t.Fatal(err)
	}
	if err := b.AgentTurn(ctx); err != nil {
		t.Errorf("agent turn after hand back: %v", err)
	}
}

func TestBrowserMasksSecrets(t *testing.T) {
	b := startTest(t)
	ctx := context.Background()
	check := checkScript(b.cfg.mask())
	waitFor(t, "the mask stylesheet", func() bool {
		ok, _ := Eval[bool](ctx, b, `!!document.getElementById('__wb_mask_css')`)
		return ok
	})
	// A token shown as text and in a field is marked and covered.
	if _, err := Eval[bool](ctx, b, fmt.Sprintf(`(() => { const p = document.createElement('p'); p.id = 'tok'; p.textContent = 'Your token: %[1]s';
		document.getElementById('out').appendChild(p); document.getElementById('name').value = '%[1]s'; return true; })()`, testToken)); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the token to be masked", func() bool {
		ok, _ := Eval[bool](ctx, b, `document.getElementById('tok').hasAttribute('data-wb-mask') && document.getElementById('name').hasAttribute('data-wb-mask')`)
		return ok
	})
	if ok, err := Eval[bool](ctx, b, check); err != nil || !ok {
		t.Errorf("check with the token masked = %v, %v", ok, err)
	}
	// With the mask stripped, the check holds frames back.
	ok, err := Eval[bool](ctx, b, `(() => { document.getElementById('tok').removeAttribute('data-wb-mask');
		document.getElementById('__wb_mask_css').remove(); return `+check+`; })()`)
	if err != nil || ok {
		t.Errorf("check with the mask stripped = %v, %v; want false", ok, err)
	}
}

func TestNavigateDoesntEndOnAPageStillLoading(t *testing.T) {
	chrome := chromePath(t)
	hang := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/slow.png" {
			select { // like a bot check's page, it never finishes loading
			case <-hang:
			case <-r.Context().Done():
			}
			return
		}
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!doctype html><title>Checking</title><body><p id="c">Checking your browser</p><img src="/slow.png"></body>`)
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(hang) })
	start, _ := url.Parse(srv.URL + "/")
	hs, _ := ParseHosts([]string{"gitlab.com"})
	b, err := Start(Config{StartURL: start, Hosts: hs, ChromePath: chrome, NoSandbox: true, Width: 800, Height: 600,
		Display: os.Getenv("BROWSER_TEST_DISPLAY"), ActionTimeout: 2 * time.Second, testOrigin: srv.URL}, nil)
	if err != nil {
		t.Fatalf("a page still loading ended the start: %v", err)
	}
	t.Cleanup(b.Close)
	t0 := time.Now()
	if err := b.Navigate(srv.URL + "/again"); err != nil {
		t.Fatalf("a page still loading ended the navigation: %v", err)
	}
	if d := time.Since(t0); d > 10*time.Second {
		t.Errorf("Navigate waited %s", d)
	}
	ok, err := Eval[bool](context.Background(), b, `!!document.getElementById('c')`)
	if err != nil || !ok {
		t.Errorf("the page isn't there to act on: %v %v", ok, err)
	}
	if err := b.Navigate("https://example.org/"); err == nil {
		t.Error("navigating off the hosts should fail")
	}
}
