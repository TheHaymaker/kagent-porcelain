package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// This file is the OAuth 2.0 Device Authorization Grant (RFC 8628) against
// an OIDC issuer found by discovery. It is written out rather than taken from
// golang.org/x/oauth2 because that client polls on a whole-second ticker that
// cannot be driven by a test, and because the ID token, not the access
// token, is what Workbench verifies (ADR 0004), so the interesting part of
// every response is an extra field.

// errNotSignedIn is returned when there are no usable tokens.
var errNotSignedIn = errors.New("not signed in: run `wb login`")

// discovery is the part of an OIDC discovery document the CLI reads.
type discovery struct {
	Issuer                      string `json:"issuer"`
	DeviceAuthorizationEndpoint string `json:"device_authorization_endpoint"`
	TokenEndpoint               string `json:"token_endpoint"`
	RevocationEndpoint          string `json:"revocation_endpoint"`
}

func discover(ctx context.Context, hc *http.Client, issuer string) (discovery, error) {
	issuer = strings.TrimRight(issuer, "/")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, issuer+"/.well-known/openid-configuration", nil)
	if err != nil {
		return discovery{}, err
	}
	resp, err := hc.Do(req)
	if err != nil {
		return discovery{}, fmt.Errorf("discovery: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return discovery{}, fmt.Errorf("discovery: %s answered %s", issuer, resp.Status)
	}
	var d discovery
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&d); err != nil {
		return discovery{}, fmt.Errorf("discovery: %w", err)
	}
	// OIDC Discovery 1.0 §4.3: the document must name the issuer it was fetched for.
	if strings.TrimRight(d.Issuer, "/") != issuer {
		return discovery{}, fmt.Errorf("discovery: document names issuer %q, not %q", d.Issuer, issuer)
	}
	if d.TokenEndpoint == "" {
		return discovery{}, fmt.Errorf("discovery: %s publishes no token endpoint", issuer)
	}
	return d, nil
}

// deviceAuth is the device authorization response (RFC 8628 §3.2).
type deviceAuth struct {
	DeviceCode              string `json:"device_code"`
	UserCode                string `json:"user_code"`
	VerificationURI         string `json:"verification_uri"`
	VerificationURIComplete string `json:"verification_uri_complete"`
	// Google's endpoint predates the RFC and says verification_url.
	VerificationURL string `json:"verification_url"`
	ExpiresIn       int64  `json:"expires_in"`
	Interval        int64  `json:"interval"`
}

func (d deviceAuth) uri() string {
	if d.VerificationURI != "" {
		return d.VerificationURI
	}
	return d.VerificationURL
}

// tokenResponse is a token endpoint answer, success or error (RFC 6749 §5).
type tokenResponse struct {
	AccessToken      string `json:"access_token"`
	IDToken          string `json:"id_token"`
	RefreshToken     string `json:"refresh_token"`
	TokenType        string `json:"token_type"`
	ExpiresIn        int64  `json:"expires_in"`
	Error            string `json:"error"`
	ErrorDescription string `json:"error_description"`
}

type oauthError struct{ code, description string }

func (e *oauthError) Error() string {
	if e.description != "" {
		return e.code + ": " + e.description
	}
	return e.code
}

// postForm sends a form to an OAuth endpoint and decodes the JSON answer.
// Error answers (400/401 with an "error" member) come back as *oauthError.
func postForm(ctx context.Context, hc *http.Client, endpoint string, form url.Values, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	var e struct {
		Error            string `json:"error"`
		ErrorDescription string `json:"error_description"`
	}
	_ = json.Unmarshal(body, &e)
	if e.Error != "" {
		return &oauthError{code: e.Error, description: e.ErrorDescription}
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s answered %s", endpoint, resp.Status)
	}
	return json.Unmarshal(body, out)
}

// oidcClient signs in and refreshes against one issuer.
type oidcClient struct {
	settings Settings
	http     *http.Client
	now      func() time.Time
	// sleep waits between polls; tests replace it so they do not wait.
	sleep func(context.Context, time.Duration) error
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func (c *oidcClient) clientForm() url.Values {
	v := url.Values{"client_id": {c.settings.ClientID}}
	if c.settings.ClientSecret != "" {
		v.Set("client_secret", c.settings.ClientSecret)
	}
	return v
}

// login runs the device flow. prompt is called once with the code to show.
func (c *oidcClient) login(ctx context.Context, prompt func(deviceAuth)) (Tokens, error) {
	if c.settings.Issuer == "" || c.settings.ClientID == "" {
		return Tokens{}, errors.New("an issuer and a client ID are needed: pass --issuer and --client-id, or ask your platform team for them")
	}
	d, err := discover(ctx, c.http, c.settings.Issuer)
	if err != nil {
		return Tokens{}, err
	}
	if d.DeviceAuthorizationEndpoint == "" {
		return Tokens{}, fmt.Errorf("%s does not offer the device authorization grant", c.settings.Issuer)
	}
	form := c.clientForm()
	form.Set("scope", strings.Join(c.settings.scopes(), " "))
	var da deviceAuth
	if err := postForm(ctx, c.http, d.DeviceAuthorizationEndpoint, form, &da); err != nil {
		return Tokens{}, fmt.Errorf("device authorization: %w", err)
	}
	if da.DeviceCode == "" || da.UserCode == "" || da.uri() == "" {
		return Tokens{}, errors.New("device authorization: incomplete answer from the issuer")
	}
	prompt(da)

	interval := time.Duration(da.Interval) * time.Second
	if interval <= 0 {
		interval = 5 * time.Second // RFC 8628 §3.2 default
	}
	if da.ExpiresIn > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, c.now().Add(time.Duration(da.ExpiresIn)*time.Second))
		defer cancel()
	}
	poll := c.clientForm()
	poll.Set("grant_type", "urn:ietf:params:oauth:grant-type:device_code")
	poll.Set("device_code", da.DeviceCode)
	for {
		if err := c.sleep(ctx, interval); err != nil {
			if errors.Is(err, context.DeadlineExceeded) {
				return Tokens{}, errors.New("the code expired before sign-in finished; run `wb login` again")
			}
			return Tokens{}, err
		}
		var tr tokenResponse
		err := postForm(ctx, c.http, d.TokenEndpoint, poll, &tr)
		var oe *oauthError
		switch {
		case err == nil:
			return c.tokens(tr, Tokens{})
		case errors.As(err, &oe) && oe.code == "authorization_pending":
		case errors.As(err, &oe) && oe.code == "slow_down":
			interval += 5 * time.Second // RFC 8628 §3.5
		case errors.As(err, &oe) && oe.code == "access_denied":
			return Tokens{}, errors.New("sign-in was refused")
		case errors.As(err, &oe) && oe.code == "expired_token":
			return Tokens{}, errors.New("the code expired before sign-in finished; run `wb login` again")
		default:
			return Tokens{}, fmt.Errorf("token: %w", err)
		}
	}
}

// tokens turns a token response into stored tokens. A refresh answer may
// omit the refresh token (keep the old one) and, from some issuers, the ID
// token (keep the old one only if it is still valid; bearer() decides).
func (c *oidcClient) tokens(tr tokenResponse, prev Tokens) (Tokens, error) {
	t := Tokens{AccessToken: tr.AccessToken, IDToken: tr.IDToken, RefreshToken: tr.RefreshToken,
		Issuer: c.settings.Issuer, ClientID: c.settings.ClientID}
	if t.RefreshToken == "" {
		t.RefreshToken = prev.RefreshToken
	}
	if t.IDToken == "" {
		t.IDToken = prev.IDToken
	}
	if tr.ExpiresIn > 0 {
		t.Expiry = c.now().Add(time.Duration(tr.ExpiresIn) * time.Second)
	}
	if c.settings.UseAccessToken && t.AccessToken == "" {
		return Tokens{}, errors.New("the issuer returned no access token")
	}
	if !c.settings.UseAccessToken && t.IDToken == "" {
		return Tokens{}, errors.New("the issuer returned no ID token: include the openid scope")
	}
	return t, nil
}

// refresh exchanges the refresh token for new tokens.
func (c *oidcClient) refresh(ctx context.Context, prev Tokens) (Tokens, error) {
	if prev.RefreshToken == "" {
		return Tokens{}, errors.New("the session has expired and there is no refresh token: run `wb login`")
	}
	d, err := discover(ctx, c.http, c.settings.Issuer)
	if err != nil {
		return Tokens{}, err
	}
	form := c.clientForm()
	form.Set("grant_type", "refresh_token")
	form.Set("refresh_token", prev.RefreshToken)
	var tr tokenResponse
	if err := postForm(ctx, c.http, d.TokenEndpoint, form, &tr); err != nil {
		var oe *oauthError
		if errors.As(err, &oe) && oe.code == "invalid_grant" {
			return Tokens{}, errors.New("the session has expired: run `wb login`")
		}
		return Tokens{}, fmt.Errorf("refresh: %w", err)
	}
	return c.tokens(tr, prev)
}

// freshFor is how long a bearer token must still be valid to be sent; less
// than this and it is refreshed first, so it does not expire in flight.
const freshFor = 2 * time.Minute

// bearer returns the token to send, and the tokens to store when it had to
// refresh them (nil otherwise).
func (c *oidcClient) bearer(ctx context.Context, t Tokens) (string, *Tokens, error) {
	if t.Issuer != c.settings.Issuer || t.ClientID != c.settings.ClientID {
		return "", nil, errNotSignedIn
	}
	tok, exp := c.pick(t)
	if tok != "" && c.now().Add(freshFor).Before(exp) {
		return tok, nil, nil
	}
	nt, err := c.refresh(ctx, t)
	if err != nil {
		return "", nil, err
	}
	tok, exp = c.pick(nt)
	if tok == "" || !c.now().Before(exp) {
		return "", nil, errors.New("the issuer's refreshed token is already expired: run `wb login`")
	}
	return tok, &nt, nil
}

// pick chooses the configured token and when it expires. An ID token's own
// exp claim is authoritative; the server checks exactly that.
func (c *oidcClient) pick(t Tokens) (string, time.Time) {
	if c.settings.UseAccessToken {
		if exp, ok := jwtExpiry(t.AccessToken); ok {
			return t.AccessToken, exp
		}
		return t.AccessToken, t.Expiry
	}
	exp, _ := jwtExpiry(t.IDToken)
	return t.IDToken, exp
}

// jwtExpiry reads a JWT's exp claim without verifying it. The CLI only uses
// it to decide when to refresh; the server verifies the signature.
func jwtExpiry(raw string) (time.Time, bool) {
	c, ok := jwtClaims(raw)
	if !ok {
		return time.Time{}, false
	}
	exp, ok := c["exp"].(float64)
	if !ok {
		return time.Time{}, false
	}
	return time.Unix(int64(exp), 0), true
}

func jwtClaims(raw string) (map[string]any, bool) {
	parts := strings.Split(raw, ".")
	if len(parts) != 3 {
		return nil, false
	}
	b, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, false
	}
	var c map[string]any
	if json.Unmarshal(b, &c) != nil {
		return nil, false
	}
	return c, true
}
