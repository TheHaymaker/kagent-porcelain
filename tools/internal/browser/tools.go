// Package browser implements browser-mcp: a headless Chromium, driven with
// chromedp, that a Verifier agent uses to try a running preview the way its
// requester would (open, click, type, read, screenshot). Each session is its
// own browser process and profile, pinned to the one allowed origin it
// opened; every request to any other origin is refused, both by request
// interception in the page and by a dead proxy for everything the browser
// does outside it.
package browser

import (
	"context"
	"encoding/base64"
	"fmt"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/thehaymaker/kagent-porcelain/tools/internal/mcpx"
	"github.com/thehaymaker/kagent-porcelain/tools/internal/validate"
)

// MaxRequestBytes bounds MCP request bodies; arguments are small.
const MaxRequestBytes = 256 << 10

// Instructions is advertised to MCP clients.
const Instructions = `A headless browser for trying a Workbench app's test version the way its requester would.
Start with browser_open_page (it returns a session id), then browser_click_element, browser_fill_field, browser_wait_for and browser_read_text, and browser_take_screenshot for evidence. Close the session when done.
Only the app's preview origin can be opened; anything else the page tries to load is refused and listed under "blocked".
Prefer finding things by the text a person sees (a button's label, a field's label) over CSS selectors.`

// Register adds the browser tools to s.
func Register(s *mcpx.Server, m *Manager) {
	mcpx.AddTool(s, &mcp.Tool{
		Name: "browser_open_page",
		Description: "Open a URL on the app's preview origin. Without a session, starts a new browser (returns its session id); " +
			"with one, navigates it (same origin only).",
		Annotations: mcpx.Mutating("Open page", false, false, false),
	}, m.open)
	mcpx.AddTool(s, &mcp.Tool{
		Name:        "browser_click_element",
		Description: "Click a button, link or other control, found by its visible text (preferred) or a CSS selector.",
		Annotations: mcpx.Mutating("Click", false, false, false),
	}, m.click)
	mcpx.AddTool(s, &mcp.Tool{
		Name:        "browser_fill_field",
		Description: "Type into a field (replacing what is there), found by its label or placeholder (preferred) or a CSS selector. For a drop-down list, value is the option to choose.",
		Annotations: mcpx.Mutating("Fill field", false, true, false),
	}, m.fill)
	mcpx.AddTool(s, &mcp.Tool{
		Name:        "browser_read_text",
		Description: fmt.Sprintf("Read the visible text of the page, or of one element by CSS selector (at most %d bytes).", MaxTextBytes),
		Annotations: mcpx.ReadOnly("Read text", false),
	}, m.text)
	mcpx.AddTool(s, &mcp.Tool{
		Name:        "browser_take_screenshot",
		Description: "Take a PNG screenshot of what is on screen (or the whole page) as evidence. Returns the PNG as base64 and a sha256 ref to cite.",
		Annotations: mcpx.ReadOnly("Screenshot", false),
	}, m.screenshot)
	mcpx.AddTool(s, &mcp.Tool{
		Name:        "browser_wait_for",
		Description: "Wait until some text appears on the page, or a CSS selector is visible (up to 30 seconds). Returns found: false on timeout rather than failing.",
		Annotations: mcpx.ReadOnly("Wait for", false),
	}, m.waitFor)
	mcpx.AddTool(s, &mcp.Tool{
		Name:        "browser_close_session",
		Description: "Close a browser session and throw away its cookies and storage.",
		Annotations: mcpx.Mutating("Close browser session", false, true, false),
	}, m.closeTool)
}

// SessionIn names a session.
type SessionIn struct {
	Session string `json:"session" jsonschema:"session id from browser_open_page"`
}

func (in SessionIn) check() error {
	return validate.Text("session", in.Session, true, 64)
}

// OpenIn are the arguments of browser_open_page.
type OpenIn struct {
	URL     string `json:"url" jsonschema:"full URL on the app's preview origin"`
	Session string `json:"session,omitempty" jsonschema:"an open session to navigate; omit to start a new one"`
}

func (m *Manager) open(_ context.Context, _ mcpx.Call, in OpenIn) (OpenResult, error) {
	if err := validate.Text("url", in.URL, true, 2048); err != nil {
		return OpenResult{}, err
	}
	u, err := m.checkURL(in.URL)
	if err != nil {
		return OpenResult{}, validate.Errorf("url", "%v", err)
	}
	if in.Session != "" {
		s, err := m.Get(in.Session)
		if err != nil {
			return OpenResult{}, err
		}
		return s.Open(u)
	}
	s, err := m.New(u)
	if err != nil {
		return OpenResult{}, err
	}
	out, err := s.Open(u)
	if err != nil {
		// The caller never learns this session's id, so it could never close
		// it: a failed first page would hold a browser until the idle reaper,
		// and a few of them would fill MaxSessions.
		m.CloseSession(s.ID)
		return OpenResult{}, err
	}
	return out, nil
}

// ElementIn names an element by text or selector.
type ElementIn struct {
	Session  string `json:"session" jsonschema:"session id from browser_open_page"`
	Text     string `json:"text,omitempty" jsonschema:"the visible text of the control, e.g. Add task"`
	Selector string `json:"selector,omitempty" jsonschema:"a CSS selector, when there is no clear text"`
}

func (in ElementIn) target(textField string) (Target, error) {
	if err := (SessionIn{in.Session}).check(); err != nil {
		return Target{}, err
	}
	if (in.Text == "") == (in.Selector == "") {
		return Target{}, validate.Errorf(textField, "give exactly one of %s or selector", textField)
	}
	if err := validate.Text(textField, in.Text, false, 200); err != nil {
		return Target{}, err
	}
	if err := validate.Text("selector", in.Selector, false, 500); err != nil {
		return Target{}, err
	}
	return Target{Selector: in.Selector, Text: in.Text}, nil
}

func (m *Manager) click(_ context.Context, _ mcpx.Call, in ElementIn) (ClickResult, error) {
	t, err := in.target("text")
	if err != nil {
		return ClickResult{}, err
	}
	s, err := m.Get(in.Session)
	if err != nil {
		return ClickResult{}, err
	}
	return s.Click(t)
}

// FillIn are the arguments of browser_fill_field.
type FillIn struct {
	Session  string `json:"session" jsonschema:"session id from browser_open_page"`
	Label    string `json:"label,omitempty" jsonschema:"the field's label or placeholder, e.g. Title"`
	Selector string `json:"selector,omitempty" jsonschema:"a CSS selector, when there is no clear label"`
	Value    string `json:"value" jsonschema:"what to type, or the option to choose"`
}

func (m *Manager) fill(_ context.Context, _ mcpx.Call, in FillIn) (PageState, error) {
	t, err := ElementIn{Session: in.Session, Text: in.Label, Selector: in.Selector}.target("label")
	if err != nil {
		return PageState{}, err
	}
	if err := validate.Text("value", in.Value, false, 4096); err != nil {
		return PageState{}, err
	}
	s, err := m.Get(in.Session)
	if err != nil {
		return PageState{}, err
	}
	return s.Fill(t, in.Value)
}

// TextIn are the arguments of browser_read_text.
type TextIn struct {
	Session  string `json:"session" jsonschema:"session id from browser_open_page"`
	Selector string `json:"selector,omitempty" jsonschema:"CSS selector of one element; omit for the whole page"`
}

func (m *Manager) text(_ context.Context, _ mcpx.Call, in TextIn) (TextResult, error) {
	if err := (SessionIn{in.Session}).check(); err != nil {
		return TextResult{}, err
	}
	if err := validate.Text("selector", in.Selector, false, 500); err != nil {
		return TextResult{}, err
	}
	s, err := m.Get(in.Session)
	if err != nil {
		return TextResult{}, err
	}
	return s.Text(in.Selector)
}

// ScreenshotIn are the arguments of browser_take_screenshot.
type ScreenshotIn struct {
	Session  string `json:"session" jsonschema:"session id from browser_open_page"`
	FullPage bool   `json:"full_page,omitempty" jsonschema:"the whole page rather than what fits on screen"`
}

func (m *Manager) screenshot(_ context.Context, _ mcpx.Call, in ScreenshotIn) (Screenshot, error) {
	if err := (SessionIn{in.Session}).check(); err != nil {
		return Screenshot{}, err
	}
	s, err := m.Get(in.Session)
	if err != nil {
		return Screenshot{}, err
	}
	shot, err := s.Shot(in.FullPage)
	if err != nil {
		return Screenshot{}, err
	}
	shot.PNGBase64 = encodeB64(shot.png)
	return shot, nil
}

// WaitIn are the arguments of browser_wait_for.
type WaitIn struct {
	Session        string `json:"session" jsonschema:"session id from browser_open_page"`
	Text           string `json:"text,omitempty" jsonschema:"text to wait for anywhere on the page"`
	Selector       string `json:"selector,omitempty" jsonschema:"CSS selector to wait for (visible)"`
	TimeoutSeconds int    `json:"timeout_seconds,omitempty" jsonschema:"default 10, max 30"`
}

func (m *Manager) waitFor(_ context.Context, _ mcpx.Call, in WaitIn) (WaitResult, error) {
	t, err := ElementIn{Session: in.Session, Text: in.Text, Selector: in.Selector}.target("text")
	if err != nil {
		return WaitResult{}, err
	}
	s, err := m.Get(in.Session)
	if err != nil {
		return WaitResult{}, err
	}
	return s.WaitFor(t, time.Duration(validate.Bounded(in.TimeoutSeconds, 10, 30))*time.Second)
}

// CloseOut is the result of browser_close_session.
type CloseOut struct {
	Closed bool `json:"closed" jsonschema:"false if the session was already gone"`
}

func (m *Manager) closeTool(_ context.Context, _ mcpx.Call, in SessionIn) (CloseOut, error) {
	if err := in.check(); err != nil {
		return CloseOut{}, err
	}
	return CloseOut{Closed: m.CloseSession(in.Session)}, nil
}

func encodeB64(b []byte) string { return base64.StdEncoding.EncodeToString(b) }
