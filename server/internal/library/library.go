// Package library is the Library (requirement 29, ADR 0012): one registry of
// definitions — agents, skills, MCP servers, workflows and app views — with
// one lifecycle and one review gate. Every version is an immutable OCI
// artifact pinned by digest; publishing is a library_publish approval decided
// through the approval service; installing opens a merge request into a
// crew's GitOps path and never touches the cluster.
//
// It is not internal/registry, which is the app catalogue.
package library

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/thehaymaker/kagent-porcelain/server/internal/approval"
	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/policy"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// Errors the API layer maps to status codes.
var (
	ErrInvalid    = errors.New("invalid")
	ErrPermission = errors.New("permission denied")
	// ErrNotAllowed is a lifecycle transition the version's status forbids.
	ErrNotAllowed = errors.New("not allowed")
	ErrNotFound   = store.ErrNotFound
)

// Audit event types.
const (
	EntryCreated     = "library.entry_created"
	VersionCreated   = "library.version_created"
	VersionSubmitted = "library.version_submitted"
	VersionPublished = "library.version_published"
	VersionReturned  = "library.version_returned"
	VersionDeprecate = "library.version_deprecated"
	VersionRetired   = "library.version_retired"
	InstallRequested = "library.install_requested"
	InstallFailed    = "library.install_failed"
)

// transitions is the one lifecycle every kind shares. in_review moves on only
// through its approval: to published when approved, back to draft otherwise.
var transitions = map[string][]string{
	store.LibraryDraft:      {store.LibraryInReview, store.LibraryRetired},
	store.LibraryInReview:   {store.LibraryPublished, store.LibraryDraft},
	store.LibraryPublished:  {store.LibraryDeprecated, store.LibraryRetired},
	store.LibraryDeprecated: {store.LibraryRetired},
}

// CanTransition reports whether the lifecycle allows from → to.
func CanTransition(from, to string) bool { return slices.Contains(transitions[from], to) }

// ApprovalOpener opens publish approvals. approval.Service implements it.
type ApprovalOpener interface {
	RequestLibraryPublish(ctx context.Context, c identity.Caller, r approval.LibraryPublishRequest) (store.Approval, error)
}

// Crews is what the Library needs to know about crews, which another part
// of Workbench owns.
type Crews interface {
	Crew(ctx context.Context, id string) (Crew, error)
	// IsMember reports whether a person belongs to a crew.
	IsMember(ctx context.Context, crewID, personID string) bool
}

// Service is the Library.
type Service struct {
	Store     *store.Store
	Approvals ApprovalOpener
	// IsPlatform reports whether directory groups make someone a platform
	// engineer (authz's platform role).
	IsPlatform func(groups []string) bool
	Pusher     OCIPusher
	// Repository is the OCI repository prefix versions are pushed under,
	// e.g. europe-docker.pkg.dev/acme-platform/workbench-library.
	Repository string
	GitOps     GitOps
	Crews      Crews
	Audit      audit.Recorder
	// PlatformGroups review organisation-scope publishes.
	PlatformGroups []string
	// ReviewerGroups review personal and crew publishes; empty means the
	// platform groups.
	ReviewerGroups []string
	Rules          ManifestRules
	// Published are told about each version once it is published, after
	// it is recorded (the bot library follows new versions with them).
	Published []func(ctx context.Context, e store.LibraryEntry, v store.LibraryVersion)
	// ForbiddenTool reports whether no bot may hold a tool (bot.Forbidden).
	// A workflow that calls one is refused. Nil forbids nothing.
	ForbiddenTool func(tool string) bool
	Log           *slog.Logger
	now           func() time.Time
}

func (s *Service) log() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.Default()
}

func (s *Service) platform(c identity.Caller) bool {
	return s.IsPlatform != nil && s.IsPlatform(c.Groups)
}

// Entry is an entry with its versions as one caller may see them.
type Entry struct {
	store.LibraryEntry
	Versions []store.LibraryVersion
	// Latest is the most recently published version, if any.
	Latest *store.LibraryVersion
	// Checks and Secrets are an MCP server's tool checks and the secrets
	// it needs, by version ID; only from GetEntry.
	Checks  map[string][]store.LibraryToolCheck
	Secrets map[string][]ConnectorSecret
}

// mayView: organisation entries are for everyone; personal ones for their
// owner; crew ones for the crew. Platform engineers see everything.
func (s *Service) mayView(ctx context.Context, c identity.Caller, e store.LibraryEntry) bool {
	switch {
	case s.platform(c), Scope(e.Scope) == ScopeOrganisation:
		return true
	case Scope(e.Scope) == ScopePersonal:
		return e.ScopeID == c.ID
	default:
		return s.Crews.IsMember(ctx, e.ScopeID, c.ID)
	}
}

// mayEdit: the owner, or a platform engineer.
func (s *Service) mayEdit(c identity.Caller, e store.LibraryEntry) bool {
	return c.ID == e.OwnerID || s.platform(c)
}

// EntryInput creates an entry.
type EntryInput struct {
	Kind        Kind
	Name        string
	Description string
	Scope       Scope
	// ScopeID is the crew for crew scope; personal entries belong to their
	// creator and organisation entries to nobody in particular.
	ScopeID string
}

func (s *Service) checkScope(ctx context.Context, c identity.Caller, scope Scope, scopeID string) (string, error) {
	switch scope {
	case ScopePersonal:
		if scopeID != "" && scopeID != c.ID {
			return "", fmt.Errorf("%w: a personal entry belongs to its creator", ErrPermission)
		}
		return c.ID, nil
	case ScopeCrew:
		if scopeID == "" {
			return "", fmt.Errorf("%w: name the crew", ErrInvalid)
		}
		if !s.platform(c) && !s.Crews.IsMember(ctx, scopeID, c.ID) {
			return "", fmt.Errorf("%w: only the crew's members can add to its library", ErrPermission)
		}
		return scopeID, nil
	case ScopeOrganisation:
		// Anyone may draft for the organisation; publishing needs the
		// platform group's review.
		return "", nil
	}
	return "", fmt.Errorf("%w: scope must be personal, crew or organisation", ErrInvalid)
}

// CreateEntry adds a named entry, with no versions yet.
func (s *Service) CreateEntry(ctx context.Context, c identity.Caller, in EntryInput) (store.LibraryEntry, error) {
	return s.createEntry(ctx, c, c, in, c.ID, "")
}

// createEntry adds an entry that c creates for owner; the scope rules are
// the owner's.
func (s *Service) createEntry(ctx context.Context, c, owner identity.Caller, in EntryInput, authorID, lessonID string) (store.LibraryEntry, error) {
	ownerID := owner.ID
	if !in.Kind.Valid() {
		return store.LibraryEntry{}, fmt.Errorf("%w: kind must be one of agent, skill, mcp_server, workflow, app_view", ErrInvalid)
	}
	if !isDNSName(in.Name) {
		return store.LibraryEntry{}, fmt.Errorf("%w: names are 1-63 lowercase letters, digits and dashes", ErrInvalid)
	}
	if len(in.Description) > 2000 {
		return store.LibraryEntry{}, fmt.Errorf("%w: description is too long", ErrInvalid)
	}
	scopeID, err := s.checkScope(ctx, owner, in.Scope, in.ScopeID)
	if err != nil {
		return store.LibraryEntry{}, err
	}
	e, err := s.Store.CreateLibraryEntry(ctx, store.LibraryEntry{Kind: string(in.Kind), Name: in.Name, Description: in.Description,
		Scope: string(in.Scope), ScopeID: scopeID, OwnerID: ownerID, AuthorID: authorID, PromotedFromLessonID: lessonID})
	if errors.Is(err, store.ErrConflict) {
		return e, fmt.Errorf("%w: a %s called %s already exists in that scope", store.ErrConflict, in.Kind, in.Name)
	}
	if err != nil {
		return e, err
	}
	s.Audit.Record(ctx, store.AuditEvent{Type: EntryCreated, ActorID: c.ID, OnBehalfOfID: onBehalf(c.ID, ownerID), Surface: c.Surface,
		Summary: fmt.Sprintf("Added %s %s to the Library (%s scope)", e.Kind, e.Name, e.Scope),
		Detail:  map[string]any{"entryId": e.ID, "kind": e.Kind, "scope": e.Scope, "scopeId": e.ScopeID, "promotedFromLessonId": lessonID}})
	return e, nil
}

func onBehalf(actor, owner string) string {
	if actor == owner {
		return ""
	}
	return owner
}

// GetEntry returns an entry with all its versions.
func (s *Service) GetEntry(ctx context.Context, c identity.Caller, id string) (Entry, error) {
	e, err := s.Store.GetLibraryEntry(ctx, id)
	if err != nil {
		return Entry{}, err
	}
	if !s.mayView(ctx, c, e) {
		return Entry{}, ErrNotFound
	}
	versions, err := s.Store.ListLibraryVersions(ctx, id)
	if err != nil {
		return Entry{}, err
	}
	out := Entry{LibraryEntry: e, Versions: versions}
	for i, v := range versions {
		if v.Status == store.LibraryPublished && (out.Latest == nil || v.PublishedAt.After(*out.Latest.PublishedAt)) {
			out.Latest = &versions[i]
		}
	}
	if err := s.connectorDetail(ctx, &out); err != nil {
		return Entry{}, err
	}
	return out, nil
}

// ListFilter narrows ListEntries.
type ListFilter struct {
	Kind          Kind
	Scope         Scope
	ScopeID       string
	Query         string
	PublishedOnly bool
}

// ListEntries lists and searches the entries a caller may see, each with its
// latest published version.
func (s *Service) ListEntries(ctx context.Context, c identity.Caller, f ListFilter, page store.Page) ([]Entry, error) {
	sf := store.LibraryFilter{Kind: string(f.Kind), Scope: string(f.Scope), ScopeID: f.ScopeID, Query: strings.TrimSpace(f.Query),
		PublishedOnly: f.PublishedOnly}
	if !s.platform(c) {
		sf.ViewerID = c.ID
	}
	list, err := s.Store.ListLibraryEntries(ctx, sf, page)
	if err != nil {
		return nil, err
	}
	var ids []string
	var out []Entry
	for _, e := range list {
		if Scope(e.Scope) == ScopeCrew && !s.mayView(ctx, c, e) {
			continue
		}
		out = append(out, Entry{LibraryEntry: e})
		ids = append(ids, e.ID)
	}
	latest, err := s.Store.LatestPublishedVersions(ctx, ids)
	if err != nil {
		return nil, err
	}
	for i := range out {
		if v, ok := latest[out[i].ID]; ok {
			out[i].Latest = &v
		}
	}
	return out, nil
}

// VersionInput is a new draft version.
type VersionInput struct {
	Semver   string
	Manifest json.RawMessage
	Files    map[string]string
}

// CreateVersion adds a draft version to an entry. Drafts are validated now,
// so review is about content, not syntax.
func (s *Service) CreateVersion(ctx context.Context, c identity.Caller, entryID string, in VersionInput) (store.LibraryVersion, error) {
	e, err := s.Store.GetLibraryEntry(ctx, entryID)
	if err != nil {
		return store.LibraryVersion{}, err
	}
	if !s.mayView(ctx, c, e) {
		return store.LibraryVersion{}, ErrNotFound
	}
	if !s.mayEdit(c, e) {
		return store.LibraryVersion{}, fmt.Errorf("%w: only the entry's owner can add versions", ErrPermission)
	}
	return s.createVersion(ctx, c, e, c.ID, in)
}

func (s *Service) createVersion(ctx context.Context, c identity.Caller, e store.LibraryEntry, authorID string, in VersionInput) (store.LibraryVersion, error) {
	if !semverRE.MatchString(in.Semver) {
		return store.LibraryVersion{}, fmt.Errorf("%w: version must be semantic (1.2.3)", ErrInvalid)
	}
	manifest, err := ValidateManifest(Kind(e.Kind), e.Name, in.Manifest, in.Files, s.Rules)
	if err != nil {
		return store.LibraryVersion{}, err
	}
	v, err := s.Store.CreateLibraryVersion(ctx, store.LibraryVersion{EntryID: e.ID, Semver: in.Semver, Manifest: manifest,
		Files: in.Files, AuthorID: authorID})
	if errors.Is(err, store.ErrConflict) {
		return v, fmt.Errorf("%w: %s %s already has version %s; versions never change, so use a new one", store.ErrConflict, e.Kind, e.Name, in.Semver)
	}
	if err != nil {
		return v, err
	}
	s.Audit.Record(ctx, store.AuditEvent{Type: VersionCreated, ActorID: c.ID, OnBehalfOfID: onBehalf(c.ID, authorID), Surface: c.Surface,
		Summary: fmt.Sprintf("Drafted %s %s %s", e.Kind, e.Name, v.Semver), Detail: map[string]any{"entryId": e.ID, "versionId": v.ID}})
	return v, nil
}

// Draft is a version drafted by Workbench itself, such as a skill the
// lessons loop wrote from a recurring lesson (requirement 37).
type Draft struct {
	Kind        Kind
	Name        string
	Description string
	Scope       Scope
	ScopeID     string
	// OwnerID is the person who will review and submit it.
	OwnerID string
	// AuthorID is who wrote it, e.g. "lessons" or the lesson's author.
	AuthorID string
	LessonID string
	Semver   string
	Manifest json.RawMessage
	Files    map[string]string
}

// Submitter is what the lessons loop depends on: drafting a skill into the
// Library. A draft is never published on its own (skills that publish
// themselves stay out, per the addendum); its owner submits it for review.
type Submitter interface {
	Submit(ctx context.Context, d Draft) (store.LibraryVersion, error)
}

var _ Submitter = (*Service)(nil)

// Submit adds a draft version, creating its entry if needed. It acts as the
// system on the owner's behalf.
func (s *Service) Submit(ctx context.Context, d Draft) (store.LibraryVersion, error) {
	if d.Kind == "" {
		d.Kind = KindSkill
	}
	if d.OwnerID == "" {
		return store.LibraryVersion{}, fmt.Errorf("%w: a draft needs an owner to review and submit it", ErrInvalid)
	}
	if d.AuthorID == "" {
		d.AuthorID = d.OwnerID
	}
	if d.Semver == "" {
		d.Semver = "0.1.0"
	}
	system := identity.Caller{ID: "system:library", Surface: "system"}
	if d.Scope == ScopeCrew && !s.Crews.IsMember(ctx, d.ScopeID, d.OwnerID) {
		return store.LibraryVersion{}, fmt.Errorf("%w: the owner is not in crew %s", ErrPermission, d.ScopeID)
	}
	scopeID := d.ScopeID
	if d.Scope == ScopePersonal {
		scopeID = d.OwnerID
	}
	e, err := s.Store.FindLibraryEntry(ctx, string(d.Kind), string(d.Scope), scopeID, d.Name)
	if errors.Is(err, store.ErrNotFound) {
		// The system creates it, under the owner's scope rules.
		in := EntryInput{Kind: d.Kind, Name: d.Name, Description: d.Description, Scope: d.Scope, ScopeID: scopeID}
		e, err = s.createEntry(ctx, system, identity.Caller{ID: d.OwnerID}, in, d.AuthorID, d.LessonID)
	}
	if err != nil {
		return store.LibraryVersion{}, err
	}
	return s.createVersion(ctx, system, e, d.AuthorID, VersionInput{Semver: d.Semver, Manifest: d.Manifest, Files: d.Files})
}

// reviewers chooses who reviews a publish: the platform group for the
// organisation (an open question the addendum settled that way), the
// configured reviewers otherwise.
func (s *Service) reviewers(scope Scope) []string {
	if scope == ScopeOrganisation || len(s.ReviewerGroups) == 0 {
		return s.PlatformGroups
	}
	return s.ReviewerGroups
}

// repository is where an entry's versions are pushed. Entry IDs keep
// same-named entries in different scopes apart; the name is in annotations.
func (s *Service) repository(e store.LibraryEntry) string {
	return strings.TrimSuffix(s.Repository, "/") + "/" + strings.ReplaceAll(e.Kind, "_", "-") + "/" + e.ID
}

// tagFor makes a semver a valid OCI tag ('+' is not allowed in tags).
func tagFor(semver string) string { return strings.ReplaceAll(semver, "+", "_") }

// artifactFiles lays a version out in its OCI layer. Every kind carries its
// manifest; a skill is also an Agent Plugins package.
func artifactFiles(e store.LibraryEntry, v store.LibraryVersion) (map[string]string, error) {
	files := map[string]string{}
	meta, err := json.MarshalIndent(map[string]any{"kind": e.Kind, "name": e.Name, "version": v.Semver,
		"scope": e.Scope, "manifest": v.Manifest}, "", "  ")
	if err != nil {
		return nil, err
	}
	files[ManifestFile] = string(meta) + "\n"
	if Kind(e.Kind) == KindSkill {
		var m SkillManifest
		_ = json.Unmarshal(v.Manifest, &m)
		plugin, err := json.MarshalIndent(map[string]any{
			"$schema": "https://agent-plugins.org/schemas/1.0.0/plugin.schema.json",
			"name":    e.Name, "version": v.Semver, "description": m.Description,
		}, "", "  ")
		if err != nil {
			return nil, err
		}
		files["plugin.json"] = string(plugin) + "\n"
		for p, c := range v.Files {
			files["skills/"+e.Name+"/"+p] = c
		}
		return files, nil
	}
	for p, c := range v.Files {
		if p == ManifestFile {
			return nil, fmt.Errorf("%w: %s is reserved", ErrInvalid, ManifestFile)
		}
		files[p] = c
	}
	return files, nil
}

// artifactAnnotations are the annotations a version's artifact is built
// with. Its digest depends on them, so PinnedSkill rebuilds with the same.
func artifactAnnotations(e store.LibraryEntry, v store.LibraryVersion) map[string]string {
	return map[string]string{
		"org.opencontainers.image.title":   e.Name,
		"org.opencontainers.image.version": v.Semver,
		"org.opencontainers.image.authors": v.AuthorID,
		"dev.workbench.library.kind":       e.Kind,
		"dev.workbench.library.entry":      e.ID,
		"dev.workbench.library.scope":      e.Scope,
	}
}

// SubmitForReview freezes a draft: it is pushed as an OCI artifact, and a
// library_publish approval for exactly that digest is opened. The version
// is published when, and only if, the approval is decided approved.
func (s *Service) SubmitForReview(ctx context.Context, c identity.Caller, versionID, note string) (store.LibraryVersion, store.Approval, error) {
	v, err := s.Store.GetLibraryVersion(ctx, versionID)
	if err != nil {
		return v, store.Approval{}, err
	}
	e, err := s.Store.GetLibraryEntry(ctx, v.EntryID)
	if err != nil {
		return v, store.Approval{}, err
	}
	if !s.mayView(ctx, c, e) {
		return v, store.Approval{}, ErrNotFound
	}
	if c.ID != e.OwnerID && c.ID != v.AuthorID {
		return v, store.Approval{}, fmt.Errorf("%w: only the entry's owner or the version's author can submit it", ErrPermission)
	}
	if !CanTransition(v.Status, store.LibraryInReview) {
		return v, store.Approval{}, fmt.Errorf("%w: a %s version cannot be submitted for review", ErrNotAllowed, v.Status)
	}
	files, err := artifactFiles(e, v)
	if err != nil {
		return v, store.Approval{}, err
	}
	art, err := BuildArtifact(files, artifactAnnotations(e, v))
	if err != nil {
		return v, store.Approval{}, err
	}
	repo := s.repository(e)
	digest, err := s.Pusher.Push(ctx, repo, tagFor(v.Semver), art)
	if err != nil {
		return v, store.Approval{}, fmt.Errorf("push %s %s: %w", e.Name, v.Semver, err)
	}
	ref := repo + "@" + digest
	a, err := s.Approvals.RequestLibraryPublish(ctx, c, approval.LibraryPublishRequest{VersionID: v.ID, EntryID: e.ID, Kind: e.Kind,
		Name: e.Name, Scope: e.Scope, ScopeID: e.ScopeID, Semver: v.Semver, OCIRef: ref, ApproverGroups: s.reviewers(Scope(e.Scope)), Note: note})
	if err != nil {
		return v, a, err
	}
	empty := ""
	v, err = s.Store.TransitionLibraryVersion(ctx, store.LibraryTransition{ID: v.ID, From: []string{store.LibraryDraft},
		To: store.LibraryInReview, OCIRef: ref, Digest: digest, ApprovalID: a.ID, SubmittedByID: c.ID, ReviewNote: &empty})
	if err != nil {
		return v, a, err
	}
	s.Audit.Record(ctx, store.AuditEvent{Type: VersionSubmitted, ActorID: c.ID, OnBehalfOfID: onBehalf(c.ID, v.AuthorID), ApprovalID: a.ID,
		Surface: c.Surface, Summary: fmt.Sprintf("Submitted %s %s %s for review", e.Kind, e.Name, v.Semver),
		Detail: map[string]any{"entryId": e.ID, "versionId": v.ID, "ociRef": ref, "reviewers": a.ApproverGroups}})
	return v, a, nil
}

// ApprovalDecided applies a decided library_publish approval: approved
// publishes the version, anything else returns it to draft. It is safe to
// call more than once and for any approval; the approval service calls it
// after each decision and Reconcile catches up on any it missed.
func (s *Service) ApprovalDecided(ctx context.Context, a store.Approval) {
	if a.Kind != policy.LibraryPublish || a.State == store.ApprovalPending {
		return
	}
	if err := s.apply(ctx, a); err != nil && !errors.Is(err, store.ErrNotFound) {
		s.log().ErrorContext(ctx, "apply library publish decision", "approval", a.ID, "error", err)
	}
}

func (s *Service) apply(ctx context.Context, a store.Approval) error {
	v, err := s.Store.GetLibraryVersionByApproval(ctx, a.ID)
	if err != nil {
		return err
	}
	if v.Status != store.LibraryInReview {
		return nil
	}
	e, err := s.Store.GetLibraryEntry(ctx, v.EntryID)
	if err != nil {
		return err
	}
	what := fmt.Sprintf("%s %s %s", e.Kind, e.Name, v.Semver)
	if a.State == store.ApprovalApproved {
		// Separation of duties, checked here as well as in routing and the
		// database: neither the submitter nor the author publishes their own.
		if a.DecidedByID == "" || a.DecidedByID == v.SubmittedByID || a.DecidedByID == v.AuthorID || a.DecidedByID == a.RequesterID {
			note := "Approved by its own author or submitter, which does not count; submit it again for someone else to review."
			if _, err := s.Store.TransitionLibraryVersion(ctx, store.LibraryTransition{ID: v.ID, From: []string{store.LibraryInReview},
				To: store.LibraryDraft, ReviewNote: &note}); err != nil {
				return err
			}
			s.Audit.Record(ctx, store.AuditEvent{Type: VersionReturned, ActorID: a.DecidedByID, ApprovalID: a.ID,
				Summary: "Refused to publish " + what + ": " + lowerFirst(note), Detail: map[string]any{"entryId": e.ID, "versionId": v.ID}})
			return nil
		}
		published, err := s.Store.TransitionLibraryVersion(ctx, store.LibraryTransition{ID: v.ID, From: []string{store.LibraryInReview},
			To: store.LibraryPublished, PublishedByID: a.DecidedByID})
		if err != nil {
			return err
		}
		s.Audit.Record(ctx, store.AuditEvent{Type: VersionPublished, ActorID: a.DecidedByID, OnBehalfOfID: v.SubmittedByID, ApprovalID: a.ID,
			Summary: "Published " + what, Detail: map[string]any{"entryId": e.ID, "versionId": v.ID, "ociRef": v.OCIRef}})
		for _, f := range s.Published {
			f(ctx, e, published)
		}
		return nil
	}
	note := a.Reason
	if a.State == store.ApprovalSuperseded {
		note = "The review was withdrawn."
	}
	if _, err := s.Store.TransitionLibraryVersion(ctx, store.LibraryTransition{ID: v.ID, From: []string{store.LibraryInReview},
		To: store.LibraryDraft, ReviewNote: &note}); err != nil {
		return err
	}
	s.Audit.Record(ctx, store.AuditEvent{Type: VersionReturned, ActorID: a.DecidedByID, OnBehalfOfID: v.SubmittedByID, ApprovalID: a.ID,
		Summary: "Returned " + what + " to draft", Detail: map[string]any{"entryId": e.ID, "versionId": v.ID, "reason": note}})
	return nil
}

// Reconcile applies every decided approval whose version is still in
// review. It makes publishing survive a crash between a decision and its
// effect.
func (s *Service) Reconcile(ctx context.Context) error {
	list, err := s.Store.ListLibraryVersionsInReview(ctx, 100)
	if err != nil {
		return err
	}
	for _, v := range list {
		a, err := s.Store.GetApproval(ctx, v.ApprovalID)
		if err != nil {
			s.log().WarnContext(ctx, "library version's approval", "version", v.ID, "approval", v.ApprovalID, "error", err)
			continue
		}
		s.ApprovalDecided(ctx, a)
	}
	return nil
}

// Reconciler runs Reconcile on the leader.
type Reconciler struct {
	Service  *Service
	Interval time.Duration
}

// Start implements controller-runtime's Runnable.
func (r Reconciler) Start(ctx context.Context) error {
	interval := r.Interval
	if interval <= 0 {
		interval = 30 * time.Second
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
		if err := r.Service.Reconcile(ctx); err != nil {
			r.Service.log().ErrorContext(ctx, "reconcile library reviews", "error", err)
		}
	}
}

// NeedLeaderElection keeps one reconciler across replicas.
func (Reconciler) NeedLeaderElection() bool { return true }

// Deprecate marks a published version as not for new installs.
func (s *Service) Deprecate(ctx context.Context, c identity.Caller, versionID, note string) (store.LibraryVersion, error) {
	return s.retireOrDeprecate(ctx, c, versionID, store.LibraryDeprecated, note)
}

// Retire ends a version: it can no longer be installed.
func (s *Service) Retire(ctx context.Context, c identity.Caller, versionID, note string) (store.LibraryVersion, error) {
	return s.retireOrDeprecate(ctx, c, versionID, store.LibraryRetired, note)
}

func (s *Service) retireOrDeprecate(ctx context.Context, c identity.Caller, versionID, to, note string) (store.LibraryVersion, error) {
	v, err := s.Store.GetLibraryVersion(ctx, versionID)
	if err != nil {
		return v, err
	}
	e, err := s.Store.GetLibraryEntry(ctx, v.EntryID)
	if err != nil {
		return v, err
	}
	if !s.mayView(ctx, c, e) {
		return v, ErrNotFound
	}
	if !s.mayEdit(c, e) {
		return v, fmt.Errorf("%w: only the entry's owner or a platform engineer can do that", ErrPermission)
	}
	if !CanTransition(v.Status, to) {
		return v, fmt.Errorf("%w: a %s version cannot become %s", ErrNotAllowed, v.Status, to)
	}
	var from []string
	for st, next := range transitions {
		if slices.Contains(next, to) && st != store.LibraryInReview {
			from = append(from, st)
		}
	}
	notePtr := &note
	if note == "" {
		notePtr = nil
	}
	v, err = s.Store.TransitionLibraryVersion(ctx, store.LibraryTransition{ID: v.ID, From: from, To: to, ReviewNote: notePtr})
	if err != nil {
		return v, err
	}
	typ, verb := VersionDeprecate, "Deprecated"
	if to == store.LibraryRetired {
		typ, verb = VersionRetired, "Retired"
	}
	s.Audit.Record(ctx, store.AuditEvent{Type: typ, ActorID: c.ID, Surface: c.Surface,
		Summary: fmt.Sprintf("%s %s %s %s", verb, e.Kind, e.Name, v.Semver), Detail: map[string]any{"entryId": e.ID, "versionId": v.ID, "note": note}})
	return v, nil
}

// InstallInput installs a version into a crew.
type InstallInput struct {
	VersionID string
	CrewID    string
	// Target is what the install attaches to: for a skill, the
	// AgentTemplate in the crew's namespace that gains it.
	Target string
}

// Install opens a merge request that adds a published version to a crew's
// GitOps path. The crew's own review merges it; nothing is applied here.
func (s *Service) Install(ctx context.Context, c identity.Caller, in InstallInput) (store.LibraryInstall, error) {
	v, err := s.Store.GetLibraryVersion(ctx, in.VersionID)
	if err != nil {
		return store.LibraryInstall{}, err
	}
	e, err := s.Store.GetLibraryEntry(ctx, v.EntryID)
	if err != nil {
		return store.LibraryInstall{}, err
	}
	if !s.mayView(ctx, c, e) {
		return store.LibraryInstall{}, ErrNotFound
	}
	if Kind(e.Kind) == KindBot {
		return store.LibraryInstall{}, fmt.Errorf("%w: a library bot is not installed; use or copy it into a crew instead", ErrNotAllowed)
	}
	if v.Status != store.LibraryPublished {
		return store.LibraryInstall{}, fmt.Errorf("%w: only published versions can be installed; this one is %s", ErrNotAllowed, v.Status)
	}
	if in.CrewID == "" {
		return store.LibraryInstall{}, fmt.Errorf("%w: name the crew to install into", ErrInvalid)
	}
	if !s.platform(c) && !s.Crews.IsMember(ctx, in.CrewID, c.ID) {
		return store.LibraryInstall{}, fmt.Errorf("%w: only the crew's members can install into it", ErrPermission)
	}
	switch Scope(e.Scope) {
	case ScopeCrew:
		if e.ScopeID != in.CrewID {
			return store.LibraryInstall{}, fmt.Errorf("%w: this entry belongs to another crew; publish it to the organisation to share it", ErrPermission)
		}
	case ScopePersonal:
		if e.ScopeID != c.ID {
			return store.LibraryInstall{}, ErrNotFound
		}
	}
	crew, err := s.Crews.Crew(ctx, in.CrewID)
	if err != nil {
		return store.LibraryInstall{}, err
	}
	if Kind(e.Kind) == KindWorkflow {
		// A graph workflow names the crew's own bots and tools, so it is
		// checked against this crew before anything is opened.
		check, err := s.checkWorkflow(ctx, crew.ID, v.Manifest)
		if err != nil {
			return store.LibraryInstall{}, err
		}
		if !check.Valid() {
			return store.LibraryInstall{}, fmt.Errorf("%w: this workflow cannot run in crew %s: %s", ErrNotAllowed, crew.ID, check.FirstError())
		}
	}
	files, err := Render(e, v, crew, in.Target)
	if err != nil {
		return store.LibraryInstall{}, err
	}
	inst := store.LibraryInstall{VersionID: v.ID, EntryID: e.ID, CrewID: crew.ID, Namespace: crew.Namespace, Target: in.Target,
		RequestedByID: c.ID, Status: store.InstallOpened}
	inst.Branch = fmt.Sprintf("library/%s-%s-%s", e.Name, tagFor(v.Semver), strings.TrimPrefix(store.NewID("x"), "x_")[:8])
	title := fmt.Sprintf("Install %s %s %s into crew %s", strings.ReplaceAll(e.Kind, "_", " "), e.Name, v.Semver, crew.ID)
	desc := installDescription(e, v, crew, c, files)
	inst.MergeRequestURL, err = s.openMR(ctx, inst.Branch, title, desc, files)
	if err != nil {
		inst.Status, inst.Error, inst.MergeRequestURL = store.InstallFailed, err.Error(), ""
		if _, serr := s.Store.CreateLibraryInstall(ctx, inst); serr != nil {
			s.log().ErrorContext(ctx, "record failed install", "error", serr)
		}
		s.Audit.Record(ctx, store.AuditEvent{Type: InstallFailed, ActorID: c.ID, Surface: c.Surface, Summary: "Could not open a merge request to " + lowerFirst(title),
			Detail: map[string]any{"entryId": e.ID, "versionId": v.ID, "crewId": crew.ID, "error": err.Error()}})
		return inst, fmt.Errorf("open merge request: %w", err)
	}
	inst, err = s.Store.CreateLibraryInstall(ctx, inst)
	if err != nil {
		return inst, err
	}
	s.Audit.Record(ctx, store.AuditEvent{Type: InstallRequested, ActorID: c.ID, Surface: c.Surface, Summary: "Opened a merge request to " + lowerFirst(title),
		Detail: map[string]any{"entryId": e.ID, "versionId": v.ID, "installId": inst.ID, "crewId": crew.ID, "mergeRequestUrl": inst.MergeRequestURL, "ociRef": v.OCIRef}})
	return inst, nil
}

func (s *Service) openMR(ctx context.Context, branch, title, desc string, files map[string]string) (string, error) {
	if err := s.GitOps.CreateBranch(ctx, branch); err != nil {
		return "", err
	}
	if err := s.GitOps.Commit(ctx, branch, title, files); err != nil {
		return "", err
	}
	return s.GitOps.OpenMergeRequest(ctx, branch, title, desc)
}

func installDescription(e store.LibraryEntry, v store.LibraryVersion, crew Crew, c identity.Caller, files map[string]string) string {
	paths := make([]string, 0, len(files))
	for p := range files {
		paths = append(paths, "- `"+p+"`")
	}
	slices.Sort(paths)
	dir := InstallDir(crew, Kind(e.Kind), e.Name)
	return fmt.Sprintf(`Requested in Workbench by %s.

**%s** %s, %s scope, from the Library.
Artifact: `+"`%s`"+`

%s

Files:
%s

Kubernetes objects are in a kustomize Component: include `+"`%s`"+` under `+"`components:`"+` in the crew's kustomization if it is not already. Workbench records (bots, routing rules, app views, policy entries) are read from Git by Workbench.

Workbench never applies these itself: merging this merge request is the review.`,
		firstNonEmpty(c.Email, c.ID), e.Name, v.Semver, e.Scope, v.OCIRef, e.Description, strings.Join(paths, "\n"), dir)
}

// ListInstalls lists installs into a crew or of an entry.
func (s *Service) ListInstalls(ctx context.Context, c identity.Caller, f store.InstallFilter, page store.Page) ([]store.LibraryInstall, error) {
	if f.CrewID != "" && !s.platform(c) && !s.Crews.IsMember(ctx, f.CrewID, c.ID) {
		return nil, fmt.Errorf("%w: only the crew's members can see its installs", ErrPermission)
	}
	if f.EntryID != "" {
		e, err := s.Store.GetLibraryEntry(ctx, f.EntryID)
		if err != nil {
			return nil, err
		}
		if !s.mayView(ctx, c, e) {
			return nil, ErrNotFound
		}
	}
	if f.CrewID == "" && f.EntryID == "" && !s.platform(c) {
		return nil, fmt.Errorf("%w: name a crew or an entry", ErrInvalid)
	}
	return s.Store.ListLibraryInstalls(ctx, f, page)
}

func lowerFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToLower(s[:1]) + s[1:]
}

func firstNonEmpty(v ...string) string {
	for _, s := range v {
		if s != "" {
			return s
		}
	}
	return ""
}
