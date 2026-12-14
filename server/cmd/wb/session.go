package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"

	workbenchv1 "github.com/thehaymaker/kagent-porcelain/server/gen/workbench/v1"
)

// surfaceHeader labels the CLI's calls in sessions and audit (identity.SurfaceHeader).
const (
	surfaceHeader = "X-Workbench-Surface"
	surfaceCLI    = "cli"
)

func (a *app) loadSettings() (Settings, error) {
	var s Settings
	if _, err := readJSON(a.dir, settingsFile, &s); err != nil {
		return s, err
	}
	if a.server != "" {
		s.Server = a.server
	}
	if a.transport != "" {
		s.Transport = a.transport
	}
	if t := s.transport(); t != transportGRPCWeb && t != transportGRPC {
		return s, fmt.Errorf("--transport must be grpc-web or grpc, not %q", t)
	}
	return s, nil
}

func (a *app) oidc(s Settings) *oidcClient {
	return &oidcClient{settings: s, http: a.http, now: a.now, sleep: a.sleep}
}

// tokenSource returns a bearer token, refreshing and re-saving the stored
// tokens when they are about to expire. It is safe for concurrent use.
type tokenSource struct {
	a  *app
	c  *oidcClient
	mu sync.Mutex
}

func (t *tokenSource) Token(ctx context.Context) (string, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	var tok Tokens
	ok, err := readJSON(t.a.dir, tokensFile, &tok)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", errNotSignedIn
	}
	bearer, refreshed, err := t.c.bearer(ctx, tok)
	if err != nil {
		return "", err
	}
	if refreshed != nil {
		if err := writeJSON(t.a.dir, tokensFile, refreshed); err != nil {
			return "", fmt.Errorf("save refreshed tokens: %w", err)
		}
	}
	return bearer, nil
}

// conn is a connection to the server plus what commands need beside it.
type conn struct {
	grpc.ClientConnInterface
	settings Settings
	close    func() error
}

// dial connects with the configured transport and the stored sign-in.
func (a *app) dial(ctx context.Context) (*conn, error) {
	s, err := a.loadSettings()
	if err != nil {
		return nil, err
	}
	if s.Server == "" {
		return nil, errors.New("no server configured: run `wb login --server https://<workbench host>`")
	}
	ts := &tokenSource{a: a, c: a.oidc(s)}
	// Fail early with a clear message rather than on the first call.
	if _, err := ts.Token(ctx); err != nil {
		return nil, err
	}
	return a.dialWith(s, ts.Token)
}

func (a *app) dialWith(s Settings, token func(context.Context) (string, error)) (*conn, error) {
	u, err := url.Parse(strings.TrimRight(s.Server, "/"))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return nil, fmt.Errorf("server %q must be an http(s) URL", s.Server)
	}
	if s.transport() == transportGRPCWeb {
		wc := &webConn{base: u.String() + s.apiPath(), client: a.http, header: func(ctx context.Context, h http.Header) error {
			tok, err := token(ctx)
			if err != nil {
				return err
			}
			h.Set("Authorization", "Bearer "+tok)
			h.Set(surfaceHeader, surfaceCLI)
			return nil
		}}
		return &conn{ClientConnInterface: wc, settings: s, close: func() error { return nil }}, nil
	}
	// Native gRPC: TLS for https, cleartext HTTP/2 for http (a port-forward).
	host := u.Host
	if u.Port() == "" {
		if u.Scheme == "https" {
			host = net.JoinHostPort(u.Hostname(), "443")
		} else {
			host = net.JoinHostPort(u.Hostname(), "80")
		}
	}
	tc := insecure.NewCredentials()
	if u.Scheme == "https" {
		tc = credentials.NewTLS(&tls.Config{MinVersion: tls.VersionTLS12})
	}
	cc, err := grpc.NewClient(host, grpc.WithTransportCredentials(tc),
		grpc.WithPerRPCCredentials(perRPC{token: token, secure: u.Scheme == "https"}))
	if err != nil {
		return nil, err
	}
	return &conn{ClientConnInterface: cc, settings: s, close: cc.Close}, nil
}

// perRPC sends the bearer token and surface on every native gRPC call.
type perRPC struct {
	token  func(context.Context) (string, error)
	secure bool
}

func (p perRPC) GetRequestMetadata(ctx context.Context, _ ...string) (map[string]string, error) {
	tok, err := p.token(ctx)
	if err != nil {
		return nil, err
	}
	return map[string]string{"authorization": "Bearer " + tok, strings.ToLower(surfaceHeader): surfaceCLI}, nil
}

// RequireTransportSecurity is false only so a cleartext port-forward to the
// controller works; the public transport is always TLS.
func (p perRPC) RequireTransportSecurity() bool { return p.secure }

// webConfig is the part of the web app's /config.json the CLI can use, so
// `wb login --server URL` needs nothing else when the deployment publishes a
// CLI client (web.runtimeConfig.cli in the Helm chart).
type webConfig struct {
	DefaultAgent string `json:"defaultAgent"`
	APIBaseURL   string `json:"apiBaseUrl"`
	CLI          struct {
		Issuer       string   `json:"issuer"`
		ClientID     string   `json:"clientId"`
		ClientSecret string   `json:"clientSecret"`
		Scopes       []string `json:"scopes"`
	} `json:"cli"`
}

func (a *app) fetchWebConfig(ctx context.Context, server string) (webConfig, error) {
	var wc webConfig
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(server, "/")+"/config.json", nil)
	if err != nil {
		return wc, err
	}
	resp, err := a.http.Do(req)
	if err != nil {
		return wc, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return wc, fmt.Errorf("%s/config.json: %s", server, resp.Status)
	}
	err = json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&wc)
	return wc, err
}

func (a *app) login(ctx context.Context, args []string) error {
	fs := a.flags("login")
	issuer := fs.String("issuer", "", "OIDC issuer URL")
	clientID := fs.String("client-id", "", "OAuth client ID registered for the device flow")
	clientSecret := fs.String("client-secret", "", "client secret, only for issuers that demand one of installed apps (Google)")
	scopes := fs.String("scopes", "", `space-separated scopes (default "openid email profile"; Entra also needs offline_access)`)
	agent := fs.String("agent", "", "default agent for wb chat, namespace/name")
	crew := fs.String("crew", "", "the crew to work in by default, by its handle (one of yours)")
	useAccess := fs.Bool("use-access-token", false, "send the access token instead of the ID token")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	s, err := a.loadSettings()
	if err != nil {
		return err
	}
	if s.Server == "" {
		return errors.New("pass --server https://<workbench host>")
	}
	// Fill gaps from the deployment's published configuration.
	if s.Issuer == "" || s.ClientID == "" || s.Agent == "" {
		if wc, err := a.fetchWebConfig(ctx, s.Server); err == nil {
			if s.Issuer == "" && *issuer == "" {
				s.Issuer, s.ClientID, s.ClientSecret, s.Scopes = wc.CLI.Issuer, wc.CLI.ClientID, wc.CLI.ClientSecret, wc.CLI.Scopes
			}
			if s.Agent == "" {
				s.Agent = wc.DefaultAgent
			}
			if s.APIPath == "" && wc.APIBaseURL != "" && strings.HasPrefix(wc.APIBaseURL, "/") {
				s.APIPath = wc.APIBaseURL
			}
		}
	}
	if *issuer != "" {
		s.Issuer = strings.TrimRight(*issuer, "/")
	}
	if *clientID != "" {
		s.ClientID = *clientID
	}
	if *clientSecret != "" {
		s.ClientSecret = *clientSecret
	}
	if *scopes != "" {
		s.Scopes = strings.Fields(*scopes)
	}
	if *agent != "" {
		s.Agent = *agent
	}
	if *useAccess {
		s.UseAccessToken = true
	}
	tok, err := a.oidc(s).login(ctx, func(d deviceAuth) {
		fmt.Fprintf(a.stderr, "To sign in, open %s and enter the code %s\n", d.uri(), d.UserCode)
		if d.VerificationURIComplete != "" {
			fmt.Fprintf(a.stderr, "(or open %s)\n", d.VerificationURIComplete)
		}
		fmt.Fprintln(a.stderr, "Waiting for you to finish signing in...")
	})
	if err != nil {
		return err
	}
	if err := writeJSON(a.dir, settingsFile, s); err != nil {
		return err
	}
	if err := writeJSON(a.dir, tokensFile, tok); err != nil {
		return err
	}
	// Prove the server accepts the token, which also records the sign-in.
	c, err := a.dial(ctx)
	if err != nil {
		return err
	}
	defer c.close()
	me, err := workbenchv1.NewIdentityServiceClient(c).GetMe(ctx, &workbenchv1.GetMeRequest{})
	if err != nil {
		return fmt.Errorf("signed in with %s, but Workbench refused the token: %s", s.Issuer, describe(err))
	}
	fmt.Fprintf(a.stdout, "Signed in to %s as %s.\n", s.Server, personLabel(me.GetPerson()))
	if *crew == "" {
		return nil
	}
	// The crew is checked against the person's own, so a typo is caught
	// here and not by the first command that needs it.
	found, err := a.myCrew(ctx, c, *crew)
	if err != nil {
		return fmt.Errorf("signed in, but the default crew was not set: %w", err)
	}
	s.Crew = found.GetSlug()
	if err := writeJSON(a.dir, settingsFile, s); err != nil {
		return err
	}
	fmt.Fprintf(a.stdout, "Working in crew %s (%s) by default.\n", found.GetSlug(), found.GetName())
	return nil
}

// myCrew finds one of the caller's crews by its handle or ID.
func (a *app) myCrew(ctx context.Context, c *conn, ref string) (*workbenchv1.Crew, error) {
	resp, err := workbenchv1.NewCrewServiceClient(c).ListCrews(ctx, &workbenchv1.ListCrewsRequest{Mine: true,
		Page: &workbenchv1.PageRequest{PageSize: 200}})
	if err != nil {
		return nil, errors.New(describe(err))
	}
	var mine []string
	for _, cr := range resp.GetCrews() {
		if strings.EqualFold(cr.GetSlug(), ref) || cr.GetId() == ref {
			return cr, nil
		}
		mine = append(mine, cr.GetSlug())
	}
	if len(mine) == 0 {
		return nil, fmt.Errorf("you are in no crew called %q, and in no crews yet", ref)
	}
	return nil, fmt.Errorf("you are in no crew called %q; your crews: %s", ref, strings.Join(sorted(mine), ", "))
}

func (a *app) logout(_ context.Context, args []string) error {
	if _, err := parse(a.flags("logout"), args); err != nil {
		return err
	}
	// The issuer's session is left alone: signing out of the browser is the
	// person's own choice. The refresh token goes with the file.
	if err := removeFile(a.dir, tokensFile); err != nil {
		return err
	}
	fmt.Fprintln(a.stdout, "Signed out.")
	return nil
}

func (a *app) token(ctx context.Context, args []string) error {
	fs := a.flags("token")
	headerJSON := fs.Bool("header-json", false, `print {"Authorization": "Bearer ..."} for an MCP client's headers helper`)
	if _, err := parse(fs, args); err != nil {
		return err
	}
	s, err := a.loadSettings()
	if err != nil {
		return err
	}
	tok, err := (&tokenSource{a: a, c: a.oidc(s)}).Token(ctx)
	if err != nil {
		return err
	}
	if *headerJSON {
		return json.NewEncoder(a.stdout).Encode(map[string]string{"Authorization": "Bearer " + tok, surfaceHeader: "mcp"})
	}
	_, err = fmt.Fprintln(a.stdout, tok)
	return err
}

func (a *app) whoami(ctx context.Context, args []string) error {
	if _, err := parse(a.flags("whoami"), args); err != nil {
		return err
	}
	c, err := a.dial(ctx)
	if err != nil {
		return err
	}
	defer c.close()
	me, err := workbenchv1.NewIdentityServiceClient(c).GetMe(ctx, &workbenchv1.GetMeRequest{})
	if err != nil {
		return err
	}
	if a.jsonOut {
		return a.printJSON(me)
	}
	roles := make([]string, 0, len(me.GetRoles()))
	for _, r := range me.GetRoles() {
		roles = append(roles, enumLabel(r.String(), "ROLE_"))
	}
	return a.kv(
		"Person", personLabel(me.GetPerson()),
		"ID", me.GetPerson().GetId(),
		"Groups", strings.Join(me.GetGroups(), ", "),
		"Roles", strings.Join(roles, ", "),
		"Surface", me.GetSurface(),
		"Server", c.settings.Server,
	)
}
