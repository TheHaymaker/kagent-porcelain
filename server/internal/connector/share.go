package connector

import (
	"context"
	"fmt"
	"strings"

	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// Sharing a connector. Its maker shares a tested connector so that anyone
// in Workbench can find it and ask to add it to one of their crews. Sharing
// shows what the connector is (its tools and the hosts it calls), never a
// credential, and adds it nowhere: each crew that wants it asks, and that
// crew's own approval decides, with the crew's own secret.

// Audit event types.
const (
	AuditShared   = "connector.shared"
	AuditUnshared = "connector.unshared"
)

// Share shares a connector or stops sharing it. Only its maker (or a
// platform engineer) may, and only a connector whose every read-only tool
// passed on a build of its project's default branch is shared. Crews that
// already added it keep their copies when sharing stops.
func (s *Service) Share(ctx context.Context, c identity.Caller, id string, share bool) (View, error) {
	con, spec, deploys, err := s.get(ctx, c, id)
	if err != nil {
		return View{}, err
	}
	if c.ID != con.OwnerID && !s.platform(c) {
		return View{}, fmt.Errorf("%w: only %s's maker can share it", ErrConflict, con.Name)
	}
	if share {
		v, err := s.view(ctx, c, con, spec, deploys, 0)
		if err != nil {
			return View{}, err
		}
		if !v.Tested || !imageFrom(v.ImageRef, s.Config.DeployImagePrefixes) {
			return v, invalid("%s is shared once every read-only tool has passed on a build of the project's default branch (connector_test_copy with build default_branch)", con.Name)
		}
	}
	if con.Shared != share {
		if con, err = s.Store.SetConnectorShared(ctx, con.ID, share); err != nil {
			return View{}, err
		}
		typ, verb := AuditShared, "Shared"
		if !share {
			typ, verb = AuditUnshared, "Stopped sharing"
		}
		s.Audit.Record(ctx, store.AuditEvent{Type: typ, ActorID: c.ID, OnBehalfOfID: onBehalf(c.ID, con.OwnerID), Surface: c.Surface,
			Summary: fmt.Sprintf("%s the connector %s", verb, con.Name),
			Detail:  map[string]any{"connector": con.ID, "image": con.ImageRef, "origins": spec.Origins()}})
	}
	return s.view(ctx, c, con, spec, deploys, 0)
}

func onBehalf(actor, owner string) string {
	if actor == owner {
		return ""
	}
	return owner
}

// Summary is a connector in a list: what it is and where it stands, read
// from what is recorded, without looking at its test copy.
type Summary struct {
	ID          string `json:"connectorId"`
	Name        string `json:"name"`
	Description string `json:"description"`
	OwnerID     string `json:"ownerId"`
	// Mine: the person made it and tests it.
	Mine   bool `json:"mine"`
	Shared bool `json:"shared"`
	// Tested: every read-only tool passed on its current image.
	Tested bool `json:"tested"`
	// Tools are the read-only tools a crew's copy serves.
	Tools   []string `json:"tools"`
	Origins []string `json:"origins"`
	// NeedsCredential names the crew secret a crew's copy reads, if any.
	NeedsCredential string `json:"needsCredential,omitempty"`
	// Crews are the person's own crews that added it or asked to.
	Crews []CrewCopy `json:"crews"`
}

// List lists the connectors a person may see: their own, those their
// crews had or added, and everyone's shared ones. crewIDs are the
// person's crews; any they are not in are left out. query narrows by name
// or description.
func (s *Service) List(ctx context.Context, c identity.Caller, crewIDs []string, query string) ([]Summary, error) {
	var mine []string
	for _, id := range crewIDs {
		if r, err := s.role(ctx, c, id); err != nil {
			return nil, err
		} else if r != "" {
			mine = append(mine, id)
		}
	}
	list, err := s.Store.ListConnectors(ctx, store.ConnectorFilter{OwnerID: c.ID, CrewIDs: mine, Shared: true})
	if err != nil {
		return nil, err
	}
	query = strings.ToLower(strings.TrimSpace(query))
	out := []Summary{}
	for _, con := range list {
		spec, err := SpecFromJSON(con.Spec)
		if err != nil {
			continue
		}
		if query != "" && !strings.Contains(strings.ToLower(con.Name+" "+spec.Description), query) {
			continue
		}
		editor, err := s.mayEdit(ctx, c, con)
		if err != nil {
			return nil, err
		}
		checks, err := s.Store.ConnectorChecks(ctx, con.ID)
		if err != nil {
			return nil, err
		}
		_, tested := toolStates(spec, con, checks)
		sm := Summary{ID: con.ID, Name: con.Name, Description: spec.Description, OwnerID: con.OwnerID, Mine: editor, Shared: con.Shared,
			Tested: tested && imageFrom(con.ImageRef, s.Config.DeployImagePrefixes), Tools: []string{}, Origins: spec.Origins(), Crews: []CrewCopy{}}
		if !editor && !sm.Tested {
			// Someone else's connector between builds can't be added.
			if !con.Shared {
				continue
			}
		}
		for _, t := range spec.Served(false) {
			sm.Tools = append(sm.Tools, t.Name)
		}
		if spec.Credential != nil {
			sm.NeedsCredential = spec.Credential.Secret
		}
		deploys, err := s.Store.ConnectorDeploys(ctx, con.ID)
		if err != nil {
			return nil, err
		}
		for _, d := range deploys {
			if !containsString(mine, d.CrewID) {
				continue
			}
			sm.Crews = append(sm.Crews, CrewCopy{CrewID: d.CrewID, Crew: firstNonEmpty(s.crewSlug(ctx, d.CrewID), d.CrewID), Status: d.Status,
				ImageRef: d.ImageRef, MergeRequestURL: d.MergeRequestURL, Note: d.Note})
		}
		out = append(out, sm)
	}
	return out, nil
}

func containsString(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}
