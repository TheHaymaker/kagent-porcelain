package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeJWT is an unsigned token with the given claims. The CLI never verifies
// tokens (the server does); it only reads exp to decide when to refresh.
func fakeJWT(claims map[string]any) string {
	h := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))
	b, _ := json.Marshal(claims)
	return h + "." + base64.RawURLEncoding.EncodeToString(b) + ".sig"
}

// fakeIssuer is an OIDC issuer offering the device authorization grant.
type fakeIssuer struct {
	*httptest.Server
	t *testing.T

	mu sync.Mutex
	// pending is how many polls answer authorization_pending; slowDown makes
	// the first poll answer slow_down.
	pending  int
	slowDown bool
	deny     bool
	polls    int
	// noDevice drops the device endpoint from discovery.
	noDevice bool
	// refreshes counts refresh_token grants; refreshIDToken is what they return.
	refreshes      int
	refreshIDToken string
	idTokenTTL     time.Duration
	forms          []map[string]string
}

func newFakeIssuer(t *testing.T) *fakeIssuer {
	f := &fakeIssuer{t: t, idTokenTTL: time.Hour}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		d := map[string]string{"issuer": f.URL, "token_endpoint": f.URL + "/token"}
		if !f.noDevice {
			d["device_authorization_endpoint"] = f.URL + "/device"
		}
		_ = json.NewEncoder(w).Encode(d)
	})
	mux.HandleFunc("POST /device", func(w http.ResponseWriter, r *http.Request) {
		f.record(r)
		if r.PostForm.Get("client_id") != "wb-cli" {
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid_client"})
			return
		}
		// Google's spelling, to prove it is understood.
		_ = json.NewEncoder(w).Encode(map[string]any{"device_code": "dev-123", "user_code": "WXYZ-1234",
			"verification_url": f.URL + "/activate", "expires_in": 600, "interval": 1})
	})
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		f.record(r)
		f.mu.Lock()
		defer f.mu.Unlock()
		oauthErr := func(code string) {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": code})
		}
		switch r.PostForm.Get("grant_type") {
		case "urn:ietf:params:oauth:grant-type:device_code":
			f.polls++
			if r.PostForm.Get("device_code") != "dev-123" {
				oauthErr("invalid_grant")
				return
			}
			if f.deny {
				oauthErr("access_denied")
				return
			}
			if f.slowDown {
				f.slowDown = false
				oauthErr("slow_down")
				return
			}
			if f.pending > 0 {
				f.pending--
				oauthErr("authorization_pending")
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "at-1", "refresh_token": "rt-1", "token_type": "Bearer",
				"expires_in": 3600, "id_token": f.idToken("first")})
		case "refresh_token":
			f.refreshes++
			if r.PostForm.Get("refresh_token") != "rt-1" {
				oauthErr("invalid_grant")
				return
			}
			// No refresh_token in the answer: the old one must be kept.
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "at-2", "token_type": "Bearer", "expires_in": 3600,
				"id_token": f.idToken("refreshed")})
		default:
			oauthErr("unsupported_grant_type")
		}
	})
	f.Server = httptest.NewServer(mux)
	t.Cleanup(f.Close)
	return f
}

func (f *fakeIssuer) idToken(nonce string) string {
	return fakeJWT(map[string]any{"iss": f.URL, "aud": "wb-cli", "sub": "alice", "email": "alice@example.com",
		"exp": time.Now().Add(f.idTokenTTL).Unix(), "n": nonce})
}

func (f *fakeIssuer) record(r *http.Request) {
	_ = r.ParseForm()
	m := map[string]string{"path": r.URL.Path}
	for k := range r.PostForm {
		m[k] = r.PostForm.Get(k)
	}
	f.mu.Lock()
	f.forms = append(f.forms, m)
	f.mu.Unlock()
}

func testOIDC(f *fakeIssuer) (*oidcClient, *[]time.Duration) {
	var waits []time.Duration
	c := &oidcClient{
		settings: Settings{Issuer: f.URL, ClientID: "wb-cli", ClientSecret: "not-secret"},
		http:     f.Client(),
		now:      time.Now,
		sleep: func(ctx context.Context, d time.Duration) error {
			waits = append(waits, d)
			return ctx.Err()
		},
	}
	return c, &waits
}

func TestDeviceFlow(t *testing.T) {
	f := newFakeIssuer(t)
	f.pending, f.slowDown = 2, true
	c, waits := testOIDC(f)
	var shown deviceAuth
	tok, err := c.login(context.Background(), func(d deviceAuth) { shown = d })
	if err != nil {
		t.Fatal(err)
	}
	if shown.UserCode != "WXYZ-1234" || shown.uri() != f.URL+"/activate" {
		t.Fatalf("prompt %+v", shown)
	}
	if tok.RefreshToken != "rt-1" || tok.AccessToken != "at-1" || !strings.Contains(tok.IDToken, ".") {
		t.Fatalf("tokens %+v", tok)
	}
	if tok.Issuer != f.URL || tok.ClientID != "wb-cli" {
		t.Fatalf("tokens not tagged with their issuer: %+v", tok)
	}
	// One slow_down, two pending, then success; slow_down adds five seconds for good.
	want := []time.Duration{time.Second, time.Second + 5*time.Second, 6 * time.Second, 6 * time.Second}
	if fmt.Sprint(*waits) != fmt.Sprint(want) {
		t.Fatalf("waits %v, want %v", *waits, want)
	}
	if f.polls != 4 {
		t.Fatalf("polls %d", f.polls)
	}
	dev := f.forms[0]
	if dev["path"] != "/device" || dev["scope"] != "openid email profile" || dev["client_secret"] != "not-secret" {
		t.Fatalf("device request %v", dev)
	}
}

func TestDeviceFlowRefused(t *testing.T) {
	f := newFakeIssuer(t)
	f.deny = true
	c, _ := testOIDC(f)
	_, err := c.login(context.Background(), func(deviceAuth) {})
	if err == nil || !strings.Contains(err.Error(), "refused") {
		t.Fatalf("err %v", err)
	}
}

func TestDeviceFlowNeedsDeviceEndpoint(t *testing.T) {
	f := newFakeIssuer(t)
	f.noDevice = true
	c, _ := testOIDC(f)
	if _, err := c.login(context.Background(), func(deviceAuth) {}); err == nil || !strings.Contains(err.Error(), "device authorization") {
		t.Fatalf("err %v", err)
	}
}

func TestDiscoveryIssuerMismatch(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{"issuer": "https://evil.example", "token_endpoint": "x"})
	}))
	defer srv.Close()
	if _, err := discover(context.Background(), srv.Client(), srv.URL); err == nil {
		t.Fatal("a discovery document naming another issuer must be refused")
	}
}

func TestBearerRefreshesNearExpiry(t *testing.T) {
	f := newFakeIssuer(t)
	c, _ := testOIDC(f)
	tok, err := c.login(context.Background(), func(deviceAuth) {})
	if err != nil {
		t.Fatal(err)
	}
	// Fresh: used as is.
	b, refreshed, err := c.bearer(context.Background(), tok)
	if err != nil || refreshed != nil || b != tok.IDToken {
		t.Fatalf("fresh token: %v %v", refreshed, err)
	}
	// About to expire: refreshed, refresh token kept.
	tok.IDToken = fakeJWT(map[string]any{"exp": time.Now().Add(30 * time.Second).Unix()})
	b, refreshed, err = c.bearer(context.Background(), tok)
	if err != nil {
		t.Fatal(err)
	}
	if refreshed == nil || refreshed.RefreshToken != "rt-1" || b != refreshed.IDToken || f.refreshes != 1 {
		t.Fatalf("refresh: %+v", refreshed)
	}
	if claims, _ := jwtClaims(b); claims["n"] != "refreshed" {
		t.Fatalf("not the refreshed token: %v", claims)
	}
	// No refresh token: sign in again.
	tok.RefreshToken = ""
	if _, _, err := c.bearer(context.Background(), tok); err == nil || !strings.Contains(err.Error(), "wb login") {
		t.Fatalf("err %v", err)
	}
	// Tokens for another issuer or client are not sent.
	other := *refreshed
	other.ClientID = "web"
	if _, _, err := c.bearer(context.Background(), other); err != errNotSignedIn {
		t.Fatalf("err %v", err)
	}
}

func TestLoginStoresTokensPrivately(t *testing.T) {
	f := newFakeIssuer(t)
	env := newTestEnv(t, transportGRPCWeb, false)
	env.app.http = f.Client()
	// The fake API server trusts whatever the fake issuer minted for alice.
	env.api.acceptAny = true
	out, err := env.run("login", "--server", env.server, "--issuer", f.URL, "--client-id", "wb-cli", "--agent", "team/builder")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Signed in to "+env.server+" as Alice <alice@example.com>") {
		t.Fatalf("output %q", out)
	}
	if !strings.Contains(env.errOut.String(), "WXYZ-1234") {
		t.Fatalf("the user code was not shown: %q", env.errOut.String())
	}
	for _, name := range []string{tokensFile, settingsFile} {
		fi, err := os.Stat(filepath.Join(env.app.dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != 0o600 {
			t.Fatalf("%s has mode %v", name, fi.Mode().Perm())
		}
	}
	var s Settings
	if _, err := readJSON(env.app.dir, settingsFile, &s); err != nil || s.Agent != "team/builder" || s.Issuer != f.URL {
		t.Fatalf("settings %+v %v", s, err)
	}
	// The surface header names the CLI.
	if env.api.lastSurface != surfaceCLI {
		t.Fatalf("surface %q", env.api.lastSurface)
	}
	if _, err := env.run("logout"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(env.app.dir, tokensFile)); !os.IsNotExist(err) {
		t.Fatal("logout must delete the tokens")
	}
	if _, err := env.run("whoami"); err == nil || !strings.Contains(err.Error(), "wb login") {
		t.Fatalf("err %v", err)
	}
}

func TestLoginReadsPublishedCLIConfig(t *testing.T) {
	f := newFakeIssuer(t)
	env := newTestEnv(t, transportGRPCWeb, false)
	env.app.http = f.Client()
	env.api.acceptAny = true
	env.api.webConfig = fmt.Sprintf(`{"defaultAgent":"ns/agent","apiBaseUrl":"/api","cli":{"issuer":%q,"clientId":"wb-cli"}}`, f.URL)
	if _, err := env.run("login", "--server", env.server); err != nil {
		t.Fatal(err)
	}
	var s Settings
	if _, err := readJSON(env.app.dir, settingsFile, &s); err != nil || s.ClientID != "wb-cli" || s.Agent != "ns/agent" {
		t.Fatalf("settings %+v %v", s, err)
	}
}
