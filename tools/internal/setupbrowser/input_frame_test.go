package setupbrowser

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
)

// The Cloudflare check GitLab.com shows is a checkbox in a frame from
// another site. A person's click on the stream has to reach it as a real
// click: one with isTrusted set, at the right spot, and with screen
// coordinates that aren't the frame's own.
func TestClickReachesACrossSiteFrame(t *testing.T) {
	chrome := chromePath(t)
	frame := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!doctype html><html><body style="margin:0">
<input id="cb" type="checkbox" style="position:absolute;left:20px;top:20px;width:30px;height:30px;margin:0">
<script>
const seen = [];
for (const t of ["pointerdown","mousedown","pointerup","mouseup","click"]) {
  addEventListener(t, e => seen.push([t, e.isTrusted, e.clientX, e.clientY, e.screenX, e.screenY, e.detail].join(":")), true);
}
document.getElementById("cb").addEventListener("change", () => parent.postMessage({checked: true, seen}, "*"));
addEventListener("click", () => setTimeout(() => parent.postMessage({checked: document.getElementById("cb").checked, seen}, "*"), 50), true);
</script></body></html>`)
	}))
	t.Cleanup(frame.Close)
	// Another site: localhost, not 127.0.0.1, so Chrome puts the frame in
	// its own process as it does Cloudflare's.
	fu, _ := url.Parse(frame.URL)
	frameOrigin := "http://localhost:" + fu.Port()
	top := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, `<!doctype html><html><head><title>Check</title></head><body style="margin:0">
<iframe id="f" src="%s/frame" style="position:absolute;left:100px;top:150px;width:300px;height:80px;border:0"></iframe>
<script>window.got = null; addEventListener("message", e => { window.got = e.data; });</script>
</body></html>`, frameOrigin)
	}))
	t.Cleanup(top.Close)
	start, _ := url.Parse(top.URL + "/check")
	hs, _ := ParseHosts([]string{"gitlab.com"})
	b, err := Start(Config{StartURL: start, Hosts: hs, ChromePath: chrome, NoSandbox: true, Width: 800, Height: 600,
		Display: os.Getenv("BROWSER_TEST_DISPLAY"), testOrigin: top.URL, testFrameOrigin: frameOrigin}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.Close)
	ctx := context.Background()
	waitFor(t, "the frame", func() bool {
		ok, _ := Eval[bool](ctx, b, `(() => { try { return document.getElementById('f').contentWindow.length >= 0 && performance.getEntriesByType('resource').some(r => r.name.includes('/frame')) } catch (e) { return false } })()`)
		return ok
	})
	time.Sleep(500 * time.Millisecond)
	if _, err := b.SetDriver(DriverPerson, "Your turn"); err != nil {
		t.Fatal(err)
	}
	// The checkbox's middle: the frame's corner plus 35, 35.
	x, y := 100.0+35, 150.0+35
	for _, e := range []InputEvent{
		{Kind: "mouse", Type: "move", X: x - 10, Y: y - 5},
		{Kind: "mouse", Type: "move", X: x, Y: y},
		{Kind: "mouse", Type: "down", X: x, Y: y, Button: "left", Clicks: 1},
		{Kind: "mouse", Type: "up", X: x, Y: y, Button: "left", Clicks: 1},
	} {
		if err := b.Input(ctx, e); err != nil {
			t.Fatalf("%+v: %v", e, err)
		}
		time.Sleep(30 * time.Millisecond)
	}
	var got string
	waitFor(t, "the frame's report", func() bool {
		got, _ = Eval[string](ctx, b, `window.got ? JSON.stringify(window.got) : ""`)
		return got != ""
	})
	t.Logf("frame saw: %s", got)
	if !strings.Contains(got, `"checked":true`) {
		t.Errorf("the checkbox in the cross-site frame wasn't ticked: %s", got)
	}
	if !strings.Contains(got, "click:true") {
		t.Errorf("no trusted click reached the frame: %s", got)
	}
}
