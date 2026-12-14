// Package preview is the preview proxy (requirement 32): it serves an app's
// test version on an origin of its own so Workbench can frame it.
//
// Test versions sit behind IAP on Cloud Run, which cannot be framed (the
// sign-in redirects and X-Frame-Options forbid it). The proxy fetches them
// as the server's own Google identity and serves them with framing allowed
// for Workbench only.
//
// It never sees Workbench's bearer token. The web app asks the API for a
// link (AppService.GetPreviewLink), which checks that the person may use
// the app and signs a ticket good once, for a minute. Opening the link
// trades the ticket for a session cookie on the preview origin, and every
// later request is served from the app that cookie names.
package preview

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	// OpenPath trades a ticket for a session. Nothing an app serves may
	// live under ReservedPrefix.
	ReservedPrefix = "/_workbench/"
	OpenPath       = ReservedPrefix + "preview/open"
	// CookieName is the session cookie. The __Host- prefix keeps it to this
	// exact host, over HTTPS, so one app's page cannot set it for another.
	CookieName = "__Host-wb-preview"

	// TicketTTL is how long a link from GetPreviewLink can be opened.
	TicketTTL = time.Minute
	// DefaultSessionTTL is how long an opened preview keeps working.
	DefaultSessionTTL = 8 * time.Hour

	appPlaceholder = "{app}"
	kindTicket     = "t"
	kindSession    = "s"
)

// DefaultServicePrefix is what cloudrun-mcp puts before an app's name to
// name its test version's Cloud Run service.
const DefaultServicePrefix = "wb-preview-"

// ErrInvalid is returned for a ticket or session that is forged, expired,
// of the wrong kind, or already used.
var ErrInvalid = errors.New("preview: invalid or expired")

// Claims is what a ticket or a session says.
type Claims struct {
	Kind    string `json:"k"`
	AppID   string `json:"a"`
	AppName string `json:"n"`
	// Viewer is the person the link was made for.
	Viewer  string `json:"v"`
	Expires int64  `json:"e"`
	Nonce   string `json:"j,omitempty"`
}

// Signer makes and checks tickets and sessions.
type Signer struct {
	key []byte
	now func() time.Time

	mu   sync.Mutex
	used map[string]int64 // ticket nonce -> expiry
}

// NewSigner derives the proxy's key from the server's internal key, so the
// same bytes are never used for two purposes.
func NewSigner(internalKey []byte) (*Signer, error) {
	if len(internalKey) < 32 {
		return nil, errors.New("preview: the internal key must be at least 32 bytes")
	}
	m := hmac.New(sha256.New, internalKey)
	m.Write([]byte("workbench preview proxy v1"))
	return &Signer{key: m.Sum(nil), now: time.Now, used: map[string]int64{}}, nil
}

func (s *Signer) sign(c Claims) string {
	body, _ := json.Marshal(c)
	b := base64.RawURLEncoding.EncodeToString(body)
	m := hmac.New(sha256.New, s.key)
	m.Write([]byte(b))
	return b + "." + base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

func (s *Signer) verify(raw, kind string) (Claims, error) {
	var c Claims
	b, sig, ok := strings.Cut(raw, ".")
	if !ok || len(raw) > 2048 {
		return c, ErrInvalid
	}
	got, err := base64.RawURLEncoding.DecodeString(sig)
	if err != nil {
		return c, ErrInvalid
	}
	m := hmac.New(sha256.New, s.key)
	m.Write([]byte(b))
	if !hmac.Equal(got, m.Sum(nil)) {
		return c, ErrInvalid
	}
	body, err := base64.RawURLEncoding.DecodeString(b)
	if err != nil || json.Unmarshal(body, &c) != nil {
		return c, ErrInvalid
	}
	if c.Kind != kind || c.AppID == "" || s.now().Unix() >= c.Expires {
		return c, ErrInvalid
	}
	return c, nil
}

// Ticket signs a single-use ticket for viewer to open the app's preview.
func (s *Signer) Ticket(appID, appName, viewer string) (string, time.Time) {
	exp := s.now().Add(TicketTTL)
	nonce := make([]byte, 12)
	_, _ = rand.Read(nonce)
	return s.sign(Claims{Kind: kindTicket, AppID: appID, AppName: appName, Viewer: viewer, Expires: exp.Unix(),
		Nonce: base64.RawURLEncoding.EncodeToString(nonce)}), exp
}

// Redeem checks a ticket and marks it used. A second use fails.
func (s *Signer) Redeem(raw string) (Claims, error) {
	c, err := s.verify(raw, kindTicket)
	if err != nil {
		return c, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now().Unix()
	for n, exp := range s.used {
		if exp <= now {
			delete(s.used, n)
		}
	}
	if _, seen := s.used[c.Nonce]; seen || c.Nonce == "" {
		return c, ErrInvalid
	}
	s.used[c.Nonce] = c.Expires
	return c, nil
}

// Session signs the cookie value for an opened preview.
func (s *Signer) Session(c Claims, ttl time.Duration) string {
	return s.sign(Claims{Kind: kindSession, AppID: c.AppID, AppName: c.AppName, Viewer: c.Viewer, Expires: s.now().Add(ttl).Unix()})
}

// VerifySession checks a session cookie's value.
func (s *Signer) VerifySession(raw string) (Claims, error) { return s.verify(raw, kindSession) }

// Origin is the preview proxy's public origin: one host for every app, or,
// with {app} in the host, one host per app.
type Origin struct {
	scheme string
	host   string // may contain {app}
}

// ParseOrigin reads preview.origin. It must be an origin (no path), over
// HTTPS unless it is a loopback address, and {app} may only be a whole
// leading DNS label.
func ParseOrigin(raw string) (Origin, error) {
	probe := strings.Replace(raw, appPlaceholder, "app", 1)
	u, err := url.Parse(probe)
	if err != nil || u.Host == "" {
		return Origin{}, fmt.Errorf("%q is not an absolute URL", raw)
	}
	if strings.Contains(probe, appPlaceholder) {
		return Origin{}, errors.New("{app} may appear once")
	}
	if u.Path != "" && u.Path != "/" || u.RawQuery != "" || u.Fragment != "" || u.User != nil {
		return Origin{}, errors.New("it must be an origin: scheme and host, nothing more")
	}
	if u.Scheme != "https" && !(u.Scheme == "http" && isLoopback(u.Hostname())) {
		return Origin{}, errors.New("it must use https")
	}
	host := strings.TrimSuffix(strings.SplitN(raw, "://", 2)[1], "/")
	if strings.Contains(host, appPlaceholder) && !strings.HasPrefix(host, appPlaceholder+".") {
		return Origin{}, errors.New("{app} must be the first label of the host, as in https://{app}.preview.example.com")
	}
	return Origin{scheme: u.Scheme, host: strings.ToLower(host)}, nil
}

func isLoopback(h string) bool {
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

// PerApp reports whether each app has a host of its own.
func (o Origin) PerApp() bool { return strings.Contains(o.host, appPlaceholder) }

// For returns the origin an app is served on.
func (o Origin) For(appName string) string {
	return o.scheme + "://" + strings.Replace(o.host, appPlaceholder, appName, 1)
}

// AppFromHost returns the app a request's Host names, for a per-app origin.
func (o Origin) AppFromHost(host string) (string, bool) {
	if !o.PerApp() {
		return "", false
	}
	suffix := strings.TrimPrefix(o.host, appPlaceholder)
	host = strings.ToLower(host)
	if !strings.HasSuffix(host, suffix) {
		return "", false
	}
	name := strings.TrimSuffix(host, suffix)
	if name == "" || strings.Contains(name, ".") {
		return "", false
	}
	return name, true
}

// Link is the address GetPreviewLink hands out for a ticket.
func (o Origin) Link(appName, ticket string) string {
	return o.For(appName) + OpenPath + "?t=" + url.QueryEscape(ticket)
}

// Upstream checks that address is the app's own test version: the Cloud
// Run service cloudrun-mcp deploys for it, named prefix + the app's name,
// over plain HTTPS. Nothing else is fetched. The proxy sends its own Google
// identity upstream, and agents record these addresses, so an address that
// merely looks like a Cloud Run one could be another service that identity
// is let into.
//
// Cloud Run gives a service two addresses, and both are accepted:
//
//	https://<service>-<hash>-<region code>.a.run.app
//	https://<service>-<project number>.<region>.run.app
//
// The service name is matched whole: what follows it must be exactly the
// hash and region code, or the project number, so the app "shop" does not
// match the service of an app named "shop-admin".
func Upstream(address, appName, prefix string) (*url.URL, error) {
	u, err := url.Parse(address)
	if err != nil || u.Host == "" {
		return nil, errors.New("the test version has no usable address")
	}
	if testUpstream != nil {
		return testUpstream(u, appName)
	}
	if u.Scheme != "https" || u.User != nil || u.Port() != "" && u.Port() != "443" {
		return nil, errors.New("the test version's address is not plain HTTPS")
	}
	if prefix == "" {
		prefix = DefaultServicePrefix
	}
	host := strings.ToLower(u.Hostname())
	rest, ok := strings.CutPrefix(host, prefix+appName+"-")
	if !hostLabel(appName) || !ok || !ownServiceRest.MatchString(rest) {
		return nil, fmt.Errorf("%s is not the address of this app's own test version (the Cloud Run service %s%s)", host, prefix, appName)
	}
	return &url.URL{Scheme: "https", Host: host}, nil
}

// ownServiceRest is what follows "<service>-" in a Cloud Run address.
var ownServiceRest = regexp.MustCompile(`^(?:[a-z0-9]+-[a-z]{2}\.a\.run\.app|[0-9]+\.[a-z]+-[a-z]+[0-9]+\.run\.app)$`)

// testUpstream lets tests stand a local server in for Cloud Run.
var testUpstream func(u *url.URL, appName string) (*url.URL, error)

// Linker makes preview links for the API.
type Linker struct {
	Signer *Signer
	Origin Origin
	// ServicePrefix is the test versions' service name prefix; default
	// DefaultServicePrefix.
	ServicePrefix string
}

// CheckAddress reports whether address is the app's own test version.
func (l *Linker) CheckAddress(appName, address string) error {
	_, err := Upstream(address, appName, l.ServicePrefix)
	return err
}

// Link returns the address that opens app's test version for viewer.
// previewURL is the app's test version as the registry holds it.
func (l *Linker) Link(_ context.Context, appID, appName, previewURL, viewer string) (string, time.Time, error) {
	if err := l.CheckAddress(appName, previewURL); err != nil {
		return "", time.Time{}, err
	}
	if l.Origin.PerApp() && !hostLabel(appName) {
		return "", time.Time{}, errors.New("this app's name can't be used in a preview address")
	}
	t, exp := l.Signer.Ticket(appID, appName, viewer)
	return l.Origin.Link(appName, t), exp, nil
}

func hostLabel(s string) bool {
	if s == "" || len(s) > 63 || s[0] == '-' || s[len(s)-1] == '-' {
		return false
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-') {
			return false
		}
	}
	return true
}
