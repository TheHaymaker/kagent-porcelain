package store

import (
	"context"
	"time"
)

// RepoRouting is what Workbench last read of a linked app's
// .workbench/routing.yaml (P5.16).
type RepoRouting struct {
	AppID         string
	IntegrationID string
	// Rules is the last file that passed validation, or "" when the
	// repository has none; Version and Commit identify it.
	Rules   string
	Version string
	Commit  string
	// Problem says why the newest file was not taken, at ProblemCommit;
	// empty when the newest file is the one in force.
	Problem       string
	ProblemCommit string
	CheckedAt     time.Time
}

// GetRepoRouting returns an app's repository routing, or ErrNotFound when
// its repository has never been read.
func (s *Store) GetRepoRouting(ctx context.Context, appID string) (RepoRouting, error) {
	var r RepoRouting
	err := s.pool.QueryRow(ctx, `SELECT app_id, integration_id, rules, rules_version, commit_sha, problem, problem_commit, checked_at
		FROM repo_routing WHERE app_id = $1`, appID).
		Scan(&r.AppID, &r.IntegrationID, &r.Rules, &r.Version, &r.Commit, &r.Problem, &r.ProblemCommit, &r.CheckedAt)
	return r, mapErr(err)
}

// SaveRepoRouting records what a read of the repository found.
func (s *Store) SaveRepoRouting(ctx context.Context, r RepoRouting) (RepoRouting, error) {
	if r.CheckedAt.IsZero() {
		r.CheckedAt = s.now()
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO repo_routing (app_id, integration_id, rules, rules_version, commit_sha, problem, problem_commit, checked_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		ON CONFLICT (app_id) DO UPDATE SET integration_id = EXCLUDED.integration_id, rules = EXCLUDED.rules,
			rules_version = EXCLUDED.rules_version, commit_sha = EXCLUDED.commit_sha, problem = EXCLUDED.problem,
			problem_commit = EXCLUDED.problem_commit, checked_at = EXCLUDED.checked_at`,
		r.AppID, r.IntegrationID, r.Rules, r.Version, r.Commit, r.Problem, r.ProblemCommit, r.CheckedAt)
	return r, mapErr(err)
}

// LinkedIntegrations lists the enabled GitLab integrations that feed a
// linked app, for reading each repository's routing file.
func (s *Store) LinkedIntegrations(ctx context.Context) ([]Integration, error) {
	return collectIntegrations(s.pool.Query(ctx, `SELECT `+integrationColumns+` FROM integration
		WHERE app_id <> '' AND kind = 'gitlab' AND enabled ORDER BY id`))
}
