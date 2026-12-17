package crew

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/hitl"
	"github.com/thehaymaker/kagent-porcelain/server/internal/kagent"
	"github.com/thehaymaker/kagent-porcelain/server/internal/policy"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
	"github.com/thehaymaker/kagent-porcelain/server/internal/testdb"
	"github.com/thehaymaker/kagent-porcelain/server/internal/usage"
)

type sent struct{ as, actor, agent string }

type fakeSessions struct {
	creators map[string]string
	sent     []sent
}

func (f *fakeSessions) Session(_ context.Context, _, id string) (kagent.SessionInfo, error) {
	c, ok := f.creators[id]
	if !ok {
		return kagent.SessionInfo{}, store.ErrNotFound
	}
	return kagent.SessionInfo{ID: id, Agent: "crew-payments/ci-watcher", Creator: c}, nil
}

func (f *fakeSessions) Send(_ context.Context, as, actor, agent string, _ hitl.Message) error {
	f.sent = append(f.sent, sent{as, actor, agent})
	return nil
}

var (
	platform = Actor{ID: "pat", Groups: []string{"platform"}, Platform: true, Auditor: true}
	alice    = Actor{ID: "alice", Groups: []string{"payments-eng"}}
	bob      = Actor{ID: "bob", Groups: []string{"payments-leads"}}
	mallory  = Actor{ID: "mallory", Groups: []string{"marketing"}}
)

type rig struct {
	svc  *Service
	db   *store.Store
	rec  *audit.Memory
	kube *FakeKube
	iam  *FakeIAM
	keys *FakeKeys
	ks   *fakeSessions
}

func newRig(t *testing.T) rig {
	db := testdb.New(t)
	r := rig{db: db, rec: &audit.Memory{}, kube: &FakeKube{}, iam: &FakeIAM{Project: "wb-test"}, keys: &FakeKeys{},
		ks: &fakeSessions{creators: map[string]string{"s-alice": "alice", "s-bob": "bob", "s-personal": "alice"}}}
	r.svc = &Service{Store: db, Audit: r.rec, Org: org(), Kagent: r.ks,
		Provisioner: &Provisioner{Kube: r.kube, IAM: r.iam, Keys: r.keys, Project: "wb-test"}}
	return r
}

func (r rig) create(t *testing.T) store.Crew {
	t.Helper()
	c, steps, err := r.svc.Create(context.Background(), platform, NewCrew{Slug: "payments", Name: "Payments", Members: []store.CrewMember{
		{Kind: store.CrewMemberGroup, Subject: "payments-eng", Role: store.CrewRoleMember},
		{Kind: store.CrewMemberGroup, Subject: "payments-leads", Role: store.CrewRoleMaint},
	}})
	if err != nil || len(steps) == 0 {
		t.Fatalf("create: %v %v", err, steps)
	}
	return c
}

func TestCreateProvisions(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	if _, _, err := r.svc.Create(ctx, bob, NewCrew{Slug: "x1", Name: "X"}); !errors.Is(err, ErrPermission) {
		t.Fatalf("only platform engineers create crews: %v", err)
	}
	if _, _, err := r.svc.Create(ctx, platform, NewCrew{Slug: "Bad Slug", Name: "X"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("slug: %v", err)
	}
	c := r.create(t)
	if c.Namespace != "crew-payments" || c.ProvisionState != store.CrewReady || c.GCPServiceAccount != "crew-payments@wb-test.iam.gserviceaccount.com" ||
		c.LiteLLMKeyRef != "crew-payments/litellm-key" {
		t.Fatalf("%+v", c)
	}
	if r.kube.Namespaces["crew-payments"]["workbench.dev/crew-id"] != c.ID || r.kube.ServiceAccounts["crew-payments/crew"] != c.GCPServiceAccount {
		t.Fatalf("kube: %+v", r.kube)
	}
	if !slices.Contains(r.iam.Bindings[c.GCPServiceAccount], "serviceAccount:wb-test.svc.id.goog[crew-payments/crew]") {
		t.Fatalf("workload identity: %+v", r.iam.Bindings)
	}
	if string(r.kube.Secrets["crew-payments/litellm-key"]["key"]) != r.keys.Live["crew-payments"] {
		t.Fatal("the key goes into the crew's secret")
	}
	// Running again changes nothing and issues no second key.
	if _, _, err := r.svc.Provision(ctx, platform, c.ID); err != nil || r.keys.Issued != 1 {
		t.Fatalf("idempotent: %v %d", err, r.keys.Issued)
	}
	if _, _, err := r.svc.Provision(ctx, bob, c.ID); !errors.Is(err, ErrPermission) {
		t.Fatal("only platform provisions")
	}
	if _, _, err := r.svc.Create(ctx, platform, NewCrew{Slug: "payments", Name: "Again"}); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("slug reuse: %v", err)
	}
	if got := r.rec.Types(); !slices.Contains(got, EventCreated) || !slices.Contains(got, EventProvisioned) {
		t.Fatal(got)
	}
}

// Phase 0 (ADR 0019): a crew's budget is its gateway key's budget, so the
// gateway refuses the crew's calls once it is spent, and the crew's agents
// call the gateway with that key.
func TestGatewayKeyBudget(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	r.svc.Provisioner.Model = &GatewayModel{Name: "workbench-gemini", BaseURL: "http://gw/v1", Model: "gemini-2.5-flash"}
	r.svc.DefaultBudgetCents = 2000
	c := r.create(t)
	if b, _ := r.keys.Budget("crew-payments"); b != (KeyBudget{Capped: true, MonthlyCents: 2000}) {
		t.Fatalf("a crew with no budget gets the default: %+v", b)
	}
	if mc := r.kube.ModelConfigs["crew-payments/workbench-gemini"]; mc["provider"] != "OpenAI" || mc["apiKeySecret"] != KeySecret {
		t.Fatalf("the crew's ModelConfig calls the gateway: %+v", mc)
	}
	if _, err := r.svc.SetBudget(ctx, platform, c.ID, 5000); err != nil {
		t.Fatal(err)
	}
	if b, _ := r.keys.Budget("crew-payments"); b != (KeyBudget{Capped: true, MonthlyCents: 5000}) {
		t.Fatalf("setting the budget sets the key's: %+v", b)
	}
	// A budget set elsewhere (UsageService.SetLimit) reaches the key with
	// the reconciler's next pass.
	if err := r.db.SetLimit(ctx, store.Limit{Subject: "crew", SubjectID: c.ID, MonthlyCents: 7000}); err != nil {
		t.Fatal(err)
	}
	if failed := r.svc.SyncGateways(ctx); failed != 0 {
		t.Fatal(failed)
	}
	if b, _ := r.keys.Budget("crew-payments"); b.MonthlyCents != 7000 {
		t.Fatalf("%+v", b)
	}
	r.svc.DefaultBudgetCents = 0
	if _, err := r.svc.SetBudget(ctx, platform, c.ID, 0); err != nil {
		t.Fatal(err)
	}
	if b, _ := r.keys.Budget("crew-payments"); b.Capped {
		t.Fatalf("no budget and no default: uncapped: %+v", b)
	}
	if r.keys.Issued != 1 {
		t.Fatal("budget changes keep the key", r.keys.Issued)
	}
	if _, err := r.svc.Archive(ctx, platform, c.ID); err != nil {
		t.Fatal(err)
	}
	if b, _ := r.keys.Budget("crew-payments"); b != (KeyBudget{Capped: true}) {
		t.Fatalf("an archived crew's key may spend nothing: %+v", b)
	}
	if failed := r.svc.SyncGateways(ctx); failed != 0 || r.keys.Issued != 1 {
		t.Fatal("archived crews get no new key", failed, r.keys.Issued)
	}
}

func TestProvisionFailureAndDisabled(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	r.kube.Fail = errors.New("forbidden")
	c := r.create(t)
	if c.ProvisionState != store.CrewFailed || c.ProvisionError == "" || !slices.Contains(r.rec.Types(), EventProvisionFailed) {
		t.Fatalf("%+v", c)
	}
	r.kube.Fail = nil
	if c, _, _ = r.svc.Provision(ctx, platform, c.ID); c.ProvisionState != store.CrewReady || c.ProvisionError != "" {
		t.Fatalf("retry: %+v", c)
	}
	r.svc.Provisioner = nil
	c2, _, err := r.svc.Create(ctx, platform, NewCrew{Slug: "search", Name: "Search"})
	if err != nil || c2.ProvisionState != store.CrewPending {
		t.Fatalf("disabled provisioning leaves the crew pending: %v %+v", err, c2)
	}
}

func TestMembershipByGroup(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	c := r.create(t)
	for _, tc := range []struct {
		a    Actor
		want Role
	}{{alice, Member}, {bob, Maintainer}, {mallory, None}, {platform, Maintainer}} {
		if got, _ := r.svc.RoleOf(ctx, tc.a.ID, tc.a.Groups, c.ID); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.a.ID, got, tc.want)
		}
	}
	// A direct membership and a group one: the higher wins.
	if _, err := r.svc.AddMember(ctx, bob, c.ID, store.CrewMember{Kind: store.CrewMemberPerson, Subject: "alice", Role: store.CrewRoleMaint}); err != nil {
		t.Fatal(err)
	}
	if got, _ := r.svc.RoleOf(ctx, "alice", alice.Groups, c.ID); got != Maintainer {
		t.Fatal(got)
	}
	if _, err := r.svc.Get(ctx, mallory, c.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("outsiders do not see the crew: %v", err)
	}
	crews, _, _ := r.svc.List(ctx, mallory, false, false, store.Page{})
	if len(crews) != 0 {
		t.Fatal("outsiders list no crews")
	}
	crews, roles, _ := r.svc.List(ctx, bob, false, false, store.Page{})
	if len(crews) != 1 || roles[c.ID] != Maintainer {
		t.Fatalf("%v %v", crews, roles)
	}
}

func TestManagingMembers(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	c := r.create(t)
	if _, err := r.svc.AddMember(ctx, alice, c.ID, store.CrewMember{Kind: store.CrewMemberPerson, Subject: "mallory", Role: store.CrewRoleMember}); !errors.Is(err, ErrPermission) {
		t.Fatalf("members do not manage membership: %v", err)
	}
	if _, err := r.svc.AddMember(ctx, bob, c.ID, store.CrewMember{Kind: "robot", Subject: "x", Role: store.CrewRoleMember}); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	if _, err := r.svc.RemoveMember(ctx, bob, c.ID, store.CrewMemberPerson, "pat"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.svc.RemoveMember(ctx, bob, c.ID, store.CrewMemberGroup, "payments-leads"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("the last maintainer stays: %v", err)
	}
	if _, err := r.svc.Update(ctx, bob, c.ID, "Payments crew", "Payments services"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.svc.Archive(ctx, bob, c.ID); !errors.Is(err, ErrPermission) {
		t.Fatal("only platform archives")
	}
	if _, err := r.svc.Archive(ctx, platform, c.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := r.svc.AddMember(ctx, bob, c.ID, store.CrewMember{Kind: store.CrewMemberPerson, Subject: "x", Role: store.CrewRoleMember}); !errors.Is(err, ErrArchived) {
		t.Fatal(err)
	}
	for _, typ := range []string{EventMemberRemoved, EventUpdated, EventArchived} {
		if !slices.Contains(r.rec.Types(), typ) {
			t.Error("not audited:", typ)
		}
	}
}

func TestGrantsBudgetAndCeiling(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	c := r.create(t)
	if _, err := r.svc.SetGrants(ctx, bob, c.ID, []store.CrewToolGrant{{Server: "gitlab-mcp"}}); !errors.Is(err, ErrPermission) {
		t.Fatal("grants widen what bots can do: platform only")
	}
	if _, err := r.svc.SetGrants(ctx, platform, c.ID, []store.CrewToolGrant{{Server: "gitlab-mcp"}, {Server: "build-mcp", Tool: "build_get_status"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.svc.SetCeiling(ctx, alice, c.ID, Ceiling{DeniedTools: []string{"x"}}); !errors.Is(err, ErrPermission) {
		t.Fatal("members do not set the ceiling")
	}
	if _, err := r.svc.SetCeiling(ctx, bob, c.ID, Ceiling{Overrides: []KindOverride{{Kind: policy.IAMChange, RequesterMayDecide: ptr(true)}}}); !errors.Is(err, ErrWidens) {
		t.Fatalf("widening refused: %v", err)
	}
	if _, err := r.svc.SetCeiling(ctx, bob, c.ID, Ceiling{DeniedTools: []string{"gitlab_merge_*"}, AskEveryCall: true}); err != nil {
		t.Fatal(err)
	}
	got, err := r.svc.GetCeiling(ctx, alice, c.ID)
	if err != nil || !got.Ceiling.AskEveryCall || got.UpdatedBy != "bob" {
		t.Fatalf("%v %+v", err, got)
	}
	if level, err := r.svc.MaxAutonomy(ctx, c.ID); err != nil || level != "draft" {
		t.Fatalf("default autonomy ceiling %q %v", level, err)
	}
	if _, err := r.svc.SetCeiling(ctx, bob, c.ID, Ceiling{DeniedTools: []string{"gitlab_merge_*"}, AskEveryCall: true, MaxAutonomy: "ready"}); err != nil {
		t.Fatal(err)
	}
	if level, err := r.svc.MaxAutonomy(ctx, c.ID); err != nil || level != "ready" {
		t.Fatalf("autonomy ceiling %q %v", level, err)
	}
	for _, tc := range []struct {
		server, tool string
		want         bool
	}{{"gitlab-mcp", "gitlab_get_file", true}, {"gitlab-mcp", "gitlab_merge_mr", false}, {"build-mcp", "build_get_status", true},
		{"build-mcp", "build_run_checks", false}, {"cloudrun-mcp", "cloudrun_deploy_preview", false}} {
		if ok, _ := r.svc.Allowed(ctx, c.ID, tc.server, tc.tool); ok != tc.want {
			t.Errorf("%s/%s: %v", tc.server, tc.tool, ok)
		}
	}

	if _, err := r.svc.SetBudget(ctx, bob, c.ID, 5000); !errors.Is(err, ErrPermission) {
		t.Fatal("platform sets budgets")
	}
	if _, err := r.svc.SetBudget(ctx, platform, c.ID, 5000); err != nil {
		t.Fatal(err)
	}
	if b, _ := r.svc.Budget(ctx, c.ID); b != 5000 {
		t.Fatal(b)
	}
	meter := &usage.Meter{Store: r.db}
	_ = meter.Record(ctx, store.UsageRecord{PersonID: "alice", CrewID: c.ID, Model: "m", CostMicros: 30_000_000, RequestID: "r1"})
	_ = meter.Record(ctx, store.UsageRecord{PersonID: "alice", Model: "m", CostMicros: 90_000_000, RequestID: "r2"})
	st, err := meter.CheckCrew(ctx, c.ID)
	if err != nil || st.SpentCents != 3000 || st.Over {
		t.Fatalf("only the crew's key's spend counts: %v %+v", err, st)
	}
	_ = meter.Record(ctx, store.UsageRecord{PersonID: "alice", CrewID: c.ID, Model: "m", CostMicros: 20_000_000, RequestID: "r3"})
	if st, _ = meter.CheckCrew(ctx, c.ID); !st.Over {
		t.Fatalf("%+v", st)
	}
	if _, err := r.svc.SetBudget(ctx, platform, c.ID, 0); err != nil {
		t.Fatal(err)
	}
	if st, _ = meter.CheckCrew(ctx, c.ID); st.Over || st.Subject != "" {
		t.Fatal("budget removed")
	}
	for _, typ := range []string{EventGrantsSet, EventCeilingSet, EventBudgetSet} {
		if !slices.Contains(r.rec.Types(), typ) {
			t.Error("not audited:", typ)
		}
	}
}

func TestSharedSessions(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	c := r.create(t)

	if ok, _ := r.svc.CanSee(ctx, "bob", bob.Groups, "s-personal"); ok {
		t.Fatal("personal conversations stay outside the crew")
	}
	if _, err := r.svc.ShareSession(ctx, alice, c.ID, "s-bob", ""); !errors.Is(err, ErrPermission) {
		t.Fatalf("only the creator shares: %v", err)
	}
	if _, err := r.svc.ShareSession(ctx, mallory, c.ID, "s-alice", ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("outsiders cannot share into the crew: %v", err)
	}
	cs, err := r.svc.ShareSession(ctx, alice, c.ID, "s-alice", "share-token-1")
	if err != nil || cs.CreatorID != "alice" || cs.Agent != "crew-payments/ci-watcher" {
		t.Fatalf("%v %+v", err, cs)
	}
	if ok, _ := r.svc.CanSee(ctx, "bob", bob.Groups, "s-alice"); !ok {
		t.Fatal("members see shared sessions")
	}
	if ok, _ := r.svc.CanSteer(ctx, "bob", bob.Groups, "s-alice"); !ok {
		t.Fatal("members steer shared sessions")
	}
	if ok, _ := r.svc.CanSee(ctx, "mallory", mallory.Groups, "s-alice"); ok {
		t.Fatal("outsiders do not")
	}
	list, _ := r.svc.ListSessions(ctx, bob, c.ID, store.Page{})
	if len(list) != 1 || list[0].ShareToken != "share-token-1" {
		t.Fatalf("%+v", list)
	}
	if _, err := r.svc.ListSessions(ctx, mallory, c.ID, store.Page{}); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}

	if err := r.svc.Steer(ctx, mallory, c.ID, "s-alice", "", "hi"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if err := r.svc.Steer(ctx, bob, c.ID, "s-personal", "", "hi"); !errors.Is(err, ErrNotFound) {
		t.Fatal("unshared sessions cannot be steered")
	}
	if err := r.svc.Steer(ctx, bob, c.ID, "s-alice", "t1", "Use the retry helper instead"); err != nil {
		t.Fatal(err)
	}
	if len(r.ks.sent) != 1 || r.ks.sent[0] != (sent{"alice", "bob", "crew-payments/ci-watcher"}) {
		t.Fatalf("sent as the creator, on behalf of the member: %+v", r.ks.sent)
	}
	last := r.rec.Events[len(r.rec.Events)-1]
	if last.Type != EventSessionSteered || last.ActorID != "bob" || last.OnBehalfOfID != "alice" || last.SessionID != "s-alice" {
		t.Fatalf("%+v", last)
	}
	// Steering never decides an approval (review M18): bob is recorded as a
	// steerer, so the session's approvals name him. Its creator is not.
	if err := r.svc.Steer(ctx, alice, c.ID, "s-alice", "t1", "And keep the old one"); err != nil {
		t.Fatal(err)
	}
	if steerers, err := r.svc.Store.SessionSteerers(ctx, "s-alice"); err != nil || !slices.Equal(steerers, []string{"bob"}) {
		t.Fatalf("steerers %v %v", steerers, err)
	}

	if _, err := r.svc.Archive(ctx, platform, c.ID); err != nil {
		t.Fatal(err)
	}
	if ok, _ := r.svc.CanSteer(ctx, "bob", bob.Groups, "s-alice"); ok {
		t.Fatal("archived crews are read-only")
	}
	if ok, _ := r.svc.CanSee(ctx, "bob", bob.Groups, "s-alice"); !ok {
		t.Fatal("archived crews' history stays readable")
	}
	if err := r.svc.UnshareSession(ctx, alice, c.ID, "s-alice"); err != nil {
		t.Fatal(err)
	}
	if ok, _ := r.svc.CanSee(ctx, "bob", bob.Groups, "s-alice"); ok {
		t.Fatal("unshared")
	}
}

// TestMembershipGrantsNoApprovalRights: Kiro lets anyone on a crew approve;
// Workbench does not. A crew maintainer outside the approver groups cannot
// decide a teammate's production deploy under the crew's effective policy,
// and no ceiling can make them able to.
func TestMembershipGrantsNoApprovalRights(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	c := r.create(t)
	if role, _ := r.svc.RoleOf(ctx, bob.ID, bob.Groups, c.ID); role != Maintainer {
		t.Fatal(role)
	}
	eff, err := r.svc.EffectivePolicy(ctx, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []policy.Kind{policy.ProductionDeploy, policy.IAMChange, policy.DataDeletion, policy.NewSpend} {
		route := eff.Route(k, "alice")
		if route.MayDecide(policy.Decider{ID: bob.ID, Groups: bob.Groups}) {
			t.Errorf("%s: a crew maintainer must not decide a teammate's approval", k)
		}
		if route.MayDecide(policy.Decider{ID: "carol", Groups: []string{"payments-eng", "crew-payments"}}) {
			t.Errorf("%s: crew groups are not approver groups", k)
		}
	}
	if eff.Route(policy.ProductionDeploy, "alice").MayDecide(policy.Decider{ID: "alice", Groups: alice.Groups}) {
		t.Fatal("separation of duties holds inside a crew")
	}
	if _, err := r.svc.SetCeiling(ctx, bob, c.ID, Ceiling{Overrides: []KindOverride{{Kind: policy.ProductionDeploy,
		ApproverGroups: []string{"payments-leads"}}}}); !errors.Is(err, ErrWidens) {
		t.Fatalf("a crew cannot make its own group an approver: %v", err)
	}
}
