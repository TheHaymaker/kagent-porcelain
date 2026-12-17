package setupbrowser

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"net/url"
	"sync"
	"sync/atomic"
	"time"

	"github.com/chromedp/cdproto/browser"
	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/fetch"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
)

// Config is the browser's configuration. It comes from the pod spec that
// Workbench writes for one setup run; nothing in it comes from the page.
type Config struct {
	// StartURL is the first page; its host must be in Hosts.
	StartURL *url.URL
	// Hosts are the only hosts the browser may load from.
	Hosts Hosts
	// Proxy is the setup egress proxy (host:port, an address, not a name)
	// every request goes through. Empty sends every host not in Hosts to a
	// proxy that does not exist and lets the rest out directly (tests and
	// local runs); in the cluster it is always set, and the proxy, not the
	// browser, decides which hosts and addresses a tunnel may open.
	Proxy string
	// ChromePath is the Chromium binary; empty means look it up.
	ChromePath string
	// NoSandbox runs Chromium without its own sandbox (see browser-mcp).
	NoSandbox bool
	// Display is an X display (such as ":99", a virtual screen from Xvfb)
	// to run Chromium on with a window, as a person's browser runs,
	// instead of headless. GitLab.com's Cloudflare check never passes a
	// headless browser. Empty runs headless (tests and local runs).
	Display string
	// Width and Height are the viewport in CSS pixels.
	Width, Height int
	// Quality is the JPEG quality of the frames (1 to 100).
	Quality int
	// ActionTimeout bounds one browser step.
	ActionTimeout time.Duration
	// SecretPatterns are what the mask looks for (see mask.go).
	SecretPatterns []string
	// MaskSelectors are extra CSS selectors always masked.
	MaskSelectors []string

	// testOrigin, set only by tests, is one more origin (an httptest
	// server on loopback) the browser may load.
	testOrigin string
	// testFrameOrigin, set only by tests, is a second loopback origin, for
	// a cross-site frame like the Cloudflare check's.
	testFrameOrigin string
}

func (c *Config) allows(u *url.URL) bool {
	if u != nil && u.Host != "" {
		if o := u.Scheme + "://" + u.Host; (c.testOrigin != "" && o == c.testOrigin) || (c.testFrameOrigin != "" && o == c.testFrameOrigin) {
			return true
		}
	}
	return c.Hosts.Allows(u)
}

// Validate fills defaults and checks the configuration.
func (c *Config) Validate() error {
	if c.StartURL == nil {
		return errors.New("setup browser: a start URL is required")
	}
	if len(c.Hosts) == 0 {
		return errors.New("setup browser: at least one host is required")
	}
	if !c.allows(c.StartURL) {
		return fmt.Errorf("setup browser: the start URL's host %s is not in the allowed hosts", c.StartURL.Host)
	}
	if c.Proxy != "" {
		ap, err := netip.ParseAddrPort(c.Proxy)
		if err != nil || ap.Port() == 0 {
			return fmt.Errorf("setup browser: the proxy %q must be an address and port, e.g. 10.4.0.9:3128", c.Proxy)
		}
	}
	if c.Width <= 0 || c.Height <= 0 {
		c.Width, c.Height = 1280, 800
	}
	if c.Width > 1920 || c.Height > 1200 {
		return errors.New("setup browser: the viewport is at most 1920 by 1200")
	}
	if c.Quality <= 0 || c.Quality > 100 {
		c.Quality = 60
	}
	if c.ActionTimeout <= 0 {
		c.ActionTimeout = 30 * time.Second
	}
	if len(c.SecretPatterns) == 0 {
		c.SecretPatterns = DefaultSecretPatterns
	}
	return checkPatterns(c.SecretPatterns)
}

func (c *Config) mask() maskConfig {
	return maskConfig{Patterns: c.SecretPatterns, Selectors: c.MaskSelectors}
}

// Driver says who has the page: Workbench's recipe, or the person.
type Driver string

// Drivers.
const (
	DriverAgent  Driver = "agent"
	DriverPerson Driver = "person"
)

// State is what the panel shows around the frames. URL and Host come from
// the browser's main frame, never from the page's own text.
type State struct {
	URL    string `json:"url"`  // scheme, host and path; no query
	Host   string `json:"host"` // the host the page is really on
	Secure bool   `json:"secure"`
	Title  string `json:"title,omitempty"`
	Driver Driver `json:"driver"`
	// Prompt says what the driver is doing, or what the person should do.
	Prompt string `json:"prompt,omitempty"`
	// Held is true while frames are held back because a secret might show.
	Held bool `json:"held,omitempty"`
	// Blocked is the last host the browser refused to load.
	Blocked string `json:"blocked,omitempty"`
	// Step is the recipe step under way, if any.
	Step string `json:"step,omitempty"`
	// TokenReady is true once a new token is on the page to capture.
	TokenReady bool `json:"token_ready,omitempty"`
	// Recipe is the recipe under way or last run; RecipeDone and
	// RecipeError say how it ended.
	Recipe      string `json:"recipe,omitempty"`
	RecipeDone  bool   `json:"recipe_done,omitempty"`
	RecipeError string `json:"recipe_error,omitempty"`
	// Ended is true once the browser has closed.
	Ended bool `json:"ended,omitempty"`
}

// Frame is one screencast image.
type Frame struct {
	Seq    int64  `json:"seq"`
	JPEG   []byte `json:"jpeg"`
	Width  int    `json:"width"`  // the viewport in CSS pixels the image shows
	Height int    `json:"height"` // (input coordinates are in these units)
}

// Event is one message on the stream: a frame or a state.
type Event struct {
	Type  string `json:"type"` // "frame" or "state"
	Frame *Frame `json:"frame,omitempty"`
	State *State `json:"state,omitempty"`
}

// Errors.
var (
	ErrNotYourTurn = errors.New("the person does not have control")
	ErrClosed      = errors.New("the browser has closed")
)

// Browser is one setup run's Chromium.
type Browser struct {
	cfg    Config
	log    *slog.Logger
	ctx    context.Context
	cancel context.CancelFunc
	hub    *hub

	mu        sync.Mutex
	st        State
	mainFrame cdp.FrameID
	turn      chan struct{} // closed while the agent may act

	seq     atomic.Int64
	active  atomic.Int64 // unix nanos of the last input or control
	done    chan struct{}
	closeMu sync.Once
}

// Start launches Chromium and opens the start URL.
func Start(cfg Config, log *slog.Logger) (*Browser, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if log == nil {
		log = slog.Default()
	}
	proxy := []chromedp.ExecAllocatorOption{
		chromedp.ProxyServer("http://127.0.0.1:9"), // discard port: nothing listens
		chromedp.Flag("proxy-bypass-list", cfg.Hosts.bypass()),
	}
	if cfg.Proxy != "" {
		// Everything through the egress proxy; nothing bypasses it.
		proxy = []chromedp.ExecAllocatorOption{chromedp.ProxyServer("http://" + cfg.Proxy)}
	}
	opts := append(chromedp.DefaultExecAllocatorOptions[:], proxy...)
	opts = append(opts, chromedp.WindowSize(cfg.Width, cfg.Height))
	for name, v := range launchFlags(cfg) {
		opts = append(opts, chromedp.Flag(name, v))
	}
	if cfg.Display != "" {
		opts = append(opts, chromedp.Env("DISPLAY="+cfg.Display))
	}
	if cfg.ChromePath != "" {
		opts = append(opts, chromedp.ExecPath(cfg.ChromePath))
	}
	if cfg.NoSandbox {
		opts = append(opts, chromedp.NoSandbox)
	}
	actx, acancel := chromedp.NewExecAllocator(context.Background(), opts...)
	cctx, ccancel := chromedp.NewContext(actx)
	b := &Browser{
		cfg: cfg, log: log, ctx: cctx, hub: newHub(),
		cancel: func() { ccancel(); acancel() },
		st:     State{Driver: DriverAgent},
		turn:   make(chan struct{}),
		done:   make(chan struct{}),
	}
	close(b.turn) // the agent drives first
	b.touch()
	if err := b.start(); err != nil {
		b.Close()
		return nil, fmt.Errorf("starting the browser: %w", err)
	}
	return b, nil
}

// launchFlags are the Chromium flags set over chromedp's defaults. A
// false value removes a default.
func launchFlags(cfg Config) map[string]any {
	f := map[string]any{
		"disable-popup-blocking": false,
		"disable-features": "Translate,BlinkGenPropertyTrees,MediaRouter,OptimizationHints,PasswordManagerOnboarding,AutofillServerCommunication," +
			"OptimizationGuideModelDownloading,CertificateTransparencyComponentUpdater,NetworkTimeServiceQuerying",
		// Chrome's own updates and checks would only be refused by the
		// egress proxy (update.googleapis.com, clients2.google.com): don't
		// send them. Its search warm-up to www.google.com has no switch and
		// is refused there too.
		"disable-component-update":   true,
		"disable-domain-reliability": true,
		"no-pings":                   true,
		"incognito":                  true,
		// The person drives this browser, so it doesn't say it is
		// automated: navigator.webdriver stays false, as in their own
		// browser. Bot checks such as Cloudflare's refuse a browser that
		// says it is automated.
		"enable-automation":      false,
		"disable-blink-features": "AutomationControlled",
	}
	if cfg.Display != "" {
		f["headless"] = false
		f["ozone-platform"] = "x11"
	}
	return f
}

func (b *Browser) start() error {
	if err := chromedp.Do(b.ctx); err != nil { // starts the browser; no timeout
		return err
	}
	if _, err := chromedp.CallBrowser(b.ctx, browser.SetDownloadBehavior,
		browser.SetDownloadBehaviorParams{Behavior: browser.SetDownloadBehaviorBehaviorDeny}); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(b.ctx, b.cfg.ActionTimeout)
	defer cancel()
	if b.cfg.Display != "" {
		// With a window, the browser's own toolbar takes part of the
		// window: pin the page to the size the person's panel draws.
		if _, err := chromedp.Call(ctx, emulation.SetDeviceMetricsOverride, emulation.SetDeviceMetricsOverrideParams{
			Width: int64(b.cfg.Width), Height: int64(b.cfg.Height), DeviceScaleFactor: 1,
			ScreenWidth: int64(b.cfg.Width), ScreenHeight: int64(b.cfg.Height)}); err != nil {
			return err
		}
	}
	if _, err := chromedp.Call(ctx, page.AddScriptToEvaluateOnNewDocument,
		page.AddScriptToEvaluateOnNewDocumentParams{Source: maskScript(b.cfg.mask())}); err != nil {
		return err
	}
	if _, err := chromedp.Call(ctx, page.SetInterceptFileChooserDialog,
		page.SetInterceptFileChooserDialogParams{Enabled: true}); err != nil {
		return err // file pickers open nothing: the browser has no files to give
	}
	go b.watchRequests()
	go b.watchNavigation()
	go b.watchDialogs()
	if _, err := chromedp.Call(ctx, fetch.Enable, fetch.EnableParams{Patterns: []*fetch.RequestPattern{{URLPattern: "*"}}}); err != nil {
		return err
	}
	go b.screencast()
	if gone, err := chromedp.Detached(b.ctx); err == nil {
		go func() {
			select {
			case <-gone:
			case <-b.ctx.Done():
			}
			b.Close()
		}()
	}
	return b.Navigate(b.cfg.StartURL.String())
}

// watchRequests lets requests to the allowed hosts through and fails all
// others. Only a refused page (the tab or a frame in it) is shown to the
// person: a site's own analytics, ads and the like are refused quietly,
// since nothing they need is missing.
func (b *Browser) watchRequests() {
	for ev, err := range chromedp.Events(b.ctx, fetch.RequestPaused) {
		if err != nil {
			return
		}
		u, perr := url.Parse(ev.Request.URL)
		switch {
		case perr == nil && (inertScheme(u) || b.cfg.allows(u)):
			_, _ = chromedp.Call(b.ctx, fetch.ContinueRequest, fetch.ContinueRequestParams{RequestID: ev.RequestID})
		default:
			host := ""
			if u != nil {
				host = u.Hostname()
			}
			if ev.ResourceType == network.ResourceTypeDocument {
				b.update(func(s *State) { s.Blocked = host })
			} else {
				b.log.Debug("refused a page's request", "host", host, "type", ev.ResourceType.String())
			}
			_, _ = chromedp.Call(b.ctx, fetch.FailRequest, fetch.FailRequestParams{RequestID: ev.RequestID, ErrorReason: network.ErrorReasonBlockedByClient})
		}
	}
}

// watchNavigation keeps State.URL and Host on the main frame's real URL.
func (b *Browser) watchNavigation() {
	go func() {
		for ev, err := range chromedp.Events(b.ctx, page.NavigatedWithinDocument) {
			if err != nil {
				return
			}
			b.mu.Lock()
			main := ev.FrameID == b.mainFrame
			b.mu.Unlock()
			if main {
				b.setURL(ev.URL)
			}
		}
	}()
	for ev, err := range chromedp.Events(b.ctx, page.FrameNavigated) {
		if err != nil {
			return
		}
		if ev.Frame == nil || ev.Frame.ParentID != "" {
			continue
		}
		b.mu.Lock()
		b.mainFrame = ev.Frame.ID
		b.mu.Unlock()
		b.setURL(ev.Frame.URL)
	}
}

// watchDialogs dismisses alerts, confirms and prompts: a page cannot ask
// the person something the panel does not show.
func (b *Browser) watchDialogs() {
	for _, err := range chromedp.Events(b.ctx, page.JavascriptDialogOpening) {
		if err != nil {
			return
		}
		_, _ = chromedp.Call(b.ctx, page.HandleJavaScriptDialog, page.HandleJavaScriptDialogParams{Accept: false})
	}
}

func (b *Browser) setURL(raw string) {
	u, err := url.Parse(raw)
	b.update(func(s *State) {
		s.URL = shownURL(raw)
		s.Host, s.Secure = "", false
		if err == nil {
			s.Host = u.Hostname()
			s.Secure = u.Scheme == "https"
		}
		s.TokenReady = false
	})
}

// screencast passes frames on once the page shows no unmasked secret.
func (b *Browser) screencast() {
	events := chromedp.Events(b.ctx, page.ScreencastFrame)
	q := int64(b.cfg.Quality)
	if _, err := chromedp.Call(b.ctx, page.StartScreencast, page.StartScreencastParams{
		Format: page.StartScreencastFormatJpeg, Quality: &q,
		MaxWidth: int64(b.cfg.Width), MaxHeight: int64(b.cfg.Height), EveryNthFrame: 1,
	}); err != nil {
		b.log.Warn("screencast did not start", "err", err)
		return
	}
	check := checkScript(b.cfg.mask())
	for ev, err := range events {
		if err != nil {
			return
		}
		ok, cerr := b.evalQuick(check)
		held := cerr != nil || !ok
		b.update(func(s *State) { s.Held = held })
		if !held && ev.Metadata != nil {
			b.hub.publish(Event{Type: "frame", Frame: &Frame{
				Seq: b.seq.Add(1), JPEG: ev.Data,
				Width: int(ev.Metadata.DeviceWidth), Height: int(ev.Metadata.DeviceHeight),
			}})
		}
		_, _ = chromedp.Call(b.ctx, page.ScreencastFrameAck, page.ScreencastFrameAckParams{SessionID: ev.SessionID})
	}
}

func (b *Browser) evalQuick(expr string) (bool, error) {
	ctx, cancel := context.WithTimeout(b.ctx, 2*time.Second)
	defer cancel()
	return chromedp.Run(ctx, chromedp.Evaluate[bool](expr))
}

// update changes the state and publishes it when it changed.
func (b *Browser) update(f func(*State)) {
	b.mu.Lock()
	old := b.st
	f(&b.st)
	st := b.st
	b.mu.Unlock()
	if st != old {
		b.hub.publish(Event{Type: "state", State: &st})
	}
}

// State is the current state.
func (b *Browser) State() State {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.st
}

// Subscribe streams events, starting with the current state. Call the
// returned func to stop.
func (b *Browser) Subscribe() (<-chan Event, func()) {
	st := b.State()
	return b.hub.subscribe(Event{Type: "state", State: &st})
}

// Subscribers is how many streams are open.
func (b *Browser) Subscribers() int { return b.hub.count() }

// SetDriver hands the page to the person or back to the agent. Prompt is
// what the panel shows; empty keeps the default for the driver.
func (b *Browser) SetDriver(d Driver, prompt string) (State, error) {
	if d != DriverAgent && d != DriverPerson {
		return State{}, fmt.Errorf("unknown driver %q", d)
	}
	select {
	case <-b.done:
		return b.State(), ErrClosed
	default:
	}
	b.touch()
	b.mu.Lock()
	if d != b.st.Driver {
		if d == DriverPerson {
			b.turn = make(chan struct{}) // the agent waits
		} else {
			close(b.turn)
		}
	}
	b.mu.Unlock()
	b.update(func(s *State) {
		s.Driver = d
		s.Prompt = prompt
	})
	return b.State(), nil
}

// SetPrompt changes what the panel says, and the recipe step under way.
func (b *Browser) SetPrompt(step, prompt string) {
	b.update(func(s *State) { s.Step, s.Prompt = step, prompt })
}

// SetTokenReady marks that a new token is on the page.
func (b *Browser) SetTokenReady(v bool) { b.update(func(s *State) { s.TokenReady = v }) }

// AgentTurn waits until the agent has the page.
func (b *Browser) AgentTurn(ctx context.Context) error {
	for {
		b.mu.Lock()
		turn := b.turn
		b.mu.Unlock()
		select {
		case <-turn:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		case <-b.done:
			return ErrClosed
		}
	}
}

// PersonTurn waits until the person has handed the page back, or ctx ends.
func (b *Browser) PersonTurn(ctx context.Context) error { return b.AgentTurn(ctx) }

// Navigate opens u in the tab; its host must be allowed. It waits for the
// page to load, but a page that is still loading when the wait ends is not
// an error: the person sees it and can act on it. GitLab.com's Cloudflare
// check is such a page; ending the run there left the person no turn.
func (b *Browser) Navigate(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || !b.cfg.allows(u) {
		return fmt.Errorf("%s is not one of the hosts this browser may open", shownURL(raw))
	}
	ctx, cancel := context.WithTimeout(b.ctx, b.cfg.ActionTimeout+15*time.Second)
	defer cancel()
	began := time.Now()
	loads := chromedp.Events(ctx, page.LoadEventFired)
	res, err := chromedp.Call(ctx, page.Navigate, page.NavigateParams{URL: u.String()})
	if err != nil {
		b.log.Warn("opening a page failed", "url", shownURL(raw), "after", time.Since(began).Round(time.Second), "err", err)
		return err
	}
	if res.ErrorText != "" {
		return fmt.Errorf("%s did not open: %s", shownURL(raw), res.ErrorText)
	}
	wait := time.NewTimer(b.cfg.ActionTimeout)
	defer wait.Stop()
	go func() {
		select {
		case <-wait.C:
			cancel()
		case <-ctx.Done():
		}
	}()
	for _, err := range loads {
		if err == nil {
			return nil
		}
		break
	}
	if b.ctx.Err() != nil {
		return b.ctx.Err()
	}
	b.log.Info("the page is still loading; carrying on", "url", shownURL(raw), "after", time.Since(began).Round(time.Second))
	return nil
}

// Eval runs a script in the page and decodes its result into T.
func Eval[T any](ctx context.Context, b *Browser, expr string) (T, error) {
	bctx, cancel := b.stepCtx(ctx)
	defer cancel()
	return chromedp.Run(bctx, chromedp.Evaluate[T](expr, chromedp.EvalAwaitPromise))
}

// Type types text into an element with real key events.
func (b *Browser) Type(ctx context.Context, css, text string) error {
	bctx, cancel := b.stepCtx(ctx)
	defer cancel()
	_, err := chromedp.Run(bctx, chromedp.SendKeys(chromedp.CSS(css), text, chromedp.NodeVisible))
	return err
}

// Click clicks an element with a real mouse event.
func (b *Browser) Click(ctx context.Context, css string) error {
	bctx, cancel := b.stepCtx(ctx)
	defer cancel()
	_, err := chromedp.Run(bctx, chromedp.Click(chromedp.CSS(css), chromedp.NodeVisible))
	return err
}

// stepCtx is a context on the browser's tab that ends with ctx, or after
// the action timeout.
func (b *Browser) stepCtx(ctx context.Context) (context.Context, context.CancelFunc) {
	bctx, cancel := context.WithTimeout(b.ctx, b.cfg.ActionTimeout)
	stop := context.AfterFunc(ctx, cancel)
	return bctx, func() { stop(); cancel() }
}

func (b *Browser) touch() { b.active.Store(time.Now().UnixNano()) }

// Idle is how long since the last input or control.
func (b *Browser) Idle() time.Duration { return time.Since(time.Unix(0, b.active.Load())) }

// Done is closed once the browser has closed.
func (b *Browser) Done() <-chan struct{} { return b.done }

// Close ends the browser and every stream.
func (b *Browser) Close() {
	b.closeMu.Do(func() {
		b.cancel()
		close(b.done)
		b.mu.Lock()
		b.st.Ended = true
		st := b.st
		b.mu.Unlock()
		b.hub.publish(Event{Type: "state", State: &st})
		b.hub.close()
	})
}
