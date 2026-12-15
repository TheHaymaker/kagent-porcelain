package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// Connector statuses (P4.5, P4.6).
const (
	// ConnectorTesting: a test copy runs; nothing real uses it.
	ConnectorTesting = "testing"
	// ConnectorInReview: a deploy was asked for and waits for an approval.
	ConnectorInReview = "in_review"
	// ConnectorApproved: the deploy was approved and its merge request
	// opened in the crew's GitOps project.
	ConnectorApproved = "approved"
	// ConnectorRefused: the deploy was refused; a new test copy starts over.
	ConnectorRefused = "refused"
	// ConnectorReversed: a maintainer reversed the reviewer's approval.
	ConnectorReversed = "reversed"
)

// Connector is a crew's connector on its way from a test copy to a real
// deploy. Spec is its connector.yaml as JSON, never a credential.
type Connector struct {
	ID      string
	CrewID  string
	Name    string
	Project string
	// ImageSource is the image asked for, by digest or commit tag.
	ImageSource string
	// ImageRef is the digest the test copy runs, "" until it has started.
	ImageRef        string
	Spec            json.RawMessage
	RequesterID     string
	Status          string
	TestURL         string
	ApprovalID      string
	MergeRequestURL string
	Note            string
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

// ConnectorCheck is what one call to a tool of a connector's test copy
// returned, and against which image.
type ConnectorCheck struct {
	ConnectorID string
	Tool        string
	ImageRef    string
	Outcome     string
	Summary     string
	LatencyMS   int
	CheckedBy   string
	CheckedAt   time.Time
}

const connectorCols = `id, crew_id, name, project, image_source, image_ref, spec, requester_id, status, test_url, approval_id, merge_request_url, note, created_at, updated_at`

func scanConnector(row pgx.Row) (Connector, error) {
	var c Connector
	err := row.Scan(&c.ID, &c.CrewID, &c.Name, &c.Project, &c.ImageSource, &c.ImageRef, &c.Spec, &c.RequesterID, &c.Status, &c.TestURL,
		&c.ApprovalID, &c.MergeRequestURL, &c.Note, &c.CreatedAt, &c.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, ErrNotFound
	}
	return c, err
}

// GetConnector returns a connector by ID.
func (s *Store) GetConnector(ctx context.Context, id string) (Connector, error) {
	return scanConnector(s.pool.QueryRow(ctx, `SELECT `+connectorCols+` FROM connector WHERE id = $1`, id))
}

// GetConnectorByName returns a crew's connector by name.
func (s *Store) GetConnectorByName(ctx context.Context, crewID, name string) (Connector, error) {
	return scanConnector(s.pool.QueryRow(ctx, `SELECT `+connectorCols+` FROM connector WHERE crew_id = $1 AND name = $2`, crewID, name))
}

// GetConnectorByApproval returns the connector a deploy approval is for.
func (s *Store) GetConnectorByApproval(ctx context.Context, approvalID string) (Connector, error) {
	if approvalID == "" {
		return Connector{}, ErrNotFound
	}
	return scanConnector(s.pool.QueryRow(ctx, `SELECT `+connectorCols+` FROM connector WHERE approval_id = $1`, approvalID))
}

// ListConnectors lists a crew's connectors by name.
func (s *Store) ListConnectors(ctx context.Context, crewID string) ([]Connector, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+connectorCols+` FROM connector WHERE crew_id = $1 ORDER BY name`, crewID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Connector
	for rows.Next() {
		c, err := scanConnector(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// PutConnectorTestCopy records a test copy of a crew's connector: a new
// connector, or a new image or spec for one that is not waiting for or
// holding a deploy approval. A new image or spec clears the checks, since
// they were made against something else. ErrConflict while a deploy
// request is open or approved.
func (s *Store) PutConnectorTestCopy(ctx context.Context, c Connector) (Connector, error) {
	var out Connector
	err := s.tx(ctx, func(tx pgx.Tx) error {
		prev, err := scanConnector(tx.QueryRow(ctx, `SELECT `+connectorCols+` FROM connector WHERE crew_id = $1 AND name = $2 FOR UPDATE`, c.CrewID, c.Name))
		switch {
		case errors.Is(err, ErrNotFound):
			out, err = scanConnector(tx.QueryRow(ctx, `INSERT INTO connector (id, crew_id, name, project, image_source, image_ref, spec, requester_id, status, test_url)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10) RETURNING `+connectorCols,
				c.ID, c.CrewID, c.Name, c.Project, c.ImageSource, c.ImageRef, c.Spec, c.RequesterID, ConnectorTesting, c.TestURL))
			return mapErr(err)
		case err != nil:
			return err
		}
		if prev.Status == ConnectorInReview || prev.Status == ConnectorApproved {
			return ErrConflict
		}
		ref := prev.ImageRef
		if prev.ImageSource != c.ImageSource || !sameJSON(prev.Spec, c.Spec) {
			ref = c.ImageRef
			if _, err := tx.Exec(ctx, `DELETE FROM connector_check WHERE connector_id = $1`, prev.ID); err != nil {
				return err
			}
		}
		out, err = scanConnector(tx.QueryRow(ctx, `UPDATE connector SET project = $2, image_source = $3, image_ref = $4, spec = $5, requester_id = $6,
			status = $7, test_url = $8, approval_id = '', merge_request_url = '', note = '', updated_at = now()
			WHERE id = $1 RETURNING `+connectorCols,
			prev.ID, c.Project, c.ImageSource, ref, c.Spec, c.RequesterID, ConnectorTesting, c.TestURL))
		return mapErr(err)
	})
	return out, err
}

// ResolveConnectorImage records the digest a connector's test copy runs for
// the image it was asked for. A digest other than the one recorded clears
// the checks: they were made against another build. ErrConflict when the
// connector has moved to another image, or is no longer being tested.
func (s *Store) ResolveConnectorImage(ctx context.Context, id, source, ref string) (Connector, error) {
	var out Connector
	err := s.tx(ctx, func(tx pgx.Tx) error {
		prev, err := scanConnector(tx.QueryRow(ctx, `SELECT `+connectorCols+` FROM connector WHERE id = $1 FOR UPDATE`, id))
		if err != nil {
			return err
		}
		if prev.ImageSource != source || prev.Status != ConnectorTesting {
			return ErrConflict
		}
		if prev.ImageRef == ref {
			out = prev
			return nil
		}
		if _, err := tx.Exec(ctx, `DELETE FROM connector_check WHERE connector_id = $1`, id); err != nil {
			return err
		}
		out, err = scanConnector(tx.QueryRow(ctx, `UPDATE connector SET image_ref = $2, updated_at = now() WHERE id = $1 RETURNING `+connectorCols, id, ref))
		return mapErr(err)
	})
	return out, err
}

// ConnectorTransition moves a connector from one of From to To, setting the
// fields given. ErrConflict when it is in none of From.
type ConnectorTransition struct {
	ID              string
	From            []string
	To              string
	ApprovalID      *string
	MergeRequestURL *string
	Note            *string
}

// TransitionConnector applies t.
func (s *Store) TransitionConnector(ctx context.Context, t ConnectorTransition) (Connector, error) {
	c, err := scanConnector(s.pool.QueryRow(ctx, `UPDATE connector SET status = $3,
		approval_id = COALESCE($4, approval_id), merge_request_url = COALESCE($5, merge_request_url), note = COALESCE($6, note),
		updated_at = now() WHERE id = $1 AND status = ANY($2) RETURNING `+connectorCols,
		t.ID, t.From, t.To, t.ApprovalID, t.MergeRequestURL, t.Note))
	if errors.Is(err, ErrNotFound) {
		if _, gerr := s.GetConnector(ctx, t.ID); gerr == nil {
			return c, ErrConflict
		}
	}
	return c, mapErr(err)
}

// PutConnectorCheck records one tool call's result, replacing the one
// before for that tool.
func (s *Store) PutConnectorCheck(ctx context.Context, c ConnectorCheck) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO connector_check (connector_id, tool, image_ref, outcome, summary, latency_ms, checked_by)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		ON CONFLICT (connector_id, tool) DO UPDATE SET image_ref = EXCLUDED.image_ref, outcome = EXCLUDED.outcome,
			summary = EXCLUDED.summary, latency_ms = EXCLUDED.latency_ms, checked_by = EXCLUDED.checked_by, checked_at = now()`,
		c.ConnectorID, c.Tool, c.ImageRef, c.Outcome, c.Summary, c.LatencyMS, c.CheckedBy)
	return mapErr(err)
}

// ConnectorChecks lists a connector's checks by tool.
func (s *Store) ConnectorChecks(ctx context.Context, connectorID string) ([]ConnectorCheck, error) {
	rows, err := s.pool.Query(ctx, `SELECT connector_id, tool, image_ref, outcome, summary, latency_ms, checked_by, checked_at
		FROM connector_check WHERE connector_id = $1 ORDER BY tool`, connectorID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ConnectorCheck
	for rows.Next() {
		var c ConnectorCheck
		if err := rows.Scan(&c.ConnectorID, &c.Tool, &c.ImageRef, &c.Outcome, &c.Summary, &c.LatencyMS, &c.CheckedBy, &c.CheckedAt); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// sameJSON says whether two JSON documents hold the same value.
func sameJSON(a, b json.RawMessage) bool {
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return string(a) == string(b)
	}
	ax, _ := json.Marshal(x)
	by, _ := json.Marshal(y)
	return string(ax) == string(by)
}
