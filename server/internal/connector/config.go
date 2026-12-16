package connector

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Config is the server's connectors setting. Omitted, there are no test
// copies and no connector deploys.
type Config struct {
	// DraftNamespace holds every crew's test copies, kept apart from the
	// crews' real tools (ADR 0018). The server may write Deployments,
	// Services, NetworkPolicies and Secrets there and nowhere else for
	// connectors (deploy/helm/workbench/templates/connector-drafts.yaml).
	DraftNamespace string `json:"draftNamespace"`
	// TestImagePrefixes are where a test copy's image may come from: the
	// builds of merge requests and of reviewed code. Each ends in "/".
	TestImagePrefixes []string `json:"testImagePrefixes"`
	// DeployImagePrefixes are where a real deploy's image may come from:
	// builds of the projects' protected default branches only (IAM.md).
	DeployImagePrefixes []string `json:"deployImagePrefixes"`
	// CallerNamespace and CallerPodLabels pick the pods that may connect to
	// a test copy: the Workbench server's own.
	CallerNamespace string            `json:"callerNamespace"`
	CallerPodLabels map[string]string `json:"callerPodLabels"`
	// CredentialsForUnreviewedBuilds lets a test copy of a merge request's
	// build hold the crew's real credential. Off, a connector that needs one
	// is tested from its default branch's build only: a merge request's code
	// is not merged yet, and a test copy can reach any public host.
	CredentialsForUnreviewedBuilds bool `json:"credentialsForUnreviewedBuilds,omitempty"`
	// ReadyTimeout is how long a test copy is waited for before the call
	// returns with it still starting (default and most MaxReadyTimeout).
	ReadyTimeout time.Duration `json:"-"`
	// ReadyTimeoutSeconds sets ReadyTimeout from configuration.
	ReadyTimeoutSeconds int `json:"readyTimeoutSeconds,omitempty"`
}

// MaxReadyTimeout bounds the wait for a test copy inside one tool call. An
// agent calls these tools through kagent, whose RemoteMCPServer waits 30s
// for an answer by default; waiting longer here made a slow start fail as
// "Client.Timeout exceeded while awaiting headers" instead of returning
// "still starting". The rest of the call (applying the copy, reading its
// tools) has the remaining 10s.
const MaxReadyTimeout = 20 * time.Second

// Validate checks the setting and fills its defaults.
func (c *Config) Validate() error {
	if c.DraftNamespace == "" {
		return errors.New("connectors.draftNamespace is required")
	}
	if strings.HasPrefix(c.DraftNamespace, "crew-") {
		return errors.New("connectors.draftNamespace must not be a crew namespace: test copies are kept apart from crews' real tools")
	}
	if len(c.TestImagePrefixes) == 0 || len(c.DeployImagePrefixes) == 0 {
		return errors.New("connectors.testImagePrefixes and connectors.deployImagePrefixes are required")
	}
	for _, p := range append(append([]string{}, c.TestImagePrefixes...), c.DeployImagePrefixes...) {
		if !strings.HasSuffix(p, "/") || strings.Count(p, "/") < 3 {
			return fmt.Errorf("connectors: image prefix %q must name a repository and end in /, e.g. us-central1-docker.pkg.dev/project/repo/", p)
		}
	}
	if c.CallerNamespace == "" || len(c.CallerPodLabels) == 0 {
		return errors.New("connectors.callerNamespace and connectors.callerPodLabels are required: they say who may connect to a test copy")
	}
	if c.ReadyTimeoutSeconds > 0 {
		c.ReadyTimeout = time.Duration(c.ReadyTimeoutSeconds) * time.Second
	}
	if c.ReadyTimeout <= 0 || c.ReadyTimeout > MaxReadyTimeout {
		c.ReadyTimeout = MaxReadyTimeout
	}
	return nil
}

var (
	digestRef = regexp.MustCompile(`^([^@:\s]+(?::[0-9]+)?/[^@:\s]+)@(sha256:[0-9a-f]{64})$`)
	commitRef = regexp.MustCompile(`^([^@:\s]+(?::[0-9]+)?/[^@:\s]+):([0-9a-f]{40})$`)
)

// splitImage returns an image reference's repository, and whether it is
// pinned by digest or tagged with a full commit SHA, the two forms CI makes.
func splitImage(ref string) (repo string, pinned, ok bool) {
	if m := digestRef.FindStringSubmatch(ref); m != nil {
		return m[1], true, true
	}
	if m := commitRef.FindStringSubmatch(ref); m != nil {
		return m[1], false, true
	}
	return "", false, false
}

// imageFrom says whether ref is a project's own image under one of
// prefixes: one path segment after the repository, pinned by digest or
// tagged with the commit it was built from.
func imageFrom(ref string, prefixes []string) bool {
	repo, _, ok := splitImage(ref)
	if !ok {
		return false
	}
	for _, p := range prefixes {
		if rest, found := strings.CutPrefix(repo, p); found && rest != "" && !strings.Contains(rest, "/") {
			return true
		}
	}
	return false
}

// pinnedFrom says whether running, the image a pod reports, is source's own
// build: the same repository, by digest, and the same digest when source
// names one.
func pinnedFrom(running, source string) bool {
	repo, pinned, ok := splitImage(running)
	srcRepo, srcPinned, srcOK := splitImage(source)
	if !ok || !pinned || !srcOK || repo != srcRepo {
		return false
	}
	return !srcPinned || running == source
}

// Builds a test copy can name.
const (
	BuildDefault      = "default_branch"
	BuildMergeRequest = "merge_request"
)

var commitSHA = regexp.MustCompile(`^[0-9a-f]{40}$`)

// buildImage is the image a connector project's CI pushes for a commit
// (scaffolds/python-mcp-server/.gitlab-ci.yml): the default branch's
// builds under the first deploy prefix, merge requests' under the first
// test prefix that is not a deploy one, named after the project.
func (c Config) buildImage(project, commit, build string) (string, error) {
	project = strings.Trim(strings.TrimSpace(project), "/")
	name := project[strings.LastIndex(project, "/")+1:]
	if !regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,99}$`).MatchString(name) {
		return "", invalid("project %q must be the connector's GitLab project, e.g. research/census-mcp", clip(project, 120))
	}
	if !commitSHA.MatchString(commit) {
		return "", invalid("commit must be the full 40-character SHA the pipeline built")
	}
	switch build {
	case BuildDefault:
		return c.DeployImagePrefixes[0] + name + ":" + commit, nil
	case BuildMergeRequest, "":
		for _, p := range c.TestImagePrefixes {
			if !slices.Contains(c.DeployImagePrefixes, p) {
				return p + name + ":" + commit, nil
			}
		}
		return "", invalid("merge requests' builds can't be tested here; test the default branch's build")
	default:
		return "", invalid("build must be %s or %s", BuildDefault, BuildMergeRequest)
	}
}
