package lesson

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
	"github.com/thehaymaker/kagent-porcelain/server/internal/testdb"
)

type fakeCrews map[string][]string

func (f fakeCrews) CrewsOf(_ context.Context, p string) ([]string, error) { return f[p], nil }

func newService(t *testing.T) (*Service, *audit.Memory) {
	t.Helper()
	s := testdb.New(t)
	ctx := context.Background()
	for _, a := range []store.App{
		{ID: "app_a", Name: "alpha", OwnerID: "alice", Status: "preview", RepositoryURL: "https://gitlab.example.com/apps/alpha.git"},
		{ID: "app_b", Name: "bravo", OwnerID: "bob", Status: "preview"},
	} {
		if _, err := s.CreateApp(ctx, a); err != nil {
			t.Fatal(err)
		}
	}
	rec := &audit.Memory{}
	return &Service{Store: s, Audit: rec, Embedder: HashEmbedder{Dims: 128}, Crews: fakeCrews{"alice": {"crew_x"}, "bob": {"crew_x"}},
		PromoteAfter: 2}, rec
}

// agent is a builder runtime working for person in session.
func agent(person, session string) Actor {
	return Actor{ID: "agent:builder", PersonID: person, SessionID: session, Surface: "agent"}
}

func person(id string) Actor { return Actor{ID: id, PersonID: id, Surface: "web"} }

var platform = Actor{ID: "pat", PersonID: "pat", Platform: true, Auditor: true}

func TestProposeAndRecallByScope(t *testing.T) {
	svc, rec := newService(t)
	ctx := context.Background()
	mustPropose := func(a Actor, p Proposal) store.Lesson {
		t.Helper()
		l, _, err := svc.Propose(ctx, a, p)
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	mine := mustPropose(agent("alice", "s1"), Proposal{Text: "Use the Firestore store from the template, never add an ORM", Scope: "person", SessionID: "s1", EventID: "e1"})
	if mine.Status != store.LessonActive || mine.ScopeID != "alice" || mine.CorrectedBy != "alice" || mine.AuthorID != "agent:builder" {
		t.Fatalf("personal lesson: %+v", mine)
	}
	app := mustPropose(agent("alice", "s1"), Proposal{Text: "The alpha app's dates are shown in UK format", Scope: "app", ScopeID: "app_a"})
	repo := mustPropose(agent("alice", "s1"), Proposal{Text: "Run make lint before pushing to the alpha repository", Scope: "repository", ScopeID: "git@gitlab.example.com:apps/alpha"})
	if repo.ScopeID != "gitlab.example.com/apps/alpha" {
		t.Fatalf("repository not normalised: %q", repo.ScopeID)
	}
	org := mustPropose(agent("alice", "s1"), Proposal{Text: "Firestore indexes are declared in firestore.indexes.json", Scope: "organisation"})
	if org.Status != store.LessonProposed {
		t.Fatalf("organisation lesson must wait for review, got %s", org.Status)
	}
	crew := mustPropose(agent("bob", "s2"), Proposal{Text: "Crew X reviews merge requests before noon", Scope: "crew", ScopeID: "crew_x"})
	bobs := mustPropose(agent("bob", "s2"), Proposal{Text: "Bob prefers Firestore emulators in tests", Scope: "person"})

	// Bob's agent cannot write lessons into Alice's app, or for Alice.
	if _, _, err := svc.Propose(ctx, agent("bob", "s2"), Proposal{Text: "x", Scope: "app", ScopeID: "app_a"}); !errors.Is(err, ErrPermission) {
		t.Fatalf("foreign app: %v", err)
	}
	if _, _, err := svc.Propose(ctx, agent("bob", "s2"), Proposal{Text: "x", Scope: "person", ScopeID: "alice"}); !errors.Is(err, ErrPermission) {
		t.Fatalf("foreign person: %v", err)
	}
	if _, _, err := svc.Propose(ctx, agent("carol", "s3"), Proposal{Text: "x", Scope: "crew", ScopeID: "crew_x"}); !errors.Is(err, ErrPermission) {
		t.Fatalf("non-member crew: %v", err)
	}

	got, err := svc.Recall(ctx, agent("alice", "s4"), RecallRequest{Query: "store data in Firestore", AppID: "app_a", CrewIDs: []string{"crew_x"}})
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]bool{}
	for _, l := range got {
		ids[l.ID] = true
	}
	// Proposed shared lessons and Bob's own lessons are not recalled.
	if !ids[mine.ID] || !ids[app.ID] || !ids[repo.ID] || ids[org.ID] || ids[crew.ID] || ids[bobs.ID] {
		t.Fatalf("recall returned %v", ids)
	}
	if got[0].ID != mine.ID {
		t.Fatalf("most similar lesson should rank first, got %q", got[0].Text)
	}
	if got[0].Score <= 0 {
		t.Fatalf("score: %v", got[0].Score)
	}
	// Recall cannot reach into someone else's app.
	if _, err := svc.Recall(ctx, agent("bob", "s5"), RecallRequest{AppID: "app_a"}); !errors.Is(err, ErrPermission) {
		t.Fatalf("foreign app recall: %v", err)
	}
	if got := rec.Types(); len(got) != 6 || got[0] != EventProposed {
		t.Fatalf("audit: %v", got)
	}
	if e := rec.Events[0]; e.ActorID != "agent:builder" || e.OnBehalfOfID != "alice" || e.SessionID != "s1" || e.Detail["lesson_id"] != mine.ID {
		t.Fatalf("attribution: %+v", e)
	}
}

func TestRecallFallsBackToTextSearch(t *testing.T) {
	svc, _ := newService(t)
	svc.Embedder = nil
	ctx := context.Background()
	for _, text := range []string{"Always pin container images by digest", "Ask before deleting a Firestore collection", "Prefer short commit messages"} {
		if _, _, err := svc.Propose(ctx, agent("alice", "s1"), Proposal{Text: text, Scope: "person"}); err != nil {
			t.Fatal(err)
		}
	}
	got, err := svc.Recall(ctx, agent("alice", "s2"), RecallRequest{Query: "I am deleting old Firestore data"})
	if err != nil || len(got) != 3 {
		t.Fatalf("recall: %v %d", err, len(got))
	}
	if !strings.Contains(got[0].Text, "Firestore") || got[0].Score <= 0 {
		t.Fatalf("text search should rank the Firestore lesson first: %+v", got[0])
	}
}

func TestRecurrenceAcrossSessions(t *testing.T) {
	svc, rec := newService(t)
	ctx := context.Background()
	first, created, err := svc.Propose(ctx, agent("alice", "s1"), Proposal{Text: "Use UK date formats", Scope: "person", SessionID: "s1"})
	if err != nil || !created {
		t.Fatal(err)
	}
	// The same session again does not count; another session does.
	for _, sess := range []string{"s1", "s2"} {
		l, created, err := svc.Propose(ctx, agent("alice", sess), Proposal{Text: "  use UK   date formats ", Scope: "person", SessionID: sess})
		if err != nil || created || l.ID != first.ID {
			t.Fatalf("dedupe: %v %v %s", err, created, l.ID)
		}
	}
	l, _ := svc.Store.GetLesson(ctx, first.ID)
	if l.RecurrenceCount != 2 {
		t.Fatalf("recurrence = %d", l.RecurrenceCount)
	}
	if got := rec.Types(); len(got) != 2 || got[1] != EventRecurred {
		t.Fatalf("audit: %v", got)
	}
	cands, err := svc.PromotionCandidates(ctx, person("alice"), store.Page{})
	if err != nil || len(cands) != 1 || cands[0].ID != first.ID {
		t.Fatalf("candidates: %v %+v", err, cands)
	}
	if cands, _ := svc.PromotionCandidates(ctx, person("bob"), store.Page{}); len(cands) != 0 {
		t.Fatalf("bob must not see alice's candidates: %+v", cands)
	}
}

func TestReviewRules(t *testing.T) {
	svc, rec := newService(t)
	ctx := context.Background()
	org, _, _ := svc.Propose(ctx, agent("alice", "s1"), Proposal{Text: "Never log email addresses", Scope: "organisation"})
	crew, _, _ := svc.Propose(ctx, agent("alice", "s1"), Proposal{Text: "Crew X deploys on Tuesdays", Scope: "crew", ScopeID: "crew_x"})

	// Only the platform team activates organisation lessons; agents never
	// activate shared ones.
	if _, err := svc.Activate(ctx, person("alice"), org.ID); !errors.Is(err, ErrPermission) {
		t.Fatalf("alice activating org: %v", err)
	}
	if _, err := svc.Activate(ctx, agent("alice", "s1"), crew.ID); !errors.Is(err, ErrPermission) {
		t.Fatalf("agent activating crew: %v", err)
	}
	if l, err := svc.Activate(ctx, platform, org.ID); err != nil || l.Status != store.LessonActive || l.ActivatedBy != "pat" {
		t.Fatalf("platform activates: %v %+v", err, l)
	}
	if l, err := svc.Activate(ctx, person("bob"), crew.ID); err != nil || l.Status != store.LessonActive {
		t.Fatalf("crew member activates: %v", err)
	}
	if _, err := svc.Activate(ctx, person("bob"), crew.ID); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("activate twice: %v", err)
	}
	// Edits: owners and the platform team; everyone sees organisation lessons.
	if _, err := svc.Edit(ctx, person("alice"), org.ID, "x"); !errors.Is(err, ErrPermission) {
		t.Fatalf("alice editing org: %v", err)
	}
	if l, err := svc.Edit(ctx, platform, org.ID, "Never log email addresses or names"); err != nil || l.Text != "Never log email addresses or names" {
		t.Fatalf("platform edit: %v", err)
	}
	if _, err := svc.Get(ctx, person("carol"), org.ID); err != nil {
		t.Fatalf("org lessons are visible to everyone: %v", err)
	}
	if _, err := svc.Get(ctx, person("carol"), crew.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("crew lessons are hidden from non-members: %v", err)
	}
	if l, err := svc.Retire(ctx, person("alice"), crew.ID, "we moved to Wednesdays"); err != nil || l.Status != store.LessonRetired || l.RetiredReason == "" {
		t.Fatalf("retire: %v %+v", err, l)
	}
	if _, err := svc.Edit(ctx, person("alice"), crew.ID, "y"); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("editing a retired lesson: %v", err)
	}
	var updated map[string]any
	for _, e := range rec.Events {
		if e.Type == EventUpdated {
			updated = e.Detail
		}
	}
	if updated["before"] != "Never log email addresses" {
		t.Fatalf("edit audit keeps the old text: %v", updated)
	}

	// Lists: alice sees her crew's and the organisation's, not bob's own.
	if _, _, err := svc.Propose(ctx, agent("bob", "s9"), Proposal{Text: "Bob's own rule", Scope: "person"}); err != nil {
		t.Fatal(err)
	}
	list, err := svc.List(ctx, person("alice"), ListFilter{}, store.Page{})
	if err != nil || len(list) != 2 {
		t.Fatalf("alice's list: %v %d", err, len(list))
	}
	all, _ := svc.List(ctx, platform, ListFilter{Statuses: []string{store.LessonActive}}, store.Page{})
	if len(all) != 2 {
		t.Fatalf("platform sees every active lesson: %d", len(all))
	}
}

func TestExportToCrewIsExplicit(t *testing.T) {
	svc, rec := newService(t)
	ctx := context.Background()
	mine, _, _ := svc.Propose(ctx, agent("alice", "s1"), Proposal{Text: "Explain cost before deploying", Scope: "person"})

	// Crew X's members never see Alice's personal lesson until she exports it.
	if got, _ := svc.Recall(ctx, agent("bob", "s2"), RecallRequest{Query: "deploying", CrewIDs: []string{"crew_x"}}); len(got) != 0 {
		t.Fatalf("personal lesson leaked: %+v", got)
	}
	if _, err := svc.ExportToCrew(ctx, agent("alice", "s1"), mine.ID, "crew_x"); !errors.Is(err, ErrPermission) {
		t.Fatalf("an agent cannot export: %v", err)
	}
	if _, err := svc.ExportToCrew(ctx, platform, mine.ID, "crew_x"); !errors.Is(err, ErrPermission) {
		t.Fatalf("the platform team cannot export someone's lesson: %v", err)
	}
	if _, err := svc.ExportToCrew(ctx, person("alice"), mine.ID, "crew_y"); !errors.Is(err, ErrPermission) {
		t.Fatalf("export to a crew she is not in: %v", err)
	}
	exp, err := svc.ExportToCrew(ctx, person("alice"), mine.ID, "crew_x")
	if err != nil || exp.Scope != "crew" || exp.ScopeID != "crew_x" || exp.Status != store.LessonProposed || exp.ExportedFrom != mine.ID {
		t.Fatalf("export: %v %+v", err, exp)
	}
	if orig, _ := svc.Store.GetLesson(ctx, mine.ID); orig.Scope != "person" || orig.Status != store.LessonActive {
		t.Fatalf("original changed: %+v", orig)
	}
	if _, err := svc.Activate(ctx, person("bob"), exp.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := svc.Recall(ctx, agent("bob", "s2"), RecallRequest{Query: "deploying", CrewIDs: []string{"crew_x"}}); len(got) != 1 || got[0].ID != exp.ID {
		t.Fatalf("exported lesson after review: %+v", got)
	}
	if rec.Types()[1] != EventExported {
		t.Fatalf("audit: %v", rec.Types())
	}
}

type fakeSummarizer struct{ calls int }

func (f *fakeSummarizer) Compare(_ context.Context, a, b string) (Verdict, error) {
	f.calls++
	if strings.Contains(a, "never") != strings.Contains(b, "never") {
		return Verdict{Relation: Conflict, Reason: "one forbids what the other requires"}, nil
	}
	return Verdict{Relation: Duplicate, Merged: "Show dates in UK format (day/month/year)"}, nil
}

func (f *fakeSummarizer) DraftSkill(_ context.Context, l store.Lesson) (string, error) {
	return "Follow this rule: " + l.Text, nil
}

type fakeLibrary struct{ drafts []SkillDraft }

func (f *fakeLibrary) SubmitSkill(_ context.Context, d SkillDraft) (string, error) {
	f.drafts = append(f.drafts, d)
	return "lib_1", nil
}

func TestConsolidation(t *testing.T) {
	svc, rec := newService(t)
	ctx := context.Background()
	svc.Embedder = nil // written before an embedder was configured
	a, _, _ := svc.Propose(ctx, agent("alice", "s1"), Proposal{Text: "Show dates in UK format", Scope: "person", SessionID: "s1"})
	b, _, _ := svc.Propose(ctx, agent("alice", "s2"), Proposal{Text: "Show dates in the UK format please", Scope: "person", SessionID: "s2"})
	c, _, _ := svc.Propose(ctx, agent("alice", "s3"), Proposal{Text: "Use pytest fixtures for Firestore", Scope: "person", SessionID: "s3"})
	d, _, _ := svc.Propose(ctx, agent("alice", "s3"), Proposal{Text: "never use pytest fixtures for Firestore", Scope: "person", SessionID: "s3"})
	// The same text in Bob's scope must never merge with Alice's.
	other, _, _ := svc.Propose(ctx, agent("bob", "s9"), Proposal{Text: "Show dates in UK format", Scope: "person", SessionID: "s9"})
	svc.Embedder = HashEmbedder{Dims: 128}

	sum, lib := &fakeSummarizer{}, &fakeLibrary{}
	con := &Consolidator{Service: svc, Summarizer: sum, Library: lib, Similarity: 0.5}
	r, err := con.RunOnce(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if r.Embedded != 5 || r.Merged != 1 || r.Conflicts != 1 {
		t.Fatalf("report: %+v", r)
	}
	kept, _ := svc.Store.GetLesson(ctx, a.ID)
	dropped, _ := svc.Store.GetLesson(ctx, b.ID)
	if kept.Text != "Show dates in UK format (day/month/year)" || kept.RecurrenceCount != 2 || kept.Status != store.LessonActive {
		t.Fatalf("kept: %+v", kept)
	}
	if dropped.Status != store.LessonRetired || dropped.MergedInto != a.ID {
		t.Fatalf("dropped: %+v", dropped)
	}
	if _, err := svc.Activate(ctx, person("alice"), b.ID); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("a merged lesson stays merged: %v", err)
	}
	if bob, _ := svc.Store.GetLesson(ctx, other.ID); bob.Status != store.LessonActive || bob.Text != "Show dates in UK format" {
		t.Fatalf("bob's lesson was touched: %+v", bob)
	}
	cl, _ := svc.Store.GetLesson(ctx, c.ID)
	if len(cl.Conflicts) != 1 || cl.Conflicts[0].LessonID != d.ID {
		t.Fatalf("conflict: %+v", cl.Conflicts)
	}
	// The merged lesson recurred in two sessions (PromoteAfter 2), so a
	// skill was drafted and submitted, not published.
	if r.Submitted != 1 || len(lib.drafts) != 1 {
		t.Fatalf("submitted: %d %+v", r.Submitted, lib.drafts)
	}
	dr := lib.drafts[0]
	if dr.LessonID != a.ID || dr.Scope != "person" || dr.ScopeID != "alice" || !strings.HasPrefix(dr.Body, "---\nname: lesson-show-dates-in-uk-format") ||
		!strings.Contains(dr.Body, "Follow this rule") {
		t.Fatalf("draft: %+v", dr)
	}
	if kept, _ = svc.Store.GetLesson(ctx, a.ID); kept.PromotionRef != "lib_1" {
		t.Fatalf("promotion ref: %q", kept.PromotionRef)
	}

	// A second run does nothing new: the conflict is known and the lesson
	// already submitted.
	calls := sum.calls
	r, err = con.RunOnce(ctx)
	if err != nil || r.Merged+r.Conflicts+r.Submitted+r.Embedded != 0 || sum.calls != calls {
		t.Fatalf("second run: %v %+v calls %d", err, r, sum.calls-calls)
	}
	var types []string
	for _, e := range rec.Events {
		if e.ActorID == SystemActor {
			types = append(types, e.Type)
		}
	}
	slices.Sort(types)
	if strings.Join(types, ",") != "lesson.conflict_flagged,lesson.merged,lesson.promotion_submitted" {
		t.Fatalf("system audit: %v", types)
	}
}

func TestGateway(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer k" {
			http.Error(w, "no key", http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/v1/embeddings":
			_, _ = w.Write([]byte(`{"data":[{"index":1,"embedding":[0,1]},{"index":0,"embedding":[1,0]}]}`))
		case "/v1/chat/completions":
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"Sure: {\"relation\":\"Duplicate\",\"merged\":\"m\",\"reason\":\"same\"}"}}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	g := &Gateway{BaseURL: srv.URL + "/v1/", APIKey: "k", EmbeddingModel: "e", ChatModel: "c"}
	vecs, err := g.Embedder().Embed(context.Background(), []string{"a", "b"})
	if err != nil || vecs[0][0] != 1 || vecs[1][1] != 1 {
		t.Fatalf("embed: %v %v", err, vecs)
	}
	v, err := g.Summarizer().Compare(context.Background(), "a", "b")
	if err != nil || v.Relation != Duplicate || v.Merged != "m" {
		t.Fatalf("compare: %v %+v", err, v)
	}
	if _, err := ParseVerdict(`{"relation":"maybe"}`); err == nil {
		t.Fatal("unknown relation accepted")
	}
	g.APIKey = ""
	if _, err := g.Embedder().Embed(context.Background(), []string{"a"}); err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("gateway error: %v", err)
	}
}

func TestNormaliseRepository(t *testing.T) {
	for in, want := range map[string]string{
		"https://GitLab.example.com/apps/alpha.git/": "gitlab.example.com/apps/alpha",
		"git@gitlab.example.com:apps/alpha.git":      "gitlab.example.com/apps/alpha",
		"gitlab.example.com/apps/alpha":              "gitlab.example.com/apps/alpha",
	} {
		if got := NormaliseRepository(in); got != want {
			t.Errorf("%s: %s", in, got)
		}
	}
}

// fixedEmbedder returns preset vectors by text.
type fixedEmbedder map[string][]float32

func (f fixedEmbedder) Model() string { return "fixed-2" }

func (f fixedEmbedder) Embed(_ context.Context, texts []string) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for i, t := range texts {
		out[i] = f[t]
	}
	return out, nil
}

// Similarities that differ only in the last bits (float32 arithmetic in
// pgvector can differ between machines) must not decide the order: the
// lesson that also matches the words ranks first.
func TestRecallBreaksNearTiesByText(t *testing.T) {
	svc, _ := newService(t)
	ctx := context.Background()
	const query = "store data in Firestore"
	related := "Use the Firestore store from the template"
	unrelated := "Dates are shown in UK format"
	// cos(query, related) = 0.8; cos(query, unrelated) = 0.8 + 1e-7.
	svc.Embedder = fixedEmbedder{
		query:     {1, 0},
		related:   {0.8, 0.6},
		unrelated: {0.8000001, 0.59999987},
	}
	for _, text := range []string{unrelated, related} {
		if _, _, err := svc.Propose(ctx, agent("alice", "s1"), Proposal{Text: text, Scope: "person"}); err != nil {
			t.Fatal(err)
		}
	}
	got, err := svc.Recall(ctx, agent("alice", "s2"), RecallRequest{Query: query})
	if err != nil || len(got) != 2 {
		t.Fatalf("recall: %v %d", err, len(got))
	}
	if got[0].Text != related {
		t.Fatalf("a near-tie in similarity should be broken by the text match, got %q first", got[0].Text)
	}
}
