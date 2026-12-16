package preview

import (
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"html"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"time"
)

// App is what the proxy needs to know about an app.
type App struct {
	Name string
	// PreviewURL is its test version's address; empty when it has none.
	PreviewURL string
	Archived   bool
}

// Apps looks an app up by ID.
type Apps interface {
	PreviewApp(ctx context.Context, id string) (App, error)
}

// IDToken returns the credential that passes the test version's sign-in
// (IAP) for audience, as the server's own service account: a JWT signed as
// that account (SignedJWT), or a Google-signed ID token (MetadataIDToken).
type IDToken func(ctx context.Context, audience string) (string, error)

// Proxy serves test versions on the preview origin.
type Proxy struct {
	Signer *Signer
	Origin Origin
	Apps   Apps
	// FrameAncestors are the origins that may frame a preview: Workbench's.
	FrameAncestors []string
	// ServicePrefix is the test versions' service name prefix; default
	// DefaultServicePrefix.
	ServicePrefix string
	// IDToken passes IAP; nil sends requests without one.
	IDToken IDToken
	// Audience is the credential's audience; empty means the test version's
	// own origin, which is what SignedJWT needs. An ID token needs IAP's
	// OAuth client ID here.
	Audience   string
	SessionTTL time.Duration
	Transport  http.RoundTripper
	Log        *slog.Logger

	once   sync.Once
	rp     *httputil.ReverseProxy
	mu     sync.Mutex
	apps   map[string]cachedApp
	tokens map[string]cachedToken
}

type cachedApp struct {
	app App
	err error
	at  time.Time
}

type cachedToken struct {
	tok string
	exp time.Time
}

type targetKey struct{}

type target struct {
	upstream *url.URL
	token    string
	// host is the preview origin's host, as the browser asked for it.
	host string
}

func (p *Proxy) init() {
	p.once.Do(func() {
		if p.SessionTTL <= 0 {
			p.SessionTTL = DefaultSessionTTL
		}
		if p.Log == nil {
			p.Log = slog.Default()
		}
		p.apps, p.tokens = map[string]cachedApp{}, map[string]cachedToken{}
		p.rp = &httputil.ReverseProxy{
			Rewrite:        p.rewrite,
			ModifyResponse: p.modifyResponse,
			Transport:      p.Transport,
			// Apps stream (server-sent events, Streamlit): never buffer.
			FlushInterval: -1,
			ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
				p.Log.Warn("preview: the test version did not answer", "error", err)
				p.page(w, http.StatusBadGateway, "The test version didn't answer",
					"It may still be starting. Use Reload in the preview's toolbar in a moment.")
			},
		}
	})
}

// ServeHTTP implements http.Handler.
func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.init()
	if r.URL.Path == "/healthz" && r.Method == http.MethodGet && r.Header.Get("Cookie") == "" {
		w.WriteHeader(http.StatusOK)
		return
	}
	if r.URL.Path == OpenPath {
		p.open(w, r)
		return
	}
	if strings.HasPrefix(r.URL.Path, ReservedPrefix) {
		p.page(w, http.StatusNotFound, "Not found", "")
		return
	}
	c, ok := p.session(r)
	if !ok {
		p.page(w, http.StatusUnauthorized, "This preview has ended",
			"Use Reload in the preview's toolbar in Workbench to start it again.")
		return
	}
	app, err := p.app(r.Context(), c.AppID)
	if err != nil || app.Archived || app.PreviewURL == "" {
		p.page(w, http.StatusNotFound, "No test version", "This app has no test version to show right now.")
		return
	}
	// Checked on every request, not only when the link was made: the
	// address can be recorded again while a session is open.
	up, err := Upstream(app.PreviewURL, app.Name, p.ServicePrefix)
	if err != nil {
		p.page(w, http.StatusBadGateway, "This preview can't be shown here", err.Error())
		return
	}
	t := target{upstream: up, host: r.Host}
	if p.IDToken != nil {
		aud := p.Audience
		if aud == "" {
			aud = up.Scheme + "://" + up.Host
		}
		if t.token, err = p.token(r.Context(), aud); err != nil {
			p.Log.Error("preview: no ID token for the test version", "error", err)
			p.page(w, http.StatusBadGateway, "The preview couldn't sign in to the test version",
				"Ask a platform engineer to check the preview proxy's Google identity.")
			return
		}
	}
	p.rp.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), targetKey{}, t)))
}

// open trades a ticket for the session cookie and goes to the app's root.
func (p *Proxy) open(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		p.page(w, http.StatusMethodNotAllowed, "Not allowed", "")
		return
	}
	c, err := p.Signer.Redeem(r.URL.Query().Get("t"))
	if err == nil && p.Origin.PerApp() {
		if name, ok := p.Origin.AppFromHost(hostOnly(r.Host)); !ok || name != c.AppName {
			err = ErrInvalid
		}
	}
	if err != nil {
		p.page(w, http.StatusForbidden, "This preview link has expired",
			"Use Reload in the preview's toolbar in Workbench to get a new one.")
		return
	}
	// Partitioned and SameSite=None: the cookie lives inside Workbench's
	// frame, which browsers treat as third-party.
	w.Header().Add("Set-Cookie", fmt.Sprintf("%s=%s; Path=/; Max-Age=%d; HttpOnly; Secure; SameSite=None; Partitioned",
		CookieName, p.Signer.Session(c, p.SessionTTL), int(p.SessionTTL.Seconds())))
	p.frameHeaders(w.Header())
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func hostOnly(hostport string) string {
	if i := strings.LastIndex(hostport, ":"); i > 0 && !strings.Contains(hostport[i:], "]") {
		return hostport[:i]
	}
	return hostport
}

func (p *Proxy) session(r *http.Request) (Claims, bool) {
	ck, err := r.Cookie(CookieName)
	if err != nil {
		return Claims{}, false
	}
	c, err := p.Signer.VerifySession(ck.Value)
	if err != nil {
		return c, false
	}
	if p.Origin.PerApp() {
		if name, ok := p.Origin.AppFromHost(hostOnly(r.Host)); !ok || name != c.AppName {
			return c, false
		}
	}
	return c, true
}

// app reads the app, remembering it briefly: a page is many requests.
func (p *Proxy) app(ctx context.Context, id string) (App, error) {
	p.mu.Lock()
	if c, ok := p.apps[id]; ok && time.Since(c.at) < 15*time.Second {
		p.mu.Unlock()
		return c.app, c.err
	}
	p.mu.Unlock()
	a, err := p.Apps.PreviewApp(ctx, id)
	if ctx.Err() != nil {
		return a, err
	}
	p.mu.Lock()
	if len(p.apps) > 1024 {
		clear(p.apps)
	}
	p.apps[id] = cachedApp{app: a, err: err, at: time.Now()}
	p.mu.Unlock()
	return a, err
}

func (p *Proxy) token(ctx context.Context, aud string) (string, error) {
	p.mu.Lock()
	if t, ok := p.tokens[aud]; ok && time.Until(t.exp) > 5*time.Minute {
		p.mu.Unlock()
		return t.tok, nil
	}
	p.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	tok, err := p.IDToken(ctx, aud)
	if err != nil {
		return "", err
	}
	p.mu.Lock()
	if len(p.tokens) > 1024 {
		clear(p.tokens)
	}
	p.tokens[aud] = cachedToken{tok: tok, exp: jwtExpiry(tok)}
	p.mu.Unlock()
	return tok, nil
}

func (p *Proxy) rewrite(pr *httputil.ProxyRequest) {
	t := pr.In.Context().Value(targetKey{}).(target)
	pr.SetURL(t.upstream)
	pr.Out.Host = t.upstream.Host
	h := pr.Out.Header
	// The session cookie is the proxy's; the app sees only its own cookies.
	var keep []string
	for _, c := range pr.In.Cookies() {
		if c.Name != CookieName {
			keep = append(keep, c.Name+"="+c.Value)
		}
	}
	h.Del("Cookie")
	if len(keep) > 0 {
		h.Set("Cookie", strings.Join(keep, "; "))
	}
	// To the app, the page is served from the app's own address.
	if h.Get("Origin") != "" {
		h.Set("Origin", t.upstream.Scheme+"://"+t.upstream.Host)
	}
	h.Del("Referer")
	for k := range h {
		if lk := strings.ToLower(k); strings.HasPrefix(lk, "x-goog-") || strings.HasPrefix(lk, "x-serverless-") {
			h.Del(k)
		}
	}
	h.Del("Proxy-Authorization")
	// The proxy may rewrite a page's body (ownURLs), which it can only do
	// for a body it can read: plain or gzip.
	if h.Get("Accept-Encoding") != "" {
		h.Set("Accept-Encoding", "gzip")
	}
	if t.token != "" {
		// IAP reads either header; an app that sends its own Authorization keeps it.
		if h.Get("Authorization") == "" {
			h.Set("Authorization", "Bearer "+t.token)
		} else {
			h.Set("Proxy-Authorization", "Bearer "+t.token)
		}
	}
}

func (p *Proxy) modifyResponse(resp *http.Response) error {
	t := resp.Request.Context().Value(targetKey{}).(target)
	h := resp.Header
	// IAP answered instead of the app: the proxy's identity was refused.
	if loc := h.Get("Location"); resp.StatusCode/100 == 3 && loc != "" {
		if u, err := url.Parse(loc); err == nil && u.Host != "" && !strings.EqualFold(u.Host, t.upstream.Host) {
			if strings.HasSuffix(strings.ToLower(u.Hostname()), "accounts.google.com") || strings.Contains(strings.ToLower(u.Hostname()), "iap.googleapis.com") {
				return p.refused(resp, t, "it sent the proxy to sign in at "+u.Hostname())
			}
		} else if err == nil && u.Host != "" {
			// A redirect to the app's own address stays on the preview origin.
			u.Scheme, u.Host = "", ""
			if u.Path == "" {
				u.Path = "/"
			}
			h.Set("Location", u.String())
		}
	}
	if h.Get("X-Goog-Iap-Generated-Response") != "" && (resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden) {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<10))
		return p.refused(resp, t, snippet(b))
	}
	// Framing: Workbench may, nobody else.
	h.Del("X-Frame-Options")
	for _, name := range []string{"Content-Security-Policy", "Content-Security-Policy-Report-Only"} {
		vals := h.Values(name)
		h.Del(name)
		for _, v := range vals {
			if v = dropDirective(v, "frame-ancestors"); v != "" {
				h.Add(name, v)
			}
		}
	}
	p.frameHeaders(h)
	if err := ownURLs(resp, t); err != nil {
		return err
	}
	// The app's cookies: bound to this host, and usable inside the frame.
	if cookies := h.Values("Set-Cookie"); len(cookies) > 0 {
		h.Del("Set-Cookie")
		for _, c := range cookies {
			if c = frameCookie(c); c != "" {
				h.Add("Set-Cookie", c)
			}
		}
	}
	return nil
}

// maxRewrite is the largest page whose links the proxy rewrites; a bigger
// one passes through as the app sent it.
const maxRewrite = 8 << 20

// ownURLs points a page's links to the app's own address at the preview
// origin instead. The app sees its own address as the Host (Cloud Run
// routes by it), so a framework that writes absolute links from the
// request (FastAPI's url_for, Django's build_absolute_uri) links its
// stylesheets and scripts to the test version's own address. The browser
// would then fetch them from there, outside the preview: the page's
// Content-Security-Policy ('self') blocks them, and the test version's
// sign-in would refuse them anyway. The page shows with no styles.
func ownURLs(resp *http.Response, t target) error {
	mt, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if mt != "text/html" || t.host == "" || resp.Body == nil || resp.Body == http.NoBody ||
		resp.Request.Method == http.MethodHead || resp.StatusCode == http.StatusNotModified {
		return nil
	}
	src := io.Reader(resp.Body)
	switch strings.ToLower(strings.TrimSpace(resp.Header.Get("Content-Encoding"))) {
	case "", "identity":
	case "gzip":
		zr, err := gzip.NewReader(resp.Body)
		if err != nil {
			return fmt.Errorf("the test version's page: %w", err)
		}
		src = zr
	default:
		return nil
	}
	b, err := io.ReadAll(io.LimitReader(src, maxRewrite+1))
	if err != nil {
		return fmt.Errorf("the test version's page: %w", err)
	}
	h := resp.Header
	h.Del("Content-Encoding")
	h.Del("Content-Length")
	if len(b) > maxRewrite {
		resp.Body = struct {
			io.Reader
			io.Closer
		}{io.MultiReader(bytes.NewReader(b), src), resp.Body}
		resp.ContentLength = -1
		return nil
	}
	_ = resp.Body.Close()
	up, own := t.upstream.Host, t.host
	if bytes.Contains(b, []byte(up)) {
		b = []byte(strings.NewReplacer(
			"https://"+up, "https://"+own, "http://"+up, "https://"+own,
			`https:\/\/`+up, `https:\/\/`+own, `http:\/\/`+up, `https:\/\/`+own,
			"//"+up, "//"+own,
		).Replace(string(b)))
		// The page differs from the app's, so its validator no longer fits.
		h.Del("ETag")
	}
	resp.Body = io.NopCloser(bytes.NewReader(b))
	resp.ContentLength = int64(len(b))
	h.Set("Content-Length", fmt.Sprint(len(b)))
	return nil
}

// refused replaces IAP's answer with the proxy's own page, and logs what IAP
// said: its reason ("Invalid JWT audience", "access denied") is the only
// way to tell a wrong credential from a missing grant.
func (p *Proxy) refused(resp *http.Response, t target, reason string) error {
	p.Log.Warn("preview: the test version's sign-in (IAP) refused the proxy",
		"service", t.upstream.Host, "status", resp.StatusCode, "reason", reason, "path", resp.Request.URL.Path)
	return p.replace(resp, http.StatusBadGateway, "The preview isn't allowed to open this test version",
		"Its sign-in turned the preview proxy away. Open it in a new tab instead, and ask a platform engineer to let the preview proxy through.")
}

func (p *Proxy) frameHeaders(h http.Header) {
	anc := "'none'"
	if len(p.FrameAncestors) > 0 {
		anc = strings.Join(p.FrameAncestors, " ")
	}
	h.Add("Content-Security-Policy", "frame-ancestors "+anc)
}

// dropDirective removes one directive from a Content-Security-Policy value.
func dropDirective(policy, name string) string {
	var keep []string
	for _, d := range strings.Split(policy, ";") {
		d = strings.TrimSpace(d)
		if d == "" {
			continue
		}
		if f := strings.Fields(d); len(f) > 0 && strings.EqualFold(f[0], name) {
			continue
		}
		keep = append(keep, d)
	}
	return strings.Join(keep, "; ")
}

// frameCookie rewrites an app's Set-Cookie for the preview origin: no
// Domain (the cookie stays on this host), and Secure, SameSite=None and
// Partitioned so it works inside Workbench's frame. A cookie that would
// shadow the proxy's own is dropped.
func frameCookie(raw string) string {
	parts := strings.Split(raw, ";")
	name, _, _ := strings.Cut(strings.TrimSpace(parts[0]), "=")
	if strings.EqualFold(name, CookieName) {
		return ""
	}
	out := []string{strings.TrimSpace(parts[0])}
	for _, a := range parts[1:] {
		a = strings.TrimSpace(a)
		k, _, _ := strings.Cut(a, "=")
		switch strings.ToLower(strings.TrimSpace(k)) {
		case "", "domain", "secure", "samesite", "partitioned":
			continue
		}
		out = append(out, a)
	}
	return strings.Join(append(out, "Secure", "SameSite=None", "Partitioned"), "; ")
}

func (p *Proxy) replace(resp *http.Response, code int, title, detail string) error {
	body := pageHTML(title, detail)
	_ = resp.Body.Close()
	resp.StatusCode, resp.Status = code, fmt.Sprintf("%d %s", code, http.StatusText(code))
	resp.Header = http.Header{"Content-Type": {"text/html; charset=utf-8"}, "Cache-Control": {"no-store"}}
	p.frameHeaders(resp.Header)
	resp.Body = readCloser{strings.NewReader(body)}
	resp.ContentLength = int64(len(body))
	return nil
}

type readCloser struct{ *strings.Reader }

func (readCloser) Close() error { return nil }

// page writes one of the proxy's own messages, framable by Workbench.
func (p *Proxy) page(w http.ResponseWriter, code int, title, detail string) {
	p.frameHeaders(w.Header())
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(code)
	_, _ = w.Write([]byte(pageHTML(title, detail)))
}

func pageHTML(title, detail string) string {
	return `<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>` +
		html.EscapeString(title) + `</title><style>body{font:15px/1.5 system-ui,sans-serif;color:#333;background:#fafafa;display:grid;place-items:center;min-height:100vh;margin:0}` +
		`main{max-width:28rem;padding:1.5rem;text-align:center}h1{font-size:1.1rem;margin:0 0 .5rem}p{margin:0;color:#666}</style></head><body><main><h1>` +
		html.EscapeString(title) + `</h1><p>` + html.EscapeString(detail) + `</p></main></body></html>`
}
