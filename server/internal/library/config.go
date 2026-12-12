package library

import (
	"fmt"
	"net/url"
	"strings"

	"github.com/thehaymaker/kagent-porcelain/server/internal/duration"
)

// Config is the Library's part of the Workbench configuration. Omitted, the
// Library is off and LibraryService answers Unimplemented.
type Config struct {
	// Repository is the Artifact Registry (Docker format) repository versions
	// are pushed under, e.g. europe-docker.pkg.dev/acme-platform/workbench-library.
	Repository string `json:"repository"`
	// ReviewerGroups review personal and crew publishes. Empty means the
	// approval policy's library_publish approvers, else the default approver
	// group. Organisation publishes always go to the platform groups.
	ReviewerGroups []string `json:"reviewerGroups,omitempty"`
	GitOps         struct {
		// GitLab is the crews' GitOps project.
		GitLab *struct {
			BaseURL      string `json:"baseUrl"`
			Project      string `json:"project"`
			TargetBranch string `json:"targetBranch,omitempty"`
			// TokenFile holds a project access token that can push branches
			// and open merge requests (Developer), never merge to main.
			TokenFile string `json:"tokenFile"`
		} `json:"gitlab,omitempty"`
		// PathTemplate is a crew's directory, with {crew} (default crews/{crew}).
		PathTemplate string `json:"pathTemplate,omitempty"`
	} `json:"gitops"`
	// InMemory keeps artifacts and merge requests in memory: development
	// only; nothing is pushed and no merge request is opened.
	InMemory          bool              `json:"inMemory,omitempty"`
	ReconcileInterval duration.Duration `json:"reconcileInterval,omitempty"`
}

// Validate checks the configuration.
func (c *Config) Validate() []string {
	var errs []string
	if c.InMemory {
		return nil
	}
	host, name, ok := strings.Cut(c.Repository, "/")
	if !ok || host == "" || name == "" || strings.Contains(c.Repository, "://") || strings.ContainsAny(c.Repository, "@:") {
		errs = append(errs, "library.repository must be host/path of an OCI repository, e.g. europe-docker.pkg.dev/project/workbench-library")
	}
	g := c.GitOps.GitLab
	if g == nil {
		errs = append(errs, "library.gitops.gitlab is required (or library.inMemory for development)")
	} else {
		if u, err := url.Parse(g.BaseURL); err != nil || u.Scheme != "https" || u.Host == "" {
			errs = append(errs, "library.gitops.gitlab.baseUrl must be an https URL")
		}
		if g.Project == "" || g.TokenFile == "" {
			errs = append(errs, "library.gitops.gitlab.project and tokenFile are required")
		}
	}
	if c.GitOps.PathTemplate != "" && !strings.Contains(c.GitOps.PathTemplate, "{crew}") {
		errs = append(errs, fmt.Sprintf("library.gitops.pathTemplate %q must contain {crew}", c.GitOps.PathTemplate))
	}
	return errs
}
