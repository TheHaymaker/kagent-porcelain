// Package identity is Workbench's authenticator. It replaces kagent's
// cookie-and-proxy sign-in with bearer tokens that every surface can carry:
// the web app and mobile apps hold a company OIDC token, the Teams bot holds
// a Microsoft token that resolves to a company person through a link, and
// the server itself mints short-lived delegation tokens for its own loopback
// calls into kagent.
package identity

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/kagent-dev/kagent/go/core/pkg/auth"
	"github.com/lestrrat-go/jwx/jwk"
	"github.com/lestrrat-go/jwx/jwt"
)

// ErrUnauthenticated is returned for any credential that does not identify a person.
var ErrUnauthenticated = errors.New("unauthenticated")

// ErrNotLinked is returned for a valid token from a linked-identity issuer
// that no person has linked yet.
var ErrNotLinked = errors.New("identity not linked to a company account")

// IssuerKind says what a token from an issuer means.
type IssuerKind string

const (
	// Company issuers sign people in directly. Their subjects are principals.
	Company IssuerKind = "company"
	// Linked issuers (Microsoft, for Teams) only identify a person through an identity link.
	Linked IssuerKind = "linked"
)

// Issuer configures one trusted token issuer.
type Issuer struct {
	Kind      IssuerKind `json:"kind" yaml:"kind"`
	URL       string     `json:"url" yaml:"url"`
	Audiences []string   `json:"audiences" yaml:"audiences"`
	// JWKSURL overrides discovery.
	JWKSURL string `json:"jwksUrl,omitempty" yaml:"jwksUrl,omitempty"`
	// JWKSFile reads the keys from a file instead (a mounted Secret). It is
	// for test issuers, such as the one the end-to-end smoke test signs with;
	// real issuers publish their keys.
	JWKSFile    string `json:"jwksFile,omitempty" yaml:"jwksFile,omitempty"`
	EmailClaim  string `json:"emailClaim,omitempty" yaml:"emailClaim,omitempty"`
	NameClaim   string `json:"nameClaim,omitempty" yaml:"nameClaim,omitempty"`
	GroupsClaim string `json:"groupsClaim,omitempty" yaml:"groupsClaim,omitempty"`
	// SubjectClaim names the stable subject; Microsoft's is "oid".
	SubjectClaim string `json:"subjectClaim,omitempty" yaml:"subjectClaim,omitempty"`
	// Surface labels sessions from this issuer (web, teams, ios, android).
	// A "surface" claim or X-Workbench-Surface header overrides it.
	Surface string `json:"surface,omitempty" yaml:"surface,omitempty"`
	// EmailGroups grants groups by email address, for issuers whose tokens
	// carry none (Google Identity Platform). A key is an address
	// (alice@example.com) or a whole domain written "@example.com", which
	// matches every address at exactly that domain (not its subdomains). It
	// applies only when the token's email_verified claim is true; groups
	// from the token are kept, and the groups of every matching key are added.
	EmailGroups map[string][]string `json:"emailGroups,omitempty" yaml:"emailGroups,omitempty"`
}

// groupsFor adds the issuer's email-mapped groups to the token's.
func (is Issuer) groupsFor(claims map[string]any, email string, groups []string) []string {
	if len(is.EmailGroups) == 0 || email == "" {
		return groups
	}
	if verified, _ := claims["email_verified"].(bool); !verified {
		return groups
	}
	at := strings.LastIndexByte(email, '@')
	if at <= 0 || at == len(email)-1 {
		return groups
	}
	domain := email[at:]
	for addr, extra := range is.EmailGroups {
		if strings.EqualFold(addr, email) || (strings.HasPrefix(addr, "@") && strings.EqualFold(addr, domain)) {
			for _, g := range extra {
				if !slices.Contains(groups, g) {
					groups = append(groups, g)
				}
			}
		}
	}
	return groups
}

// Claims Workbench adds to a principal.
const (
	ClaimEmail      = "email"
	ClaimName       = "name"
	ClaimGroups     = "groups"
	ClaimSurface    = "workbench_surface"
	ClaimActor      = "workbench_actor"
	ClaimDelegated  = "workbench_delegated"
	InternalIssuer  = "workbench-internal"
	SurfaceHeader   = "X-Workbench-Surface"
	internalTTL     = 2 * time.Minute
	maxClockSkew    = 60 * time.Second
	defaultSurface  = "web"
	tokenTypeHeader = "wbi"
	// Claims of a caller that presented an access token (P5.14).
	ClaimToken      = "workbench_token"
	ClaimTokenKind  = "workbench_token_kind"
	ClaimTokenScope = "workbench_token_scope"
	ClaimTokenCrew  = "workbench_token_crew"
	ClaimTokenName  = "workbench_token_name"
	// SystemPrincipal is the server itself, for reads no person makes (looking
	// up the session a push notification is about). It holds SystemGroups.
	SystemPrincipal = "workbench-system"
)

// Links resolves linked identities and remembers who signed in.
type Links interface {
	ResolveLink(ctx context.Context, issuer, subject string) (string, error)
	// PersonGroups returns what the person's company sign-in last reported.
	PersonGroups(ctx context.Context, personID string) (email, name string, groups []string, err error)
	// Seen records a company sign-in.
	Seen(ctx context.Context, personID, email, name string, groups []string)
}

// Access token prefixes: a personal token and a crew's CI key (P5.14).
const (
	PersonalTokenPrefix = "wbp_"
	CIKeyPrefix         = "wbk_"
)

// IsAccessToken reports whether a bearer value is shaped like an access
// token rather than a sign-in.
func IsAccessToken(raw string) bool {
	return strings.HasPrefix(raw, PersonalTokenPrefix) || strings.HasPrefix(raw, CIKeyPrefix)
}

// Grant is what an access token allows: it acts as a person, within a
// scope, and a CI key within one crew.
type Grant struct {
	TokenID string
	// Kind is personal or ci.
	Kind string
	Name string
	// Scope is read or run.
	Scope string
	// CrewID is the one crew a CI key works in; empty for a personal token.
	CrewID string
}

// AccessTokens checks a presented access token on every request, so a
// revoked one is refused at once.
type AccessTokens interface {
	// VerifyAccessToken returns the person the token acts as and what it
	// allows, or an error for an unknown, revoked or expired token.
	VerifyAccessToken(ctx context.Context, raw string) (personID string, g Grant, err error)
}

// KeySet fetches an issuer's verification keys.
type KeySet interface {
	Keys(ctx context.Context, issuer Issuer) (jwk.Set, error)
}

// Authenticator implements kagent's auth.AuthProvider.
type Authenticator struct {
	issuers  []Issuer
	keys     KeySet
	links    Links
	internal []byte
	// SystemGroups are the groups SystemPrincipal holds; typically the
	// platform group, so it may read any session.
	SystemGroups []string
	// Tokens accepts personal tokens and CI keys; nil refuses them all.
	Tokens AccessTokens
	now    func() time.Time
	log    *slog.Logger
}

var _ auth.AuthProvider = (*Authenticator)(nil)

// New builds an authenticator. internalKey signs the server's own delegation
// tokens and must be at least 32 bytes.
func New(issuers []Issuer, keys KeySet, links Links, internalKey []byte) (*Authenticator, error) {
	if len(internalKey) < 32 {
		return nil, fmt.Errorf("identity: internal signing key must be at least 32 bytes")
	}
	if len(issuers) == 0 {
		return nil, fmt.Errorf("identity: at least one issuer is required")
	}
	for i := range issuers {
		is := &issuers[i]
		is.URL = strings.TrimRight(is.URL, "/")
		if is.URL == "" || len(is.Audiences) == 0 {
			return nil, fmt.Errorf("identity: issuer %d needs a url and at least one audience", i)
		}
		if is.Kind != Company && is.Kind != Linked {
			return nil, fmt.Errorf("identity: issuer %s has unknown kind %q", is.URL, is.Kind)
		}
		if is.URL == InternalIssuer {
			return nil, fmt.Errorf("identity: %s is reserved", InternalIssuer)
		}
	}
	return &Authenticator{issuers: issuers, keys: keys, links: links, internal: internalKey, now: time.Now, log: slog.Default()}, nil
}

// session is an authenticated caller. It deliberately carries no token
// source, so kagent never forwards the caller's own credential onwards.
type session struct{ p auth.Principal }

func (s session) Principal() auth.Principal { return s.p }

// Authenticate identifies the caller from its bearer token.
func (a *Authenticator) Authenticate(ctx context.Context, h http.Header, _ url.Values) (auth.Session, error) {
	if len(h.Values("Authorization")) != 1 {
		return nil, ErrUnauthenticated
	}
	raw, ok := strings.CutPrefix(h.Get("Authorization"), "Bearer ")
	if !ok || raw == "" {
		return nil, ErrUnauthenticated
	}
	if strings.HasPrefix(raw, tokenTypeHeader+".") {
		p, err := a.verifyInternal(raw)
		if err != nil {
			return nil, ErrUnauthenticated
		}
		return session{p}, nil
	}
	if IsAccessToken(raw) {
		p, err := a.verifyAccessToken(ctx, raw, h.Get(SurfaceHeader))
		if err != nil {
			a.log.WarnContext(ctx, "access token rejected", "error", err)
			return nil, ErrUnauthenticated
		}
		return session{p}, nil
	}
	p, err := a.verifyExternal(ctx, raw, h.Get(SurfaceHeader))
	if err != nil {
		// The reason names the check that failed and the issuer, never the token.
		a.log.WarnContext(ctx, "token rejected", "error", err)
		if errors.Is(err, ErrNotLinked) {
			return nil, err
		}
		return nil, ErrUnauthenticated
	}
	return session{p}, nil
}

// UpstreamAuth passes the caller's identity, not their token, onwards.
func (a *Authenticator) UpstreamAuth(r *http.Request, s auth.Session, _ string) error {
	return auth.ForwardCredential(r, s)
}

// Surfaces an access token's calls come from: wb, or any other MCP client.
const (
	SurfaceMCP = "mcp"
	SurfaceCLI = "wb"
)

// IsCLISurface reports whether a surface label means the wb command line:
// "wb", or "cli" as wb's own header has always said.
func IsCLISurface(surface string) bool { return surface == SurfaceCLI || surface == "cli" }

// verifyAccessToken identifies the person an access token acts as. The
// principal is that person, with what their last company sign-in reported,
// and carries the token's grant; Workbench's own services refuse such a
// caller everywhere but the person-facing tools on /mcp.
func (a *Authenticator) verifyAccessToken(ctx context.Context, raw, surfaceHeader string) (auth.Principal, error) {
	if a.Tokens == nil || a.links == nil {
		return auth.Principal{}, errors.New("access tokens are not accepted here")
	}
	personID, g, err := a.Tokens.VerifyAccessToken(ctx, raw)
	if err != nil {
		return auth.Principal{}, err
	}
	if personID == "" || g.TokenID == "" {
		return auth.Principal{}, errors.New("access token names no person")
	}
	email, name, groups, err := a.links.PersonGroups(ctx, personID)
	if err != nil {
		return auth.Principal{}, fmt.Errorf("the token's person: %w", err)
	}
	surface := SurfaceMCP
	if IsCLISurface(surfaceHeader) {
		surface = SurfaceCLI
	}
	return auth.Principal{ID: personID, Claims: map[string]any{
		"iss": InternalIssuer, ClaimEmail: email, ClaimName: name, ClaimGroups: groups, ClaimSurface: surface,
		ClaimToken: g.TokenID, ClaimTokenKind: g.Kind, ClaimTokenScope: g.Scope, ClaimTokenCrew: g.CrewID, ClaimTokenName: g.Name,
	}}, nil
}

func (a *Authenticator) issuer(iss string) (Issuer, bool) {
	iss = strings.TrimRight(iss, "/")
	for _, is := range a.issuers {
		if is.URL == iss {
			return is, true
		}
	}
	return Issuer{}, false
}

func (a *Authenticator) verifyExternal(ctx context.Context, raw, surfaceHeader string) (auth.Principal, error) {
	unverified, err := jwt.ParseString(raw)
	if err != nil {
		return auth.Principal{}, err
	}
	is, ok := a.issuer(unverified.Issuer())
	if !ok {
		return auth.Principal{}, fmt.Errorf("untrusted issuer %q", unverified.Issuer())
	}
	set, err := a.keys.Keys(ctx, is)
	if err != nil {
		return auth.Principal{}, fmt.Errorf("keys for %s: %w", is.URL, err)
	}
	tok, err := jwt.ParseString(raw, jwt.WithKeySet(set), jwt.WithValidate(true),
		jwt.WithClock(jwt.ClockFunc(a.now)), jwt.WithAcceptableSkew(maxClockSkew))
	if err != nil {
		return auth.Principal{}, err
	}
	if strings.TrimRight(tok.Issuer(), "/") != is.URL {
		return auth.Principal{}, fmt.Errorf("issuer mismatch")
	}
	if !slices.ContainsFunc(tok.Audience(), func(aud string) bool { return slices.Contains(is.Audiences, aud) }) {
		return auth.Principal{}, fmt.Errorf("audience not accepted")
	}
	if tok.Expiration().IsZero() {
		return auth.Principal{}, fmt.Errorf("token has no expiry")
	}
	claims, err := tok.AsMap(ctx)
	if err != nil {
		return auth.Principal{}, err
	}
	subject := tok.Subject()
	if is.SubjectClaim != "" {
		subject, _ = claims[is.SubjectClaim].(string)
	}
	if subject == "" {
		return auth.Principal{}, fmt.Errorf("token has no subject")
	}
	surface := firstNonEmpty(stringClaim(claims, "surface"), surfaceHeader, is.Surface, defaultSurface)

	if is.Kind == Linked {
		personID, err := a.links.ResolveLink(ctx, is.URL, subject)
		if err != nil {
			return auth.Principal{}, fmt.Errorf("%w (%s)", ErrNotLinked, err)
		}
		email, name, groups, err := a.links.PersonGroups(ctx, personID)
		if err != nil {
			return auth.Principal{}, err
		}
		return auth.Principal{ID: personID, Claims: map[string]any{
			"iss": is.URL, "sub": subject, ClaimEmail: email, ClaimName: name, ClaimGroups: groups, ClaimSurface: surface,
		}}, nil
	}

	email := stringClaim(claims, firstNonEmpty(is.EmailClaim, "email"))
	name := stringClaim(claims, firstNonEmpty(is.NameClaim, "name"))
	groups := is.groupsFor(claims, email, stringsClaim(claims, firstNonEmpty(is.GroupsClaim, "groups")))
	id := auth.PrincipalID(is.URL, subject)
	if a.links != nil {
		a.links.Seen(ctx, id, email, name, groups)
	}
	return auth.Principal{ID: id, Claims: map[string]any{
		"iss": is.URL, "sub": subject, ClaimEmail: email, ClaimName: name, ClaimGroups: groups, ClaimSurface: surface,
	}}, nil
}

// VerifyLinkToken checks an ID token from a linked issuer for the
// LinkIdentity call and returns its issuer, subject and a display hint.
func (a *Authenticator) VerifyLinkToken(ctx context.Context, raw string) (issuer, subject, hint string, err error) {
	unverified, err := jwt.ParseString(raw)
	if err != nil {
		return "", "", "", ErrUnauthenticated
	}
	is, ok := a.issuer(unverified.Issuer())
	if !ok || is.Kind != Linked {
		return "", "", "", fmt.Errorf("issuer %q is not one that can be linked", unverified.Issuer())
	}
	set, err := a.keys.Keys(ctx, is)
	if err != nil {
		return "", "", "", err
	}
	tok, err := jwt.ParseString(raw, jwt.WithKeySet(set), jwt.WithValidate(true),
		jwt.WithClock(jwt.ClockFunc(a.now)), jwt.WithAcceptableSkew(maxClockSkew))
	if err != nil {
		return "", "", "", ErrUnauthenticated
	}
	if !slices.ContainsFunc(tok.Audience(), func(aud string) bool { return slices.Contains(is.Audiences, aud) }) {
		return "", "", "", ErrUnauthenticated
	}
	claims, err := tok.AsMap(ctx)
	if err != nil {
		return "", "", "", err
	}
	subject = tok.Subject()
	if is.SubjectClaim != "" {
		subject, _ = claims[is.SubjectClaim].(string)
	}
	if subject == "" {
		return "", "", "", ErrUnauthenticated
	}
	hint = firstNonEmpty(stringClaim(claims, "preferred_username"), stringClaim(claims, "email"), stringClaim(claims, "name"))
	return is.URL, subject, hint, nil
}

// internalClaims are the payload of a delegation token.
type internalClaims struct {
	Sub     string   `json:"sub"`
	Actor   string   `json:"act,omitempty"`
	Groups  []string `json:"groups,omitempty"`
	Email   string   `json:"email,omitempty"`
	Expires int64    `json:"exp"`
	Purpose string   `json:"purpose"`
}

// Mint issues a short-lived token the server uses to call kagent as
// principalID. actorID records who the call is really for (an approver whose
// decision is being delivered); it is kept on the principal for audit.
//
// These tokens never leave the process's loopback calls: nothing returns
// them to a client.
func (a *Authenticator) Mint(principalID, actorID, purpose string) string {
	c := internalClaims{Sub: principalID, Actor: actorID, Expires: a.now().Add(internalTTL).Unix(), Purpose: purpose}
	body, _ := json.Marshal(c)
	payload := base64.RawURLEncoding.EncodeToString(body)
	return tokenTypeHeader + "." + payload + "." + a.sign(payload)
}

func (a *Authenticator) sign(payload string) string {
	m := hmac.New(sha256.New, a.internal)
	m.Write([]byte(tokenTypeHeader + "." + payload))
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

func (a *Authenticator) verifyInternal(raw string) (auth.Principal, error) {
	parts := strings.Split(raw, ".")
	if len(parts) != 3 || parts[0] != tokenTypeHeader {
		return auth.Principal{}, ErrUnauthenticated
	}
	if !hmac.Equal([]byte(a.sign(parts[1])), []byte(parts[2])) {
		return auth.Principal{}, ErrUnauthenticated
	}
	body, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return auth.Principal{}, ErrUnauthenticated
	}
	var c internalClaims
	if err := json.Unmarshal(body, &c); err != nil || c.Sub == "" {
		return auth.Principal{}, ErrUnauthenticated
	}
	if a.now().Unix() > c.Expires {
		return auth.Principal{}, ErrUnauthenticated
	}
	claims := map[string]any{"iss": InternalIssuer, ClaimDelegated: true, ClaimSurface: "workbench", "purpose": c.Purpose}
	if c.Actor != "" {
		claims[ClaimActor] = c.Actor
	}
	if c.Sub == SystemPrincipal {
		claims[ClaimGroups] = slices.Clone(a.SystemGroups)
		claims[ClaimName] = "Workbench"
	} else if a.links != nil {
		if email, name, groups, err := a.links.PersonGroups(context.Background(), c.Sub); err == nil {
			claims[ClaimEmail], claims[ClaimName], claims[ClaimGroups] = email, name, groups
		}
	}
	return auth.Principal{ID: c.Sub, Claims: claims}, nil
}

// Caller is the identity of a request as Workbench's own services see it.
type Caller struct {
	ID      string
	Email   string
	Name    string
	Groups  []string
	Surface string
	// Delegated is true for the server's own loopback calls.
	Delegated bool
	// RuntimeSessionID is set when an agent runtime is calling (kagent's
	// runtime binding): the session it runs, and CreatorID the requester.
	RuntimeSessionID string
	CreatorID        string
	// Token is set when the caller presented an access token instead of
	// signing in: they act as the person, limited to what it grants.
	Token *Grant
}

// IsRuntime reports whether an agent runtime made the call.
func (c Caller) IsRuntime() bool { return c.RuntimeSessionID != "" }

// FromPrincipal reads Workbench's view of a kagent principal.
func FromPrincipal(p auth.Principal) Caller {
	c := Caller{ID: p.ID}
	if p.RuntimeBinding != nil {
		c.RuntimeSessionID = p.RuntimeBinding.SessionID
		c.CreatorID = p.RuntimeBinding.CreatorID
	}
	c.Email = stringClaim(p.Claims, ClaimEmail)
	c.Name = stringClaim(p.Claims, ClaimName)
	c.Groups = stringsClaim(p.Claims, ClaimGroups)
	c.Surface = stringClaim(p.Claims, ClaimSurface)
	c.Delegated, _ = p.Claims[ClaimDelegated].(bool)
	if id := stringClaim(p.Claims, ClaimToken); id != "" {
		c.Token = &Grant{TokenID: id, Kind: stringClaim(p.Claims, ClaimTokenKind), Name: stringClaim(p.Claims, ClaimTokenName),
			Scope: stringClaim(p.Claims, ClaimTokenScope), CrewID: stringClaim(p.Claims, ClaimTokenCrew)}
	}
	return c
}

// HasToken reports whether a principal presented an access token.
func HasToken(p auth.Principal) bool { return stringClaim(p.Claims, ClaimToken) != "" }

// FromContext returns the caller kagent's interceptors authenticated. A
// caller holding an access token is not returned: such tokens work only
// where code asks for them by name, with AnyFromContext, so nothing accepts
// one by accident.
func FromContext(ctx context.Context) (Caller, bool) {
	c, ok := AnyFromContext(ctx)
	if c.Token != nil {
		return Caller{}, false
	}
	return c, ok
}

// AnyFromContext is FromContext including callers that hold an access
// token. Whoever uses it must honour Caller.Token.
func AnyFromContext(ctx context.Context) (Caller, bool) {
	s, ok := auth.AuthSessionFrom(ctx)
	if !ok {
		return Caller{}, false
	}
	c := FromPrincipal(s.Principal())
	return c, c.ID != "" || c.IsRuntime()
}

func stringClaim(m map[string]any, k string) string {
	s, _ := m[k].(string)
	return s
}

func stringsClaim(m map[string]any, k string) []string {
	switch v := m[k].(type) {
	case []string:
		return slices.Clone(v)
	case []any:
		out := make([]string, 0, len(v))
		for _, x := range v {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
		return out
	case string:
		if v == "" {
			return nil
		}
		return strings.Fields(strings.ReplaceAll(v, ",", " "))
	}
	return nil
}

func firstNonEmpty(v ...string) string {
	for _, s := range v {
		if s != "" {
			return s
		}
	}
	return ""
}
