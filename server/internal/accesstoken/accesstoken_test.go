package accesstoken

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
	"github.com/thehaymaker/kagent-porcelain/server/internal/testdb"
)

type fixture struct {
	svc  *Service
	s    *store.Store
	rec  *audit.Memory
	now  *time.Time
	apps store.Crew
}

func newFixture(t *testing.T) fixture {
	t.Helper()
	s := testdb.New(t)
	ctx := context.Background()
	for _, p := range []store.Person{{ID: "alice"}, {ID: "mallory"}, {ID: "oscar"}, {ID: "pat", Groups: []string{"platform"}}} {
		if err := s.UpsertPerson(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	apps, err := s.CreateCrew(ctx, store.Crew{Slug: "apps", Name: "Apps", Namespace: "crew-apps", CreatedBy: "pat"}, []store.CrewMember{
		{Kind: store.CrewMemberPerson, Subject: "mallory", Role: store.CrewRoleMaint},
		{Kind: store.CrewMemberPerson, Subject: "alice", Role: store.CrewRoleMember}})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	rec := &audit.Memory{}
	svc := &Service{Store: s, Audit: rec, Now: func() time.Time { return now },
		IsPlatform: func(g []string) bool { return len(g) > 0 && g[0] == "platform" }}
	return fixture{svc: svc, s: s, rec: rec, now: &now, apps: apps}
}

func actor(id string) Actor { return Actor{ID: id, Name: id, Surface: "web", Platform: id == "pat"} }

func TestPersonalTokens(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	v, secret, err := f.svc.Create(ctx, actor("alice"), Request{Kind: store.TokenPersonal, Name: "  my   laptop ", Scope: store.ScopeRead})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(secret, identity.PersonalTokenPrefix) || len(secret) < 40 || v.Name != "my laptop" || v.Hint != secret[:8] ||
		v.ExpiresAt.Sub(*f.now).Round(time.Second) != MaxLifetime {
		t.Fatalf("%+v %q", v, secret)
	}
	// Only the hash is kept.
	stored, _ := f.s.GetAccessToken(ctx, v.ID)
	if len(stored.Hash) != 0 || strings.Contains(stored.Hint, secret[9:]) {
		t.Fatalf("the secret is not readable back: %+v", stored)
	}
	person, g, err := f.svc.VerifyAccessToken(ctx, secret)
	if err != nil || person != "alice" || g.TokenID != v.ID || g.Scope != store.ScopeRead || g.CrewID != "" || g.Kind != store.TokenPersonal {
		t.Fatalf("%v %+v %v", person, g, err)
	}

	for name, r := range map[string]Request{
		"no name":      {Kind: store.TokenPersonal, Scope: store.ScopeRead},
		"no scope":     {Kind: store.TokenPersonal, Name: "x"},
		"too long":     {Kind: store.TokenPersonal, Name: "x", Scope: store.ScopeRead, Days: 91},
		"negative":     {Kind: store.TokenPersonal, Name: "x", Scope: store.ScopeRead, Days: -1},
		"with a crew":  {Kind: store.TokenPersonal, Name: "x", Scope: store.ScopeRead, Crew: "apps"},
		"unknown kind": {Kind: "robot", Name: "x", Scope: store.ScopeRead},
	} {
		if _, _, err := f.svc.Create(ctx, actor("alice"), r); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}

	// Others do not see it and cannot revoke it; a platform engineer can.
	if list, _ := f.svc.List(ctx, actor("mallory")); len(list) != 0 {
		t.Fatalf("%+v", list)
	}
	if _, err := f.svc.Revoke(ctx, actor("mallory"), v.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("someone else's token is not found: %v", err)
	}
	list, _ := f.svc.List(ctx, actor("alice"))
	if len(list) != 1 || !list[0].CanRevoke || Status(list[0].AccessToken, *f.now) != "active" {
		t.Fatalf("%+v", list)
	}

	// It expires.
	short, shortSecret, err := f.svc.Create(ctx, actor("alice"), Request{Kind: store.TokenPersonal, Name: "a week", Scope: store.ScopeRun, Days: 7})
	if err != nil {
		t.Fatal(err)
	}
	*f.now = f.now.Add(8 * 24 * time.Hour)
	if _, _, err := f.svc.VerifyAccessToken(ctx, shortSecret); !errors.Is(err, ErrRefused) {
		t.Fatalf("an expired token is refused: %v", err)
	}
	if Status(short.AccessToken, *f.now) != "expired" {
		t.Fatal("and says so")
	}
	if _, _, err := f.svc.VerifyAccessToken(ctx, secret); err != nil {
		t.Fatalf("the 90-day one still works: %v", err)
	}

	// Revoking ends it at once, once.
	if _, err := f.svc.Revoke(ctx, actor("alice"), v.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.svc.VerifyAccessToken(ctx, secret); !errors.Is(err, ErrRefused) {
		t.Fatalf("a revoked token is refused: %v", err)
	}
	if _, err := f.svc.Revoke(ctx, actor("alice"), v.ID); !errors.Is(err, ErrInvalid) {
		t.Fatalf("%v", err)
	}
	if types := f.rec.Types(); strings.Join(types, " ") != EventCreated+" "+EventCreated+" "+EventRevoked {
		t.Fatalf("%v", types)
	}
	for _, e := range f.rec.Events {
		if strings.Contains(e.Summary, secret) || strings.Contains(e.Summary, shortSecret) {
			t.Fatal("a secret is never written to the audit trail")
		}
	}
}

func TestCIKeysBelongToACrewAndItsMaintainers(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	key := Request{Kind: store.TokenCI, Name: "deploy pipeline", Scope: store.ScopeRun, Crew: "apps"}

	if _, _, err := f.svc.Create(ctx, actor("alice"), key); !errors.Is(err, ErrPermission) {
		t.Fatalf("a member cannot make a CI key: %v", err)
	}
	if _, _, err := f.svc.Create(ctx, actor("oscar"), key); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "among yours") {
		t.Fatalf("an outsider learns nothing: %v", err)
	}
	if _, _, err := f.svc.Create(ctx, actor("mallory"), Request{Kind: store.TokenCI, Name: "x", Scope: store.ScopeRead}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a CI key needs a crew: %v", err)
	}
	v, secret, err := f.svc.Create(ctx, actor("mallory"), key)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(secret, identity.CIKeyPrefix) || v.CrewID != f.apps.ID || v.CrewSlug != "apps" || v.ExpiresAt.Sub(*f.now).Round(time.Second) != 90*24*time.Hour {
		t.Fatalf("%+v", v)
	}
	person, g, err := f.svc.VerifyAccessToken(ctx, secret)
	if err != nil || person != "mallory" || g.CrewID != f.apps.ID || g.Scope != store.ScopeRun {
		t.Fatalf("%v %+v %v", person, g, err)
	}

	// The crew sees its keys; only maintainers (and platform) revoke them.
	list, _ := f.svc.List(ctx, actor("alice"))
	if len(list) != 1 || list[0].CanRevoke || list[0].CrewName != "Apps" {
		t.Fatalf("%+v", list)
	}
	if list, _ := f.svc.List(ctx, actor("oscar")); len(list) != 0 {
		t.Fatalf("%+v", list)
	}
	if _, err := f.svc.Revoke(ctx, actor("alice"), v.ID); !errors.Is(err, ErrPermission) {
		t.Fatalf("%v", err)
	}
	if _, err := f.svc.Revoke(ctx, actor("oscar"), v.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("%v", err)
	}
	if crews, _ := f.svc.KeyCrews(ctx, actor("mallory")); len(crews) != 1 || crews[0].Slug != "apps" {
		t.Fatalf("%+v", crews)
	}
	if crews, _ := f.svc.KeyCrews(ctx, actor("alice")); len(crews) != 0 {
		t.Fatalf("%+v", crews)
	}

	// The key is only as good as its maker's place in the crew.
	if err := f.s.AddCrewMember(ctx, f.apps.ID, store.CrewMember{Kind: store.CrewMemberPerson, Subject: "mallory", Role: store.CrewRoleMember}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.svc.VerifyAccessToken(ctx, secret); !errors.Is(err, ErrRefused) {
		t.Fatalf("%v", err)
	}
	if err := f.s.AddCrewMember(ctx, f.apps.ID, store.CrewMember{Kind: store.CrewMemberPerson, Subject: "mallory", Role: store.CrewRoleMaint}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.svc.VerifyAccessToken(ctx, secret); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Revoke(ctx, actor("pat"), v.ID); err != nil {
		t.Fatalf("a platform engineer revokes any key: %v", err)
	}
	if _, _, err := f.svc.VerifyAccessToken(ctx, secret); !errors.Is(err, ErrRefused) {
		t.Fatalf("%v", err)
	}
}

func TestTokenLimit(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	var first View
	for i := range MaxLive {
		v, _, err := f.svc.Create(ctx, actor("alice"), Request{Kind: store.TokenPersonal, Name: "t", Scope: store.ScopeRead})
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			first = v
		}
	}
	if _, _, err := f.svc.Create(ctx, actor("alice"), Request{Kind: store.TokenPersonal, Name: "one more", Scope: store.ScopeRead}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("%v", err)
	}
	if _, err := f.svc.Revoke(ctx, actor("alice"), first.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.svc.Create(ctx, actor("alice"), Request{Kind: store.TokenPersonal, Name: "one more", Scope: store.ScopeRead}); err != nil {
		t.Fatalf("a revoked token makes room: %v", err)
	}
}
