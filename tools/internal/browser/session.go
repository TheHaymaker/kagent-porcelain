package browser

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/chromedp/cdproto/browser"
	"github.com/chromedp/cdproto/fetch"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
)

// Config is the server-side configuration. None of it comes from tool args.
type Config struct {
	// AllowedOrigins are the origin patterns a session may open (see
	// ParseOrigin). A session is then pinned to the one origin it opened
	// first, and every request to any other origin is refused.
	AllowedOrigins []OriginPattern
	// ChromePath is the Chromium binary; empty means look it up.
	ChromePath string
	// NoSandbox runs Chromium without its own sandbox. Needed when the
	// container cannot create user namespaces; the pod's seccomp profile,
	// non-root user and dropped capabilities still apply.
	NoSandbox bool
	// MaxSessions bounds concurrent browsers (each is its own process).
	MaxSessions int
	// IdleTimeout closes a session nobody used for this long.
	IdleTimeout time.Duration
	// ActionTimeout bounds one tool call's browser work.
	ActionTimeout time.Duration
	// Width and Height are the viewport size.
	Width, Height int
	// IDToken, if set, is called for a Google-signed ID token that is sent
	// as a bearer token to the session's origin only, so the browser passes
	// IAP as the verifier's service identity. The audience is IDTokenAudience,
	// or the session's origin when that is empty.
	IDToken         func(ctx context.Context, audience string) (string, error)
	IDTokenAudience string
	// ArtifactDir, if set, keeps a copy of every screenshot as
	// <dir>/<sha256>.png so evidence outlives the session.
	ArtifactDir string
	// Evidence, if set, stores every screenshot in a bucket so a check
	// can cite it and the requester can see it on the board.
	Evidence *Evidence
}

// Limits.
const (
	MaxTextBytes       = 32 << 10
	MaxScreenshotBytes = 4 << 20
	MaxBlockedReported = 20
)

// Validate fills defaults and checks the configuration.
func (c *Config) Validate() error {
	if len(c.AllowedOrigins) == 0 {
		return errors.New("browser: at least one allowed origin is required")
	}
	if c.MaxSessions <= 0 {
		c.MaxSessions = 4
	}
	if c.IdleTimeout <= 0 {
		c.IdleTimeout = 10 * time.Minute
	}
	if c.ActionTimeout <= 0 {
		c.ActionTimeout = 30 * time.Second
	}
	if c.Width <= 0 || c.Height <= 0 {
		c.Width, c.Height = 1280, 800
	}
	return nil
}

func (c *Config) allowed(u *url.URL) bool {
	for _, p := range c.AllowedOrigins {
		if p.Match(u) {
			return true
		}
	}
	return false
}

// proxyBypass turns the allowed origins into Chromium's proxy bypass list.
// With every other host sent to a proxy that does not exist, the browser as a
// whole (pop-ups, workers and WebSockets included, which request
// interception does not see) can reach only the allowed origins.
func (c *Config) proxyBypass() string {
	parts := []string{"<-loopback>"}
	for _, p := range c.AllowedOrigins {
		parts = append(parts, p.raw)
	}
	return strings.Join(parts, ";")
}

// Manager owns the browser sessions of one server.
type Manager struct {
	cfg      Config
	mu       sync.Mutex
	sessions map[string]*Session
	tokens   tokenCache
	done     chan struct{}
}

// NewManager starts a manager; Close stops every browser.
func NewManager(cfg Config) *Manager {
	m := &Manager{cfg: cfg, sessions: map[string]*Session{}, done: make(chan struct{})}
	go m.reap()
	return m
}

// Close ends all sessions.
func (m *Manager) Close() {
	select {
	case <-m.done:
	default:
		close(m.done)
	}
	m.mu.Lock()
	ss := m.sessions
	m.sessions = map[string]*Session{}
	m.mu.Unlock()
	for _, s := range ss {
		s.close()
	}
}

func (m *Manager) reap() {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-m.done:
			return
		case <-t.C:
			m.mu.Lock()
			var idle []*Session
			for id, s := range m.sessions {
				if time.Since(s.lastUsed()) > m.cfg.IdleTimeout {
					idle = append(idle, s)
					delete(m.sessions, id)
				}
			}
			m.mu.Unlock()
			for _, s := range idle {
				s.close()
			}
		}
	}
}

// Session is one isolated browser (its own process and profile) pinned to
// one origin.
type Session struct {
	ID     string
	m      *Manager
	origin *url.URL
	ctx    context.Context
	cancel context.CancelFunc

	mu      sync.Mutex // serialises actions
	stateMu sync.Mutex
	used    time.Time
	blocked []string
	tagSeq  int
}

func (s *Session) lastUsed() time.Time {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	return s.used
}

func (s *Session) touch() {
	s.stateMu.Lock()
	s.used = time.Now()
	s.stateMu.Unlock()
}

func (s *Session) noteBlocked(u string) {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	if len(s.blocked) < 200 {
		s.blocked = append(s.blocked, u)
	}
}

// takeBlocked returns (and forgets) the requests refused since the last call.
func (s *Session) takeBlocked() []string {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	out := s.blocked
	s.blocked = nil
	if len(out) > MaxBlockedReported {
		out = append(out[:MaxBlockedReported], fmt.Sprintf("… and %d more", len(out)-MaxBlockedReported))
	}
	return out
}

func (s *Session) close() {
	s.cancel()
}

// ErrNoSession is returned for an unknown or expired session id.
var ErrNoSession = errors.New("no such browser session (it may have been idle too long); open the page again with browser_open_page")

// Get returns a live session.
func (m *Manager) Get(id string) (*Session, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.sessions[id]
	if !ok {
		return nil, ErrNoSession
	}
	return s, nil
}

// CloseSession ends one session.
func (m *Manager) CloseSession(id string) bool {
	m.mu.Lock()
	s, ok := m.sessions[id]
	delete(m.sessions, id)
	m.mu.Unlock()
	if ok {
		s.close()
	}
	return ok
}

// checkURL validates a URL a tool wants to open.
func (m *Manager) checkURL(raw string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" || u.User != nil {
		return nil, fmt.Errorf("%q is not an absolute http(s) URL", raw)
	}
	if !m.cfg.allowed(u) {
		return nil, fmt.Errorf("%s is not an allowed origin; this browser may open only the app's preview (%s)", OriginOf(u), m.originList())
	}
	return u, nil
}

func (m *Manager) originList() string {
	var s []string
	for _, p := range m.cfg.AllowedOrigins {
		s = append(s, p.raw)
	}
	return strings.Join(s, ", ")
}

// New starts a browser pinned to u's origin.
func (m *Manager) New(u *url.URL) (*Session, error) {
	id := newID()
	s := &Session{ID: id, m: m, origin: &url.URL{Scheme: u.Scheme, Host: u.Host}, used: time.Now()}

	opts := append(chromedp.DefaultExecAllocatorOptions[:],
		chromedp.WindowSize(m.cfg.Width, m.cfg.Height),
		chromedp.ProxyServer("http://127.0.0.1:9"), // discard port: nothing listens
		chromedp.Flag("proxy-bypass-list", m.cfg.proxyBypass()),
		chromedp.Flag("disable-popup-blocking", false),
		chromedp.Flag("disable-features", "Translate,BlinkGenPropertyTrees,MediaRouter,OptimizationHints"),
	)
	if m.cfg.ChromePath != "" {
		opts = append(opts, chromedp.ExecPath(m.cfg.ChromePath))
	}
	if m.cfg.NoSandbox {
		opts = append(opts, chromedp.NoSandbox)
	}
	actx, acancel := chromedp.NewExecAllocator(context.Background(), opts...)
	cctx, ccancel := chromedp.NewContext(actx)
	s.ctx = cctx
	s.cancel = func() { ccancel(); acancel() }

	// The session joins the map only once it can be closed: the reaper and
	// Close may end it at any time from here on. No browser runs yet (the
	// allocator starts Chromium on the first Run, in start).
	m.mu.Lock()
	if len(m.sessions) >= m.cfg.MaxSessions {
		m.mu.Unlock()
		s.cancel()
		return nil, fmt.Errorf("%d browser sessions are already open; close one with browser_close_session", m.cfg.MaxSessions)
	}
	m.sessions[id] = s
	m.mu.Unlock()

	if err := s.start(); err != nil {
		m.CloseSession(id)
		return nil, fmt.Errorf("starting the browser: %w", err)
	}
	return s, nil
}

func newID() string {
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	return "bs_" + hex.EncodeToString(b)
}

// start launches the browser, refuses downloads and turns on request
// interception before any page loads.
func (s *Session) start() error {
	// The first Run starts the browser; it must not carry a timeout.
	if err := chromedp.Do(s.ctx); err != nil {
		return err
	}
	if _, err := chromedp.CallBrowser(s.ctx, browser.SetDownloadBehavior,
		browser.SetDownloadBehaviorParams{Behavior: browser.SetDownloadBehaviorBehaviorDeny}); err != nil {
		return err
	}
	events := chromedp.Events(s.ctx, fetch.RequestPaused)
	go func() {
		for ev, err := range events {
			if err != nil {
				return
			}
			s.handle(ev)
		}
	}()
	_, err := chromedp.Call(s.ctx, fetch.Enable, fetch.EnableParams{Patterns: []*fetch.RequestPattern{{URLPattern: "*"}}})
	return err
}

// handle decides one intercepted request: the session's origin passes (with
// the IAP bearer token when configured), inert schemes pass, all else fails.
func (s *Session) handle(ev fetch.EventRequestPaused) {
	ctx := s.ctx
	u, err := url.Parse(ev.Request.URL)
	switch {
	case err == nil && inertScheme(u):
		_, _ = chromedp.Call(ctx, fetch.ContinueRequest, fetch.ContinueRequestParams{RequestID: ev.RequestID})
	case err == nil && OriginOf(u) == OriginOf(s.origin):
		p := fetch.ContinueRequestParams{RequestID: ev.RequestID}
		if h, ok := s.authHeaders(ctx, ev.Request.Headers); ok {
			p.Headers = h
		}
		_, _ = chromedp.Call(ctx, fetch.ContinueRequest, p)
	default:
		shown := ev.Request.URL
		if u != nil {
			shown = OriginOf(u) + u.EscapedPath()
		}
		s.noteBlocked(clip(shown, 200))
		_, _ = chromedp.Call(ctx, fetch.FailRequest, fetch.FailRequestParams{RequestID: ev.RequestID, ErrorReason: network.ErrorReasonBlockedByClient})
	}
}

func (s *Session) authHeaders(ctx context.Context, in network.Headers) ([]*fetch.HeaderEntry, bool) {
	if s.m.cfg.IDToken == nil {
		return nil, false
	}
	aud := s.m.cfg.IDTokenAudience
	if aud == "" {
		aud = OriginOf(s.origin)
	}
	tok, err := s.m.tokens.get(ctx, aud, s.m.cfg.IDToken)
	if err != nil {
		return nil, false // the request goes without; IAP then refuses it visibly
	}
	var out []*fetch.HeaderEntry
	for k, v := range in {
		if strings.EqualFold(k, "Authorization") {
			return nil, false // the app sends its own; leave it alone
		}
		out = append(out, &fetch.HeaderEntry{Name: k, Value: fmt.Sprint(v)})
	}
	return append(out, &fetch.HeaderEntry{Name: "Authorization", Value: "Bearer " + tok}), true
}

// run executes one action under the session lock and the action timeout.
func run[T any](s *Session, timeout time.Duration, a chromedp.Action[T]) (T, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.touch()
	defer s.touch()
	ctx, cancel := context.WithTimeout(s.ctx, timeout)
	defer cancel()
	v, err := chromedp.Run(ctx, a)
	if err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return v, fmt.Errorf("timed out after %s", timeout)
	}
	return v, err
}

// PageState is returned by every action.
type PageState struct {
	Session string   `json:"session"`
	URL     string   `json:"url"`
	Title   string   `json:"title"`
	Blocked []string `json:"blocked,omitempty" jsonschema:"requests refused because they left the app's origin (since the last call)"`
}

func (s *Session) state() PageState {
	st := PageState{Session: s.ID}
	type loc struct {
		URL   string `json:"url"`
		Title string `json:"title"`
	}
	l, err := run(s, 5*time.Second, chromedp.Evaluate[loc](`({url: location.href, title: document.title})`))
	if err == nil {
		st.URL, st.Title = l.URL, clip(l.Title, 300)
	}
	st.Blocked = s.takeBlocked()
	return st
}

// OpenResult is the result of Open.
type OpenResult struct {
	PageState
	Status int `json:"status,omitempty" jsonschema:"HTTP status of the page"`
}

// Open navigates the session to u, which must be on its origin.
func (s *Session) Open(u *url.URL) (OpenResult, error) {
	if OriginOf(u) != OriginOf(s.origin) {
		return OpenResult{}, fmt.Errorf("this session is pinned to %s; open %s in a new session", OriginOf(s.origin), OriginOf(u))
	}
	resp, err := run(s, s.m.cfg.ActionTimeout+15*time.Second, chromedp.NavigateResponse(u.String()))
	if err != nil {
		blocked := s.takeBlocked()
		if strings.Contains(err.Error(), "ERR_BLOCKED_BY_CLIENT") || len(blocked) > 0 {
			hint := ""
			for _, b := range blocked {
				if strings.Contains(b, "accounts.google.com") {
					hint = " The page sent the browser to Google sign-in: the verifier's identity is not allowed through IAP for this preview."
				}
			}
			return OpenResult{}, fmt.Errorf("the page tried to leave the app's origin and was stopped (blocked: %s).%s", strings.Join(blocked, ", "), hint)
		}
		return OpenResult{}, err
	}
	out := OpenResult{PageState: s.state()}
	if resp != nil {
		out.Status = int(resp.Status)
	}
	return out, nil
}

// Target names an element: a CSS selector, or the visible text (for click)
// or label (for fill) a person would look for.
type Target struct {
	Selector string
	Text     string
}

// findJS marks the element a person would mean with data-wb-target and
// describes it. For clicks it looks at buttons, links and other controls by
// their visible text; for fields, at inputs by their label, placeholder or
// accessible name. Exact matches win over partial ones; hidden elements are
// skipped.
const findJS = `(function(sel, text, kind, tag) {
  const norm = s => (s || '').replace(/\s+/g, ' ').trim().toLowerCase();
  const visible = el => { const r = el.getBoundingClientRect(); const st = getComputedStyle(el);
    return r.width > 0 && r.height > 0 && st.visibility !== 'hidden' && st.display !== 'none'; };
  const fieldName = el => {
    const parts = [el.getAttribute('aria-label'), el.getAttribute('placeholder'), el.getAttribute('name'), el.id];
    if (el.labels) for (const l of el.labels) parts.unshift(l.innerText);
    const by = el.getAttribute('aria-labelledby');
    if (by) for (const id of by.split(/\s+/)) { const n = document.getElementById(id); if (n) parts.unshift(n.innerText); }
    return parts.map(norm).filter(Boolean);
  };
  let el = null;
  if (sel) {
    el = document.querySelector(sel);
  } else {
    const want = norm(text);
    const q = kind === 'fill'
      ? 'input:not([type=hidden]), textarea, select, [contenteditable=""], [contenteditable=true]'
      : 'a, button, [role=button], [role=link], [role=tab], [role=menuitem], [role=checkbox], input[type=submit], input[type=button], input[type=checkbox], input[type=radio], label, summary';
    let partial = null;
    for (const c of document.querySelectorAll(q)) {
      if (!visible(c)) continue;
      const names = kind === 'fill' ? fieldName(c) : [norm(c.innerText || c.value || c.getAttribute('aria-label') || c.getAttribute('title'))];
      if (names.includes(want)) { el = c; break; }
      if (!partial && names.some(n => n.includes(want))) partial = c;
    }
    el = el || partial;
  }
  if (!el) return {found: false};
  el.setAttribute('data-wb-target', tag);
  el.scrollIntoView({block: 'center'});
  return {found: true, tag: el.tagName.toLowerCase(), type: (el.getAttribute('type') || '').toLowerCase(),
          text: (el.innerText || el.value || '').slice(0, 200)};
})`

type found struct {
	Found bool   `json:"found"`
	Tag   string `json:"tag"`
	Type  string `json:"type"`
	Text  string `json:"text"`
}

func (s *Session) find(t Target, kind string) (found, string, error) {
	s.stateMu.Lock()
	s.tagSeq++
	tag := fmt.Sprintf("t%d", s.tagSeq)
	s.stateMu.Unlock()
	expr := fmt.Sprintf("%s(%s, %s, %s, %s)", findJS, jsString(t.Selector), jsString(t.Text), jsString(kind), jsString(tag))
	var f found
	// Poll briefly: pages often render controls just after load.
	deadline := time.Now().Add(min(s.m.cfg.ActionTimeout, 10*time.Second))
	for {
		var err error
		f, err = run(s, 5*time.Second, chromedp.Evaluate[found](expr))
		if err != nil {
			if strings.Contains(err.Error(), "SyntaxError") || strings.Contains(err.Error(), "is not a valid selector") {
				return f, "", fmt.Errorf("selector %q is not valid CSS", clip(t.Selector, 80))
			}
			return f, "", err
		}
		if f.Found || time.Now().After(deadline) {
			break
		}
		time.Sleep(250 * time.Millisecond)
	}
	if !f.Found {
		what := "selector " + clip(t.Selector, 80)
		if t.Selector == "" {
			what = fmt.Sprintf("a visible %s named %q", map[string]string{"click": "control", "fill": "field"}[kind], clip(t.Text, 80))
		}
		return f, "", fmt.Errorf("could not find %s on the page", what)
	}
	return f, `[data-wb-target="` + tag + `"]`, nil
}

// ClickResult is the result of Click.
type ClickResult struct {
	PageState
	Clicked string `json:"clicked" jsonschema:"the text of the element clicked"`
}

// Click clicks an element with a real mouse event.
func (s *Session) Click(t Target) (ClickResult, error) {
	f, css, err := s.find(t, "click")
	if err != nil {
		return ClickResult{}, err
	}
	if _, err := run(s, s.m.cfg.ActionTimeout, chromedp.Click(chromedp.CSS(css), chromedp.NodeVisible)); err != nil {
		return ClickResult{}, fmt.Errorf("clicking: %w", err)
	}
	s.settle()
	return ClickResult{PageState: s.state(), Clicked: clip(strings.TrimSpace(f.Text), 200)}, nil
}

// settle gives a click's navigation or re-render a moment to start and
// finish, so the next read sees its effect.
func (s *Session) settle() {
	_, _ = run(s, 5*time.Second, chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
		select {
		case <-time.After(300 * time.Millisecond):
		case <-ctx.Done():
		}
		return nil
	}))
	_, _ = run(s, 10*time.Second, chromedp.Poll[bool](`document.readyState === 'complete'`))
}

// Fill types value into a field the way a person would. Selects choose the
// option whose text or value matches; checkboxes and radios are clicked.
func (s *Session) Fill(t Target, value string) (PageState, error) {
	f, css, err := s.find(t, "fill")
	if err != nil {
		return PageState{}, err
	}
	switch {
	case f.Type == "file":
		return PageState{}, errors.New("file inputs cannot be filled: the browser has no files to give")
	case f.Type == "checkbox" || f.Type == "radio":
		return PageState{}, errors.New("this is a checkbox or radio button: use browser_click_element on it")
	case f.Tag == "select":
		ok, err := run(s, s.m.cfg.ActionTimeout, chromedp.Evaluate[bool](fmt.Sprintf(`(function(css, v){
  const el = document.querySelector(css); const want = v.trim().toLowerCase();
  for (const o of el.options) {
    if (o.value.toLowerCase() === want || o.text.trim().toLowerCase() === want) {
      el.value = o.value; el.dispatchEvent(new Event('input', {bubbles: true})); el.dispatchEvent(new Event('change', {bubbles: true})); return true;
    }
  }
  return false;
})(%s, %s)`, jsString(css), jsString(value))))
		if err != nil {
			return PageState{}, err
		}
		if !ok {
			return PageState{}, fmt.Errorf("the list has no option %q", clip(value, 80))
		}
	default:
		clear := fmt.Sprintf(`(function(css){ const el = document.querySelector(css); el.focus();
  if ('value' in el) { el.value = ''; } else { el.textContent = ''; }
  el.dispatchEvent(new Event('input', {bubbles: true})); return true; })(%s)`, jsString(css))
		if _, err := run(s, s.m.cfg.ActionTimeout, chromedp.Evaluate[bool](clear)); err != nil {
			return PageState{}, err
		}
		if _, err := run(s, s.m.cfg.ActionTimeout, chromedp.SendKeys(chromedp.CSS(css), value)); err != nil {
			return PageState{}, fmt.Errorf("typing: %w", err)
		}
	}
	return s.state(), nil
}

// TextResult is the result of Text.
type TextResult struct {
	PageState
	Text      string `json:"text"`
	Truncated bool   `json:"truncated,omitempty"`
}

// Text returns the visible text of the page or of one element.
func (s *Session) Text(selector string) (TextResult, error) {
	expr := `document.body ? document.body.innerText : ''`
	if selector != "" {
		expr = fmt.Sprintf(`(function(css){ const el = document.querySelector(css); return el ? el.innerText : null; })(%s)`, jsString(selector))
	}
	txt, err := run(s, s.m.cfg.ActionTimeout, chromedp.Evaluate[*string](expr))
	if err != nil {
		return TextResult{}, err
	}
	if txt == nil {
		return TextResult{}, fmt.Errorf("could not find selector %s on the page", clip(selector, 80))
	}
	out := TextResult{PageState: s.state(), Text: *txt}
	if len(out.Text) > MaxTextBytes {
		out.Text, out.Truncated = clip(out.Text, MaxTextBytes), true
	}
	return out, nil
}

// Screenshot is a captured PNG.
type Screenshot struct {
	PageState
	Ref       string `json:"ref" jsonschema:"evidence reference: sha256 of the PNG"`
	Path      string `json:"path,omitempty" jsonschema:"where the server kept a copy, if it keeps artifacts"`
	Stored    bool   `json:"stored,omitempty" jsonschema:"true when the screenshot is kept as evidence: cite its ref in the check's evidence"`
	NotStored string `json:"not_stored,omitempty" jsonschema:"why the screenshot could not be kept as evidence; describe what it shows in words instead"`
	Bytes     int    `json:"bytes"`
	PNGBase64 string `json:"png_base64"`
	png       []byte
}

// Shot captures the viewport, or the whole page.
func (s *Session) Shot(fullPage bool) (Screenshot, error) {
	a := chromedp.CaptureScreenshot()
	if fullPage {
		a = chromedp.FullScreenshot(100)
	}
	png, err := run(s, s.m.cfg.ActionTimeout, a)
	if err != nil {
		return Screenshot{}, err
	}
	if len(png) > MaxScreenshotBytes {
		return Screenshot{}, fmt.Errorf("the screenshot is %d bytes, over the %d limit; take the visible part only (full_page false)", len(png), MaxScreenshotBytes)
	}
	sum := sha256.Sum256(png)
	out := Screenshot{PageState: s.state(), Ref: "sha256:" + hex.EncodeToString(sum[:]), Bytes: len(png), png: png}
	if dir := s.m.cfg.ArtifactDir; dir != "" {
		p := filepath.Join(dir, hex.EncodeToString(sum[:])+".png")
		if err := os.WriteFile(p, png, 0o640); err != nil {
			return Screenshot{}, fmt.Errorf("keeping the screenshot: %w", err)
		}
		out.Path = p
	}
	if e := s.m.cfg.Evidence; e != nil {
		// A screenshot that could not be kept is still returned: the check
		// can go on, it just cannot cite it for the board.
		if err := e.Put(context.Background(), sum[:], png); err != nil {
			out.NotStored = err.Error()
		} else {
			out.Stored = true
		}
	}
	return out, nil
}

// WaitResult is the result of WaitFor.
type WaitResult struct {
	PageState
	Found     bool `json:"found"`
	ElapsedMS int  `json:"elapsed_ms"`
}

// WaitFor waits until a selector is visible or text appears on the page.
func (s *Session) WaitFor(t Target, timeout time.Duration) (WaitResult, error) {
	cond := fmt.Sprintf(`(function(css, text){
  if (css) { const el = document.querySelector(css); if (!el) return false; const r = el.getBoundingClientRect(); return r.width > 0 && r.height > 0; }
  const norm = s => (s || '').replace(/\s+/g, ' ').toLowerCase();
  return !!document.body && norm(document.body.innerText).includes(norm(text).trim());
})(%s, %s)`, jsString(t.Selector), jsString(t.Text))
	start := time.Now()
	found := false
	for {
		ok, err := run(s, 5*time.Second, chromedp.Evaluate[bool](cond))
		if err != nil && strings.Contains(err.Error(), "not a valid selector") {
			return WaitResult{}, fmt.Errorf("selector %q is not valid CSS", clip(t.Selector, 80))
		}
		if ok {
			found = true
			break
		}
		if time.Since(start) > timeout {
			break
		}
		time.Sleep(250 * time.Millisecond)
	}
	return WaitResult{PageState: s.state(), Found: found, ElapsedMS: int(time.Since(start).Milliseconds())}, nil
}

// jsString quotes s as a JavaScript string literal.
func jsString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := n
	for cut > 0 && s[cut]&0xC0 == 0x80 {
		cut--
	}
	return s[:cut] + "…"
}
