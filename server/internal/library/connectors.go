package library

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// Connector listings (P4.7). A connector is an MCP server entry. Its scope
// is who may use it: personal is the maker's own chats, crew is the crew's
// bots and people, organisation is everyone once the platform group has
// reviewed it. The listing also shows what a test call to each tool
// returned, and whether the crew has stored the secret the connector needs.

// Audit event types for connector listings.
const (
	EntryScopeChanged = "library.entry_scope_changed"
	ToolsChecked      = "library.tools_checked"
)

// maxCheckSummary bounds a tool check's one-line summary.
const maxCheckSummary = 300

// ConnectorSecret is a secret an MCP server version needs, and whether the
// crew that owns the entry has stored it. Never the value.
type ConnectorSecret struct {
	Name   string
	Origin string
	// CrewID is the crew whose secret store holds it; empty unless the
	// entry is a crew's.
	CrewID string
	Stored bool
	SetAt  time.Time
	SetBy  string
	// NeedsReconnect: a tool check was refused with this secret since it
	// was last stored.
	NeedsReconnect bool
}

// ToolCheckInput is one test call's result.
type ToolCheckInput struct {
	Tool      string
	Outcome   string
	Summary   string
	LatencyMS int
}

// ScopeMayChange reports whether an entry's scope can still change: only
// while no version has been sent for review. A review is for one audience,
// so a reviewed entry is shared more widely as a new entry.
func ScopeMayChange(versions []store.LibraryVersion) bool {
	for _, v := range versions {
		if v.SubmittedAt != nil || (v.Status != store.LibraryDraft && v.Status != store.LibraryRetired) {
			return false
		}
	}
	return true
}

// ChangeScope changes who may use an entry. The owner or a platform
// engineer may, under the same rules as creating it in the new scope.
func (s *Service) ChangeScope(ctx context.Context, c identity.Caller, id string, scope Scope, scopeID string) (Entry, error) {
	e, err := s.GetEntry(ctx, c, id)
	if err != nil {
		return Entry{}, err
	}
	if !s.mayEdit(c, e.LibraryEntry) {
		return Entry{}, fmt.Errorf("%w: only the entry's owner can change who may use it", ErrPermission)
	}
	if !ScopeMayChange(e.Versions) {
		return Entry{}, fmt.Errorf("%w: a version has been sent for review for the %s scope; to share it differently, add a new entry", ErrNotAllowed, e.Scope)
	}
	owner := c
	if c.ID != e.OwnerID {
		// A platform engineer changes it for the owner: a personal entry
		// stays the owner's.
		owner = identity.Caller{ID: e.OwnerID, Groups: c.Groups}
	}
	newID, err := s.checkScope(ctx, owner, scope, scopeID)
	if err != nil {
		return Entry{}, err
	}
	if string(scope) == e.Scope && newID == e.ScopeID {
		return e, nil
	}
	from := e.Scope
	updated, err := s.Store.SetLibraryEntryScope(ctx, id, string(scope), newID)
	if errors.Is(err, store.ErrConflict) {
		return Entry{}, fmt.Errorf("%w: a %s called %s already exists in that scope", store.ErrConflict, e.Kind, e.Name)
	}
	if err != nil {
		return Entry{}, err
	}
	s.Audit.Record(ctx, store.AuditEvent{Type: EntryScopeChanged, ActorID: c.ID, OnBehalfOfID: onBehalf(c.ID, e.OwnerID), Surface: c.Surface,
		Summary: fmt.Sprintf("Changed who may use %s %s from %s to %s", e.Kind, e.Name, from, scope),
		Detail:  map[string]any{"entryId": e.ID, "from": from, "fromScopeId": e.ScopeID, "to": string(scope), "toScopeId": newID}})
	return s.GetEntry(ctx, c, updated.ID)
}

func checkSummary(s string) (string, error) {
	s = strings.TrimSpace(s)
	if !utf8.ValidString(s) {
		return "", fmt.Errorf("%w: a check's summary must be text", ErrInvalid)
	}
	for _, r := range s {
		if unicode.IsControl(r) {
			return "", fmt.Errorf("%w: a check's summary is one line", ErrInvalid)
		}
	}
	if utf8.RuneCountInString(s) > maxCheckSummary {
		return "", fmt.Errorf("%w: a check's summary is at most %d characters", ErrInvalid, maxCheckSummary)
	}
	return s, nil
}

// RecordToolChecks stores what a test call to each named tool of an MCP
// server version returned, replacing the earlier result for those tools.
// The entry's owner, the version's author or a platform engineer may.
func (s *Service) RecordToolChecks(ctx context.Context, c identity.Caller, versionID string, in []ToolCheckInput) ([]store.LibraryToolCheck, error) {
	v, err := s.Store.GetLibraryVersion(ctx, versionID)
	if err != nil {
		return nil, err
	}
	e, err := s.Store.GetLibraryEntry(ctx, v.EntryID)
	if err != nil {
		return nil, err
	}
	if !s.mayView(ctx, c, e) {
		return nil, ErrNotFound
	}
	if !s.mayEdit(c, e) && c.ID != v.AuthorID {
		return nil, fmt.Errorf("%w: only the entry's owner can record tool checks", ErrPermission)
	}
	if Kind(e.Kind) != KindMCPServer {
		return nil, fmt.Errorf("%w: only an MCP server has tools to check", ErrInvalid)
	}
	if v.Status == store.LibraryRetired {
		return nil, fmt.Errorf("%w: %s is retired", ErrNotAllowed, v.Semver)
	}
	if len(in) == 0 {
		return nil, fmt.Errorf("%w: send at least one check", ErrInvalid)
	}
	var m MCPServerManifest
	if err := json.Unmarshal(v.Manifest, &m); err != nil {
		return nil, fmt.Errorf("%w: the version's manifest can't be read", ErrInvalid)
	}
	listed := map[string]bool{}
	for _, t := range m.Tools {
		listed[t.Name] = true
	}
	seen := map[string]bool{}
	checks := make([]store.LibraryToolCheck, 0, len(in))
	counts := map[string]int{}
	for _, ch := range in {
		switch {
		case !listed[ch.Tool]:
			return nil, fmt.Errorf("%w: %s %s has no tool called %q", ErrInvalid, e.Name, v.Semver, ch.Tool)
		case seen[ch.Tool]:
			return nil, fmt.Errorf("%w: tool %s is checked twice", ErrInvalid, ch.Tool)
		case ch.Outcome != store.ToolCheckPassed && ch.Outcome != store.ToolCheckFailed && ch.Outcome != store.ToolCheckSecretRejected:
			return nil, fmt.Errorf("%w: tool %s: outcome must be passed, failed or secret_rejected", ErrInvalid, ch.Tool)
		case ch.LatencyMS < 0:
			return nil, fmt.Errorf("%w: tool %s: latency can't be negative", ErrInvalid, ch.Tool)
		}
		summary, err := checkSummary(ch.Summary)
		if err != nil {
			return nil, err
		}
		seen[ch.Tool] = true
		counts[ch.Outcome]++
		checks = append(checks, store.LibraryToolCheck{VersionID: v.ID, Tool: ch.Tool, Outcome: ch.Outcome, Summary: summary,
			LatencyMS: ch.LatencyMS, CheckedBy: c.ID})
	}
	if err := s.Store.PutLibraryToolChecks(ctx, v.ID, checks); err != nil {
		return nil, err
	}
	// The audit record says which tools and how they went, not what came
	// back: a summary can quote the other system.
	s.Audit.Record(ctx, store.AuditEvent{Type: ToolsChecked, ActorID: c.ID, OnBehalfOfID: onBehalf(c.ID, e.OwnerID), Surface: c.Surface,
		Summary: fmt.Sprintf("Tested %d tool(s) of %s %s: %d passed, %d failed, %d refused the secret", len(checks), e.Name, v.Semver,
			counts[store.ToolCheckPassed], counts[store.ToolCheckFailed], counts[store.ToolCheckSecretRejected]),
		Detail: map[string]any{"entryId": e.ID, "versionId": v.ID, "passed": counts[store.ToolCheckPassed],
			"failed": counts[store.ToolCheckFailed], "secretRejected": counts[store.ToolCheckSecretRejected]}})
	all, err := s.Store.LibraryToolChecks(ctx, []string{v.ID})
	return all[v.ID], err
}

// connectorDetail fills in an MCP server entry's tool checks and secrets.
func (s *Service) connectorDetail(ctx context.Context, e *Entry) error {
	if Kind(e.Kind) != KindMCPServer || len(e.Versions) == 0 {
		return nil
	}
	ids := make([]string, len(e.Versions))
	for i, v := range e.Versions {
		ids[i] = v.ID
	}
	checks, err := s.Store.LibraryToolChecks(ctx, ids)
	if err != nil {
		return err
	}
	e.Checks = checks
	stored := map[string]store.CrewSecret{}
	crewID := ""
	if Scope(e.Scope) == ScopeCrew {
		crewID = e.ScopeID
		list, err := s.Store.CrewSecrets(ctx, crewID)
		if err != nil {
			return err
		}
		for _, cs := range list {
			stored[cs.Name] = cs
		}
	}
	e.Secrets = map[string][]ConnectorSecret{}
	for _, v := range e.Versions {
		var m MCPServerManifest
		if json.Unmarshal(v.Manifest, &m) != nil {
			continue
		}
		// The newest refusal: a secret stored after it has not been refused.
		var refused time.Time
		for _, ch := range checks[v.ID] {
			if ch.Outcome == store.ToolCheckSecretRejected && ch.CheckedAt.After(refused) {
				refused = ch.CheckedAt
			}
		}
		seen := map[string]bool{}
		for _, eg := range m.Egress {
			if eg.SecretRef == nil || seen[eg.SecretRef.Name] {
				continue
			}
			seen[eg.SecretRef.Name] = true
			cs := ConnectorSecret{Name: eg.SecretRef.Name, Origin: eg.Origin, CrewID: crewID}
			if have, ok := stored[cs.Name]; ok {
				cs.Stored, cs.SetAt, cs.SetBy = true, have.SetAt, have.SetBy
				cs.NeedsReconnect = refused.After(have.SetAt)
			}
			e.Secrets[v.ID] = append(e.Secrets[v.ID], cs)
		}
	}
	return nil
}
