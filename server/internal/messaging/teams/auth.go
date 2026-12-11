package teams

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/lestrrat-go/jwx/jwa"
	"github.com/lestrrat-go/jwx/jwk"
	"github.com/lestrrat-go/jwx/jws"
	"github.com/lestrrat-go/jwx/jwt"
)

// Bot Framework's published signing configuration for requests to bots.
const (
	DefaultOpenIDMetadataURL = "https://login.botframework.com/v1/.well-known/openidconfiguration"
	DefaultIssuer            = "https://api.botframework.com"
)

// KeySource returns the keys the Bot Framework signs requests with.
type KeySource interface {
	Keys(ctx context.Context) (jwk.Set, error)
}

// OpenIDKeys discovers the JWKS from an OpenID metadata document and keeps
// it fresh (the Bot Framework rotates its keys).
type OpenIDKeys struct {
	MetadataURL string
	Client      *http.Client

	once    sync.Once
	refresh *jwk.AutoRefresh
	mu      sync.Mutex
	jwksURL string
}

// NewOpenIDKeys returns a key source that lives as long as ctx.
func NewOpenIDKeys(ctx context.Context, metadataURL string, client *http.Client) *OpenIDKeys {
	if metadataURL == "" {
		metadataURL = DefaultOpenIDMetadataURL
	}
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	return &OpenIDKeys{MetadataURL: metadataURL, Client: client, refresh: jwk.NewAutoRefresh(ctx)}
}

// Keys implements KeySource.
func (o *OpenIDKeys) Keys(ctx context.Context) (jwk.Set, error) {
	u, err := o.discover(ctx)
	if err != nil {
		return nil, err
	}
	return o.refresh.Fetch(ctx, u)
}

func (o *OpenIDKeys) discover(ctx context.Context) (string, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.jwksURL != "" {
		return o.jwksURL, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, o.MetadataURL, nil)
	if err != nil {
		return "", err
	}
	resp, err := o.Client.Do(req)
	if err != nil {
		return "", fmt.Errorf("bot framework metadata: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("bot framework metadata: %s", resp.Status)
	}
	var doc struct {
		JWKSURI string `json:"jwks_uri"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&doc); err != nil || doc.JWKSURI == "" {
		return "", errors.New("bot framework metadata: no jwks_uri")
	}
	o.refresh.Configure(doc.JWKSURI, jwk.WithHTTPClient(o.Client), jwk.WithMinRefreshInterval(time.Hour))
	o.jwksURL = doc.JWKSURI
	return o.jwksURL, nil
}

// StaticKeys is a fixed key set, for tests.
type StaticKeys struct{ Set jwk.Set }

// Keys implements KeySource.
func (s StaticKeys) Keys(context.Context) (jwk.Set, error) { return s.Set, nil }

// Verifier checks the bearer token on a request the Bot Framework sends to
// the bot, following the Bot Framework's authentication rules: an RS256
// token signed by a current key, issued by the Bot Framework, for this bot's
// app id, unexpired; a key that lists endorsements must endorse the
// activity's channel; and the token's serviceurl claim must match the
// activity's, so a replayed token cannot redirect replies.
type Verifier struct {
	AppID string
	// Issuers defaults to the Bot Framework's.
	Issuers []string
	Keys    KeySource
	now     func() time.Time
}

const clockSkew = 5 * time.Minute

// Verify checks an Authorization header against an activity.
func (v *Verifier) Verify(ctx context.Context, header string, a Activity) error {
	if v.AppID == "" || v.Keys == nil {
		return errors.New("bot authentication is not configured")
	}
	raw, ok := strings.CutPrefix(header, "Bearer ")
	if !ok || raw == "" {
		return errors.New("no bearer token")
	}
	msg, err := jws.ParseString(raw)
	if err != nil || len(msg.Signatures()) != 1 {
		return errors.New("malformed token")
	}
	hdr := msg.Signatures()[0].ProtectedHeaders()
	if hdr.Algorithm() != jwa.RS256 {
		return fmt.Errorf("unexpected signing algorithm %q", hdr.Algorithm())
	}
	set, err := v.Keys.Keys(ctx)
	if err != nil {
		return fmt.Errorf("signing keys: %w", err)
	}
	key, ok := set.LookupKeyID(hdr.KeyID())
	if !ok {
		return fmt.Errorf("unknown signing key %q", hdr.KeyID())
	}
	if endorsed, ok := key.Get("endorsements"); ok {
		if !endorses(endorsed, a.ChannelID) {
			return fmt.Errorf("signing key does not endorse channel %q", a.ChannelID)
		}
	}
	now := time.Now
	if v.now != nil {
		now = v.now
	}
	tok, err := jwt.ParseString(raw, jwt.WithVerify(jwa.RS256, key), jwt.WithValidate(true),
		jwt.WithAudience(v.AppID), jwt.WithClock(jwt.ClockFunc(now)), jwt.WithAcceptableSkew(clockSkew))
	if err != nil {
		return err
	}
	issuers := v.Issuers
	if len(issuers) == 0 {
		issuers = []string{DefaultIssuer}
	}
	if !slices.Contains(issuers, tok.Issuer()) {
		return fmt.Errorf("untrusted issuer %q", tok.Issuer())
	}
	if tok.Expiration().IsZero() {
		return errors.New("token has no expiry")
	}
	claimed, _ := tok.PrivateClaims()["serviceurl"].(string)
	if claimed == "" {
		claimed, _ = tok.PrivateClaims()["serviceUrl"].(string)
	}
	if claimed == "" || !sameServiceURL(claimed, a.ServiceURL) {
		return errors.New("token is for another service URL")
	}
	return nil
}

func endorses(raw any, channel string) bool {
	switch list := raw.(type) {
	case []any:
		for _, e := range list {
			if s, ok := e.(string); ok && s == channel {
				return true
			}
		}
	case []string:
		return slices.Contains(list, channel)
	}
	return false
}

func sameServiceURL(a, b string) bool {
	return strings.EqualFold(strings.TrimRight(a, "/"), strings.TrimRight(b, "/"))
}
