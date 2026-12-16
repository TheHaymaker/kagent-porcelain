package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// Connector statuses (P4.5). A connector itself is only ever being tested;
// each crew's copy of it has a deploy status (ConnectorDeploy).
const (
	// ConnectorTesting: a test copy runs; nothing real uses it.
	ConnectorTesting = "testing"
	// ConnectorInReview: a crew asked to add it and waits for an approval.
	ConnectorInReview = "in_review"
	// ConnectorApproved: the crew's approval came, and its merge request
	// was opened in the crew's GitOps project.
	ConnectorApproved = "approved"
	// ConnectorRefused: the crew's approval was refused.
	ConnectorRefused = "refused"
	// ConnectorReversed: a maintainer reversed the reviewer's approval.
	ConnectorReversed = "reversed"
)

// ErrConnectorNameTaken: another connector with the same name is in, or on
// its way into, the crew.
var ErrConnectorNameTaken = errors.New("another connector with that name is in the crew")

// Connector is a connector its maker builds and tests, apart from every
// crew's real tools. Spec is its connector.yaml as JSON, never a
// credential.
type Connector struct {
	ID string
	// OwnerID is the person who builds it.
	OwnerID string
	// CrewID is the crew a connector built before connectors were shared
	// belonged to, "" for every newer one.
	CrewID string
	// TestCrewID is the crew whose stored secret the test copy holds, ""
	// for a connector that needs no credential.
	TestCrewID string
	// Shared: anyone may find it and ask to add it to one of their crews.
	Shared  bool
	Name    string
	Project string
	// ImageSource is the image asked for, by digest or commit tag.
	ImageSource string
	// ImageRef is the digest the test copy runs, "" until it has started.
	ImageRef    string
	Spec        json.RawMessage
	RequesterID string
	Status      string
	TestURL     string
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

// ConnectorDeploy is one crew's copy of a connector, from the request to
// add it through its approval and merge request. ImageRef and Spec are
// what was asked for, whatever the connector's maker tests since.
type ConnectorDeploy struct {
	ID              string
	ConnectorID     string
	CrewID          string
	Name            string
	ImageRef        string
	Spec            json.RawMessage
	RequesterID     string
	Status          string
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

const connectorCols = `id, owner_id, COALESCE(crew_id, ''), COALESCE(test_crew_id, ''), shared, name, project, image_source, image_ref, spec,
	requester_id, status, test_url, created_at, updated_at`

func scanConnector(row pgx.Row) (Connector, error) {
	var c Connector
	err := row.Scan(&c.ID, &c.OwnerID, &c.CrewID, &c.TestCrewID, &c.Shared, &c.Name, &c.Project, &c.ImageSource, &c.ImageRef, &c.Spec,
		&c.RequesterID, &c.Status, &c.TestURL, &c.CreatedAt, &c.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, ErrNotFound
	}
	return c, err
}

// GetConnector returns a connector by ID.
func (s *Store) GetConnector(ctx context.Context, id string) (Connector, error) {
	return scanConnector(s.pool.QueryRow(ctx, `SELECT `+connectorCols+` FROM connector WHERE id = $1`, id))
}

// FindConnector returns a person's connector by name: the one that belongs
// to no crew first, else the newest of theirs a crew had before connectors
// were shared.
func (s *Store) FindConnector(ctx context.Context, ownerID, name string) (Connector, error) {
	return scanConnector(s.pool.QueryRow(ctx, `SELECT `+connectorCols+` FROM connector WHERE owner_id = $1 AND name = $2
		ORDER BY (crew_id IS NULL) DESC, updated_at DESC LIMIT 1`, ownerID, name))
}

// ConnectorFilter picks the connectors a person may see: their own, those
// of the crews given (a crew's older connectors and those added to it),
// and, with Shared, everyone's shared ones.
type ConnectorFilter struct {
	OwnerID string
	CrewIDs []string
	Shared  bool
	// Name narrows to one name.
	Name string
}

// ListConnectors lists the connectors f picks, by name, at most 200.
func (s *Store) ListConnectors(ctx context.Context, f ConnectorFilter) ([]Connector, error) {
	crews := f.CrewIDs
	if crews == nil {
		crews = []string{}
	}
	rows, err := s.pool.Query(ctx, `SELECT `+connectorCols+` FROM connector c
		WHERE ($4 = '' OR c.name = $4) AND ((c.owner_id = $1 AND $1 <> '') OR c.crew_id = ANY($2) OR ($3 AND c.shared)
			OR EXISTS (SELECT 1 FROM connector_deploy d WHERE d.connector_id = c.id AND d.crew_id = ANY($2)))
		ORDER BY c.name, c.updated_at DESC LIMIT 200`, f.OwnerID, crews, f.Shared, f.Name)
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

// PutConnectorTestCopy records a test copy: a new connector when c.ID names
// none, else a new image, spec or test crew for that one. A new image or
// spec clears the checks, since they were made against something else.
// Crews' copies are not touched: each runs what it asked for.
func (s *Store) PutConnectorTestCopy(ctx context.Context, c Connector) (Connector, error) {
	var out Connector
	err := s.tx(ctx, func(tx pgx.Tx) error {
		prev, err := scanConnector(tx.QueryRow(ctx, `SELECT `+connectorCols+` FROM connector WHERE id = $1 FOR UPDATE`, c.ID))
		switch {
		case errors.Is(err, ErrNotFound):
			out, err = scanConnector(tx.QueryRow(ctx, `INSERT INTO connector (id, owner_id, crew_id, test_crew_id, name, project, image_source, image_ref,
				spec, requester_id, status, test_url)
				VALUES ($1, $2, NULL, $3, $4, $5, $6, $7, $8, $9, $10, $11) RETURNING `+connectorCols,
				c.ID, c.OwnerID, nullable(c.TestCrewID), c.Name, c.Project, c.ImageSource, c.ImageRef, c.Spec, c.RequesterID, ConnectorTesting, c.TestURL))
			return mapErr(err)
		case err != nil:
			return err
		}
		ref := prev.ImageRef
		if prev.ImageSource != c.ImageSource || !sameJSON(prev.Spec, c.Spec) {
			ref = c.ImageRef
			if _, err := tx.Exec(ctx, `DELETE FROM connector_check WHERE connector_id = $1`, prev.ID); err != nil {
				return err
			}
		}
		out, err = scanConnector(tx.QueryRow(ctx, `UPDATE connector SET project = $2, image_source = $3, image_ref = $4, spec = $5, requester_id = $6,
			status = $7, test_url = $8, test_crew_id = $9, updated_at = now()
			WHERE id = $1 RETURNING `+connectorCols,
			prev.ID, c.Project, c.ImageSource, ref, c.Spec, c.RequesterID, ConnectorTesting, c.TestURL, nullable(c.TestCrewID)))
		return mapErr(err)
	})
	return out, err
}

// SetConnectorShared shares a connector, or stops sharing it.
func (s *Store) SetConnectorShared(ctx context.Context, id string, shared bool) (Connector, error) {
	c, err := scanConnector(s.pool.QueryRow(ctx, `UPDATE connector SET shared = $2, updated_at = now() WHERE id = $1 RETURNING `+connectorCols, id, shared))
	return c, mapErr(err)
}

// ResolveConnectorImage records the digest a connector's test copy runs for
// the image it was asked for. A digest other than the one recorded clears
// the checks: they were made against another build. ErrConflict when the
// connector has moved to another image.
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

const deployCols = `id, connector_id, crew_id, name, image_ref, spec, requester_id, status, approval_id, merge_request_url, note, created_at, updated_at`

func scanDeploy(row pgx.Row) (ConnectorDeploy, error) {
	var d ConnectorDeploy
	err := row.Scan(&d.ID, &d.ConnectorID, &d.CrewID, &d.Name, &d.ImageRef, &d.Spec, &d.RequesterID, &d.Status, &d.ApprovalID,
		&d.MergeRequestURL, &d.Note, &d.CreatedAt, &d.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return d, ErrNotFound
	}
	return d, err
}

func (s *Store) deploys(ctx context.Context, where string, arg any) ([]ConnectorDeploy, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+deployCols+` FROM connector_deploy WHERE `+where+` ORDER BY created_at`, arg)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ConnectorDeploy
	for rows.Next() {
		d, err := scanDeploy(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// ConnectorDeploys lists the crews' copies of a connector.
func (s *Store) ConnectorDeploys(ctx context.Context, connectorID string) ([]ConnectorDeploy, error) {
	return s.deploys(ctx, `connector_id = $1`, connectorID)
}

// CrewConnectorDeploys lists the connectors a crew has added or asked to.
func (s *Store) CrewConnectorDeploys(ctx context.Context, crewID string) ([]ConnectorDeploy, error) {
	return s.deploys(ctx, `crew_id = $1`, crewID)
}

// GetConnectorDeploy returns one crew's copy of a connector.
func (s *Store) GetConnectorDeploy(ctx context.Context, connectorID, crewID string) (ConnectorDeploy, error) {
	return scanDeploy(s.pool.QueryRow(ctx, `SELECT `+deployCols+` FROM connector_deploy WHERE connector_id = $1 AND crew_id = $2`, connectorID, crewID))
}

// GetConnectorDeployByApproval returns the crew copy an approval is for.
func (s *Store) GetConnectorDeployByApproval(ctx context.Context, approvalID string) (ConnectorDeploy, error) {
	if approvalID == "" {
		return ConnectorDeploy{}, ErrNotFound
	}
	return scanDeploy(s.pool.QueryRow(ctx, `SELECT `+deployCols+` FROM connector_deploy WHERE approval_id = $1`, approvalID))
}

// RequestConnectorDeploy records a crew's request to add a connector at
// d.ImageRef and d.Spec: a new crew copy, or a new request for one that
// was refused, reversed or approved for another build. ErrConflict while
// a request waits, or when that exact build is already approved;
// ErrConnectorNameTaken when another connector of that name is in the crew.
func (s *Store) RequestConnectorDeploy(ctx context.Context, d ConnectorDeploy) (ConnectorDeploy, error) {
	var out ConnectorDeploy
	err := s.tx(ctx, func(tx pgx.Tx) error {
		var taken bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM connector_deploy WHERE crew_id = $1 AND name = $2 AND connector_id <> $3
			AND status IN ('in_review', 'approved'))`, d.CrewID, d.Name, d.ConnectorID).Scan(&taken); err != nil {
			return err
		}
		if taken {
			return ErrConnectorNameTaken
		}
		prev, err := scanDeploy(tx.QueryRow(ctx, `SELECT `+deployCols+` FROM connector_deploy WHERE connector_id = $1 AND crew_id = $2 FOR UPDATE`,
			d.ConnectorID, d.CrewID))
		switch {
		case errors.Is(err, ErrNotFound):
			out, err = scanDeploy(tx.QueryRow(ctx, `INSERT INTO connector_deploy (id, connector_id, crew_id, name, image_ref, spec, requester_id, status)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8) RETURNING `+deployCols,
				d.ID, d.ConnectorID, d.CrewID, d.Name, d.ImageRef, d.Spec, d.RequesterID, ConnectorInReview))
			return mapErr(err)
		case err != nil:
			return err
		}
		if prev.Status == ConnectorInReview || (prev.Status == ConnectorApproved && prev.ImageRef == d.ImageRef && sameJSON(prev.Spec, d.Spec)) {
			return ErrConflict
		}
		out, err = scanDeploy(tx.QueryRow(ctx, `UPDATE connector_deploy SET name = $2, image_ref = $3, spec = $4, requester_id = $5, status = $6,
			approval_id = '', note = '', updated_at = now() WHERE id = $1 RETURNING `+deployCols,
			prev.ID, d.Name, d.ImageRef, d.Spec, d.RequesterID, ConnectorInReview))
		return mapErr(err)
	})
	return out, err
}

// ConnectorDeployTransition moves a crew copy from one of From to To,
// setting the fields given. ErrConflict when it is in none of From.
type ConnectorDeployTransition struct {
	ID              string
	From            []string
	To              string
	ApprovalID      *string
	MergeRequestURL *string
	Note            *string
}

// TransitionConnectorDeploy applies t.
func (s *Store) TransitionConnectorDeploy(ctx context.Context, t ConnectorDeployTransition) (ConnectorDeploy, error) {
	d, err := scanDeploy(s.pool.QueryRow(ctx, `UPDATE connector_deploy SET status = $3,
		approval_id = COALESCE($4, approval_id), merge_request_url = COALESCE($5, merge_request_url), note = COALESCE($6, note),
		updated_at = now() WHERE id = $1 AND status = ANY($2) RETURNING `+deployCols,
		t.ID, t.From, t.To, t.ApprovalID, t.MergeRequestURL, t.Note))
	if errors.Is(err, ErrNotFound) {
		var exists bool
		if s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM connector_deploy WHERE id = $1)`, t.ID).Scan(&exists) == nil && exists {
			return d, ErrConflict
		}
	}
	return d, mapErr(err)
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
