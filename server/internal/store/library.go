package store

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// Library version statuses (ADR 0012).
const (
	LibraryDraft      = "draft"
	LibraryInReview   = "in_review"
	LibraryPublished  = "published"
	LibraryDeprecated = "deprecated"
	LibraryRetired    = "retired"
)

// Library install statuses.
const (
	InstallOpened = "opened"
	InstallMerged = "merged"
	InstallClosed = "closed"
	InstallFailed = "failed"
)

// LibraryEntry is one named definition in the Library.
type LibraryEntry struct {
	ID                   string
	Kind                 string
	Name                 string
	Description          string
	Scope                string
	ScopeID              string
	OwnerID              string
	AuthorID             string
	PromotedFromLessonID string
	CreatedAt            time.Time
	UpdatedAt            time.Time
}

// LibraryVersion is one immutable version of an entry.
type LibraryVersion struct {
	ID            string
	EntryID       string
	Semver        string
	OCIRef        string
	Digest        string
	Manifest      json.RawMessage
	Files         map[string]string
	Status        string
	ApprovalID    string
	AuthorID      string
	SubmittedByID string
	PublishedByID string
	ReviewNote    string
	CreatedAt     time.Time
	UpdatedAt     time.Time
	SubmittedAt   *time.Time
	PublishedAt   *time.Time
	DeprecatedAt  *time.Time
	RetiredAt     *time.Time
}

// LibraryInstall is a request to put a version into a crew.
type LibraryInstall struct {
	ID              string
	VersionID       string
	EntryID         string
	CrewID          string
	Namespace       string
	Target          string
	RequestedByID   string
	Branch          string
	MergeRequestURL string
	Status          string
	Error           string
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

const libraryEntryColumns = `id, kind, name, description, scope, scope_id, owner_id, author_id, promoted_from_lesson_id, created_at, updated_at`

func scanLibraryEntry(row pgx.Row) (LibraryEntry, error) {
	var e LibraryEntry
	err := row.Scan(&e.ID, &e.Kind, &e.Name, &e.Description, &e.Scope, &e.ScopeID, &e.OwnerID, &e.AuthorID,
		&e.PromotedFromLessonID, &e.CreatedAt, &e.UpdatedAt)
	return e, mapErr(err)
}

// CreateLibraryEntry adds an entry. A name is unique per kind and scope.
func (s *Store) CreateLibraryEntry(ctx context.Context, e LibraryEntry) (LibraryEntry, error) {
	if e.ID == "" {
		e.ID = NewID("lib")
	}
	return scanLibraryEntry(s.pool.QueryRow(ctx, `
		INSERT INTO library_entry (id, kind, name, description, scope, scope_id, owner_id, author_id, promoted_from_lesson_id)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9) RETURNING `+libraryEntryColumns,
		e.ID, e.Kind, e.Name, e.Description, e.Scope, e.ScopeID, e.OwnerID, e.AuthorID, e.PromotedFromLessonID))
}

// GetLibraryEntry returns one entry.
func (s *Store) GetLibraryEntry(ctx context.Context, id string) (LibraryEntry, error) {
	return scanLibraryEntry(s.pool.QueryRow(ctx, `SELECT `+libraryEntryColumns+` FROM library_entry WHERE id = $1`, id))
}

// FindLibraryEntry returns the entry with a kind, scope and name.
func (s *Store) FindLibraryEntry(ctx context.Context, kind, scope, scopeID, name string) (LibraryEntry, error) {
	return scanLibraryEntry(s.pool.QueryRow(ctx, `SELECT `+libraryEntryColumns+` FROM library_entry
		WHERE kind = $1 AND scope = $2 AND scope_id = $3 AND name = $4`, kind, scope, scopeID, name))
}

// LibraryFilter narrows ListLibraryEntries.
type LibraryFilter struct {
	Kind    string
	Scope   string
	ScopeID string
	// Query matches name and description.
	Query string
	// ViewerID, when set, hides other people's personal entries.
	ViewerID string
	// PublishedOnly keeps entries with at least one published version.
	PublishedOnly bool
}

// ListLibraryEntries lists entries, most recently changed first.
func (s *Store) ListLibraryEntries(ctx context.Context, f LibraryFilter, page Page) ([]LibraryEntry, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+libraryEntryColumns+` FROM library_entry e
		WHERE ($1 = '' OR kind = $1)
		  AND ($2 = '' OR scope = $2)
		  AND ($3 = '' OR scope_id = $3)
		  AND ($4 = '' OR name ILIKE '%' || $4 || '%' OR description ILIKE '%' || $4 || '%')
		  AND ($5 = '' OR scope <> 'personal' OR scope_id = $5)
		  AND (NOT $6 OR EXISTS (SELECT 1 FROM library_version v WHERE v.entry_id = e.id AND v.status = 'published'))
		ORDER BY updated_at DESC, id LIMIT $7 OFFSET $8`,
		f.Kind, f.Scope, f.ScopeID, f.Query, f.ViewerID, f.PublishedOnly, page.limit(), page.Offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []LibraryEntry
	for rows.Next() {
		e, err := scanLibraryEntry(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

const libraryVersionColumns = `id, entry_id, semver, oci_ref, digest, manifest, files, status, approval_id, author_id,
	submitted_by_id, published_by_id, review_note, created_at, updated_at, submitted_at, published_at, deprecated_at, retired_at`

func scanLibraryVersion(row pgx.Row) (LibraryVersion, error) {
	var v LibraryVersion
	var manifest, files []byte
	err := row.Scan(&v.ID, &v.EntryID, &v.Semver, &v.OCIRef, &v.Digest, &manifest, &files, &v.Status, &v.ApprovalID, &v.AuthorID,
		&v.SubmittedByID, &v.PublishedByID, &v.ReviewNote, &v.CreatedAt, &v.UpdatedAt, &v.SubmittedAt, &v.PublishedAt,
		&v.DeprecatedAt, &v.RetiredAt)
	if err != nil {
		return v, mapErr(err)
	}
	v.Manifest = manifest
	if err := json.Unmarshal(files, &v.Files); err != nil {
		return v, fmt.Errorf("library version %s files: %w", v.ID, err)
	}
	return v, nil
}

func scanLibraryVersions(rows pgx.Rows, err error) ([]LibraryVersion, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []LibraryVersion
	for rows.Next() {
		v, err := scanLibraryVersion(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// CreateLibraryVersion adds a draft version. A semver is unique per entry.
func (s *Store) CreateLibraryVersion(ctx context.Context, v LibraryVersion) (LibraryVersion, error) {
	if v.ID == "" {
		v.ID = NewID("libv")
	}
	if len(v.Manifest) == 0 {
		v.Manifest = json.RawMessage(`{}`)
	}
	if v.Files == nil {
		v.Files = map[string]string{}
	}
	files, err := json.Marshal(v.Files)
	if err != nil {
		return v, err
	}
	var out LibraryVersion
	err = s.tx(ctx, func(tx pgx.Tx) error {
		var err error
		out, err = scanLibraryVersion(tx.QueryRow(ctx, `
			INSERT INTO library_version (id, entry_id, semver, manifest, files, status, author_id)
			VALUES ($1, $2, $3, $4, $5, 'draft', $6) RETURNING `+libraryVersionColumns,
			v.ID, v.EntryID, v.Semver, []byte(v.Manifest), files, v.AuthorID))
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE library_entry SET updated_at = now() WHERE id = $1`, v.EntryID)
		return err
	})
	return out, mapErr(err)
}

// GetLibraryVersion returns one version.
func (s *Store) GetLibraryVersion(ctx context.Context, id string) (LibraryVersion, error) {
	return scanLibraryVersion(s.pool.QueryRow(ctx, `SELECT `+libraryVersionColumns+` FROM library_version WHERE id = $1`, id))
}

// GetLibraryVersionByApproval returns the version a publish approval is for.
func (s *Store) GetLibraryVersionByApproval(ctx context.Context, approvalID string) (LibraryVersion, error) {
	return scanLibraryVersion(s.pool.QueryRow(ctx, `SELECT `+libraryVersionColumns+` FROM library_version WHERE approval_id = $1`, approvalID))
}

// ListLibraryVersions lists an entry's versions, newest first.
func (s *Store) ListLibraryVersions(ctx context.Context, entryID string) ([]LibraryVersion, error) {
	return scanLibraryVersions(s.pool.Query(ctx, `SELECT `+libraryVersionColumns+` FROM library_version
		WHERE entry_id = $1 ORDER BY created_at DESC, id`, entryID))
}

// LatestPublishedVersions returns, for each entry, its most recently
// published version that is still published.
func (s *Store) LatestPublishedVersions(ctx context.Context, entryIDs []string) (map[string]LibraryVersion, error) {
	out := map[string]LibraryVersion{}
	if len(entryIDs) == 0 {
		return out, nil
	}
	list, err := scanLibraryVersions(s.pool.Query(ctx, `SELECT DISTINCT ON (entry_id) `+libraryVersionColumns+` FROM library_version
		WHERE entry_id = ANY($1) AND status = 'published' ORDER BY entry_id, published_at DESC, id`, entryIDs))
	for _, v := range list {
		out[v.EntryID] = v
	}
	return out, err
}

// ListLibraryVersionsInReview lists versions waiting for a publish decision.
func (s *Store) ListLibraryVersionsInReview(ctx context.Context, limit int) ([]LibraryVersion, error) {
	return scanLibraryVersions(s.pool.Query(ctx, `SELECT `+libraryVersionColumns+` FROM library_version
		WHERE status = 'in_review' ORDER BY submitted_at, id LIMIT $1`, limit))
}

// LibraryTransition is a status change of a version, applied only if the
// version is still in one of From. Fields left empty are not changed.
type LibraryTransition struct {
	ID            string
	From          []string
	To            string
	OCIRef        string
	Digest        string
	ApprovalID    string
	SubmittedByID string
	PublishedByID string
	ReviewNote    *string
}

// TransitionLibraryVersion moves a version from one status to another. It
// returns ErrConflict if the version has already moved on, so two deciders
// or a decider and a worker cannot both apply a change.
func (s *Store) TransitionLibraryVersion(ctx context.Context, t LibraryTransition) (LibraryVersion, error) {
	note, setNote := "", t.ReviewNote != nil
	if setNote {
		note = *t.ReviewNote
	}
	var out LibraryVersion
	err := s.tx(ctx, func(tx pgx.Tx) error {
		var err error
		out, err = scanLibraryVersion(tx.QueryRow(ctx, `
			UPDATE library_version SET
				status          = $3,
				oci_ref         = COALESCE(NULLIF($4, ''), oci_ref),
				digest          = COALESCE(NULLIF($5, ''), digest),
				approval_id     = COALESCE(NULLIF($6, ''), approval_id),
				submitted_by_id = COALESCE(NULLIF($7, ''), submitted_by_id),
				published_by_id = COALESCE(NULLIF($8, ''), published_by_id),
				review_note     = CASE WHEN $9 THEN $10 ELSE review_note END,
				submitted_at    = CASE WHEN $3 = 'in_review' THEN now() ELSE submitted_at END,
				published_at    = CASE WHEN $3 = 'published' AND published_at IS NULL THEN now() ELSE published_at END,
				deprecated_at   = CASE WHEN $3 = 'deprecated' THEN now() ELSE deprecated_at END,
				retired_at      = CASE WHEN $3 = 'retired' THEN now() ELSE retired_at END,
				updated_at      = now()
			WHERE id = $1 AND status = ANY($2) RETURNING `+libraryVersionColumns,
			t.ID, t.From, t.To, t.OCIRef, t.Digest, t.ApprovalID, t.SubmittedByID, t.PublishedByID, setNote, note))
		if err == ErrNotFound {
			if _, gerr := s.GetLibraryVersion(ctx, t.ID); gerr != nil {
				return gerr
			}
			return fmt.Errorf("%w: the version is no longer %v", ErrConflict, t.From)
		}
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE library_entry SET updated_at = now() WHERE id = $1`, out.EntryID)
		return err
	})
	return out, mapErr(err)
}

const libraryInstallColumns = `id, version_id, entry_id, crew_id, namespace, target, requested_by_id, branch, merge_request_url,
	status, error, created_at, updated_at`

func scanLibraryInstall(row pgx.Row) (LibraryInstall, error) {
	var i LibraryInstall
	err := row.Scan(&i.ID, &i.VersionID, &i.EntryID, &i.CrewID, &i.Namespace, &i.Target, &i.RequestedByID, &i.Branch,
		&i.MergeRequestURL, &i.Status, &i.Error, &i.CreatedAt, &i.UpdatedAt)
	return i, mapErr(err)
}

// CreateLibraryInstall records an install request.
func (s *Store) CreateLibraryInstall(ctx context.Context, i LibraryInstall) (LibraryInstall, error) {
	if i.ID == "" {
		i.ID = NewID("libi")
	}
	return scanLibraryInstall(s.pool.QueryRow(ctx, `
		INSERT INTO library_install (id, version_id, entry_id, crew_id, namespace, target, requested_by_id, branch,
			merge_request_url, status, error)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11) RETURNING `+libraryInstallColumns,
		i.ID, i.VersionID, i.EntryID, i.CrewID, i.Namespace, i.Target, i.RequestedByID, i.Branch, i.MergeRequestURL, i.Status, i.Error))
}

// SetLibraryInstallStatus records what became of an install's merge request.
func (s *Store) SetLibraryInstallStatus(ctx context.Context, id, status string) (LibraryInstall, error) {
	return scanLibraryInstall(s.pool.QueryRow(ctx, `UPDATE library_install SET status = $2, updated_at = now()
		WHERE id = $1 RETURNING `+libraryInstallColumns, id, status))
}

// InstallFilter narrows ListLibraryInstalls.
type InstallFilter struct {
	CrewID  string
	EntryID string
}

// ListLibraryInstalls lists installs, newest first.
func (s *Store) ListLibraryInstalls(ctx context.Context, f InstallFilter, page Page) ([]LibraryInstall, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+libraryInstallColumns+` FROM library_install
		WHERE ($1 = '' OR crew_id = $1) AND ($2 = '' OR entry_id = $2)
		ORDER BY created_at DESC, id LIMIT $3 OFFSET $4`, f.CrewID, f.EntryID, page.limit(), page.Offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []LibraryInstall
	for rows.Next() {
		i, err := scanLibraryInstall(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, i)
	}
	return out, rows.Err()
}
