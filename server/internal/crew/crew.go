// Package crew holds crews (requirement 24, ADR 0007): shared workspaces
// with members by directory group or person, their own namespace, service
// identity, model gateway key, budget and tool grants, a policy ceiling that
// can only narrow the organisation's approval policy (requirement 41), and
// the sessions their members share with them.
//
// Crew roles (member, maintainer) decide who may see, steer and manage a
// crew. They are never approval roles: approvals still route by the
// organisation's policy and directory groups, with separation of duties.
package crew

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/hitl"
	"github.com/thehaymaker/kagent-porcelain/server/internal/kagent"
	"github.com/thehaymaker/kagent-porcelain/server/internal/policy"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// Errors the API layer maps to status codes.
var (
	ErrPermission = errors.New("permission denied")
	ErrInvalid    = errors.New("invalid")
	ErrArchived   = errors.New("the crew is archived")
	ErrNotFound   = store.ErrNotFound
)

// Audit event types. Clients filter on the "crew." prefix.
const (
	EventCreated         = "crew.created"
	EventUpdated         = "crew.updated"
	EventArchived        = "crew.archived"
	EventProvisioned     = "crew.provisioned"
	EventProvisionFailed = "crew.provision_failed"
	EventMemberAdded     = "crew.member_added"
	EventMemberRemoved   = "crew.member_removed"
	EventGrantsSet       = "crew.grants_set"
	EventBudgetSet       = "crew.budget_set"
	EventCeilingSet      = "crew.ceiling_set"
	// EventStartPolicySet: who may start the crew's bots changed (P5.13).
	EventStartPolicySet = "crew.start_policy_set"
	// EventModelsSet: the models the crew's bots may run on changed (P0.11).
	EventModelsSet       = "crew.models_set"
	EventSessionShared   = "crew.session_shared"
	EventSessionUnshared = "crew.session_unshared"
	EventSessionSteered  = "crew.session_steered"
)

// Role is a role within one crew. The zero value means not a member.
type Role string

const (
	None       Role = ""
	Member     Role = store.CrewRoleMember
	Maintainer Role = store.CrewRoleMaint
)

func (r Role) atLeast(o Role) bool { return rank[r] >= rank[o] }

var rank = map[Role]int{None: 0, Member: 1, Maintainer: 2}

// Actor is the signed-in person acting, with what their Workbench roles
// allow. The API layer fills it from the caller and authz.
type Actor struct {
	ID       string
	Groups   []string
	Surface  string
	Platform bool
	Auditor  bool
}

// Sessions is the part of kagent crews use.
type Sessions interface {
	Session(ctx context.Context, asPrincipal, sessionID string) (kagent.SessionInfo, error)
	Send(ctx context.Context, asPrincipal, actorID, agent string, msg hitl.Message) error
}

// Service is the crew domain.
type Service struct {
	Store       *store.Store
	Audit       audit.Recorder
	Org         policy.Policy
	Kagent      Sessions
	Provisioner *Provisioner
	// BotCrew names the crew of the bot running a session, or "" when no
	// bot is. The bots component provides it; nil means only sessions
	// shared with a crew are the crew's (SessionCeilings).
	BotCrew func(ctx context.Context, sessionID string) (string, error)
	// DefaultBudgetCents caps, at the model gateway, the key of a crew that
	// has no budget of its own; zero leaves such a crew's key uncapped.
	DefaultBudgetCents int64
	// Models is the organisation's model list (crews.liteLLM.models): the
	// gateway aliases a crew may allow its bots. Empty: no list, and no
	// crew's models are restricted. DefaultModel (crews.liteLLM.agentModel)
	// is what a bot that names no model runs on; every crew allows it.
	Models       []string
	DefaultModel string
	Log          *slog.Logger
}

func (s *Service) log() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.Default()
}

var slugRE = regexp.MustCompile(`^[a-z][a-z0-9-]{0,38}[a-z0-9]$`)

// Namespace is a crew's Kubernetes namespace.
func Namespace(slug string) string { return "crew-" + slug }

// RoleOf resolves a person's role in a crew from their own membership and
// their directory groups. The highest role wins.
func (s *Service) RoleOf(ctx context.Context, personID string, groups []string, crewID string) (Role, error) {
	roles, err := s.roles(ctx, personID, groups)
	if err != nil {
		return None, err
	}
	return roles[crewID], nil
}

func (s *Service) roles(ctx context.Context, personID string, groups []string) (map[string]Role, error) {
	rows, err := s.Store.MembershipsFor(ctx, personID, groups)
	if err != nil {
		return nil, err
	}
	out := map[string]Role{}
	for _, m := range rows {
		if r := Role(m.Role); !out[m.CrewID].atLeast(r) {
			out[m.CrewID] = r
		}
	}
	return out, nil
}

// load returns a crew and the actor's role in it, refusing people who may
// not see it. Platform engineers and auditors see every crew.
func (s *Service) load(ctx context.Context, a Actor, id string) (store.Crew, Role, error) {
	c, err := s.Store.GetCrew(ctx, id)
	if err != nil {
		return c, None, err
	}
	role, err := s.RoleOf(ctx, a.ID, a.Groups, id)
	if err != nil {
		return c, None, err
	}
	if role == None && !a.Platform && !a.Auditor {
		return c, None, ErrNotFound
	}
	return c, role, nil
}

// manage loads a live crew the actor may manage: a maintainer or a platform engineer.
func (s *Service) manage(ctx context.Context, a Actor, id string) (store.Crew, Role, error) {
	c, role, err := s.load(ctx, a, id)
	if err != nil {
		return c, role, err
	}
	if !role.atLeast(Maintainer) && !a.Platform {
		return c, role, fmt.Errorf("%w: only the crew's maintainers manage it", ErrPermission)
	}
	if c.Archived {
		return c, role, ErrArchived
	}
	return c, role, nil
}

// platform loads a live crew for a platform-only change.
func (s *Service) platform(ctx context.Context, a Actor, id, what string) (store.Crew, Role, error) {
	if !a.Platform {
		return store.Crew{}, None, fmt.Errorf("%w: only platform engineers %s", ErrPermission, what)
	}
	c, role, err := s.load(ctx, a, id)
	if err == nil && c.Archived {
		err = ErrArchived
	}
	return c, role, err
}

func (s *Service) record(ctx context.Context, a Actor, typ string, c store.Crew, summary string, detail map[string]any) {
	if detail == nil {
		detail = map[string]any{}
	}
	detail["crewId"] = c.ID
	detail["crewSlug"] = c.Slug
	s.Audit.Record(ctx, store.AuditEvent{Type: typ, ActorID: a.ID, Surface: a.Surface, Summary: summary, Detail: detail})
}

// NewCrew is what Create needs.
type NewCrew struct {
	Slug        string
	Name        string
	Description string
	Members     []store.CrewMember
	// Owners, when set, are the crew's maintainers instead of its creator
	// (Platform admins own the Platform crew, P1.24).
	Owners []store.CrewMember
	// MonthlyBudgetCents, when above zero, is the crew's budget from the
	// start, before its gateway key is issued.
	MonthlyBudgetCents int64
	// Grants are the tools the crew's bots may use from the start.
	Grants []store.CrewToolGrant
}

// Create makes a crew and runs its provisioning plan. Only platform
// engineers create crews; the creator becomes a maintainer. A crew whose
// provisioning fails is still created, marked failed, and can be
// provisioned again.
func (s *Service) Create(ctx context.Context, a Actor, n NewCrew) (store.Crew, []string, error) {
	if !a.Platform {
		return store.Crew{}, nil, fmt.Errorf("%w: only platform engineers create crews", ErrPermission)
	}
	n.Slug = strings.TrimSpace(n.Slug)
	n.Name = strings.TrimSpace(n.Name)
	if !slugRE.MatchString(n.Slug) {
		return store.Crew{}, nil, fmt.Errorf("%w: a crew's slug is 2 to 40 lowercase letters, digits and dashes, starting with a letter", ErrInvalid)
	}
	if n.Name == "" {
		return store.Crew{}, nil, fmt.Errorf("%w: a crew needs a name", ErrInvalid)
	}
	members := []store.CrewMember{{Kind: store.CrewMemberPerson, Subject: a.ID, Role: store.CrewRoleMaint, AddedBy: a.ID}}
	if len(n.Owners) > 0 {
		members = nil
		for _, m := range n.Owners {
			m.AddedBy, m.Role = a.ID, store.CrewRoleMaint
			if err := checkMember(m); err != nil {
				return store.Crew{}, nil, err
			}
			members = append(members, m)
		}
	}
	if n.MonthlyBudgetCents < 0 {
		return store.Crew{}, nil, fmt.Errorf("%w: a budget cannot be negative", ErrInvalid)
	}
	for _, m := range n.Members {
		m.AddedBy = a.ID
		if err := checkMember(m); err != nil {
			return store.Crew{}, nil, err
		}
		if slices.ContainsFunc(members, func(o store.CrewMember) bool { return o.Kind == m.Kind && o.Subject == m.Subject }) {
			continue
		}
		members = append(members, m)
	}
	c, err := s.Store.CreateCrew(ctx, store.Crew{Slug: n.Slug, Name: n.Name, Description: n.Description, Namespace: Namespace(n.Slug), CreatedBy: a.ID}, members)
	if err != nil {
		return c, nil, err
	}
	s.record(ctx, a, EventCreated, c, "Created crew "+c.Name, map[string]any{"namespace": c.Namespace, "members": len(members)})
	if n.MonthlyBudgetCents > 0 {
		if err := s.Store.SetLimit(ctx, store.Limit{Subject: "crew", SubjectID: c.ID, MonthlyCents: n.MonthlyBudgetCents}); err != nil {
			return c, nil, err
		}
		s.record(ctx, a, EventBudgetSet, c, fmt.Sprintf("Set crew %s's monthly budget to $%.2f", c.Name, float64(n.MonthlyBudgetCents)/100),
			map[string]any{"monthlyCents": n.MonthlyBudgetCents})
	}
	if len(n.Grants) > 0 {
		if _, err := s.SetGrants(ctx, a, c.ID, n.Grants); err != nil {
			return c, nil, err
		}
	}
	c, steps := s.provision(ctx, a, c)
	return c, steps, nil
}

// Provision (re)runs a crew's provisioning plan. Platform engineers only.
func (s *Service) Provision(ctx context.Context, a Actor, id string) (store.Crew, []string, error) {
	c, _, err := s.platform(ctx, a, id, "provision crews")
	if err != nil {
		return c, nil, err
	}
	c, steps := s.provision(ctx, a, c)
	return c, steps, nil
}

func (s *Service) provision(ctx context.Context, a Actor, c store.Crew) (store.Crew, []string) {
	budget, err := s.KeyBudget(ctx, c)
	if err != nil {
		return c, []string{"Failed: read the crew's budget: " + err.Error()}
	}
	models, err := s.KeyModels(ctx, c.ID)
	if err != nil {
		return c, []string{"Failed: read the crew's allowed models: " + err.Error()}
	}
	res, err := s.Provisioner.Provision(ctx, c, budget, models...)
	if errors.Is(err, ErrNotConfigured) {
		// Left pending: the record is usable, and the platform team can
		// provision once the cluster side is configured.
		return c, []string{"Provisioning is not configured; the crew stays pending"}
	}
	state, errText, typ, summary := store.CrewReady, "", EventProvisioned, "Provisioned crew "+c.Name
	if err != nil {
		state, errText, typ, summary = store.CrewFailed, err.Error(), EventProvisionFailed, "Provisioning crew "+c.Name+" failed"
		s.log().WarnContext(ctx, "crew provisioning failed", "crew", c.ID, "error", err)
		res.Steps = append(res.Steps, "Failed: "+errText)
	}
	updated, uerr := s.Store.SetCrewProvisioning(ctx, c.ID, state, errText, res.ServiceAccount, res.KeyRef)
	if uerr == nil {
		c = updated
	}
	s.record(ctx, a, typ, c, summary, map[string]any{"steps": res.Steps, "error": errText,
		"gcpServiceAccount": res.ServiceAccount, "litellmKeyRef": res.KeyRef})
	return c, res.Steps
}

// View is a crew as one actor sees it.
type View struct {
	Crew    store.Crew
	Role    Role
	Members []store.CrewMember
	Grants  []store.CrewToolGrant
}

// Get returns a crew with its members and grants.
func (s *Service) Get(ctx context.Context, a Actor, id string) (View, error) {
	c, role, err := s.load(ctx, a, id)
	if err != nil {
		return View{}, err
	}
	members, err := s.Store.CrewMembers(ctx, id)
	if err != nil {
		return View{}, err
	}
	grants, err := s.Store.CrewToolGrants(ctx, id)
	if err != nil {
		return View{}, err
	}
	return View{Crew: c, Role: role, Members: members, Grants: grants}, nil
}

// List returns crews the actor belongs to, or every crew for platform
// engineers and auditors unless mine is set, with the actor's role in each.
func (s *Service) List(ctx context.Context, a Actor, mine, includeArchived bool, p store.Page) ([]store.Crew, map[string]Role, error) {
	roles, err := s.roles(ctx, a.ID, a.Groups)
	if err != nil {
		return nil, nil, err
	}
	f := store.CrewFilter{IncludeArchived: includeArchived}
	if mine || (!a.Platform && !a.Auditor) {
		f.IDs = make([]string, 0, len(roles))
		for id := range roles {
			f.IDs = append(f.IDs, id)
		}
	}
	crews, err := s.Store.ListCrews(ctx, f, p)
	return crews, roles, err
}

// Update renames or redescribes a crew. Maintainers and platform engineers.
func (s *Service) Update(ctx context.Context, a Actor, id, name, description string) (store.Crew, error) {
	c, _, err := s.manage(ctx, a, id)
	if err != nil {
		return c, err
	}
	if name = strings.TrimSpace(name); name == "" {
		name = c.Name
	}
	updated, err := s.Store.UpdateCrew(ctx, id, name, description)
	if err != nil {
		return c, err
	}
	s.record(ctx, a, EventUpdated, updated, "Updated crew "+updated.Name, map[string]any{"name": name, "description": description})
	return updated, nil
}

// Archive archives a crew. Its namespace, service account and key are left
// for the platform team to remove through GitOps; Workbench stops granting
// access through it at once.
func (s *Service) Archive(ctx context.Context, a Actor, id string) (store.Crew, error) {
	c, _, err := s.platform(ctx, a, id, "archive crews")
	if err != nil {
		return c, err
	}
	c, err = s.Store.ArchiveCrew(ctx, id)
	if err != nil {
		return c, err
	}
	s.record(ctx, a, EventArchived, c, "Archived crew "+c.Name, nil)
	// Its key stops paying for calls at once (a budget of zero).
	s.SyncKey(ctx, c.ID)
	return c, nil
}

func checkMember(m store.CrewMember) error {
	if m.Kind != store.CrewMemberGroup && m.Kind != store.CrewMemberPerson {
		return fmt.Errorf("%w: a member is a directory group or a person", ErrInvalid)
	}
	if strings.TrimSpace(m.Subject) == "" {
		return fmt.Errorf("%w: a member needs a group name or a person", ErrInvalid)
	}
	if m.Role != store.CrewRoleMember && m.Role != store.CrewRoleMaint {
		return fmt.Errorf("%w: a member's role is member or maintainer", ErrInvalid)
	}
	return nil
}

// AddMember adds a group or person, or changes their role. Maintainers and
// platform engineers.
func (s *Service) AddMember(ctx context.Context, a Actor, crewID string, m store.CrewMember) ([]store.CrewMember, error) {
	c, _, err := s.manage(ctx, a, crewID)
	if err != nil {
		return nil, err
	}
	m.AddedBy = a.ID
	if err := checkMember(m); err != nil {
		return nil, err
	}
	if err := s.Store.AddCrewMember(ctx, crewID, m); err != nil {
		return nil, err
	}
	s.record(ctx, a, EventMemberAdded, c, fmt.Sprintf("Added %s %s to crew %s as %s", m.Kind, m.Subject, c.Name, m.Role),
		map[string]any{"kind": m.Kind, "subject": m.Subject, "role": m.Role})
	return s.Store.CrewMembers(ctx, crewID)
}

// RemoveMember removes a group or person. A crew keeps at least one
// maintainer row, so someone besides the platform team can manage it.
func (s *Service) RemoveMember(ctx context.Context, a Actor, crewID, kind, subject string) ([]store.CrewMember, error) {
	c, _, err := s.manage(ctx, a, crewID)
	if err != nil {
		return nil, err
	}
	members, err := s.Store.CrewMembers(ctx, crewID)
	if err != nil {
		return nil, err
	}
	maintainers := 0
	removingMaintainer := false
	for _, m := range members {
		if m.Role == store.CrewRoleMaint {
			maintainers++
			if m.Kind == kind && m.Subject == subject {
				removingMaintainer = true
			}
		}
	}
	if removingMaintainer && maintainers == 1 {
		return nil, fmt.Errorf("%w: a crew needs at least one maintainer; add another first", ErrInvalid)
	}
	if err := s.Store.RemoveCrewMember(ctx, crewID, kind, subject); err != nil {
		return nil, err
	}
	s.record(ctx, a, EventMemberRemoved, c, fmt.Sprintf("Removed %s %s from crew %s", kind, subject, c.Name),
		map[string]any{"kind": kind, "subject": subject})
	return s.Store.CrewMembers(ctx, crewID)
}

// SetGrants replaces which tool servers and tools the crew's bots may use.
// Granting tools widens what bots can do, so it is for platform engineers.
func (s *Service) SetGrants(ctx context.Context, a Actor, crewID string, grants []store.CrewToolGrant) ([]store.CrewToolGrant, error) {
	c, _, err := s.platform(ctx, a, crewID, "grant tools to crews")
	if err != nil {
		return nil, err
	}
	for i, g := range grants {
		g.Server, g.Tool = strings.TrimSpace(g.Server), strings.TrimSpace(g.Tool)
		if g.Tool == "" {
			g.Tool = "*"
		}
		if g.Server == "" {
			return nil, fmt.Errorf("%w: a grant names a tool server", ErrInvalid)
		}
		grants[i] = g
	}
	if err := s.Store.SetCrewToolGrants(ctx, crewID, a.ID, grants); err != nil {
		return nil, err
	}
	list := make([]string, len(grants))
	for i, g := range grants {
		list[i] = g.Server + "/" + g.Tool
	}
	s.record(ctx, a, EventGrantsSet, c, "Set the tools crew "+c.Name+" may use", map[string]any{"grants": list})
	return s.Store.CrewToolGrants(ctx, crewID)
}

// Allowed reports whether a crew's bots may call a tool on a server: it
// must be granted and not denied by the crew's ceiling.
func (s *Service) Allowed(ctx context.Context, crewID, server, tool string) (bool, error) {
	grants, err := s.Store.CrewToolGrants(ctx, crewID)
	if err != nil {
		return false, err
	}
	if !slices.ContainsFunc(grants, func(g store.CrewToolGrant) bool { return g.Server == server && (g.Tool == "*" || g.Tool == tool) }) {
		return false, nil
	}
	eff, err := s.EffectivePolicy(ctx, crewID)
	if err != nil {
		return false, err
	}
	return !eff.Denied(tool), nil
}

// MaxAutonomy is the crew's autonomy ceiling for its bots: suggest, draft
// or ready (the default is draft). It implements bot.CrewTools.
func (s *Service) MaxAutonomy(ctx context.Context, crewID string) (string, error) {
	c, err := s.ceiling(ctx, crewID)
	if err != nil {
		return "", err
	}
	return c.Ceiling.Autonomy(), nil
}

// SetBudget sets the crew's monthly budget. Zero removes it.
func (s *Service) SetBudget(ctx context.Context, a Actor, crewID string, cents int64) (store.Crew, error) {
	c, _, err := s.platform(ctx, a, crewID, "set crew budgets")
	if err != nil {
		return c, err
	}
	if cents < 0 {
		return c, fmt.Errorf("%w: a budget cannot be negative", ErrInvalid)
	}
	if cents == 0 {
		err = s.Store.DeleteLimit(ctx, "crew", crewID)
		if errors.Is(err, store.ErrNotFound) {
			err = nil
		}
	} else {
		err = s.Store.SetLimit(ctx, store.Limit{Subject: "crew", SubjectID: crewID, MonthlyCents: cents})
	}
	if err != nil {
		return c, err
	}
	s.record(ctx, a, EventBudgetSet, c, fmt.Sprintf("Set crew %s's monthly budget to $%.2f", c.Name, float64(cents)/100),
		map[string]any{"monthlyCents": cents})
	s.SyncKey(ctx, crewID)
	return c, nil
}

// KeyBudget is what a crew's gateway key may spend a month: its budget,
// else DefaultBudgetCents, else no cap. An archived crew's key may spend
// nothing.
func (s *Service) KeyBudget(ctx context.Context, c store.Crew) (KeyBudget, error) {
	if c.Archived {
		return KeyBudget{Capped: true}, nil
	}
	limits, err := s.Store.Limits(ctx)
	if err != nil {
		return KeyBudget{}, err
	}
	for _, l := range limits {
		// A stored limit of zero (UsageService.SetLimit can set one) is a
		// crew that may spend nothing, as the Usage page counts it.
		if l.Subject == "crew" && l.SubjectID == c.ID {
			return KeyBudget{Capped: true, MonthlyCents: l.MonthlyCents}, nil
		}
	}
	if s.DefaultBudgetCents > 0 {
		return KeyBudget{Capped: true, MonthlyCents: s.DefaultBudgetCents}, nil
	}
	return KeyBudget{}, nil
}

// SyncKey brings one crew's gateway key and ModelConfig in line with its
// budget, now rather than at the reconciler's next pass. A failure is
// logged, and the reconciler tries again.
func (s *Service) SyncKey(ctx context.Context, crewID string) {
	c, err := s.Store.GetCrew(ctx, crewID)
	if err == nil {
		err = s.syncGateway(ctx, c)
	}
	if err != nil {
		s.log().WarnContext(ctx, "crew model gateway key not updated; the reconciler will retry", "crew", crewID, "error", err)
	}
}

func (s *Service) syncGateway(ctx context.Context, c store.Crew) error {
	if s.Provisioner == nil || s.Provisioner.Keys == nil || c.ProvisionState != store.CrewReady {
		return nil
	}
	budget, err := s.KeyBudget(ctx, c)
	if err != nil {
		return err
	}
	models, err := s.KeyModels(ctx, c.ID)
	if err != nil {
		return err
	}
	_, err = s.Provisioner.SyncGateway(ctx, c, budget, models...)
	return err
}

// syncBots copies the bot pack's prerequisites into a provisioned crew's
// namespace (Provisioner.SyncBots).
func (s *Service) syncBots(ctx context.Context, c store.Crew) error {
	if s.Provisioner == nil || s.Provisioner.Bots == nil || c.ProvisionState != store.CrewReady {
		return nil
	}
	_, err := s.Provisioner.SyncBots(ctx, c)
	return err
}

// SyncGateways runs SyncKey for every provisioned crew, archived ones
// included, so budgets changed outside the crew page, a gateway whose
// database was replaced, and crews provisioned before phase 0 all come
// into line. It also copies the bot pack's prerequisites into every
// provisioned crew's namespace (P1.18), so crews made before the platform
// had them, and platform changes, reach every crew. It returns how many
// crews failed.
func (s *Service) SyncGateways(ctx context.Context) int {
	if s.Provisioner == nil || (s.Provisioner.Keys == nil && s.Provisioner.Bots == nil && s.Provisioner.Credentials == nil) {
		return 0
	}
	failed := 0
	var namespaces []string
	defer func() {
		// One policy change for every crew, so the credential provider
		// restarts at most once a pass (and only when an entry was added).
		if s.Provisioner.Credentials != nil && len(namespaces) > 0 {
			if _, err := s.Provisioner.Credentials.Allow(ctx, namespaces); err != nil && !errors.Is(err, ErrNoCredentialProvider) {
				s.log().WarnContext(ctx, "credential provider policy not in line", "error", err)
			}
		}
	}()
	for page := (store.Page{Size: 200}); ; page.Offset += page.Size {
		crews, err := s.Store.ListCrews(ctx, store.CrewFilter{IncludeArchived: true}, page)
		if err != nil {
			s.log().ErrorContext(ctx, "list crews for the model gateway", "error", err)
			return failed + 1
		}
		for _, c := range crews {
			if c.ProvisionState == store.CrewReady && !c.Archived {
				namespaces = append(namespaces, c.Namespace)
			}
			gerr := s.syncGateway(ctx, c)
			if gerr != nil {
				s.log().WarnContext(ctx, "crew model gateway key not in line", "crew", c.ID, "error", gerr)
			}
			berr := s.syncBots(ctx, c)
			if berr != nil {
				s.log().WarnContext(ctx, "crew bot prerequisites not in line", "crew", c.ID, "namespace", c.Namespace, "error", berr)
			}
			if gerr != nil || berr != nil {
				failed++
			}
		}
		if len(crews) < page.Size {
			return failed
		}
	}
}

// GatewayReconciler runs SyncGateways at start and then every Interval
// (default 10 minutes), as a controller-runtime Runnable: crews' gateway
// keys and ModelConfigs, and their copies of the bot pack's prerequisites.
type GatewayReconciler struct {
	Service  *Service
	Interval time.Duration
	// After, if set, runs after each pass, once every crew's prerequisites
	// are copied: the bots' Agents are applied there (P1.29).
	After func(ctx context.Context)
}

// Start implements controller-runtime's Runnable.
func (r GatewayReconciler) Start(ctx context.Context) error {
	interval := r.Interval
	if interval <= 0 {
		interval = 10 * time.Minute
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		r.Service.SyncGateways(ctx)
		if r.After != nil {
			r.After(ctx)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}

// Budget returns a crew's monthly budget in cents, zero for none.
func (s *Service) Budget(ctx context.Context, crewID string) (int64, error) {
	limits, err := s.Store.Limits(ctx)
	if err != nil {
		return 0, err
	}
	for _, l := range limits {
		if l.Subject == "crew" && l.SubjectID == crewID {
			return l.MonthlyCents, nil
		}
	}
	return 0, nil
}

// StoredCeiling is a ceiling with who last set it.
type StoredCeiling struct {
	Ceiling Ceiling
	store.StoredCeiling
}

// GetCeiling returns a crew's policy ceiling.
func (s *Service) GetCeiling(ctx context.Context, a Actor, crewID string) (StoredCeiling, error) {
	if _, _, err := s.load(ctx, a, crewID); err != nil {
		return StoredCeiling{}, err
	}
	return s.ceiling(ctx, crewID)
}

func (s *Service) ceiling(ctx context.Context, crewID string) (StoredCeiling, error) {
	raw, err := s.Store.CrewPolicyCeiling(ctx, crewID)
	if err != nil {
		return StoredCeiling{}, err
	}
	out := StoredCeiling{StoredCeiling: raw}
	if err := json.Unmarshal(raw.Ceiling, &out.Ceiling); err != nil {
		return out, fmt.Errorf("crew %s: stored ceiling: %w", crewID, err)
	}
	return out, nil
}

// SetCeiling validates and stores a crew's ceiling. Maintainers and
// platform engineers; a ceiling that would widen the organisation's policy
// is refused with ErrWidens.
func (s *Service) SetCeiling(ctx context.Context, a Actor, crewID string, c Ceiling) (StoredCeiling, error) {
	if c.StartPolicy == nil {
		// A caller that does not know the start policy (the ceiling form,
		// an older client) keeps it rather than resetting it to the default.
		cur, err := s.ceiling(ctx, crewID)
		if err != nil {
			return StoredCeiling{}, err
		}
		c.StartPolicy = cur.Ceiling.StartPolicy
	}
	if c.AllowedModels == nil {
		// The ceiling form does not carry the allowed models
		// (SetAllowedModels sets them); keep them.
		cur, err := s.ceiling(ctx, crewID)
		if err != nil {
			return StoredCeiling{}, err
		}
		c.AllowedModels = cur.Ceiling.AllowedModels
	}
	return s.setCeiling(ctx, a, crewID, c, EventCeilingSet, "policy ceiling")
}

// EffectivePolicy is the organisation's policy narrowed by the crew's
// ceiling: what the crew's bots run under.
func (s *Service) EffectivePolicy(ctx context.Context, crewID string) (Effective, error) {
	c, err := s.ceiling(ctx, crewID)
	if err != nil {
		return Effective{}, err
	}
	return c.Ceiling.Effective(s.Org), nil
}

// ShareSession shares one of the actor's own sessions with a crew they
// belong to. Sessions are personal until shared: nothing is visible to the
// crew by default. shareToken, if given, is a read-only kagent share token
// members use to read the transcript.
func (s *Service) ShareSession(ctx context.Context, a Actor, crewID, sessionID, shareToken string) (store.CrewSession, error) {
	c, role, err := s.load(ctx, a, crewID)
	if err != nil {
		return store.CrewSession{}, err
	}
	if c.Archived {
		return store.CrewSession{}, ErrArchived
	}
	if !role.atLeast(Member) {
		return store.CrewSession{}, fmt.Errorf("%w: only members share sessions with a crew", ErrPermission)
	}
	if sessionID == "" {
		return store.CrewSession{}, fmt.Errorf("%w: which session?", ErrInvalid)
	}
	info, err := s.Kagent.Session(ctx, a.ID, sessionID)
	if err != nil {
		return store.CrewSession{}, fmt.Errorf("%w: session %s not found", ErrNotFound, sessionID)
	}
	if info.Creator != a.ID {
		return store.CrewSession{}, fmt.Errorf("%w: only a session's creator shares it with a crew", ErrPermission)
	}
	cs, err := s.Store.ShareCrewSession(ctx, store.CrewSession{CrewID: crewID, SessionID: sessionID, Agent: info.Agent,
		CreatorID: info.Creator, AddedBy: a.ID, ShareToken: shareToken})
	if err != nil {
		return cs, err
	}
	s.Audit.Record(ctx, store.AuditEvent{Type: EventSessionShared, ActorID: a.ID, Surface: a.Surface, SessionID: sessionID,
		Summary: "Shared a conversation with crew " + c.Name, Detail: map[string]any{"crewId": c.ID, "crewSlug": c.Slug, "agent": info.Agent}})
	return cs, nil
}

// UnshareSession takes a session back out of a crew. Its creator, the
// crew's maintainers and platform engineers may.
func (s *Service) UnshareSession(ctx context.Context, a Actor, crewID, sessionID string) error {
	c, role, err := s.load(ctx, a, crewID)
	if err != nil {
		return err
	}
	shared, err := s.sharedIn(ctx, crewID, sessionID)
	if err != nil {
		return err
	}
	if shared.CreatorID != a.ID && !role.atLeast(Maintainer) && !a.Platform {
		return fmt.Errorf("%w: only the session's creator or a maintainer unshares it", ErrPermission)
	}
	if err := s.Store.UnshareCrewSession(ctx, crewID, sessionID); err != nil {
		return err
	}
	s.Audit.Record(ctx, store.AuditEvent{Type: EventSessionUnshared, ActorID: a.ID, Surface: a.Surface, SessionID: sessionID,
		OnBehalfOfID: shared.CreatorID, Summary: "Took a conversation out of crew " + c.Name, Detail: map[string]any{"crewId": c.ID, "crewSlug": c.Slug}})
	return nil
}

func (s *Service) sharedIn(ctx context.Context, crewID, sessionID string) (store.CrewSession, error) {
	list, err := s.Store.SessionCrews(ctx, sessionID)
	if err != nil {
		return store.CrewSession{}, err
	}
	for _, cs := range list {
		if cs.CrewID == crewID {
			return cs, nil
		}
	}
	return store.CrewSession{}, ErrNotFound
}

// ListSessions lists the sessions shared with a crew. Share tokens are
// returned only to members.
func (s *Service) ListSessions(ctx context.Context, a Actor, crewID string, p store.Page) ([]store.CrewSession, error) {
	_, role, err := s.load(ctx, a, crewID)
	if err != nil {
		return nil, err
	}
	list, err := s.Store.CrewSessions(ctx, crewID, p)
	if err != nil {
		return nil, err
	}
	if role == None {
		for i := range list {
			list[i].ShareToken = ""
		}
	}
	return list, nil
}

// CanSee reports whether a person may read a session through a crew: it is
// shared with a crew they belong to. Archived crews still count, so their
// history stays readable to their members. The creator's own access does
// not come through here.
func (s *Service) CanSee(ctx context.Context, personID string, groups []string, sessionID string) (bool, error) {
	_, ok, err := s.crewFor(ctx, personID, groups, sessionID, Member, true)
	return ok, err
}

// CanSteer reports whether a person may send messages into a session
// through a crew: it is shared with a live crew they belong to.
func (s *Service) CanSteer(ctx context.Context, personID string, groups []string, sessionID string) (bool, error) {
	_, ok, err := s.crewFor(ctx, personID, groups, sessionID, Member, false)
	return ok, err
}

func (s *Service) crewFor(ctx context.Context, personID string, groups []string, sessionID string, min Role, archivedOK bool) (store.CrewSession, bool, error) {
	shared, err := s.Store.SessionCrews(ctx, sessionID)
	if err != nil || len(shared) == 0 {
		return store.CrewSession{}, false, err
	}
	roles, err := s.roles(ctx, personID, groups)
	if err != nil {
		return store.CrewSession{}, false, err
	}
	for _, cs := range shared {
		if !roles[cs.CrewID].atLeast(min) {
			continue
		}
		if !archivedOK {
			c, err := s.Store.GetCrew(ctx, cs.CrewID)
			if err != nil {
				return store.CrewSession{}, false, err
			}
			if c.Archived {
				continue
			}
		}
		return cs, true, nil
	}
	return store.CrewSession{}, false, nil
}

// Steer sends a member's message into a crew session. kagent sees the
// session's creator as the principal, since kagent partitions sessions by
// creator, and the member as the actor; the audit trail records both.
// Steering never decides an approval: a paused call is still decided only
// through ApprovalService, by whoever the policy routes it to.
func (s *Service) Steer(ctx context.Context, a Actor, crewID, sessionID, taskID, text string) error {
	c, role, err := s.load(ctx, a, crewID)
	if err != nil {
		return err
	}
	if c.Archived {
		return ErrArchived
	}
	if !role.atLeast(Member) {
		return fmt.Errorf("%w: only the crew's members steer its sessions", ErrPermission)
	}
	if strings.TrimSpace(text) == "" {
		return fmt.Errorf("%w: say something", ErrInvalid)
	}
	cs, err := s.sharedIn(ctx, crewID, sessionID)
	if err != nil {
		return err
	}
	// Steering never decides an approval (ADR 0007): whoever steers is
	// recorded first, so every approval the session raises from here on
	// (and every one still pending) names them as someone who may not
	// decide it (review M18).
	if a.ID != cs.CreatorID {
		if err := s.Store.RecordSteer(ctx, sessionID, a.ID); err != nil {
			return fmt.Errorf("record who steered the session: %w", err)
		}
	}
	msg := hitl.Message{MessageID: store.NewID("msg"), ContextID: sessionID, TaskID: taskID, Role: "user",
		Parts:    []hitl.Part{{Text: text}},
		Metadata: map[string]any{"workbench.dev/crew": c.ID, "workbench.dev/sent-by": a.ID}}
	if err := s.Kagent.Send(ctx, cs.CreatorID, a.ID, cs.Agent, msg); err != nil {
		return fmt.Errorf("send to the session: %w", err)
	}
	s.Audit.Record(ctx, store.AuditEvent{Type: EventSessionSteered, ActorID: a.ID, OnBehalfOfID: cs.CreatorID, Surface: a.Surface,
		SessionID: sessionID, TaskID: taskID, Summary: "Sent a message into a crew " + c.Name + " conversation",
		Detail: map[string]any{"crewId": c.ID, "crewSlug": c.Slug, "agent": cs.Agent, "chars": len(text)}})
	return nil
}

// ValidSlug reports whether s may be a crew's slug: 2 to 40 lowercase
// letters, digits and dashes, starting with a letter.
func ValidSlug(s string) bool { return slugRE.MatchString(s) }
