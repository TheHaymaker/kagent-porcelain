package library

import (
	"context"
	"fmt"
	"strings"
)

// StaticCrews derives a crew's namespace and GitOps path from its ID by
// convention, for use until the crews service (requirement 24) provides
// them. It treats every signed-in person as a member: an install is still
// only a merge request, and the crew's reviewers decide whether to merge it.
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
