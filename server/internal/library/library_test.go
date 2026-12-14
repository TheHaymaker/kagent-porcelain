package library

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/thehaymaker/kagent-porcelain/server/internal/approval"
	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/hitl"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/kagent"
	"github.com/thehaymaker/kagent-porcelain/server/internal/notify"
	"github.com/thehaymaker/kagent-porcelain/server/internal/policy"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
	"github.com/thehaymaker/kagent-porcelain/server/internal/testdb"
)

type nopKagent struct{}

func (nopKagent) Session(context.Context, string, string) (kagent.SessionInfo, error) {
	return kagent.SessionInfo{}, errors.New("no sessions here")
}
func (nopKagent) Task(context.Context, string, string, string) (kagent.Task, error) {
	return kagent.Task{}, errors.New("no tasks here")
}
func (nopKagent) PausedTasks(context.Context, string, string, string) ([]kagent.Task, error) {
	return nil, nil
}
func (nopKagent) Send(context.Context, string, string, string, hitl.Message) error { return nil }
func (nopKagent) Watch(context.Context, string, string, string, string) error      { return nil }

type nopNotify struct{}

func (nopNotify) Notify(context.Context, []string, notify.Notice) {}

// crewSet is a Crews where membership is listed.
type crewSet map[string][]string

func (c crewSet) Crew(ctx context.Context, id string) (Crew, error) {
	return StaticCrews{}.Crew(ctx, id)
}
func (c crewSet) IsMember(_ context.Context, crew, person string) bool {
	return slices.Contains(c[crew], person)
}

type env struct {
	lib       *Service
	approvals *approval.Service
	store     *store.Store
	pusher    *MemoryPusher
	gitops    *MemoryGitOps
	audit     *audit.Memory
}

var (
	alice = identity.Caller{ID: "alice", Email: "alice@example.com", Groups: []string{"staff"}}
	bob   = identity.Caller{ID: "bob", Groups: []string{"approvers"}}
	pat   = identity.Caller{ID: "pat", Groups: []string{"platform"}}
)

func newEnv(t *testing.T) *env {
	t.Helper()
	db := testdb.New(t)
	rec := &audit.Memory{}
	approvals := &approval.Service{Store: db, Policy: policy.Default("approvers"), Kagent: nopKagent{}, Audit: rec, Notify: nopNotify{}}
	e := &env{approvals: approvals, store: db, pusher: &MemoryPusher{}, gitops: &MemoryGitOps{}, audit: rec}
	e.lib = &Service{Store: db, Approvals: approvals, Pusher: e.pusher, GitOps: e.gitops, Audit: rec,
		Repository: "europe-docker.pkg.dev/acme/library/", Crews: crewSet{"payments": {"alice", "bob"}},
		IsPlatform:     func(g []string) bool { return slices.Contains(g, "platform") },
		PlatformGroups: []string{"platform"}, ReviewerGroups: []string{"approvers"}}
	approvals.Decided = append(approvals.Decided, e.lib.ApprovalDecided)
	return e
}

const skillMD = "---\nname: triaging-ci\ndescription: How to classify a failed pipeline. Use when a pipeline fails.\n---\n\n# Triaging CI\n"

func (e *env) draftSkill(t *testing.T, scope Scope, scopeID string) (store.LibraryEntry, store.LibraryVersion) {
	t.Helper()
	ctx := context.Background()
	ent, err := e.lib.CreateEntry(ctx, alice, EntryInput{Kind: KindSkill, Name: "triaging-ci", Description: "CI triage", Scope: scope, ScopeID: scopeID})
	if err != nil {
		t.Fatal(err)
	}
	v, err := e.lib.CreateVersion(ctx, alice, ent.ID, VersionInput{Semver: "1.0.0",
		Files: map[string]string{"SKILL.md": skillMD, "reference/flaky.md": "Known flaky tests.\n"}})
	if err != nil {
		t.Fatal(err)
	}
	return ent, v
}

func TestPublishNeedsSomeoneElsesApproval(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	ent, v := e.draftSkill(t, ScopeOrganisation, "")
	if v.Status != store.LibraryDraft || v.Digest != "" {
		t.Fatalf("new version: %+v", v)
	}
	v, a, err := e.lib.SubmitForReview(ctx, alice, v.ID, "please review")
	if err != nil {
		t.Fatal(err)
	}
	if v.Status != store.LibraryInReview || !strings.HasPrefix(v.OCIRef, "europe-docker.pkg.dev/acme/library/skill/"+ent.ID+"@sha256:") || v.ApprovalID != a.ID {
		t.Fatalf("submitted: %+v", v)
	}
	// Organisation scope goes to the platform group, never the author.
	if a.Kind != policy.LibraryPublish || a.RequesterMayDecide || !slices.Equal(a.ApproverGroups, []string{"platform"}) || a.RequesterID != "alice" {
		t.Fatalf("approval: %+v", a)
	}
	if _, ok := e.pusher.Artifacts[strings.Replace(v.OCIRef, "@", "@", 1)]; !ok {
		t.Fatalf("artifact %s not pushed: %v", v.OCIRef, e.pusher.Tags)
	}
	if e.pusher.Tags["europe-docker.pkg.dev/acme/library/skill/"+ent.ID+":1.0.0"] != v.Digest {
		t.Fatal("tag does not point at the digest")
	}
	// Installing before publication is refused.
	if _, err := e.lib.Install(ctx, alice, InstallInput{VersionID: v.ID, CrewID: "payments", Target: "ci-watcher"}); !errors.Is(err, ErrNotAllowed) {
		t.Fatalf("install of an unpublished version: %v", err)
	}
	// The author cannot approve their own publish; an approver outside the
	// platform group cannot decide an organisation publish either.
	if _, err := e.approvals.Decide(ctx, alice, approval.Decision{ApprovalID: a.ID, Approved: true}); !errors.Is(err, approval.ErrPermission) {
		t.Fatalf("self-approval: %v", err)
	}
	if _, err := e.approvals.Decide(ctx, bob, approval.Decision{ApprovalID: a.ID, Approved: true}); !errors.Is(err, approval.ErrPermission) {
		t.Fatalf("non-platform approval: %v", err)
	}
	if _, err := e.approvals.Decide(ctx, pat, approval.Decision{ApprovalID: a.ID, Approved: true}); err != nil {
		t.Fatal(err)
	}
	got, err := e.lib.GetEntry(ctx, bob, ent.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Latest == nil || got.Latest.Status != store.LibraryPublished || got.Latest.PublishedByID != "pat" || got.Latest.SubmittedByID != "alice" {
		t.Fatalf("not published: %+v", got.Latest)
	}
	if !slices.Contains(e.audit.Types(), VersionPublished) {
		t.Fatalf("audit: %v", e.audit.Types())
	}

	// Install opens a merge request and applies nothing.
	inst, err := e.lib.Install(ctx, bob, InstallInput{VersionID: v.ID, CrewID: "payments", Target: "ci-watcher"})
	if err != nil {
		t.Fatal(err)
	}
	if inst.Status != store.InstallOpened || inst.MergeRequestURL == "" || inst.Namespace != "crew-payments" {
		t.Fatalf("install: %+v", inst)
	}
	files := e.gitops.Branches[inst.Branch]
	k := files["crews/payments/library/skill-triaging-ci/kustomization.yaml"]
	if !strings.Contains(k, "kind: Component") || !strings.Contains(k, v.OCIRef) || !strings.Contains(k, "name: ci-watcher") {
		t.Fatalf("kustomization:\n%s", k)
	}
	if len(e.gitops.MergeRequests) != 1 || !strings.Contains(e.gitops.MergeRequests[0].Description, v.OCIRef) {
		t.Fatalf("merge requests: %+v", e.gitops.MergeRequests)
	}
	list, err := e.lib.ListInstalls(ctx, bob, store.InstallFilter{CrewID: "payments"}, store.Page{})
	if err != nil || len(list) != 1 || list[0].ID != inst.ID {
		t.Fatalf("installs: %v %+v", err, list)
	}

	// Deprecated versions are not installed again; retired is the end.
	if _, err := e.lib.Deprecate(ctx, bob, v.ID, ""); !errors.Is(err, ErrPermission) {
		t.Fatalf("deprecate by a stranger: %v", err)
	}
	if v, err = e.lib.Deprecate(ctx, alice, v.ID, "use 2.0.0"); err != nil || v.Status != store.LibraryDeprecated || v.ReviewNote != "use 2.0.0" {
		t.Fatalf("deprecate: %v %+v", err, v)
	}
	if _, err := e.lib.Install(ctx, alice, InstallInput{VersionID: v.ID, CrewID: "payments", Target: "x"}); !errors.Is(err, ErrNotAllowed) {
		t.Fatalf("install of deprecated: %v", err)
	}
	if v, err = e.lib.Retire(ctx, pat, v.ID, ""); err != nil || v.Status != store.LibraryRetired {
		t.Fatalf("retire: %v %+v", err, v)
	}
	if _, err := e.lib.Deprecate(ctx, alice, v.ID, ""); !errors.Is(err, ErrNotAllowed) {
		t.Fatalf("retired came back: %v", err)
	}
}

func TestRefusalReturnsToDraftAndResubmitIsANewReview(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	_, v := e.draftSkill(t, ScopeCrew, "payments")
	v, a, err := e.lib.SubmitForReview(ctx, alice, v.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(a.ApproverGroups, []string{"approvers"}) {
		t.Fatalf("crew publishes go to the reviewer groups: %v", a.ApproverGroups)
	}
	if _, _, err := e.lib.SubmitForReview(ctx, alice, v.ID, ""); !errors.Is(err, ErrNotAllowed) {
		t.Fatalf("double submit: %v", err)
	}
	if _, err := e.approvals.Decide(ctx, bob, approval.Decision{ApprovalID: a.ID, Approved: false, Reason: "too vague"}); err != nil {
		t.Fatal(err)
	}
	v, _ = e.store.GetLibraryVersion(ctx, v.ID)
	if v.Status != store.LibraryDraft || v.ReviewNote != "too vague" {
		t.Fatalf("after refusal: %+v", v)
	}
	v2, a2, err := e.lib.SubmitForReview(ctx, alice, v.ID, "clearer now")
	if err != nil {
		t.Fatal(err)
	}
	if a2.ID == a.ID || v2.ApprovalID != a2.ID || v2.ReviewNote != "" {
		t.Fatalf("resubmission: %+v %+v", v2, a2)
	}
}

func TestReconcileCatchesUpOnMissedDecisions(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.approvals.Decided = nil // as if the server stopped between decision and publish
	_, v := e.draftSkill(t, ScopePersonal, "")
	v, a, err := e.lib.SubmitForReview(ctx, alice, v.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.approvals.Decide(ctx, bob, approval.Decision{ApprovalID: a.ID, Approved: true}); err != nil {
		t.Fatal(err)
	}
	if v, _ = e.store.GetLibraryVersion(ctx, v.ID); v.Status != store.LibraryInReview {
		t.Fatalf("published without the hook: %s", v.Status)
	}
	if err := e.lib.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if v, _ = e.store.GetLibraryVersion(ctx, v.ID); v.Status != store.LibraryPublished {
		t.Fatalf("after reconcile: %s", v.Status)
	}
	// Applying twice changes nothing.
	a, _ = e.store.GetApproval(ctx, a.ID)
	e.lib.ApprovalDecided(ctx, a)
	if v2, _ := e.store.GetLibraryVersion(ctx, v.ID); v2.Status != store.LibraryPublished || !v2.UpdatedAt.Equal(v.UpdatedAt) {
		t.Fatalf("second apply changed it: %+v", v2)
	}
}

func TestSelfPublishedIsRefusedEvenIfTheDatabaseAllowedIt(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	// Bob writes a version; Alice (the owner) submits it; Bob approving it
	// would be the author approving their own work.
	ent, err := e.lib.CreateEntry(ctx, alice, EntryInput{Kind: KindSkill, Name: "triaging-ci", Scope: ScopeOrganisation})
	if err != nil {
		t.Fatal(err)
	}
	v, err := e.lib.createVersion(ctx, alice, ent, "pat", VersionInput{Semver: "1.0.0", Files: map[string]string{"SKILL.md": skillMD}})
	if err != nil {
		t.Fatal(err)
	}
	v, a, err := e.lib.SubmitForReview(ctx, alice, v.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.approvals.Decide(ctx, pat, approval.Decision{ApprovalID: a.ID, Approved: true}); err != nil {
		t.Fatal(err)
	}
	if v, _ = e.store.GetLibraryVersion(ctx, v.ID); v.Status != store.LibraryDraft || !strings.Contains(v.ReviewNote, "own author") {
		t.Fatalf("author's own approval published it: %+v", v)
	}
}

func TestScopesAndVisibility(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	mine, _ := e.draftSkill(t, ScopePersonal, "")
	if mine.ScopeID != "alice" {
		t.Fatalf("personal scope id: %q", mine.ScopeID)
	}
	if _, err := e.lib.GetEntry(ctx, bob, mine.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("bob read alice's personal entry: %v", err)
	}
	if _, err := e.lib.GetEntry(ctx, pat, mine.ID); err != nil {
		t.Fatalf("platform cannot read: %v", err)
	}
	if _, err := e.lib.CreateVersion(ctx, bob, mine.ID, VersionInput{Semver: "2.0.0"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("bob added a version: %v", err)
	}
	list, err := e.lib.ListEntries(ctx, bob, ListFilter{}, store.Page{})
	if err != nil || len(list) != 0 {
		t.Fatalf("bob's list: %v %+v", err, list)
	}
	if _, err := e.lib.CreateEntry(ctx, pat, EntryInput{Kind: KindSkill, Name: "x", Scope: ScopeCrew, ScopeID: "payments"}); err != nil {
		t.Fatalf("platform adds to a crew: %v", err)
	}
	stranger := identity.Caller{ID: "zed"}
	if _, err := e.lib.CreateEntry(ctx, stranger, EntryInput{Kind: KindSkill, Name: "y", Scope: ScopeCrew, ScopeID: "payments"}); !errors.Is(err, ErrPermission) {
		t.Fatalf("stranger added to a crew: %v", err)
	}
	if list, _ := e.lib.ListEntries(ctx, stranger, ListFilter{}, store.Page{}); len(list) != 0 {
		t.Fatalf("stranger sees crew entries: %+v", list)
	}
	if _, err := e.lib.CreateEntry(ctx, alice, EntryInput{Kind: KindSkill, Name: "triaging-ci", Scope: ScopePersonal}); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("duplicate name: %v", err)
	}
	if _, err := e.lib.CreateVersion(ctx, alice, mine.ID, VersionInput{Semver: "1.0.0", Files: map[string]string{"SKILL.md": skillMD}}); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("versions must never change: %v", err)
	}
	if _, err := e.lib.CreateVersion(ctx, alice, mine.ID, VersionInput{Semver: "v1", Files: map[string]string{"SKILL.md": skillMD}}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad semver: %v", err)
	}
}

func TestSubmitDraftFromALesson(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	var sub Submitter = e.lib
	v, err := sub.Submit(ctx, Draft{Name: "triaging-ci", Scope: ScopeCrew, ScopeID: "payments", OwnerID: "alice", AuthorID: "lessons",
		LessonID: "les_123", Files: map[string]string{"SKILL.md": skillMD}})
	if err != nil {
		t.Fatal(err)
	}
	if v.Status != store.LibraryDraft || v.Semver != "0.1.0" || v.AuthorID != "lessons" {
		t.Fatalf("draft: %+v", v)
	}
	ent, _ := e.store.GetLibraryEntry(ctx, v.EntryID)
	if ent.PromotedFromLessonID != "les_123" || ent.OwnerID != "alice" || ent.Kind != "skill" || ent.AuthorID != "lessons" {
		t.Fatalf("provenance: %+v", ent)
	}
	// A second lesson draft lands on the same entry as a new version.
	v2, err := sub.Submit(ctx, Draft{Name: "triaging-ci", Scope: ScopeCrew, ScopeID: "payments", OwnerID: "alice", Semver: "0.2.0",
		Files: map[string]string{"SKILL.md": skillMD}})
	if err != nil || v2.EntryID != v.EntryID {
		t.Fatalf("second draft: %v %+v", err, v2)
	}
	// The owner submits; a lesson never publishes itself.
	if _, _, err := e.lib.SubmitForReview(ctx, alice, v.ID, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := sub.Submit(ctx, Draft{Name: "x", Scope: ScopeCrew, ScopeID: "payments", OwnerID: "zed", Files: map[string]string{"SKILL.md": skillMD}}); !errors.Is(err, ErrPermission) {
		t.Fatalf("draft for a non-member: %v", err)
	}
}

func TestInstallFailureIsRecorded(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	_, v := e.draftSkill(t, ScopeOrganisation, "")
	_, a, err := e.lib.SubmitForReview(ctx, alice, v.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.approvals.Decide(ctx, pat, approval.Decision{ApprovalID: a.ID, Approved: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.lib.Install(ctx, alice, InstallInput{VersionID: v.ID, CrewID: "payments"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("skill without a target: %v", err)
	}
	e.gitops.Fail = errors.New("gitlab is down")
	inst, err := e.lib.Install(ctx, alice, InstallInput{VersionID: v.ID, CrewID: "payments", Target: "ci-watcher"})
	if err == nil || inst.Status != store.InstallFailed {
		t.Fatalf("failure: %v %+v", err, inst)
	}
	list, _ := e.lib.ListInstalls(ctx, alice, store.InstallFilter{EntryID: v.EntryID}, store.Page{})
	if len(list) != 1 || list[0].Status != store.InstallFailed || !strings.Contains(list[0].Error, "down") {
		t.Fatalf("recorded: %+v", list)
	}
}

func TestSubmittedArtifactIsAnAgentPluginsPackage(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	_, v := e.draftSkill(t, ScopeOrganisation, "")
	v, _, err := e.lib.SubmitForReview(ctx, alice, v.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	art := e.pusher.Artifacts[v.OCIRef]
	names := layerFiles(t, art.Layers[0].Data)
	for _, want := range []string{"plugin.json", "skills/triaging-ci/SKILL.md", "skills/triaging-ci/reference/flaky.md", ManifestFile} {
		if _, ok := names[want]; !ok {
			t.Fatalf("layer lacks %s: %v", want, names)
		}
	}
	var plugin map[string]any
	_ = json.Unmarshal([]byte(names["plugin.json"]), &plugin)
	if plugin["name"] != "triaging-ci" || plugin["version"] != "1.0.0" {
		t.Fatalf("plugin.json: %v", plugin)
	}
}

func layerFiles(t *testing.T, gz []byte) map[string]string {
	t.Helper()
	zr, err := gzip.NewReader(bytes.NewReader(gz))
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(zr)
	out := map[string]string{}
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		if h.Typeflag == tar.TypeReg {
			b, _ := io.ReadAll(tr)
			out[h.Name] = string(b)
		}
	}
}

func TestCrewConventionsSkill(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	if _, err := e.store.CreateCrew(ctx, store.Crew{ID: "payments", Slug: "payments", Name: "Payments", Namespace: "crew-payments", CreatedBy: "pat"}, nil); err != nil {
		t.Fatal(err)
	}
	skills := LessonSkills{Library: e.lib}
	if s, err := skills.ConventionsSkill(ctx, "payments"); err != nil || s.Name != "payments-conventions" || s.EntryID != "" {
		t.Fatalf("before any draft: %v %+v", err, s)
	}
	first := store.Lesson{ID: "les_1", Text: "Run the checks before marking a draft ready"}
	one, err := skills.PublishConventions(ctx, "payments", "alice", []store.Lesson{first})
	if err != nil || one.EntryID == "" || one.VersionID == "" {
		t.Fatalf("first draft: %v %+v", err, one)
	}
	v, _ := e.store.GetLibraryVersion(ctx, one.VersionID)
	if v.Status != store.LibraryDraft || v.Semver != "0.1.0" || !strings.Contains(v.Files["SKILL.md"], "- "+first.Text) ||
		!strings.HasPrefix(v.Files["SKILL.md"], "---\nname: payments-conventions\n") {
		t.Fatalf("version: %+v", v)
	}
	ent, _ := e.store.GetLibraryEntry(ctx, one.EntryID)
	if ent.Scope != "crew" || ent.ScopeID != "payments" || ent.PromotedFromLessonID != "les_1" || ent.OwnerID != "alice" {
		t.Fatalf("entry: %+v", ent)
	}
	// The same rules again draft nothing.
	same, err := skills.PublishConventions(ctx, "payments", "bob", []store.Lesson{first})
	if err != nil || same != one {
		t.Fatalf("same rules: %v %+v", err, same)
	}
	// A new rule is a new version of the same entry; newest first in, oldest first out.
	second := store.Lesson{ID: "les_2", Text: "Keep each branch to one issue"}
	two, err := skills.PublishConventions(ctx, "payments", "bob", []store.Lesson{second, first})
	if err != nil || two.EntryID != one.EntryID || two.VersionID == one.VersionID {
		t.Fatalf("second draft: %v %+v", err, two)
	}
	v2, _ := e.store.GetLibraryVersion(ctx, two.VersionID)
	body := v2.Files["SKILL.md"]
	if v2.Semver != "0.2.0" || strings.Index(body, first.Text) > strings.Index(body, second.Text) || !strings.Contains(body, second.Text) {
		t.Fatalf("second version: %s %q", v2.Semver, body)
	}
	if s, _ := skills.ConventionsSkill(ctx, "payments"); s != two {
		t.Fatalf("lookup: %+v, want %+v", s, two)
	}
	// Someone outside the crew cannot draft its conventions.
	if _, err := skills.PublishConventions(ctx, "payments", "zed", nil); !errors.Is(err, ErrPermission) {
		t.Fatalf("outsider: %v", err)
	}
}
