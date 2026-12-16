package store

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Setup run statuses (integration setup agent, phase 1).
const (
	SetupOffered   = "offered"
	SetupStarted   = "started"
	SetupFinished  = "finished"
	SetupFailed    = "failed"
	SetupCancelled = "cancelled"
)

// Ways in: the Connect button (sign in to the provider, then Workbench
// makes the token over its API) or by hand (the Add integration page).
const (
	WayInConnect = "connect"
	WayInManual  = "manual"
	// WayInBrowser is the setup browser (phase 2): Workbench fills the
	// provider's forms in a browser it streams into the Setup card, and the
	// person signs in and presses Create.
	WayInBrowser = "browser"
)

// SetupStep is one line of a setup run's progress, as the Setup card shows
// it. Note is for a person and never holds a token.
type SetupStep struct {
	Key   string `json:"key"`
	Label string `json:"label"`
	State string `json:"state"`
	Note  string `json:"note,omitempty"`
}

// Step states.
const (
	StepPending = "pending"
	StepRunning = "running"
	StepDone    = "done"
	StepFailed  = "failed"
	StepSkipped = "skipped"
)

// IntegrationSetup is a setup run: what the Concierge offered, the plan the
// person starts, and how it went. It never holds a token.
type IntegrationSetup struct {
	ID      string
	CrewID  string
	Kind    string
	URL     string
	BaseURL string
	Target  string
	WayIn   string
	// The plan: the token Workbench may make, and where it is stored.
	TokenName   string
	TokenRole   string
	TokenScopes []string
	TokenDays   int
	SecretName  string

	Status    string
	Steps     []SetupStep
	Detail    string
	OfferedBy string
	StartedBy string
	StartedAt time.Time

	// The provider sign-in in flight: the SHA-256 of its state and the
	// sealed PKCE verifier.
	OAuthStateHash []byte
	OAuthVerifier  []byte
	OAuthExpiresAt time.Time

	// The setup browser in use (way in browser): its pod, the sealed key the
	// server calls it with, and how long the server driving the run holds
	// it. The store clears all three once the run is no longer started.
	BrowserPod        string
	BrowserKey        []byte
	BrowserLeaseUntil time.Time

	IntegrationID        string
	ProviderTokenID      string
	ProviderTokenExpires time.Time
	StoredSecretName     string
	CreatedAt            time.Time
	UpdatedAt            time.Time
}

const setupColumns = `id, crew_id, kind, url, base_url, target, way_in, token_name, token_role, token_scopes, token_days, secret_name,
	status, steps, detail, offered_by, started_by, started_at, oauth_state_hash, oauth_verifier, oauth_expires_at,
	integration_id, provider_token_id, provider_token_expires, stored_secret_name, browser_pod, browser_key, browser_lease_until,
	created_at, updated_at`

func scanSetup(row pgx.Row) (IntegrationSetup, error) {
	var s IntegrationSetup
	var steps []byte
	var started, oauthExp, tokenExp, lease *time.Time
	err := row.Scan(&s.ID, &s.CrewID, &s.Kind, &s.URL, &s.BaseURL, &s.Target, &s.WayIn, &s.TokenName, &s.TokenRole, &s.TokenScopes,
		&s.TokenDays, &s.SecretName, &s.Status, &steps, &s.Detail, &s.OfferedBy, &s.StartedBy, &started, &s.OAuthStateHash,
		&s.OAuthVerifier, &oauthExp, &s.IntegrationID, &s.ProviderTokenID, &tokenExp, &s.StoredSecretName, &s.BrowserPod, &s.BrowserKey, &lease,
		&s.CreatedAt, &s.UpdatedAt)
	if err != nil {
		return s, mapErr(err)
	}
	if started != nil {
		s.StartedAt = *started
	}
	if oauthExp != nil {
		s.OAuthExpiresAt = *oauthExp
	}
	s.OAuthStateHash, s.OAuthVerifier, s.BrowserKey = bytesOrNil(s.OAuthStateHash), bytesOrNil(s.OAuthVerifier), bytesOrNil(s.BrowserKey)
	if lease != nil {
		s.BrowserLeaseUntil = *lease
	}
	if tokenExp != nil {
		s.ProviderTokenExpires = *tokenExp
	}
	if len(steps) > 0 {
		if err := json.Unmarshal(steps, &s.Steps); err != nil {
			return s, err
		}
	}
	return s, nil
}

func stepsJSON(steps []SetupStep) ([]byte, error) {
	if steps == nil {
		steps = []SetupStep{}
	}
	return json.Marshal(steps)
}

// bytesOrNil keeps an empty value NULL, which the table's checks rely on.
func bytesOrNil(b []byte) []byte {
	if len(b) == 0 {
		return nil
	}
	return b
}

func timeOrNil(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

// CreateIntegrationSetup records an offered setup run.
func (s *Store) CreateIntegrationSetup(ctx context.Context, r IntegrationSetup) (IntegrationSetup, error) {
	if r.ID == "" {
		r.ID = NewID("set")
	}
	if r.Status == "" {
		r.Status = SetupOffered
	}
	if r.TokenScopes == nil {
		r.TokenScopes = []string{}
	}
	steps, err := stepsJSON(r.Steps)
	if err != nil {
		return r, err
	}
	return scanSetup(s.pool.QueryRow(ctx, `
		INSERT INTO integration_setup (id, crew_id, kind, url, base_url, target, way_in, token_name, token_role, token_scopes, token_days,
			secret_name, status, steps, detail, offered_by)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16)
		RETURNING `+setupColumns,
		r.ID, r.CrewID, r.Kind, r.URL, r.BaseURL, r.Target, r.WayIn, r.TokenName, r.TokenRole, r.TokenScopes, r.TokenDays,
		r.SecretName, r.Status, steps, r.Detail, r.OfferedBy))
}

// GetIntegrationSetup returns one setup run, or ErrNotFound.
func (s *Store) GetIntegrationSetup(ctx context.Context, id string) (IntegrationSetup, error) {
	return scanSetup(s.pool.QueryRow(ctx, `SELECT `+setupColumns+` FROM integration_setup WHERE id = $1`, id))
}

// UpdateIntegrationSetup writes what a run changes as it goes: its status,
// steps, detail, who started it, the sign-in in flight and what was made.
// The plan is never changed. from is the status the caller read; a run that
// has since moved on is ErrConflict, so two presses cannot both act.
func (s *Store) UpdateIntegrationSetup(ctx context.Context, r IntegrationSetup, from string) (IntegrationSetup, error) {
	steps, err := stepsJSON(r.Steps)
	if err != nil {
		return r, err
	}
	out, err := scanSetup(s.pool.QueryRow(ctx, `
		UPDATE integration_setup SET status = $3, steps = $4, detail = $5, started_by = $6, started_at = $7, oauth_state_hash = $8,
			oauth_verifier = $9, oauth_expires_at = $10, integration_id = $11, provider_token_id = $12, provider_token_expires = $13,
			stored_secret_name = $14,
			-- A run that is no longer started holds no browser.
			browser_pod = CASE WHEN $3 = 'started' THEN $15 ELSE '' END,
			browser_key = CASE WHEN $3 = 'started' THEN $16::bytea END,
			browser_lease_until = CASE WHEN $3 = 'started' THEN $17::timestamptz END,
			updated_at = now()
		WHERE id = $1 AND status = $2
		RETURNING `+setupColumns,
		r.ID, from, r.Status, steps, r.Detail, r.StartedBy, timeOrNil(r.StartedAt), bytesOrNil(r.OAuthStateHash), bytesOrNil(r.OAuthVerifier),
		timeOrNil(r.OAuthExpiresAt), r.IntegrationID, r.ProviderTokenID, timeOrNil(r.ProviderTokenExpires), r.StoredSecretName,
		r.BrowserPod, bytesOrNil(r.BrowserKey), timeOrNil(r.BrowserLeaseUntil)))
	if errors.Is(err, ErrNotFound) {
		if _, gerr := s.GetIntegrationSetup(ctx, r.ID); gerr == nil {
			return out, ErrConflict
		}
	}
	return out, err
}

// FindOpenIntegrationSetup returns the crew's newest setup run for this
// project that is still offered or started, or ErrNotFound.
func (s *Store) FindOpenIntegrationSetup(ctx context.Context, crewID, baseURL, target string) (IntegrationSetup, error) {
	return scanSetup(s.pool.QueryRow(ctx, `SELECT `+setupColumns+` FROM integration_setup
		WHERE crew_id = $1 AND base_url = $2 AND target = $3 AND status IN ('offered', 'started')
		ORDER BY created_at DESC, id LIMIT 1`, crewID, baseURL, target))
}

// ClaimIntegrationSetupSignIn uses up a run's provider sign-in: if the run
// is started, its state hash is stateHash and the sign-in has not expired,
// it clears the sign-in and returns the run with the sealed verifier it
// held. Any other run, including one whose sign-in was already claimed,
// gives ErrNotFound, so a state works once.
func (s *Store) ClaimIntegrationSetupSignIn(ctx context.Context, id string, stateHash []byte) (IntegrationSetup, error) {
	returning := strings.Replace(setupColumns, "oauth_verifier,", "old.v AS oauth_verifier,", 1)
	return scanSetup(s.pool.QueryRow(ctx, `
		UPDATE integration_setup SET oauth_state_hash = NULL, oauth_verifier = NULL, oauth_expires_at = NULL, updated_at = now()
		FROM (SELECT id AS oid, oauth_verifier AS v FROM integration_setup WHERE id = $1 FOR UPDATE) old
		WHERE integration_setup.id = old.oid AND status = 'started' AND oauth_state_hash = $2 AND oauth_expires_at > now()
		RETURNING `+returning, id, stateHash))
}

// RenewIntegrationSetupBrowser extends the lease of the server driving a
// started browser run on pod, to until. It gives ErrNotFound once the run
// has ended or moved to another pod, which tells the driver to stop.
func (s *Store) RenewIntegrationSetupBrowser(ctx context.Context, id, pod string, until time.Time) error {
	tag, err := s.pool.Exec(ctx, `UPDATE integration_setup SET browser_lease_until = $3
		WHERE id = $1 AND browser_pod = $2 AND status = 'started'`, id, pod, until)
	if err != nil {
		return mapErr(err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// ListIntegrationSetupBrowsers returns every started run that holds a
// browser, so the reaper can end those whose lease ran out and remove pods
// no run holds.
func (s *Store) ListIntegrationSetupBrowsers(ctx context.Context) ([]IntegrationSetup, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+setupColumns+` FROM integration_setup WHERE browser_pod <> '' ORDER BY created_at, id`)
	if err != nil {
		return nil, mapErr(err)
	}
	defer rows.Close()
	var out []IntegrationSetup
	for rows.Next() {
		r, err := scanSetup(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, mapErr(rows.Err())
}
