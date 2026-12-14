// Package accesstoken issues and checks personal tokens and CI keys
// (P5.14): long-lived credentials for /mcp and wb, for clients that cannot
// sign in with a browser. A token acts as the person who made it, within a
// scope (read, or run for starting bots and creating goals). A personal
// token works in all of that person's crews. A CI key works in one crew,
// is made by one of its maintainers, and stops working if they stop being
// one. Both last at most 90 days, are shown once, and are checked against
// the database on every request, so revoking one takes effect at once.
package accesstoken

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// Errors the API maps to status codes. A token the actor may not see is
// store.ErrNotFound.
var (
	ErrInvalid    = errors.New("invalid token request")
	ErrPermission = errors.New("permission denied")
	// ErrRefused is why a presented token does not work; never shown to
	// the caller, who only learns they are not signed in.
	ErrRefused = errors.New("access token refused")
)

// Audit event types.
const (
	EventCreated = "access_token.created"
	EventRevoked = "access_token.revoked"
)

const (
	// MaxLifetime is how long a token may last (Brett, 12 Dec 2026).
	MaxLifetime = 90 * 24 * time.Hour
	// MaxLive is how many working tokens a person, or keys a crew, may have.
	MaxLive = 20
)

// Actor is the signed-in person managing tokens.
type Actor struct {
	ID      string
	Name    string
	Groups  []string
	Surface string
	// Platform engineers may make and revoke any crew's CI keys.
	Platform bool
}

// Service issues, lists, revokes and verifies access tokens.
type Service struct {
	Store *store.Store
	Audit audit.Recorder
	// IsPlatform says whether groups make a platform engineer; nil means
	// nobody.
	IsPlatform func(groups []string) bool
	// Now is replaced in tests.
	Now func() time.Time
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// NowTime is the service's clock.
func (s *Service) NowTime() time.Time { return s.now() }

// KeyCrews lists the crews the actor may make CI keys for: those they
// maintain.
func (s *Service) KeyCrews(ctx context.Context, a Actor) ([]store.Crew, error) {
	roles, err := s.roles(ctx, a.ID, a.Groups)
	if err != nil {
		return nil, err
	}
	var out []store.Crew
	for id, role := range roles {
		if role != store.CrewRoleMaint {
			continue
		}
		if c, err := s.Store.GetCrew(ctx, id); err == nil {
			out = append(out, c)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Slug < out[j].Slug })
	return out, nil
}

func (s *Service) record(ctx context.Context, e store.AuditEvent) {
	if s.Audit != nil {
		s.Audit.Record(ctx, e)
	}
}

func invalidf(f string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(f, a...))
}

// roles maps the crews a person belongs to onto their highest role there.
func (s *Service) roles(ctx context.Context, personID string, groups []string) (map[string]string, error) {
	rows, err := s.Store.MembershipsFor(ctx, personID, groups)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, m := range rows {
		if out[m.CrewID] != store.CrewRoleMaint {
			out[m.CrewID] = m.Role
		}
	}
	return out, nil
}

// Request asks for a new token.
type Request struct {
	// Kind is store.TokenPersonal or store.TokenCI.
	Kind string
	Name string
	// Scope is store.ScopeRead or store.ScopeRun.
	Scope string
	// Crew is the CI key's crew, by ID or slug.
	Crew string
	// Days is the lifetime, 90 unless given, 90 at most.
	Days int
}

// View is a token as its lists show it.
type View struct {
	store.AccessToken
	// CrewSlug and CrewName describe a CI key's crew.
	CrewSlug, CrewName string
	// CanRevoke is whether the actor may revoke it.
	CanRevoke bool
}

// Status is active, expired or revoked.
func Status(t store.AccessToken, now time.Time) string {
	switch {
	case t.RevokedAt != nil:
		return "revoked"
	case !t.ExpiresAt.After(now):
		return "expired"
	}
	return "active"
}

func hashOf(secret string) []byte {
	h := sha256.Sum256([]byte(secret))
	return h[:]
}

func newSecret(kind string) (secret, hint string) {
	var b [25]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	prefix := identity.PersonalTokenPrefix
	if kind == store.TokenCI {
		prefix = identity.CIKeyPrefix
	}
	secret = prefix + strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(b[:]))
	return secret, secret[:len(prefix)+4]
}

func cleanName(name string) (string, error) {
	name = strings.Join(strings.Fields(name), " ")
	if name == "" {
		return "", invalidf("give the token a name that says where it is used, such as \"laptop\" or \"deploy pipeline\"")
	}
	if len([]rune(name)) > 60 {
		return "", invalidf("keep the name under 60 characters")
	}
	for _, r := range name {
		if !unicode.IsPrint(r) {
			return "", invalidf("the name has a character that cannot be shown")
		}
	}
	return name, nil
}

// Create makes a token and returns it with its secret, which is not kept
// and cannot be shown again.
func (s *Service) Create(ctx context.Context, a Actor, r Request) (View, string, error) {
	name, err := cleanName(r.Name)
	if err != nil {
		return View{}, "", err
	}
	if r.Scope != store.ScopeRead && r.Scope != store.ScopeRun {
		return View{}, "", invalidf("choose a scope: read, or run to also start bots and create goals")
	}
	days := r.Days
	if days == 0 {
		days = int(MaxLifetime / (24 * time.Hour))
	}
	if days < 1 || time.Duration(days)*24*time.Hour > MaxLifetime {
		return View{}, "", invalidf("a token lasts between 1 and 90 days")
	}
	t := store.AccessToken{Kind: r.Kind, Name: name, PersonID: a.ID, Scope: r.Scope, ExpiresAt: s.now().Add(time.Duration(days) * 24 * time.Hour)}
	v := View{CanRevoke: true}
	switch r.Kind {
	case store.TokenPersonal:
		if strings.TrimSpace(r.Crew) != "" {
			return View{}, "", invalidf("a personal token works in all your crews; make a CI key to limit one to a crew")
		}
	case store.TokenCI:
		crew, err := s.crew(ctx, r.Crew)
		if err != nil {
			return View{}, "", err
		}
		roles, err := s.roles(ctx, a.ID, a.Groups)
		if err != nil {
			return View{}, "", err
		}
		switch {
		case a.Platform || roles[crew.ID] == store.CrewRoleMaint:
		case roles[crew.ID] == "":
			// Whether the crew exists is not theirs to know.
			return View{}, "", invalidf("no crew %q among yours", r.Crew)
		default:
			return View{}, "", fmt.Errorf("%w: only %s's maintainers make its CI keys", ErrPermission, crew.Name)
		}
		t.CrewID, v.CrewSlug, v.CrewName = crew.ID, crew.Slug, crew.Name
	default:
		return View{}, "", invalidf("choose personal or ci")
	}
	n, err := s.Store.CountLiveAccessTokens(ctx, t.Kind, t.PersonID, t.CrewID)
	if err != nil {
		return View{}, "", err
	}
	if n >= MaxLive {
		return View{}, "", invalidf("there are already %d working tokens here: revoke one you no longer use first", n)
	}
	secret, hint := newSecret(t.Kind)
	t.Hash, t.Hint = hashOf(secret), hint
	if v.AccessToken, err = s.Store.CreateAccessToken(ctx, t); err != nil {
		return View{}, "", err
	}
	what := "a personal token"
	if t.Kind == store.TokenCI {
		what = "a CI key for crew " + v.CrewSlug
	}
	s.record(ctx, store.AuditEvent{Type: EventCreated, ActorID: a.ID, Surface: a.Surface,
		Summary: fmt.Sprintf("%s made %s, %q (%s, until %s)", label(a), what, name, t.Scope, t.ExpiresAt.UTC().Format("2 Jan 2006")),
		Detail:  detail(v.AccessToken)})
	return v, secret, nil
}

func label(a Actor) string {
	if a.Name != "" {
		return a.Name
	}
	return "a person"
}

func detail(t store.AccessToken) map[string]any {
	d := map[string]any{"tokenId": t.ID, "kind": t.Kind, "name": t.Name, "scope": t.Scope, "expires": t.ExpiresAt.UTC().Format(time.RFC3339)}
	if t.CrewID != "" {
		d["crew"] = t.CrewID
	}
	return d
}

func (s *Service) crew(ctx context.Context, ref string) (store.Crew, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return store.Crew{}, invalidf("a CI key belongs to one crew: say which")
	}
	c, err := s.Store.GetCrew(ctx, ref)
	if errors.Is(err, store.ErrNotFound) {
		c, err = s.Store.GetCrewBySlug(ctx, ref)
	}
	if errors.Is(err, store.ErrNotFound) {
		return c, invalidf("no crew %q among yours", ref)
	}
	return c, err
}

// List returns the actor's personal tokens and the CI keys of their crews,
// newest first, with what became of each.
func (s *Service) List(ctx context.Context, a Actor) ([]View, error) {
	roles, err := s.roles(ctx, a.ID, a.Groups)
	if err != nil {
		return nil, err
	}
	crewIDs := make([]string, 0, len(roles))
	for id := range roles {
		crewIDs = append(crewIDs, id)
	}
	tokens, err := s.Store.ListAccessTokens(ctx, a.ID, crewIDs)
	if err != nil {
		return nil, err
	}
	crews := map[string]store.Crew{}
	out := make([]View, 0, len(tokens))
	for _, t := range tokens {
		v := View{AccessToken: t, CanRevoke: s.mayRevoke(a, t, roles) && t.RevokedAt == nil}
		if t.CrewID != "" {
			c, ok := crews[t.CrewID]
			if !ok {
				c, _ = s.Store.GetCrew(ctx, t.CrewID)
				crews[t.CrewID] = c
			}
			v.CrewSlug, v.CrewName = c.Slug, c.Name
		}
		out = append(out, v)
	}
	return out, nil
}

func (s *Service) mayRevoke(a Actor, t store.AccessToken, roles map[string]string) bool {
	if a.Platform || t.PersonID == a.ID {
		return true
	}
	return t.Kind == store.TokenCI && roles[t.CrewID] == store.CrewRoleMaint
}

// Revoke ends a token for good: its owner, a maintainer of a CI key's crew,
// or a platform engineer may.
func (s *Service) Revoke(ctx context.Context, a Actor, id string) (View, error) {
	t, err := s.Store.GetAccessToken(ctx, id)
	if err != nil {
		return View{}, err
	}
	roles, err := s.roles(ctx, a.ID, a.Groups)
	if err != nil {
		return View{}, err
	}
	if !s.mayRevoke(a, t, roles) {
		if t.Kind == store.TokenCI && roles[t.CrewID] != "" {
			return View{}, fmt.Errorf("%w: only the crew's maintainers revoke its CI keys", ErrPermission)
		}
		return View{}, store.ErrNotFound
	}
	t, err = s.Store.RevokeAccessToken(ctx, id, a.ID)
	if errors.Is(err, store.ErrConflict) {
		return View{}, invalidf("it is already revoked")
	}
	if err != nil {
		return View{}, err
	}
	s.record(ctx, store.AuditEvent{Type: EventRevoked, ActorID: a.ID, OnBehalfOfID: other(a.ID, t.PersonID), Surface: a.Surface,
		Summary: fmt.Sprintf("%s revoked the %s token %q", label(a), t.Kind, t.Name), Detail: detail(t)})
	v := View{AccessToken: t}
	if t.CrewID != "" {
		if c, err := s.Store.GetCrew(ctx, t.CrewID); err == nil {
			v.CrewSlug, v.CrewName = c.Slug, c.Name
		}
	}
	return v, nil
}

func other(actor, owner string) string {
	if actor == owner {
		return ""
	}
	return owner
}

// VerifyAccessToken implements identity.AccessTokens. It reads the token on
// every call: a revoked or expired one, or a CI key whose maker no longer
// maintains its crew, is refused from that moment.
func (s *Service) VerifyAccessToken(ctx context.Context, raw string) (string, identity.Grant, error) {
	if !identity.IsAccessToken(raw) || len(raw) > 200 {
		return "", identity.Grant{}, ErrRefused
	}
	t, err := s.Store.AccessTokenByHash(ctx, hashOf(raw))
	if errors.Is(err, store.ErrNotFound) {
		return "", identity.Grant{}, fmt.Errorf("%w: unknown token", ErrRefused)
	}
	if err != nil {
		return "", identity.Grant{}, err
	}
	if st := Status(t, s.now()); st != "active" {
		return "", identity.Grant{}, fmt.Errorf("%w: token %s is %s", ErrRefused, t.ID, st)
	}
	p, err := s.Store.GetPerson(ctx, t.PersonID)
	if err != nil {
		return "", identity.Grant{}, fmt.Errorf("%w: token %s: its person is gone", ErrRefused, t.ID)
	}
	if t.Kind == store.TokenCI && !(s.IsPlatform != nil && s.IsPlatform(p.Groups)) {
		roles, err := s.roles(ctx, p.ID, p.Groups)
		if err != nil {
			return "", identity.Grant{}, err
		}
		if roles[t.CrewID] != store.CrewRoleMaint {
			return "", identity.Grant{}, fmt.Errorf("%w: key %s: its maker no longer maintains the crew", ErrRefused, t.ID)
		}
	}
	// Best effort: a failed note of use must not refuse a good token.
	_ = s.Store.TouchAccessToken(ctx, t.ID)
	return t.PersonID, identity.Grant{TokenID: t.ID, Kind: t.Kind, Name: t.Name, Scope: t.Scope, CrewID: t.CrewID}, nil
}

var _ identity.AccessTokens = (*Service)(nil)
