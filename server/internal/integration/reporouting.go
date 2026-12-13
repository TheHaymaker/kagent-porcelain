package integration

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/thehaymaker/kagent-porcelain/server/internal/ingest"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// Routing rules in each linked repository (P5.16). Workbench reads
// .workbench/routing.yaml from the default branch of every linked GitLab
// project, validates it, and routes that project's items by it. The file
// changes by merge request in the repository; Workbench only reads it. An
// invalid or unreadable file changes nothing: the last good one stays in
// force, and the reason is kept for people to read. A repository without
// the file is routed by the central rules.

// repoRulesCache holds parsed repository rules by app, keyed on the stored
// version and crew so a new file or a renamed crew is parsed again.
type repoRulesCache struct {
	mu    sync.Mutex
	byApp map[string]cachedRules
}

type cachedRules struct {
	key   string
	rules *ingest.Rules
}

// RepoRules implements ingest.RepoRuleSource: the rules in force for a
// linked app, or nil when its repository has none.
func (s *Service) RepoRules(ctx context.Context, appID string) (*ingest.Rules, error) {
	rr, err := s.Store.GetRepoRouting(ctx, appID)
	if errors.Is(err, store.ErrNotFound) || (err == nil && rr.Rules == "") {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	slug, err := s.appCrewSlug(ctx, appID)
	if err != nil || slug == "" {
		return nil, err
	}
	key := rr.Version + "@" + rr.Commit + "/" + slug
	s.repoRules.mu.Lock()
	defer s.repoRules.mu.Unlock()
	if c, ok := s.repoRules.byApp[appID]; ok && c.key == key {
		return c.rules, nil
	}
	rules, err := ingest.ParseRepoRules([]byte(rr.Rules), slug)
	if err != nil {
		// The stored file was valid when it was read; it no longer is
		// (the app changed crew, say). The central rules apply until the
		// repository is read again.
		s.log().WarnContext(ctx, "stored repository routing rules no longer parse", "app", appID, "error", err)
		return nil, nil
	}
	rules.Origin = RepoRulesOrigin(rr.Commit)
	if s.repoRules.byApp == nil {
		s.repoRules.byApp = map[string]cachedRules{}
	}
	s.repoRules.byApp[appID] = cachedRules{key: key, rules: rules}
	return rules, nil
}

// RepoRulesOrigin names a repository's rules file at a commit, for routing
// decisions' reasons.
func RepoRulesOrigin(commit string) string {
	if len(commit) > 8 {
		commit = commit[:8]
	}
	if commit == "" {
		return ingest.RepoRulesFile
	}
	return ingest.RepoRulesFile + "@" + commit
}

// appCrewSlug is the slug of the crew that owns a linked app, or "" when
// the app is gone, archived or not linked.
func (s *Service) appCrewSlug(ctx context.Context, appID string) (string, error) {
	a, err := s.Store.GetApp(ctx, appID)
	if errors.Is(err, store.ErrNotFound) || (err == nil && (!a.Linked() || a.Status == store.AppArchived)) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	c, err := s.Store.GetCrew(ctx, a.CrewID)
	if errors.Is(err, store.ErrNotFound) {
		return "", nil
	}
	return c.Slug, err
}

// SyncRepoRouting reads the routing file of the repository behind a linked
// integration and records what it found. It returns an error only when
// nothing could be recorded; a file that cannot be read or is invalid is
// recorded as the routing's Problem, with the last good rules kept.
func (s *Service) SyncRepoRouting(ctx context.Context, integrationID string) (store.RepoRouting, error) {
	i, err := s.Store.GetIntegration(ctx, integrationID)
	if err != nil {
		return store.RepoRouting{}, err
	}
	if i.Kind != KindGitLab || i.AppID == "" {
		return store.RepoRouting{}, invalid("only a GitLab project linked as an app has routing rules in its repository")
	}
	slug, err := s.appCrewSlug(ctx, i.AppID)
	if err != nil {
		return store.RepoRouting{}, err
	}
	if slug == "" {
		return store.RepoRouting{}, invalid("the linked app has no crew")
	}
	rr, err := s.Store.GetRepoRouting(ctx, i.AppID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return rr, err
	}
	rr.AppID, rr.IntegrationID, rr.CheckedAt = i.AppID, i.ID, time.Time{}

	file, found, err := s.readRepoRules(ctx, i)
	switch {
	case err != nil:
		// Unreadable: keep what is in force, and say why.
		rr.Problem, rr.ProblemCommit = fmt.Sprintf("Workbench could not read %s: %s", ingest.RepoRulesFile, err.Error()), ""
	case !found:
		// No file (any more): the central rules apply.
		rr.Rules, rr.Version, rr.Commit, rr.Problem, rr.ProblemCommit = "", "", "", "", ""
	default:
		rules, perr := ingest.ParseRepoRules(file.Content, slug)
		if perr != nil {
			// Invalid: the last good rules stay in force.
			rr.Problem, rr.ProblemCommit = perr.Error(), file.LastCommitID
		} else {
			rr.Rules, rr.Version, rr.Commit, rr.Problem, rr.ProblemCommit = string(file.Content), rules.Version, file.LastCommitID, "", ""
		}
	}
	return s.Store.SaveRepoRouting(ctx, rr)
}

// readRepoRules fetches the file from the project's default branch; found
// is false when the repository has no such file.
func (s *Service) readRepoRules(ctx context.Context, i store.Integration) (GitLabFile, bool, error) {
	if err := s.Guard.CheckURL(i.BaseURL); err != nil {
		return GitLabFile{}, false, err
	}
	c, _, err := s.credential(i)
	if err != nil {
		return GitLabFile{}, false, errors.New("the integration's credential could not be opened")
	}
	g := s.gitlab(i, c)
	p, err := g.Project(ctx, i.Target)
	if err != nil {
		return GitLabFile{}, false, err
	}
	if p.DefaultBranch == "" {
		// An empty repository has no default branch, and so no file.
		return GitLabFile{}, false, nil
	}
	f, err := g.File(ctx, i.Target, ingest.RepoRulesFile, p.DefaultBranch)
	var se *SourceError
	if errors.As(err, &se) && se.Status == http.StatusNotFound {
		return GitLabFile{}, false, nil
	}
	if err != nil {
		return GitLabFile{}, false, err
	}
	return f, true, nil
}

// RepoRoutingSyncer re-reads every linked repository's routing file on an
// interval, so a merged change takes effect without anyone telling
// Workbench. It is a controller-runtime Runnable.
type RepoRoutingSyncer struct {
	Service *Service
	// Interval between rounds; default 5 minutes.
	Interval time.Duration
	Log      *slog.Logger
}

// Start syncs until ctx ends.
func (r *RepoRoutingSyncer) Start(ctx context.Context) error {
	every := r.Interval
	if every <= 0 {
		every = 5 * time.Minute
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		r.Round(ctx)
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}

// NeedLeaderElection keeps one syncer across replicas.
func (*RepoRoutingSyncer) NeedLeaderElection() bool { return true }

// Round reads every linked repository once.
func (r *RepoRoutingSyncer) Round(ctx context.Context) {
	log := r.Log
	if log == nil {
		log = slog.Default()
	}
	list, err := r.Service.Store.LinkedIntegrations(ctx)
	if err != nil {
		log.WarnContext(ctx, "list linked integrations to read routing rules", "error", err)
		return
	}
	for _, i := range list {
		if ctx.Err() != nil {
			return
		}
		if _, err := r.Service.SyncRepoRouting(ctx, i.ID); err != nil {
			log.WarnContext(ctx, "read a repository's routing rules", "integration", i.ID, "error", err)
		}
	}
}
