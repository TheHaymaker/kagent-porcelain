// Package lesson is Workbench's learning loop (requirement 37). Agents write
// down a short rule when a person corrects them or a task fails
// (lesson_propose), and read the rules that apply before they start work
// (memory_recall). A lesson has a scope: a person, an app, a repository, a
// crew or the whole organisation.
//
// Two boundaries matter more than anything else here. A person's own lessons
// never reach a crew except through an explicit ExportToCrew by that person,
// and organisation-wide lessons stay proposed until the platform team
// activates them. Every change is audited with who acted and who directed it.
package lesson

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// Errors the API maps to status codes.
var (
	ErrPermission = errors.New("permission denied")
	ErrInvalid    = errors.New("invalid")
)

// Audit event types.
const (
	EventProposed           = "lesson.proposed"
	EventRecurred           = "lesson.recurred"
	EventUpdated            = "lesson.updated"
	EventActivated          = "lesson.activated"
	EventRetired            = "lesson.retired"
	EventExported           = "lesson.exported"
	EventMerged             = "lesson.merged"
	EventConflictFlagged    = "lesson.conflict_flagged"
	EventPromotionSubmitted = "lesson.promotion_submitted"
)

// MaxText bounds a lesson. A lesson is a rule, not a document.
const MaxText = 500

// Embedder turns text into vectors for similarity search. Model names what
// produced them, so vectors from different models are never compared.
type Embedder interface {
	Model() string
	Embed(ctx context.Context, texts []string) ([][]float32, error)
}

// Crews answers crew membership. The crews workstream implements it; with
// none configured, crew lessons are reachable by the platform team only.
type Crews interface {
	CrewsOf(ctx context.Context, personID string) ([]string, error)
}

// Actor is who is acting on a lesson: a person through the API, or an agent
// runtime working for a person.
type Actor struct {
	// ID is the principal that acted (the person, or the agent's runtime).
	ID string
	// PersonID is the person on whose behalf it acted; for a person, ID.
	PersonID  string
	SessionID string
	Surface   string
	Platform  bool
	Auditor   bool
}

func (a Actor) agent() bool { return a.ID != a.PersonID }

// Service implements the lesson operations.
type Service struct {
	Store *store.Store
	Audit audit.Recorder
	// Embedder is optional; without one recall falls back to text search.
	Embedder Embedder
	// Crews is optional; see Crews.
	Crews Crews
	// PromoteAfter is how many distinct sessions a lesson must come up in
	// before it is a promotion candidate. Zero means 3.
	PromoteAfter int
	// Conventions is optional; without it a promoted lesson is a convention
	// but no conventions skill is drafted in the Library.
	Conventions ConventionsPublisher
	Log         *slog.Logger
}

func (s *Service) log() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.Default()
}

// PromoteThreshold returns the configured recurrence threshold.
func (s *Service) PromoteThreshold() int {
	if s.PromoteAfter <= 0 {
		return 3
	}
	return s.PromoteAfter
}

// Proposal is a new lesson.
type Proposal struct {
	Text    string
	Scope   string
	ScopeID string
	// SessionID and EventID are where it was learned.
	SessionID   string
	EventID     string
	CorrectedBy string
	// FromFailure marks a lesson learned from a failed task rather than a
	// person's correction, so nobody is recorded as having corrected it.
	FromFailure bool
}

// NormaliseRepository makes one repository read the same however an agent
// wrote it: no scheme, no trailing slash or .git, lower case.
func NormaliseRepository(r string) string {
	r = strings.ToLower(strings.TrimSpace(r))
	if rest, ok := strings.CutPrefix(r, "git@"); ok {
		// scp-like form: git@host:group/project
		r = strings.Replace(rest, ":", "/", 1)
	}
	for _, p := range []string{"https://", "http://", "ssh://"} {
		r = strings.TrimPrefix(r, p)
	}
	return strings.TrimSuffix(strings.TrimSuffix(r, "/"), ".git")
}

func validText(t string) (string, error) {
	t = strings.Join(strings.Fields(t), " ")
	if t == "" {
		return "", fmt.Errorf("%w: a lesson needs text", ErrInvalid)
	}
	if utf8.RuneCountInString(t) > MaxText {
		return "", fmt.Errorf("%w: a lesson is one short rule of at most %d characters", ErrInvalid, MaxText)
	}
	return t, nil
}

// initialStatus is where a new lesson starts. Lessons about the person's own
// work apply at once; shared ones wait for review.
func initialStatus(scope string) string {
	switch scope {
	case store.ScopeCrew, store.ScopeOrganisation:
		return store.LessonProposed
	}
	return store.LessonActive
}

// Propose records a lesson, or, when the same rule already exists in the
// scope, counts another occurrence of it. It reports whether a new lesson
// was created.
func (s *Service) Propose(ctx context.Context, a Actor, p Proposal) (store.Lesson, bool, error) {
	text, err := validText(p.Text)
	if err != nil {
		return store.Lesson{}, false, err
	}
	scope, scopeID, err := s.resolveScope(ctx, a, p.Scope, p.ScopeID)
	if err != nil {
		return store.Lesson{}, false, err
	}
	if p.CorrectedBy == "" && !p.FromFailure {
		p.CorrectedBy = a.PersonID
	}
	if existing, err := s.Store.FindLessonByText(ctx, scope, scopeID, text); err == nil {
		if p.SessionID == "" {
			return existing, false, nil
		}
		l, added, err := s.Store.AddLessonOccurrence(ctx, existing.ID, p.SessionID, p.EventID, p.CorrectedBy)
		if err != nil {
			return existing, false, err
		}
		if added {
			s.record(ctx, a, EventRecurred, l, fmt.Sprintf("Lesson came up again (%d sessions): %s", l.RecurrenceCount, l.Text), nil)
		}
		return l, false, nil
	} else if !errors.Is(err, store.ErrNotFound) {
		return store.Lesson{}, false, err
	}
	l := store.Lesson{Text: text, Scope: scope, ScopeID: scopeID, Status: initialStatus(scope), SourceSessionID: p.SessionID,
		SourceEventID: p.EventID, CorrectedBy: p.CorrectedBy, AuthorID: a.ID}
	if l.Status == store.LessonActive {
		l.ActivatedBy = a.PersonID
	}
	l.Embedding, l.EmbeddingModel = s.embed(ctx, text)
	l, err = s.Store.CreateLesson(ctx, l)
	if err != nil {
		return l, false, err
	}
	s.record(ctx, a, EventProposed, l, "Lesson proposed: "+l.Text, nil)
	return l, true, nil
}

// embed returns text's embedding, or nothing when there is no embedder or it
// fails: a lesson without one is still found by text search, and
// consolidation fills it in later.
func (s *Service) embed(ctx context.Context, text string) ([]float32, string) {
	if s.Embedder == nil {
		return nil, ""
	}
	v, err := s.Embedder.Embed(ctx, []string{text})
	if err != nil || len(v) != 1 || len(v[0]) == 0 {
		s.log().WarnContext(ctx, "embed lesson", "error", err)
		return nil, ""
	}
	if !slices.ContainsFunc(v[0], func(f float32) bool { return f != 0 }) {
		// A zero vector has no direction to compare.
		return nil, ""
	}
	return v[0], s.Embedder.Model()
}

// resolveScope checks the actor may write lessons in a scope, and fills in
// the scope ID where the scope implies it.
func (s *Service) resolveScope(ctx context.Context, a Actor, scope, id string) (string, string, error) {
	id = strings.TrimSpace(id)
	switch scope {
	case store.ScopePerson:
		if id == "" {
			id = a.PersonID
		}
		if id != a.PersonID {
			return "", "", fmt.Errorf("%w: personal lessons are written for yourself only", ErrPermission)
		}
	case store.ScopeApp:
		if err := s.ownsApp(ctx, a, id); err != nil {
			return "", "", err
		}
	case store.ScopeRepository:
		id = NormaliseRepository(id)
		if id == "" {
			return "", "", fmt.Errorf("%w: a repository lesson names the repository", ErrInvalid)
		}
	case store.ScopeCrew:
		if err := s.member(ctx, a, id); err != nil {
			return "", "", err
		}
	case store.ScopeOrganisation:
		id = ""
	default:
		return "", "", fmt.Errorf("%w: scope must be person, app, repository, crew or organisation", ErrInvalid)
	}
	return scope, id, nil
}

func (s *Service) ownsApp(ctx context.Context, a Actor, appID string) error {
	if appID == "" {
		return fmt.Errorf("%w: an app lesson names the app", ErrInvalid)
	}
	app, err := s.Store.GetApp(ctx, appID)
	if errors.Is(err, store.ErrNotFound) {
		return fmt.Errorf("%w: no app %s", ErrInvalid, appID)
	}
	if err != nil {
		return err
	}
	if app.OwnerID != a.PersonID && !a.Platform {
		return fmt.Errorf("%w: app %s belongs to someone else", ErrPermission, appID)
	}
	return nil
}

// member checks the actor's person is in a crew. The platform team may act
// on any crew's lessons.
func (s *Service) member(ctx context.Context, a Actor, crewID string) error {
	if crewID == "" {
		return fmt.Errorf("%w: a crew lesson names the crew", ErrInvalid)
	}
	if a.Platform && !a.agent() {
		return nil
	}
	crews, err := s.crewsOf(ctx, a.PersonID)
	if err != nil {
		return err
	}
	if !slices.Contains(crews, crewID) {
		return fmt.Errorf("%w: not a member of crew %s", ErrPermission, crewID)
	}
	return nil
}

func (s *Service) crewsOf(ctx context.Context, personID string) ([]string, error) {
	if s.Crews == nil || personID == "" {
		return nil, nil
	}
	return s.Crews.CrewsOf(ctx, personID)
}

// RecallRequest asks for the lessons that apply to a piece of work.
type RecallRequest struct {
	// Query is what the agent is about to do.
	Query      string
	AppID      string
	Repository string
	CrewIDs    []string
	Limit      int
}

// Recall returns the active lessons that apply to the actor's work: their
// own, the app's and repository's, their crews', and the organisation's,
// ranked by similarity to the query.
func (s *Service) Recall(ctx context.Context, a Actor, r RecallRequest) ([]store.Lesson, error) {
	scopes := []store.LessonScope{{Scope: store.ScopeOrganisation}}
	if a.PersonID != "" {
		scopes = append(scopes, store.LessonScope{Scope: store.ScopePerson, ID: a.PersonID})
	}
	if r.AppID != "" {
		if err := s.ownsApp(ctx, a, r.AppID); err != nil {
			return nil, err
		}
		scopes = append(scopes, store.LessonScope{Scope: store.ScopeApp, ID: r.AppID})
		if app, err := s.Store.GetApp(ctx, r.AppID); err == nil && app.RepositoryURL != "" {
			scopes = append(scopes, store.LessonScope{Scope: store.ScopeRepository, ID: NormaliseRepository(app.RepositoryURL)})
		}
	}
	if repo := NormaliseRepository(r.Repository); repo != "" {
		scopes = append(scopes, store.LessonScope{Scope: store.ScopeRepository, ID: repo})
	}
	for _, c := range r.CrewIDs {
		if err := s.member(ctx, a, c); err != nil {
			return nil, err
		}
		scopes = append(scopes, store.LessonScope{Scope: store.ScopeCrew, ID: c})
	}
	q := store.RecallQuery{Scopes: scopes, Text: r.Query, Limit: r.Limit}
	if strings.TrimSpace(r.Query) != "" {
		q.Embedding, q.EmbeddingModel = s.embed(ctx, r.Query)
	}
	return s.Store.RecallLessons(ctx, q)
}

// canRead reports whether the actor may see a lesson. Every lesson is
// visible to the people it applies to, and to auditors.
func (s *Service) canRead(ctx context.Context, a Actor, l store.Lesson) bool {
	if a.Platform || a.Auditor || l.Scope == store.ScopeOrganisation {
		return true
	}
	return s.canEdit(ctx, a, l) == nil
}

// canEdit reports whether the actor may change a lesson's text or retire
// it. The organisation's lessons are the platform team's; everything else
// belongs to the people it applies to.
func (s *Service) canEdit(ctx context.Context, a Actor, l store.Lesson) error {
	if a.Platform && !a.agent() {
		return nil
	}
	deny := fmt.Errorf("%w: this lesson belongs to someone else", ErrPermission)
	switch l.Scope {
	case store.ScopePerson:
		if l.ScopeID == a.PersonID {
			return nil
		}
	case store.ScopeApp:
		return s.ownsApp(ctx, a, l.ScopeID)
	case store.ScopeRepository:
		if l.CorrectedBy == a.PersonID {
			return nil
		}
		repos, err := s.ownRepositories(ctx, a.PersonID)
		if err == nil && slices.Contains(repos, l.ScopeID) {
			return nil
		}
	case store.ScopeCrew:
		return s.member(ctx, a, l.ScopeID)
	case store.ScopeOrganisation:
		return fmt.Errorf("%w: organisation-wide lessons are reviewed by the platform team", ErrPermission)
	}
	return deny
}

func (s *Service) ownApps(ctx context.Context, personID string) ([]store.App, error) {
	return s.Store.ListApps(ctx, store.AppFilter{OwnerID: personID, IncludeArchived: true}, store.Page{Size: 200})
}

func (s *Service) ownRepositories(ctx context.Context, personID string) ([]string, error) {
	apps, err := s.ownApps(ctx, personID)
	var out []string
	for _, app := range apps {
		if app.RepositoryURL != "" {
			out = append(out, NormaliseRepository(app.RepositoryURL))
		}
	}
	return out, err
}

// visibleScopes lists the scopes whose lessons the actor may list.
func (s *Service) visibleScopes(ctx context.Context, a Actor) ([]store.LessonScope, error) {
	scopes := []store.LessonScope{{Scope: store.ScopeOrganisation}, {Scope: store.ScopePerson, ID: a.PersonID}}
	apps, err := s.ownApps(ctx, a.PersonID)
	if err != nil {
		return nil, err
	}
	for _, app := range apps {
		scopes = append(scopes, store.LessonScope{Scope: store.ScopeApp, ID: app.ID})
		if app.RepositoryURL != "" {
			scopes = append(scopes, store.LessonScope{Scope: store.ScopeRepository, ID: NormaliseRepository(app.RepositoryURL)})
		}
	}
	crews, err := s.crewsOf(ctx, a.PersonID)
	if err != nil {
		return nil, err
	}
	for _, c := range crews {
		scopes = append(scopes, store.LessonScope{Scope: store.ScopeCrew, ID: c})
	}
	return scopes, nil
}

// Get reads one lesson.
func (s *Service) Get(ctx context.Context, a Actor, id string) (store.Lesson, error) {
	l, err := s.Store.GetLesson(ctx, id)
	if err != nil {
		return l, err
	}
	if !s.canRead(ctx, a, l) {
		return store.Lesson{}, store.ErrNotFound
	}
	return l, nil
}

// ListFilter narrows List.
type ListFilter struct {
	Scope    string
	ScopeID  string
	Statuses []string
}

// List lists the lessons the actor may see.
func (s *Service) List(ctx context.Context, a Actor, f ListFilter, page store.Page) ([]store.Lesson, error) {
	sf := store.LessonFilter{Scope: f.Scope, ScopeID: f.ScopeID, Statuses: f.Statuses}
	if err := s.restrict(ctx, a, &sf); err != nil {
		return nil, err
	}
	return s.Store.ListLessons(ctx, sf, page)
}

func (s *Service) restrict(ctx context.Context, a Actor, f *store.LessonFilter) error {
	if a.Platform || a.Auditor {
		f.Unrestricted = true
		return nil
	}
	scopes, err := s.visibleScopes(ctx, a)
	f.Scopes = scopes
	return err
}

// PromotionCandidates lists active lessons that recurred often enough to
// become a skill and have not been submitted yet.
func (s *Service) PromotionCandidates(ctx context.Context, a Actor, page store.Page) ([]store.Lesson, error) {
	f := store.LessonFilter{Statuses: []string{store.LessonActive}, MinRecurrence: s.PromoteThreshold(), NotPromoted: true}
	if err := s.restrict(ctx, a, &f); err != nil {
		return nil, err
	}
	return s.Store.ListLessons(ctx, f, page)
}

// Edit changes a lesson's text.
func (s *Service) Edit(ctx context.Context, a Actor, id, text string) (store.Lesson, error) {
	l, err := s.Get(ctx, a, id)
	if err != nil {
		return l, err
	}
	if err := s.canEdit(ctx, a, l); err != nil {
		return l, err
	}
	if l.Status == store.LessonRetired {
		return l, fmt.Errorf("%w: lesson %s is retired; activate it before editing", store.ErrConflict, id)
	}
	if text, err = validText(text); err != nil {
		return l, err
	}
	if text == l.Text {
		return l, nil
	}
	emb, model := s.embed(ctx, text)
	updated, err := s.Store.UpdateLessonText(ctx, id, text, emb, model)
	if err != nil {
		return l, err
	}
	s.record(ctx, a, EventUpdated, updated, "Lesson edited: "+updated.Text, map[string]any{"before": l.Text, "after": updated.Text})
	return updated, nil
}

// Activate puts a proposed or retired lesson into use. Organisation-wide
// lessons need the platform team; crew lessons a member of the crew. Agents
// cannot activate shared lessons.
func (s *Service) Activate(ctx context.Context, a Actor, id string) (store.Lesson, error) {
	l, err := s.Get(ctx, a, id)
	if err != nil {
		return l, err
	}
	if a.agent() && (l.Scope == store.ScopeCrew || l.Scope == store.ScopeOrganisation) {
		return l, fmt.Errorf("%w: a person reviews shared lessons", ErrPermission)
	}
	if err := s.canEdit(ctx, a, l); err != nil {
		return l, err
	}
	if l.MergedInto != "" {
		return l, fmt.Errorf("%w: lesson %s was merged into %s", store.ErrConflict, id, l.MergedInto)
	}
	updated, err := s.Store.SetLessonStatus(ctx, id, store.LessonActive, a.PersonID, "", store.LessonProposed, store.LessonRetired)
	if err != nil {
		return l, err
	}
	s.record(ctx, a, EventActivated, updated, "Lesson activated: "+updated.Text, map[string]any{"from": l.Status})
	if updated.Convention() {
		// A retired convention is back in use: draft the skill with it.
		s.draftConventions(ctx, a, updated.ScopeID, updated)
	}
	return updated, nil
}

// Retire takes a lesson out of use. It stays visible.
func (s *Service) Retire(ctx context.Context, a Actor, id, reason string) (store.Lesson, error) {
	l, err := s.Get(ctx, a, id)
	if err != nil {
		return l, err
	}
	if err := s.canEdit(ctx, a, l); err != nil {
		return l, err
	}
	updated, err := s.Store.SetLessonStatus(ctx, id, store.LessonRetired, a.PersonID, strings.TrimSpace(reason), store.LessonProposed, store.LessonActive)
	if err != nil {
		return l, err
	}
	s.record(ctx, a, EventRetired, updated, "Lesson retired: "+updated.Text, map[string]any{"from": l.Status, "reason": updated.RetiredReason})
	if l.Convention() && l.Status == store.LessonActive && !a.agent() {
		// The rule left the crew's conventions: draft the skill without it.
		s.draftConventions(ctx, a, l.ScopeID, updated)
	}
	return updated, nil
}

// ExportToCrew copies one of the person's own lessons into a crew, as a
// proposal the crew reviews. This is the only way a personal, app or
// repository lesson reaches a crew; the original stays where it was.
func (s *Service) ExportToCrew(ctx context.Context, a Actor, id, crewID string) (store.Lesson, error) {
	if a.agent() {
		return store.Lesson{}, fmt.Errorf("%w: only the person who owns a lesson may share it with a crew", ErrPermission)
	}
	src, err := s.Get(ctx, a, id)
	if err != nil {
		return src, err
	}
	switch src.Scope {
	case store.ScopePerson:
		// Not even the platform team shares someone's own lessons for them.
		if src.ScopeID != a.PersonID {
			return src, fmt.Errorf("%w: only %s may share their own lessons", ErrPermission, src.ScopeID)
		}
	case store.ScopeApp, store.ScopeRepository:
		if err := s.canEdit(ctx, a, src); err != nil {
			return src, err
		}
	default:
		return src, fmt.Errorf("%w: only personal, app and repository lessons are exported to a crew", ErrInvalid)
	}
	if src.Status == store.LessonRetired {
		return src, fmt.Errorf("%w: lesson %s is retired", store.ErrConflict, id)
	}
	// The exporter must be in the crew, whatever their role.
	crews, err := s.crewsOf(ctx, a.PersonID)
	if err != nil {
		return src, err
	}
	if !slices.Contains(crews, crewID) {
		return src, fmt.Errorf("%w: not a member of crew %s", ErrPermission, crewID)
	}
	if existing, err := s.Store.FindLessonByText(ctx, store.ScopeCrew, crewID, src.Text); err == nil {
		return existing, nil
	}
	emb, model := s.embed(ctx, src.Text)
	l, err := s.Store.CreateLesson(ctx, store.Lesson{Text: src.Text, Scope: store.ScopeCrew, ScopeID: crewID, Status: store.LessonProposed,
		CorrectedBy: src.CorrectedBy, AuthorID: a.ID, ExportedFrom: src.ID, Embedding: emb, EmbeddingModel: model})
	if err != nil {
		return l, err
	}
	s.record(ctx, a, EventExported, l, "Lesson shared with crew "+crewID+": "+l.Text, map[string]any{"exported_from": src.ID, "crew_id": crewID})
	return l, nil
}

// record writes an audit event for a change to a lesson.
func (s *Service) record(ctx context.Context, a Actor, typ string, l store.Lesson, summary string, detail map[string]any) {
	if s.Audit == nil {
		return
	}
	d := map[string]any{"lesson_id": l.ID, "scope": l.Scope, "scope_id": l.ScopeID, "status": l.Status}
	for k, v := range detail {
		d[k] = v
	}
	e := store.AuditEvent{Type: typ, ActorID: a.ID, SessionID: a.SessionID, Summary: summary, Detail: d, Surface: a.Surface}
	if a.ID != a.PersonID {
		e.OnBehalfOfID = a.PersonID
	}
	if l.Scope == store.ScopeApp {
		e.AppID = l.ScopeID
	}
	s.Audit.Record(ctx, e)
}
