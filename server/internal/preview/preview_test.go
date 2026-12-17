package preview

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

var key = []byte("0123456789abcdef0123456789abcdef")

type apps map[string]App

func (a apps) PreviewApp(_ context.Context, id string) (App, error) {
	app, ok := a[id]
	if !ok {
		return App{}, errors.New("not found")
	}
	return app, nil
}

func TestTicketsAreSingleUseAndExpire(t *testing.T) {
	s, err := NewSigner(key)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1_700_000_000, 0)
	s.now = func() time.Time { return now }
	tk, exp := s.Ticket("app_1", "tracker", "alice")
	if !exp.Equal(now.Add(TicketTTL)) {
		t.Fatalf("expiry %v", exp)
	}
	c, err := s.Redeem(tk)
	if err != nil || c.AppID != "app_1" || c.Viewer != "alice" {
		t.Fatalf("redeem: %v %+v", err, c)
	}
	if _, err := s.Redeem(tk); err == nil {
		t.Fatal("a ticket must work once")
	}
	if _, err := s.VerifySession(tk); err == nil {
		t.Fatal("a ticket is not a session")
	}
	sess := s.Session(c, time.Hour)
	if _, err := s.Redeem(sess); err == nil {
		t.Fatal("a session is not a ticket")
	}
	if got, err := s.VerifySession(sess); err != nil || got.AppName != "tracker" {
		t.Fatalf("session: %v %+v", err, got)
	}
	if _, err := s.VerifySession(sess[:len(sess)-2] + "xx"); err == nil {
		t.Fatal("a changed signature must fail")
	}
	late, _ := s.Ticket("app_1", "tracker", "alice")
	now = now.Add(TicketTTL + time.Second)
	if _, err := s.Redeem(late); err == nil {
		t.Fatal("an old ticket must fail")
	}
	other, _ := NewSigner([]byte("ffffffffffffffffffffffffffffffff"))
	forged, _ := other.Ticket("app_1", "tracker", "mallory")
	if _, err := s.Redeem(forged); err == nil {
		t.Fatal("another key's ticket must fail")
	}
	if _, err := NewSigner([]byte("short")); err == nil {
		t.Fatal("a short key must be refused")
	}
}

func TestOrigin(t *testing.T) {
	for _, bad := range []string{"", "preview.example.com", "http://preview.example.com", "https://preview.example.com/apps",
		"https://x.{app}.example.com", "https://{app}.{app}.example.com", "https://u:p@preview.example.com", "https://{app}-preview.example.com"} {
		if _, err := ParseOrigin(bad); err == nil {
			t.Errorf("%q must be refused", bad)
		}
	}
	one, err := ParseOrigin("https://preview.1-2-3-4.sslip.io")
	if err != nil || one.PerApp() || one.For("tracker") != "https://preview.1-2-3-4.sslip.io" {
		t.Fatalf("shared origin: %v %+v", err, one)
	}
	if !strings.HasPrefix(one.Link("tracker", "a.b"), "https://preview.1-2-3-4.sslip.io/_workbench/preview/open?t=a.b") {
		t.Fatal(one.Link("tracker", "a.b"))
	}
	per, err := ParseOrigin("https://{app}.preview.example.com")
	if err != nil || !per.PerApp() || per.For("tracker") != "https://tracker.preview.example.com" {
		t.Fatalf("per-app origin: %v %+v", err, per)
	}
	if n, ok := per.AppFromHost("Tracker.preview.example.com"); !ok || n != "tracker" {
		t.Fatal("host to app")
	}
	for _, h := range []string{"preview.example.com", "a.b.preview.example.com", "tracker.preview.example.org"} {
		if _, ok := per.AppFromHost(h); ok {
			t.Errorf("%s names no app", h)
		}
	}
	if _, err := ParseOrigin("http://localhost:8092"); err != nil {
		t.Fatal("loopback may use http")
	}
}

func TestUpstreamIsOnlyTheAppsOwnService(t *testing.T) {
	for _, raw := range []string{
		"https://wb-preview-tracker-abc123xyz-uc.a.run.app",
		"https://wb-preview-tracker-abc123xyz-uc.a.run.app/path?x=1",
		"https://wb-preview-tracker-123456789012.us-central1.run.app",
		"https://WB-Preview-Tracker-123456789012.europe-west4.run.app:443/",
	} {
		u, err := Upstream(raw, "tracker", "")
		if err != nil || u.Scheme != "https" || !strings.HasPrefix(u.Host, "wb-preview-tracker-") || u.Path != "" {
			t.Errorf("%s: %v %v", raw, u, err)
		}
	}
	for _, raw := range []string{
		"",
		"http://wb-preview-tracker-abc123xyz-uc.a.run.app",
		"https://u:p@wb-preview-tracker-abc123xyz-uc.a.run.app",
		"https://wb-preview-tracker-abc123xyz-uc.a.run.app:8443",
		// Another app's test version, including one whose name starts with this one's.
		"https://wb-preview-payroll-abc123xyz-uc.a.run.app",
		"https://wb-preview-tracker-admin-abc123xyz-uc.a.run.app",
		"https://wb-preview-tracker-admin-123456789012.us-central1.run.app",
		// Another service in the project that is not a test version at all.
		"https://internal-admin-abc123xyz-uc.a.run.app",
		"https://tracker-abc123xyz-uc.a.run.app",
		// Look-alikes and other hosts.
		"https://wb-preview-tracker-abc123xyz-uc.a.run.app.evil.example",
		"https://wb-preview-tracker-abc123xyz-uc.evil.example",
		"https://wb-preview-tracker-.a.run.app",
		"https://metadata.google.internal",
		"https://10.0.0.1",
		"https://run.app",
	} {
		if _, err := Upstream(raw, "tracker", ""); err == nil {
			t.Errorf("%q must be refused", raw)
		}
	}
	// A name that could not be a service name matches nothing.
	if _, err := Upstream("https://wb-preview-a.b-abc-uc.a.run.app", "a.b", ""); err == nil {
		t.Error("an app name with a dot must be refused")
	}
	if _, err := Upstream("https://test-tracker-abc123xyz-uc.a.run.app", "tracker", "test-"); err != nil {
		t.Errorf("a configured prefix: %v", err)
	}
}

// world is a test version behind the proxy.
type world struct {
	proxy    *Proxy
	upstream *httptest.Server
	seen     []*http.Request
}

func newWorld(t *testing.T, origin string, handler http.HandlerFunc) *world {
	t.Helper()
	w := &world{}
	w.upstream = httptest.NewTLSServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		w.seen = append(w.seen, r.Clone(context.Background()))
		handler(rw, r)
	}))
	t.Cleanup(w.upstream.Close)
	// The test server stands in for Cloud Run, as the service of the app
	// named in its path-less address book below.
	up0, _ := url.Parse(w.upstream.URL)
	testUpstream = func(u *url.URL, appName string) (*url.URL, error) {
		if u.Host != up0.Host || appName != "tracker" {
			return nil, errors.New("not this app's own test version")
		}
		return &url.URL{Scheme: u.Scheme, Host: u.Host}, nil
	}
	t.Cleanup(func() { testUpstream = nil })
	signer, _ := NewSigner(key)
	o, err := ParseOrigin(origin)
	if err != nil {
		t.Fatal(err)
	}
	w.proxy = &Proxy{Signer: signer, Origin: o, FrameAncestors: []string{"https://workbench.example.com"},
		Apps: apps{"app_1": {Name: "tracker", PreviewURL: w.upstream.URL}, "app_2": {Name: "empty"},
			// Recorded by a builder that was talked into it: another app's test version.
			"app_3": {Name: "odd", PreviewURL: w.upstream.URL}},
		IDToken:   func(_ context.Context, aud string) (string, error) { return "idtoken-for-" + aud, nil },
		Transport: w.upstream.Client().Transport,
	}
	return w
}

func (w *world) do(method, target string, h http.Header) *http.Response {
	r := httptest.NewRequest(method, target, nil)
	for k, v := range h {
		r.Header[k] = v
	}
	rec := httptest.NewRecorder()
	w.proxy.ServeHTTP(rec, r)
	return rec.Result()
}

func (w *world) open(t *testing.T, appID, name, host string) string {
	t.Helper()
	tk, _ := w.proxy.Signer.Ticket(appID, name, "alice")
	resp := w.do("GET", "https://"+host+OpenPath+"?t="+url.QueryEscape(tk), nil)
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/" {
		t.Fatalf("open: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	sc := resp.Header.Get("Set-Cookie")
	for _, want := range []string{CookieName + "=", "HttpOnly", "Secure", "SameSite=None", "Partitioned", "Path=/"} {
		if !strings.Contains(sc, want) {
			t.Fatalf("session cookie %q lacks %s", sc, want)
		}
	}
	return strings.SplitN(sc, ";", 2)[0]
}

func TestProxyServesTheTestVersionFramably(t *testing.T) {
	w := newWorld(t, "https://preview.example.com", func(rw http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/login":
			http.Redirect(rw, r, "https://"+r.Host+"/home?x=1", http.StatusFound)
		default:
			rw.Header().Set("X-Frame-Options", "DENY")
			rw.Header().Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'")
			rw.Header().Add("Set-Cookie", "sid=abc; Domain=a.run.app; Path=/; SameSite=Lax")
			rw.Header().Add("Set-Cookie", CookieName+"=evil; Path=/")
			_, _ = io.WriteString(rw, "hello from the app")
		}
	})
	if resp := w.do("GET", "https://preview.example.com/", nil); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("no session: %d", resp.StatusCode)
	} else if !strings.Contains(resp.Header.Get("Content-Security-Policy"), "frame-ancestors https://workbench.example.com") {
		t.Fatal("the proxy's own pages must be framable by Workbench")
	}
	if len(w.seen) != 0 {
		t.Fatal("nothing reaches the app without a session")
	}
	cookie := w.open(t, "app_1", "tracker", "preview.example.com")

	resp := w.do("POST", "https://preview.example.com/api/items?q=1", http.Header{
		"Cookie": {cookie + "; theme=dark"}, "Origin": {"https://preview.example.com"}, "Referer": {"https://preview.example.com/"},
		"X-Goog-Authenticated-User-Email": {"accounts.google.com:mallory@example.com"}})
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 || string(body) != "hello from the app" {
		t.Fatalf("proxied: %d %q", resp.StatusCode, body)
	}
	got := w.seen[len(w.seen)-1]
	up, _ := url.Parse(w.upstream.URL)
	if got.URL.Path != "/api/items" || got.URL.RawQuery != "q=1" || got.Host != up.Host {
		t.Fatalf("upstream request: %s %s host %s", got.URL.Path, got.URL.RawQuery, got.Host)
	}
	if got.Header.Get("Authorization") != "Bearer idtoken-for-"+w.upstream.URL {
		t.Fatalf("ID token: %q", got.Header.Get("Authorization"))
	}
	if c := got.Header.Get("Cookie"); c != "theme=dark" {
		t.Fatalf("the app must see its own cookies only, got %q", c)
	}
	if got.Header.Get("Origin") != w.upstream.URL || got.Header.Get("Referer") != "" || got.Header.Get("X-Goog-Authenticated-User-Email") != "" {
		t.Fatalf("headers to the app: %v", got.Header)
	}
	if resp.Header.Get("X-Frame-Options") != "" {
		t.Fatal("X-Frame-Options must go")
	}
	csp := strings.Join(resp.Header.Values("Content-Security-Policy"), " | ")
	if csp != "default-src 'self' | frame-ancestors https://workbench.example.com" {
		t.Fatalf("CSP: %s", csp)
	}
	cookies := resp.Header.Values("Set-Cookie")
	if len(cookies) != 1 || cookies[0] != "sid=abc; Path=/; Secure; SameSite=None; Partitioned" {
		t.Fatalf("app cookies: %q", cookies)
	}

	// An app that sends its own Authorization keeps it; IAP reads the other header.
	w.do("GET", "https://preview.example.com/", http.Header{"Cookie": {cookie}, "Authorization": {"Bearer app-token"}, "Proxy-Authorization": {"Bearer smuggled"}})
	got = w.seen[len(w.seen)-1]
	if got.Header.Get("Authorization") != "Bearer app-token" || got.Header.Get("Proxy-Authorization") != "Bearer idtoken-for-"+w.upstream.URL {
		t.Fatalf("authorization: %v", got.Header)
	}

	// The app's redirect to its own address stays on the preview origin.
	resp = w.do("GET", "https://preview.example.com/login", http.Header{"Cookie": {cookie}})
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "/home?x=1" {
		t.Fatalf("redirect: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	if resp := w.do("GET", "https://preview.example.com/_workbench/other", http.Header{"Cookie": {cookie}}); resp.StatusCode != http.StatusNotFound {
		t.Fatal("the reserved prefix is never proxied")
	}
}

func TestProxyRefusals(t *testing.T) {
	w := newWorld(t, "https://preview.example.com", func(rw http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/iap" {
			rw.Header().Set("X-Goog-IAP-Generated-Response", "true")
			rw.WriteHeader(http.StatusForbidden)
			return
		}
		http.Redirect(rw, r, "https://accounts.google.com/o/oauth2/v2/auth?client_id=x", http.StatusFound)
	})
	if resp := w.do("GET", "https://preview.example.com"+OpenPath+"?t=nonsense", nil); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("bad ticket: %d", resp.StatusCode)
	}
	cookie := w.open(t, "app_1", "tracker", "preview.example.com")
	for _, path := range []string{"/", "/iap"} {
		resp := w.do("GET", "https://preview.example.com"+path, http.Header{"Cookie": {cookie}})
		body, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusBadGateway || !strings.Contains(string(body), "allowed to open") || resp.Header.Get("Location") != "" {
			t.Fatalf("%s: a sign-in wall must become the proxy's own message: %d %s", path, resp.StatusCode, body)
		}
	}
	// No test version, and one that is not the app's own service.
	if resp := w.do("GET", "https://preview.example.com/", http.Header{"Cookie": {w.open(t, "app_2", "empty", "preview.example.com")}}); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("no test version: %d", resp.StatusCode)
	}
	before := len(w.seen)
	if resp := w.do("GET", "https://preview.example.com/", http.Header{"Cookie": {w.open(t, "app_3", "odd", "preview.example.com")}}); resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("another app's service: %d", resp.StatusCode)
	}
	if len(w.seen) != before {
		t.Fatal("a service that is not the app's own must not be fetched")
	}
	// The ID token is required once configured.
	w.proxy.IDToken = func(context.Context, string) (string, error) { return "", errors.New("no metadata server") }
	w.proxy.tokens = map[string]cachedToken{}
	if resp := w.do("GET", "https://preview.example.com/", http.Header{"Cookie": {cookie}}); resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("no token: %d", resp.StatusCode)
	}
}

func TestPerAppHostsKeepSessionsApart(t *testing.T) {
	w := newWorld(t, "https://{app}.preview.example.com", func(rw http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(rw, "ok") })
	tk, _ := w.proxy.Signer.Ticket("app_1", "tracker", "alice")
	if resp := w.do("GET", "https://other.preview.example.com"+OpenPath+"?t="+url.QueryEscape(tk), nil); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("a ticket opens only its own app's host: %d", resp.StatusCode)
	}
	cookie := w.open(t, "app_1", "tracker", "tracker.preview.example.com")
	if resp := w.do("GET", "https://tracker.preview.example.com/", http.Header{"Cookie": {cookie}}); resp.StatusCode != 200 {
		t.Fatalf("own host: %d", resp.StatusCode)
	}
	if resp := w.do("GET", "https://other.preview.example.com/", http.Header{"Cookie": {cookie}}); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("another app's host: %d", resp.StatusCode)
	}
}

func TestLinker(t *testing.T) {
	signer, _ := NewSigner(key)
	o, _ := ParseOrigin("https://{app}.preview.example.com")
	l := &Linker{Signer: signer, Origin: o}
	link, exp, err := l.Link(context.Background(), "app_1", "tracker", "https://wb-preview-tracker-abc123-uc.a.run.app", "alice")
	if err != nil || !strings.HasPrefix(link, "https://tracker.preview.example.com"+OpenPath+"?t=") || exp.IsZero() {
		t.Fatalf("link: %v %s", err, link)
	}
	u, _ := url.Parse(link)
	if c, err := signer.Redeem(u.Query().Get("t")); err != nil || c.Viewer != "alice" || c.AppID != "app_1" {
		t.Fatalf("the link's ticket: %v %+v", err, c)
	}
	if _, _, err := l.Link(context.Background(), "app_1", "Bad_Name", "https://x.a.run.app", "alice"); err == nil {
		t.Fatal("a name that is no DNS label has no per-app host")
	}
	for _, other := range []string{"https://evil.example.com", "https://wb-preview-payroll-abc123-uc.a.run.app", "https://internal-admin-abc123-uc.a.run.app"} {
		if _, _, err := l.Link(context.Background(), "app_1", "tracker", other, "alice"); err == nil {
			t.Fatalf("no link to %s: it is not this app's own test version", other)
		}
	}
}

func TestSignedJWT(t *testing.T) {
	var payload map[string]any
	status := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/default/email"):
			if r.Header.Get("Metadata-Flavor") != "Google" {
				t.Error("metadata calls carry Metadata-Flavor")
			}
			_, _ = rw.Write([]byte("workbench-server@p.iam.gserviceaccount.com\n"))
		case strings.HasSuffix(r.URL.Path, "/default/token"):
			_, _ = rw.Write([]byte(`{"access_token":"at-1","expires_in":3000}`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/projects/-/serviceAccounts/workbench-server@p.iam.gserviceaccount.com:signJwt":
			if r.Header.Get("Authorization") != "Bearer at-1" {
				t.Errorf("signJwt is called as the account itself: %q", r.Header.Get("Authorization"))
			}
			var in struct{ Payload string }
			_ = json.NewDecoder(r.Body).Decode(&in)
			_ = json.Unmarshal([]byte(in.Payload), &payload)
			if status != http.StatusOK {
				rw.WriteHeader(status)
				_, _ = rw.Write([]byte(`{"error":{"message":"Permission iam.serviceAccounts.signJwt denied"}}`))
				return
			}
			_, _ = rw.Write([]byte(`{"keyId":"k","signedJwt":"a.b.c"}`))
		default:
			t.Errorf("unexpected call %s %s", r.Method, r.URL.Path)
			rw.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	s := &SignedJWT{MetadataURL: srv.URL, IAMURL: srv.URL}
	tok, err := s.Token(context.Background(), "https://wb-preview-tracker-abc123-uc.a.run.app")
	if err != nil || tok != "a.b.c" {
		t.Fatalf("token: %q %v", tok, err)
	}
	const sa = "workbench-server@p.iam.gserviceaccount.com"
	// IAP on Cloud Run wants the service's own address, with /* for every path.
	if payload["iss"] != sa || payload["sub"] != sa || payload["aud"] != "https://wb-preview-tracker-abc123-uc.a.run.app/*" {
		t.Fatalf("claims: %v", payload)
	}
	iat, exp := payload["iat"].(float64), payload["exp"].(float64)
	if exp-iat != 3600 || time.Since(time.Unix(int64(iat), 0)) > time.Minute {
		t.Fatalf("an hour at most, from now: %v", payload)
	}
	status = http.StatusForbidden
	if _, err := s.Token(context.Background(), "https://wb-preview-tracker-abc123-uc.a.run.app"); err == nil ||
		!strings.Contains(err.Error(), "serviceAccountTokenCreator") || !strings.Contains(err.Error(), "signJwt denied") {
		t.Fatalf("a missing grant must say which: %v", err)
	}
}

// A framework that writes absolute links from the request's Host (FastAPI's
// url_for) links its stylesheets to the test version's own address; the
// proxy points them back to the preview origin, or the page shows with no
// styles.
func TestProxyKeepsAPagesLinksOnThePreviewOrigin(t *testing.T) {
	page := func(host string) string {
		return `<link rel="stylesheet" href="https://` + host + `/static/app.css"><script src="//` + host +
			`/static/app.js"></script><script>var u="https:\/\/` + host + `/api"</script>`
	}
	w := newWorld(t, "https://preview.example.com", func(rw http.ResponseWriter, r *http.Request) {
		rw.Header().Set("ETag", `"v1"`)
		switch r.URL.Path {
		case "/static/app.css":
			rw.Header().Set("Content-Type", "text/css")
			_, _ = io.WriteString(rw, "body{color:red} /* https://"+r.Host+" */")
		case "/gz":
			if r.Header.Get("Accept-Encoding") != "gzip" {
				http.Error(rw, "the proxy asks for gzip only: "+r.Header.Get("Accept-Encoding"), http.StatusBadRequest)
				return
			}
			rw.Header().Set("Content-Type", "text/html; charset=utf-8")
			rw.Header().Set("Content-Encoding", "gzip")
			zw := gzip.NewWriter(rw)
			_, _ = io.WriteString(zw, page(r.Host))
			_ = zw.Close()
		default:
			rw.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = io.WriteString(rw, page(r.Host))
		}
	})
	cookie := w.open(t, "app_1", "tracker", "preview.example.com")
	want := page("preview.example.com")

	resp := w.do("GET", "https://preview.example.com/", http.Header{"Cookie": {cookie}})
	body, _ := io.ReadAll(resp.Body)
	if string(body) != want || resp.Header.Get("Content-Length") != fmt.Sprint(len(want)) || resp.Header.Get("ETag") != "" {
		t.Fatalf("page: %q %v", body, resp.Header)
	}
	resp = w.do("GET", "https://preview.example.com/gz", http.Header{"Cookie": {cookie}, "Accept-Encoding": {"br, gzip, zstd"}})
	body, _ = io.ReadAll(resp.Body)
	if resp.StatusCode != 200 || string(body) != want || resp.Header.Get("Content-Encoding") != "" {
		t.Fatalf("gzip page: %d %q %v", resp.StatusCode, body, resp.Header)
	}
	// Anything but a page passes through as the app sent it.
	resp = w.do("GET", "https://preview.example.com/static/app.css", http.Header{"Cookie": {cookie}})
	body, _ = io.ReadAll(resp.Body)
	up, _ := url.Parse(w.upstream.URL)
	if string(body) != "body{color:red} /* https://"+up.Host+" */" || resp.Header.Get("ETag") != `"v1"` || resp.Header.Get("Content-Type") != "text/css" {
		t.Fatalf("stylesheet: %q %v", body, resp.Header)
	}
}
