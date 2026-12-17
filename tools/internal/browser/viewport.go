package browser

import (
	"fmt"
	"strings"
	"time"

	"github.com/chromedp/chromedp"
)

// Viewport bounds, in CSS pixels.
const (
	MinViewport = 320
	MaxViewport = 2560
)

// viewportPresets are the screen sizes a check can name. desktop is the
// server's configured size (it is filled in at call time).
var viewportPresets = map[string]Viewport{
	"phone":  {Width: 390, Height: 844, Mobile: true, Touch: true},
	"tablet": {Width: 820, Height: 1180, Mobile: true, Touch: true},
}

// Viewport is a screen size to emulate.
type Viewport struct {
	Width, Height int
	Mobile, Touch bool
}

// ViewportPreset returns the named preset; "desktop" is the configured size.
func (m *Manager) ViewportPreset(name string) (Viewport, error) {
	if name == "desktop" {
		return Viewport{Width: m.cfg.Width, Height: m.cfg.Height}, nil
	}
	v, ok := viewportPresets[name]
	if !ok {
		return Viewport{}, fmt.Errorf("unknown screen size %q; use one of %s, or give width and height", name, presetNames())
	}
	return v, nil
}

// ViewportResult is the result of SetViewport.
type ViewportResult struct {
	PageState
	Width       int      `json:"width" jsonschema:"the emulated screen width in CSS pixels"`
	Height      int      `json:"height" jsonschema:"the emulated screen height in CSS pixels"`
	Mobile      bool     `json:"mobile" jsonschema:"whether the page is told it is on a phone or tablet"`
	LayoutWidth int      `json:"layout_width" jsonschema:"the width the page lays itself out at"`
	ScrollWidth int      `json:"scroll_width" jsonschema:"how wide the page's content is; wider than layout_width means it scrolls sideways"`
	Notes       []string `json:"notes,omitempty" jsonschema:"what looks wrong at this size"`
}

type layout struct {
	Inner  int  `json:"inner"`
	Scroll int  `json:"scroll"`
	Meta   bool `json:"meta"`
}

// SetViewport resizes the session's screen (it stays that size until the
// next SetViewport, across navigations) and reports how the page fits it.
func (s *Session) SetViewport(v Viewport) (ViewportResult, error) {
	if v.Width < MinViewport || v.Width > MaxViewport || v.Height < MinViewport || v.Height > MaxViewport {
		return ViewportResult{}, fmt.Errorf("width and height must each be %d to %d", MinViewport, MaxViewport)
	}
	opts := []chromedp.EmulateViewportOption{chromedp.EmulateScale(1)}
	if v.Height >= v.Width {
		opts = append(opts, chromedp.EmulatePortrait)
	} else {
		opts = append(opts, chromedp.EmulateLandscape)
	}
	if v.Mobile {
		opts = append(opts, chromedp.EmulateMobile)
	}
	if v.Touch {
		opts = append(opts, chromedp.EmulateTouch)
	}
	if _, err := run(s, s.m.cfg.ActionTimeout, chromedp.EmulateViewport(int64(v.Width), int64(v.Height), opts...)); err != nil {
		return ViewportResult{}, fmt.Errorf("setting the screen size: %w", err)
	}
	s.settle()
	l, err := run(s, 5*time.Second, chromedp.Evaluate[layout](`({
  inner: window.innerWidth,
  scroll: document.documentElement ? document.documentElement.scrollWidth : 0,
  meta: !!document.querySelector('meta[name="viewport" i]')})`))
	if err != nil {
		return ViewportResult{}, fmt.Errorf("measuring the page: %w", err)
	}
	out := ViewportResult{
		PageState:   s.state(),
		Width:       v.Width,
		Height:      v.Height,
		Mobile:      v.Mobile,
		LayoutWidth: l.Inner,
		ScrollWidth: l.Scroll,
	}
	if v.Mobile && !l.Meta {
		out.Notes = append(out.Notes, "The page has no viewport meta tag, so phones lay it out as a desktop page and shrink it; add <meta name=\"viewport\" content=\"width=device-width, initial-scale=1\">.")
	} else if v.Mobile && l.Inner > v.Width {
		out.Notes = append(out.Notes, fmt.Sprintf("The page lays itself out %dpx wide on a %dpx screen; check its viewport meta tag.", l.Inner, v.Width))
	}
	if l.Scroll > l.Inner+1 {
		out.Notes = append(out.Notes, fmt.Sprintf("The content is %dpx wide on a %dpx layout, so it scrolls sideways; look for a fixed width, a wide table or a long unbroken word.", l.Scroll, l.Inner))
	}
	return out, nil
}

// presetNames lists the presets for messages.
func presetNames() string {
	return strings.Join([]string{"phone", "tablet", "desktop"}, ", ")
}
