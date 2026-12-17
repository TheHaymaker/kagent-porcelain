package browser

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chromedp/chromedp"

	"github.com/thehaymaker/kagent-porcelain/tools/internal/mcpx/mcpxtest"
)

// The vendored axe-core is the release axe/README.md names, unchanged.
func TestVendoredAxe(t *testing.T) {
	sum := sha256.Sum256([]byte(axeSource))
	if got := hex.EncodeToString(sum[:]); got != axeSHA256 {
		t.Fatalf("axe/axe.min.js sha256 = %s, want %s; update axeSHA256 and axe/README.md together with the file", got, axeSHA256)
	}
	if !strings.HasPrefix(axeSource, "/*! axe v"+AxeVersion) {
		t.Fatalf("axe/axe.min.js is not axe-core %s", AxeVersion)
	}
}

func TestScreenSizeArgs(t *testing.T) {
	m := NewManager(Config{Width: 1280, Height: 800})
	defer m.Close()
	for _, c := range []struct {
		in   ScreenSizeIn
		want Viewport
	}{
		{ScreenSizeIn{Preset: "phone"}, Viewport{Width: 390, Height: 844, Mobile: true, Touch: true}},
		{ScreenSizeIn{Preset: "desktop"}, Viewport{Width: 1280, Height: 800}},
		{ScreenSizeIn{Width: 600, Height: 900, Mobile: true}, Viewport{Width: 600, Height: 900, Mobile: true, Touch: true}},
	} {
		got, err := c.in.viewport(m)
		if err != nil || got != c.want {
			t.Errorf("%+v: got %+v, %v", c.in, got, err)
		}
	}
	for _, bad := range []ScreenSizeIn{
		{},
		{Preset: "watch"},
		{Preset: "phone", Width: 400},
		{Width: 400},
		{Width: 100, Height: 800},
		{Width: 800, Height: 9000},
	} {
		if _, err := bad.viewport(m); err == nil {
			t.Errorf("%+v should be refused", bad)
		}
	}
}

func TestScreenSizeAndAccessibility(t *testing.T) {
	ta, m, cs := setup(t)
	var open OpenResult
	mcpxtest.MustOK(t, cs, "browser_open_page", map[string]any{"url": ta.app.URL + "/"}, &open)
	sess := open.Session

	// The test page has no viewport meta tag, so a phone lays it out wide.
	var v ViewportResult
	mcpxtest.MustOK(t, cs, "browser_set_screen_size", map[string]any{"session": sess, "preset": "phone"}, &v)
	if v.Width != 390 || !v.Mobile || v.LayoutWidth <= 390 || len(v.Notes) == 0 || !strings.Contains(v.Notes[0], "viewport meta tag") {
		t.Fatalf("phone = %+v", v)
	}
	v = ViewportResult{} // a fresh value: absent notes would not clear the old ones
	mcpxtest.MustOK(t, cs, "browser_set_screen_size", map[string]any{"session": sess, "preset": "desktop"}, &v)
	if v.LayoutWidth != 1280 || v.Mobile || len(v.Notes) != 0 {
		t.Fatalf("desktop = %+v", v)
	}
	mcpxtest.MustErr(t, cs, "browser_set_screen_size", map[string]any{"session": sess, "width": 100, "height": 800}, "320 to 2560")

	// No lang on <html> and an image without alt text.
	var a A11yResult
	mcpxtest.MustOK(t, cs, "browser_check_accessibility", map[string]any{"session": sess}, &a)
	rules := map[string]A11yViolation{}
	for _, v := range a.Violations {
		rules[v.Rule] = v
	}
	if _, ok := rules["html-has-lang"]; !ok {
		t.Errorf("html-has-lang not reported: %+v", a.Violations)
	}
	img, ok := rules["image-alt"]
	if !ok || img.Count != 1 || len(img.Examples) != 1 || !strings.Contains(img.Examples[0].HTML, "<img") {
		t.Errorf("image-alt = %+v", img)
	}
	if a.Engine != "axe-core "+AxeVersion || a.Passed == 0 || a.Elements < 2 {
		t.Errorf("result = %+v", a)
	}

	// axe ran in its own world: the page's scripts can neither see nor
	// replace it.
	s, err := m.Get(sess)
	if err != nil {
		t.Fatal(err)
	}
	if seen, err := run(s, s.m.cfg.ActionTimeout, chromedp.Evaluate[bool](`typeof window.axe !== 'undefined'`)); err != nil || seen {
		t.Errorf("axe visible to the page: %v, %v", seen, err)
	}

	// One part of the page: the heading breaks no rule.
	a = A11yResult{}
	mcpxtest.MustOK(t, cs, "browser_check_accessibility", map[string]any{"session": sess, "selector": "h1"}, &a)
	if len(a.Violations) != 0 {
		t.Errorf("h1 violations = %+v", a.Violations)
	}
	mcpxtest.MustErr(t, cs, "browser_check_accessibility", map[string]any{"session": sess, "selector": "#nothing-here"}, "could not find")
}

func TestRunScriptScreenSizeAndAccessibility(t *testing.T) {
	ta, m, _ := setup(t)
	out := t.TempDir()
	res, err := m.RunScript(Script{Steps: []Step{
		{Action: "open", URL: ta.app.URL + "/"},
		{Action: "set_screen_size", Preset: "phone"},
		{Action: "check_accessibility"},
		{Action: "screenshot", Name: "phone"},
	}}, out)
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != 4 || !res[1].OK || res[1].ScreenSize == nil || !res[2].OK || res[2].Accessibility == nil ||
		len(res[2].Accessibility.Violations) == 0 || !res[3].OK {
		b, _ := json.MarshalIndent(res, "", " ")
		t.Fatalf("results: %s", b)
	}
	if _, err := os.Stat(filepath.Join(out, "phone.png")); err != nil {
		t.Fatal(err)
	}
}
