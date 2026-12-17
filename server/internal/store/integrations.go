package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// Integration kinds; each is also the ingest source its deliveries carry.
const (
	IntegrationGitLab          = "gitlab"
	IntegrationJira            = "jira"
	IntegrationCloudMonitoring = "cloudmonitoring"
	IntegrationGrafana         = "grafana"
)

// Integration statuses. Whether it is turned off is Enabled, not a status.
const (
	IntegrationWaiting        = "waiting"
	IntegrationConnected      = "connected"
	IntegrationNeedsAttention = "needs_attention"
)

// Webhook modes.
const (
	WebhookAutomatic = "automatic"
	WebhookManual    = "manual"
)

// Integration is a source connected from inside Workbench (ADR 0017).
type Integration struct {
	ID      string
	Kind    string
	Name    string
	URL     string
	BaseURL string
	Target  string
	// CrewID is empty when routing rules alone decide.
	CrewID     string
	DefaultBot string
	// Credential is the sealed (encrypted) credential, or nil.
	Credential     []byte
	CredentialHint string
	WebhookMode    string
	ExternalHookID string
	Generation     int
	Enabled        bool
	Status         string
	StatusDetail   string
	LastDeliveryAt time.Time
	CreatedBy      string
	CreatedAt      time.Time
	UpdatedAt      time.Time
	// HandoffComments says whether Triage posts its one-line reason on the
	// issue when it hands one off (ADR 0021 decision 15). On by default.
	HandoffComments bool
	// LabelFilter routes only issues with at least one of these labels
	// (decision 17); empty routes every issue.
	LabelFilter []string
	// AppID is the linked app this integration feeds (P5.1), or empty. It
	// is set by LinkApp, never by UpdateIntegration.
	AppID string
}

const integrationColumns = `id, kind, name, url, base_url, target, COALESCE(crew_id, ''), default_bot, credential, credential_hint,
	webhook_mode, external_hook_id, generation, enabled, status, status_detail, last_delivery_at, created_by, created_at, updated_at,
	handoff_comments, label_filter, app_id`

func scanIntegration(row pgx.Row) (Integration, error) {
	var i Integration
	var last *time.Time
	err := row.Scan(&i.ID, &i.Kind, &i.Name, &i.URL, &i.BaseURL, &i.Target, &i.CrewID, &i.DefaultBot, &i.Credential, &i.CredentialHint,
		&i.WebhookMode, &i.ExternalHookID, &i.Generation, &i.Enabled, &i.Status, &i.StatusDetail, &last, &i.CreatedBy, &i.CreatedAt, &i.UpdatedAt,
		&i.HandoffComments, &i.LabelFilter, &i.AppID)
	if last != nil {
		i.LastDeliveryAt = *last
	}
	return i, mapErr(err)
}

func collectIntegrations(rows pgx.Rows, err error) ([]Integration, error) {
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Integration, error) { return scanIntegration(r) })
}

func nullable(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// CreateIntegration records an integration. The caller chooses the ID, since
// the credential is sealed with it.
func (s *Store) CreateIntegration(ctx context.Context, i Integration) (Integration, error) {
	if i.ID == "" {
		i.ID = NewID("int")
	}
	if i.Generation == 0 {
		i.Generation = 1
	}
	if i.Status == "" {
		i.Status = IntegrationWaiting
	}
	if i.WebhookMode == "" {
		i.WebhookMode = WebhookManual
	}
	return scanIntegration(s.pool.QueryRow(ctx, `
		INSERT INTO integration (id, kind, name, url, base_url, target, crew_id, default_bot, credential, credential_hint, webhook_mode,
			external_hook_id, generation, enabled, status, status_detail, created_by)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17)
		RETURNING `+integrationColumns,
		i.ID, i.Kind, i.Name, i.URL, i.BaseURL, i.Target, nullable(i.CrewID), i.DefaultBot, i.Credential, i.CredentialHint, i.WebhookMode,
		i.ExternalHookID, i.Generation, i.Enabled, i.Status, i.StatusDetail, i.CreatedBy))
}

// GetIntegration returns one integration.
func (s *Store) GetIntegration(ctx context.Context, id string) (Integration, error) {
	return scanIntegration(s.pool.QueryRow(ctx, `SELECT `+integrationColumns+` FROM integration WHERE id = $1`, id))
}

// IntegrationFilter narrows ListIntegrations. Empty fields match everything.
type IntegrationFilter struct {
	CrewID string
	Kind   string
	// CrewIDs, when not nil, limits the list to these crews (a member's
	// view); integrations without a crew are then left out.
	CrewIDs []string
	// Polled keeps only enabled integrations with a credential.
	Polled bool
}

// ListIntegrations lists integrations, newest first.
func (s *Store) ListIntegrations(ctx context.Context, f IntegrationFilter, p Page) ([]Integration, error) {
	var scope any
	if f.CrewIDs != nil {
		scope = f.CrewIDs
	}
	return collectIntegrations(s.pool.Query(ctx, `SELECT `+integrationColumns+` FROM integration
		WHERE ($1 = '' OR crew_id = $1) AND ($2 = '' OR kind = $2) AND ($3::text[] IS NULL OR crew_id = ANY($3))
			AND (NOT $4 OR (enabled AND credential IS NOT NULL))
		ORDER BY created_at DESC, id LIMIT $5 OFFSET $6`, f.CrewID, f.Kind, scope, f.Polled, p.limit(), p.Offset))
}

// UpdateIntegration writes an integration's changeable fields: name,
// routing, credential, webhook, enabled, status, handoff comments and label
// filter. Kind, URL, generation, creator and last delivery are not changed
// here.
func (s *Store) UpdateIntegration(ctx context.Context, i Integration) (Integration, error) {
	if i.LabelFilter == nil {
		i.LabelFilter = []string{}
	}
	return scanIntegration(s.pool.QueryRow(ctx, `
		UPDATE integration SET name = $2, crew_id = $3, default_bot = $4, credential = $5, credential_hint = $6, webhook_mode = $7,
			external_hook_id = $8, enabled = $9, status = $10, status_detail = $11, updated_at = $12, handoff_comments = $13,
			label_filter = $14
		WHERE id = $1 RETURNING `+integrationColumns,
		i.ID, i.Name, nullable(i.CrewID), i.DefaultBot, i.Credential, i.CredentialHint, i.WebhookMode, i.ExternalHookID, i.Enabled,
		i.Status, i.StatusDetail, s.now(), i.HandoffComments, i.LabelFilter))
}

// RotateIntegration bumps the generation, which changes the webhook address
// and secret; the old ones stop working at once.
func (s *Store) RotateIntegration(ctx context.Context, id string) (Integration, error) {
	return scanIntegration(s.pool.QueryRow(ctx, `
		UPDATE integration SET generation = generation + 1, updated_at = $2 WHERE id = $1 RETURNING `+integrationColumns, id, s.now()))
}

// IntegrationDelivered stamps a delivery. A delivery proves the webhook
// works, so a waiting integration, or one that needed attention, is now
// connected.
func (s *Store) IntegrationDelivered(ctx context.Context, id string, at time.Time) error {
	tag, err := s.pool.Exec(ctx, `
		UPDATE integration SET last_delivery_at = GREATEST(last_delivery_at, $2),
			status_detail = CASE WHEN status = 'connected' THEN status_detail ELSE '' END,
			status = 'connected'
		WHERE id = $1`, id, at)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return mapErr(err)
}

// SetIntegrationStatus records a status and its detail.
func (s *Store) SetIntegrationStatus(ctx context.Context, id, status, detail string) (Integration, error) {
	return scanIntegration(s.pool.QueryRow(ctx, `
		UPDATE integration SET status = $2, status_detail = $3, updated_at = $4 WHERE id = $1 RETURNING `+integrationColumns,
		id, status, detail, s.now()))
}

// DeleteIntegration removes an integration and its credential. Work items it
// brought in stay.
func (s *Store) DeleteIntegration(ctx context.Context, id string) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM integration WHERE id = $1`, id)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return mapErr(err)
}
