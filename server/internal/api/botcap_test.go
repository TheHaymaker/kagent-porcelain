package api

import (
	"context"
	"testing"

	"google.golang.org/grpc/codes"

	wb "github.com/thehaymaker/kagent-porcelain/server/gen/workbench/v1"
	"github.com/thehaymaker/kagent-porcelain/server/internal/crew"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// A bot's crew maintainers set its monthly cap (P0.13); members see it with
// the bot's own spend, and nobody else may set it.
func TestBotCapIsSetByCrewMaintainers(t *testing.T) {
	srv, s, as := newServer(t)
	ctx := context.Background()
	srv.Crews = &crew.Service{Store: s, Audit: srv.Audit, Org: srv.Policy, Kagent: srv.Kagent}
	c, err := s.CreateCrew(ctx, store.Crew{Slug: "apps", Name: "Apps", Namespace: "crew-apps", CreatedBy: "pat"}, []store.CrewMember{
		{Kind: store.CrewMemberPerson, Subject: "bob", Role: store.CrewRoleMaint},
		{Kind: store.CrewMemberPerson, Subject: "alice", Role: store.CrewRoleMember}})
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.CreateBot(ctx, store.Bot{Name: "implementer", CrewID: c.ID, Goal: "fix", AgentRef: "crew-apps/implementer", Status: store.BotActive, OwnerID: "bob"})
	if err != nil {
		t.Fatal(err)
	}
	_ = s.RecordUsage(ctx, store.UsageRecord{CrewID: c.ID, BotID: b.ID, Model: "m", CostMicros: 300_000})
	capOf := func(cents int64) *wb.SetLimitRequest {
		return &wb.SetLimitRequest{Limit: &wb.Limit{Subject: wb.LimitSubject_LIMIT_SUBJECT_BOT, SubjectId: b.ID, MonthlyCents: cents}}
	}

	*as = identity.Caller{ID: "alice", Groups: []string{"requesters"}}
	if _, err := srv.SetLimit(ctx, capOf(50)); code(err) != codes.PermissionDenied {
		t.Fatalf("a member sets a bot's cap: %v", err)
	}
	*as = identity.Caller{ID: "bob", Groups: []string{"requesters"}}
	if _, err := srv.SetLimit(ctx, capOf(50)); err != nil {
		t.Fatalf("a maintainer sets the cap: %v", err)
	}
	if _, err := srv.SetLimit(ctx, &wb.SetLimitRequest{Limit: &wb.Limit{Subject: wb.LimitSubject_LIMIT_SUBJECT_BOT, SubjectId: "bot_nope", MonthlyCents: 50}}); code(err) != codes.NotFound {
		t.Fatalf("an unknown bot: %v", err)
	}
	if _, err := srv.SetLimit(ctx, &wb.SetLimitRequest{Limit: &wb.Limit{Subject: wb.LimitSubject_LIMIT_SUBJECT_CREW, SubjectId: c.ID, MonthlyCents: 50}}); code(err) != codes.PermissionDenied {
		t.Fatalf("a maintainer still cannot set other limits here: %v", err)
	}

	*as = identity.Caller{ID: "alice", Groups: []string{"requesters"}}
	l, err := srv.ListLimits(ctx, &wb.ListLimitsRequest{})
	if err != nil || len(l.Limits) != 1 || l.Limits[0].Subject != wb.LimitSubject_LIMIT_SUBJECT_BOT || l.Limits[0].MonthlyCents != 50 || l.Limits[0].SpentCentsMtd != 30 ||
		l.Limits[0].SubjectName != "implementer" {
		t.Fatalf("a member sees the bot's cap and spend: %v %+v", err, l.GetLimits())
	}
	*as = identity.Caller{ID: "mallory", Groups: []string{"requesters"}}
	if l, _ := srv.ListLimits(ctx, &wb.ListLimitsRequest{}); len(l.GetLimits()) != 0 {
		t.Fatalf("an outsider sees another crew's bot cap: %+v", l.GetLimits())
	}

	// Zero removes the cap.
	*as = identity.Caller{ID: "bob", Groups: []string{"requesters"}}
	if _, err := srv.SetLimit(ctx, capOf(0)); err != nil {
		t.Fatal(err)
	}
	if l, _ := srv.ListLimits(ctx, &wb.ListLimitsRequest{}); len(l.GetLimits()) != 0 {
		t.Fatalf("the cap was removed: %+v", l.GetLimits())
	}
}

// A crew's members see each bot's spend this month, highest first, with its
// cap (P0.7); outsiders do not see the crew.
func TestListBotSpend(t *testing.T) {
	srv, s, as := newServer(t)
	ctx := context.Background()
	srv.Crews = &crew.Service{Store: s, Audit: srv.Audit, Org: srv.Policy, Kagent: srv.Kagent}
	c, err := s.CreateCrew(ctx, store.Crew{Slug: "apps", Name: "Apps", Namespace: "crew-apps", CreatedBy: "pat"}, []store.CrewMember{
		{Kind: store.CrewMemberPerson, Subject: "alice", Role: store.CrewRoleMember}})
	if err != nil {
		t.Fatal(err)
	}
	mk := func(name, st string) store.Bot {
		b, err := s.CreateBot(ctx, store.Bot{Name: name, CrewID: c.ID, Goal: "g", AgentRef: "crew-apps/" + name, Status: st, OwnerID: "alice"})
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	impl, triage, _ := mk("implementer", store.BotActive), mk("triage", store.BotActive), mk("old", store.BotRetired)
	_ = s.RecordUsage(ctx, store.UsageRecord{CrewID: c.ID, BotID: triage.ID, Model: "m", CostMicros: 120_000})
	_ = s.RecordUsage(ctx, store.UsageRecord{CrewID: c.ID, BotID: impl.ID, Model: "m", CostMicros: 2_500_000})
	_ = s.RecordUsage(ctx, store.UsageRecord{CrewID: c.ID, BotID: impl.ID, Model: "m", CostMicros: 1_000_000})
	_ = s.SetLimit(ctx, store.Limit{Subject: "bot", SubjectID: impl.ID, MonthlyCents: 300})

	*as = identity.Caller{ID: "alice", Groups: []string{"requesters"}}
	got, err := srv.ListBotSpend(ctx, &wb.ListBotSpendRequest{CrewId: c.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Bots) != 2 || got.Bots[0].BotName != "implementer" || got.Bots[0].SpentCentsMtd != 350 || got.Bots[0].CapCents != 300 || !got.Bots[0].AtCap ||
		got.Bots[1].BotName != "triage" || got.Bots[1].SpentCentsMtd != 12 || got.Bots[1].CapCents != 0 || got.Bots[1].AtCap {
		t.Fatalf("%+v", got.Bots)
	}
	*as = identity.Caller{ID: "bob", Groups: []string{"requesters"}}
	if _, err := srv.ListBotSpend(ctx, &wb.ListBotSpendRequest{CrewId: c.ID}); code(err) != codes.NotFound {
		t.Fatalf("an outsider: %v", err)
	}
	*as = identity.Caller{ID: "pat", Groups: []string{"platform"}}
	if got, err := srv.ListBotSpend(ctx, &wb.ListBotSpendRequest{CrewId: c.ID}); err != nil || len(got.Bots) != 2 {
		t.Fatalf("platform: %v %+v", err, got.GetBots())
	}
}
