package library

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// CrewRecords is what the Library needs of the crews service.
// crew.Service implements it.
type CrewRecords interface {
	// Lookup finds a crew by ID or slug.
	Lookup(ctx context.Context, ref string) (store.Crew, error)
	IsMember(ctx context.Context, crewRef, personID string) bool
}

// DirectoryCrews answers Crews from the crews service: a crew's own
// namespace (crew-<slug>) and membership, and its GitOps directory by slug.
type DirectoryCrews struct {
	Records CrewRecords
	// PathTemplate is the crew's GitOps directory, with {crew} for its slug
	// (default crews/{crew}).
	PathTemplate string
}

// Crew implements Crews. An archived crew takes no installs.
func (d DirectoryCrews) Crew(ctx context.Context, id string) (Crew, error) {
	c, err := d.Records.Lookup(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return Crew{}, fmt.Errorf("%w: there is no crew %q", ErrInvalid, id)
	}
	if err != nil {
		return Crew{}, err
	}
	if c.Archived {
		return Crew{}, fmt.Errorf("%w: crew %s is archived", ErrInvalid, c.Slug)
	}
	tmpl := d.PathTemplate
	if tmpl == "" {
		tmpl = "crews/{crew}"
	}
	return Crew{ID: c.ID, Namespace: c.Namespace, GitOpsPath: strings.ReplaceAll(tmpl, "{crew}", c.Slug)}, nil
}

// IsMember implements Crews.
func (d DirectoryCrews) IsMember(ctx context.Context, crewID, personID string) bool {
	return d.Records.IsMember(ctx, crewID, personID)
}

// StaticCrews derives a crew's namespace and GitOps path from its ID by
// convention, for tests and a server without crews. It treats every
// signed-in person as a member: an install is still only a merge request,
// and the crew's reviewers decide whether to merge it.
type StaticCrews struct {
	// PathTemplate is the crew's GitOps directory, with {crew} for its ID
	// (default crews/{crew}).
	PathTemplate string
}

// Crew implements Crews.
func (s StaticCrews) Crew(_ context.Context, id string) (Crew, error) {
	if !isDNSName(id) || len(id) > 58 {
		return Crew{}, fmt.Errorf("%w: crew %q is not a valid crew name", ErrInvalid, id)
	}
	tmpl := s.PathTemplate
	if tmpl == "" {
		tmpl = "crews/{crew}"
	}
	return Crew{ID: id, Namespace: "crew-" + id, GitOpsPath: strings.ReplaceAll(tmpl, "{crew}", id)}, nil
}

// IsMember implements Crews.
func (StaticCrews) IsMember(context.Context, string, string) bool { return true }
