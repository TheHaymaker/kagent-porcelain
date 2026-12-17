package api

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	wb "github.com/thehaymaker/kagent-porcelain/server/gen/workbench/v1"
	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/authz"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// A crew secret's limits. The name becomes a Secret in the crew's namespace,
// so it is a DNS label; the value is one line.
const (
	maxSecretValueBytes = 8192
	maxSecretPurpose    = 200
)

var secretNameRE = regexp.MustCompile(`^[a-z]([a-z0-9-]{0,61}[a-z0-9])?$`)

// secretSealID is the associated data a secret is sealed with. The prefix
// keeps a secret's ciphertext from ever opening as an integration's
// credential, which is sealed with the same key under its bare ID.
func secretSealID(id string) string { return "crew-secret/" + id }

// secretHint names a value without revealing it: the last four characters
// of a long one, and nothing of a short one.
func secretHint(value string) string {
	r := []rune(value)
	if len(r) < 12 {
		return "…"
	}
	return "…" + string(r[len(r)-4:])
}

// secretAccess is what the caller may do with a crew's secrets: see their
// names and add one (any member), and change any of them (a maintainer or a
// platform engineer). An archived or missing crew gives nothing.
func (s *Server) secretAccess(ctx context.Context, c identity.Caller, crewID string) (member, changeAny bool, err error) {
	crew, err := s.Store.GetCrew(ctx, crewID)
	if errors.Is(err, store.ErrNotFound) {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	if crew.Archived {
		return false, false, nil
	}
	if s.has(c, authz.PlatformEngineer) {
		return true, true, nil
	}
	ms, err := s.Store.MembershipsFor(ctx, c.ID, c.Groups)
	if err != nil {
		return false, false, err
	}
	for _, m := range ms {
		if m.CrewID != crewID {
			continue
		}
		member = true
		if m.Role == store.CrewRoleMaint {
			changeAny = true
		}
	}
	return member, changeAny, nil
}

func (p people) crewSecret(cs store.CrewSecret, c identity.Caller, changeAny bool) *wb.CrewSecret {
	return &wb.CrewSecret{Id: cs.ID, CrewId: cs.CrewID, Name: cs.Name, Purpose: cs.Purpose, Hint: cs.Hint,
		SetBy: p.person(cs.SetBy), SetAt: timestamppb.New(cs.SetAt), CallerMayChange: changeAny || cs.CreatedBy == c.ID}
}

// secretsReady refuses when the server has no key to encrypt secrets with.
func (s *Server) secretsReady() error {
	if s.Secrets == nil {
		return status.Error(codes.FailedPrecondition, "this Workbench is not set up to keep secrets yet (it has no credential key)")
	}
	return nil
}

// ListCrewSecrets implements CrewSecretService.
func (s *Server) ListCrewSecrets(ctx context.Context, req *wb.ListCrewSecretsRequest) (*wb.ListCrewSecretsResponse, error) {
	c, err := s.caller(ctx)
	if err != nil {
		return nil, err
	}
	member, changeAny, err := s.secretAccess(ctx, c, req.GetCrewId())
	if err != nil {
		return nil, toStatus(err)
	}
	if !member {
		return nil, status.Error(codes.NotFound, "not found")
	}
	list, err := s.Store.CrewSecrets(ctx, req.GetCrewId())
	if err != nil {
		return nil, toStatus(err)
	}
	ids := make([]string, 0, len(list))
	for _, cs := range list {
		ids = append(ids, cs.SetBy)
	}
	p := s.people(ctx, ids...)
	out := &wb.ListCrewSecretsResponse{CallerMayAdd: s.Secrets != nil}
	for _, cs := range list {
		out.Secrets = append(out.Secrets, p.crewSecret(cs, c, changeAny))
	}
	return out, nil
}

// checkSecretValue returns the value to store: one line, without the line
// break a paste often ends with.
func checkSecretValue(v string) (string, error) {
	v = strings.TrimRight(v, "\r\n")
	switch {
	case strings.TrimSpace(v) == "":
		return "", status.Error(codes.InvalidArgument, "enter the secret")
	case len(v) > maxSecretValueBytes:
		return "", status.Error(codes.InvalidArgument, "the secret is too long (8192 bytes at most)")
	case !utf8.ValidString(v):
		return "", status.Error(codes.InvalidArgument, "the secret must be text")
	case v != strings.TrimSpace(v):
		return "", status.Error(codes.InvalidArgument, "the secret starts or ends with a space; paste it again without")
	}
	for _, r := range v {
		if unicode.IsControl(r) {
			return "", status.Error(codes.InvalidArgument, "the secret must be one line, with no line breaks or control characters")
		}
	}
	return v, nil
}

// PutCrewSecret implements CrewSecretService. Any member may add a secret;
// replacing one takes the person who first entered it, a maintainer or a
// platform engineer. The value is sealed before it is stored, and nothing
// written here (the response, the audit entry, an error) holds it.
func (s *Server) PutCrewSecret(ctx context.Context, req *wb.PutCrewSecretRequest) (*wb.PutCrewSecretResponse, error) {
	c, err := s.caller(ctx)
	if err != nil {
		return nil, err
	}
	member, changeAny, err := s.secretAccess(ctx, c, req.GetCrewId())
	if err != nil {
		return nil, toStatus(err)
	}
	if !member {
		return nil, status.Error(codes.NotFound, "not found")
	}
	if err := s.secretsReady(); err != nil {
		return nil, err
	}
	name := req.GetName()
	if !secretNameRE.MatchString(name) {
		return nil, status.Error(codes.InvalidArgument, "the name must be lowercase letters, digits and hyphens, starting with a letter (63 at most)")
	}
	value, err := checkSecretValue(req.GetValue())
	if err != nil {
		return nil, err
	}
	purpose := strings.TrimSpace(req.GetPurpose())
	if utf8.RuneCountInString(purpose) > maxSecretPurpose {
		return nil, status.Error(codes.InvalidArgument, "say what it is for in 200 characters or fewer")
	}
	if strings.Contains(purpose, value) {
		return nil, status.Error(codes.InvalidArgument, "the description must not contain the secret")
	}

	existing, err := s.Store.CrewSecret(ctx, req.GetCrewId(), name)
	replaced := err == nil
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return nil, toStatus(err)
	}
	var saved store.CrewSecret
	if replaced {
		if !changeAny && existing.CreatedBy != c.ID {
			return nil, status.Error(codes.PermissionDenied, "only the person who entered this secret or a maintainer of the crew can replace it")
		}
		sealed, err := s.Secrets.Seal(secretSealID(existing.ID), []byte(value))
		if err != nil {
			return nil, status.Error(codes.Internal, "the secret could not be stored")
		}
		if purpose == "" {
			purpose = existing.Purpose
		}
		if saved, err = s.Store.ReplaceCrewSecret(ctx, existing.ID, sealed, secretHint(value), purpose, c.ID); err != nil {
			return nil, toStatus(err)
		}
	} else {
		id := store.NewID("sec")
		sealed, err := s.Secrets.Seal(secretSealID(id), []byte(value))
		if err != nil {
			return nil, status.Error(codes.Internal, "the secret could not be stored")
		}
		saved, err = s.Store.CreateCrewSecret(ctx, store.CrewSecret{ID: id, CrewID: req.GetCrewId(), Name: name, Purpose: purpose,
			Sealed: sealed, Hint: secretHint(value), CreatedBy: c.ID})
		if errors.Is(err, store.ErrConflict) {
			return nil, status.Error(codes.Aborted, "someone else just stored a secret with this name; reload and try again")
		}
		if err != nil {
			return nil, toStatus(err)
		}
	}
	typ, verb := audit.CrewSecretSet, "Stored"
	if replaced {
		typ, verb = audit.CrewSecretReplaced, "Replaced"
	}
	// The name and where it lives; never the value or its hint.
	s.Audit.Record(ctx, store.AuditEvent{Type: typ, ActorID: c.ID, Surface: c.Surface, Summary: verb + " the secret " + name,
		Detail: map[string]any{"crew": saved.CrewID, "secret": saved.ID, "name": saved.Name}})
	return &wb.PutCrewSecretResponse{Secret: s.people(ctx, saved.SetBy).crewSecret(saved, c, changeAny), Replaced: replaced}, nil
}

// ForgetCrewSecret implements CrewSecretService.
func (s *Server) ForgetCrewSecret(ctx context.Context, req *wb.ForgetCrewSecretRequest) (*wb.ForgetCrewSecretResponse, error) {
	c, err := s.caller(ctx)
	if err != nil {
		return nil, err
	}
	member, changeAny, err := s.secretAccess(ctx, c, req.GetCrewId())
	if err != nil {
		return nil, toStatus(err)
	}
	if !member {
		return nil, status.Error(codes.NotFound, "not found")
	}
	cs, err := s.Store.CrewSecret(ctx, req.GetCrewId(), req.GetName())
	if err != nil {
		return nil, toStatus(err)
	}
	if !changeAny && cs.CreatedBy != c.ID {
		return nil, status.Error(codes.PermissionDenied, "only the person who entered this secret or a maintainer of the crew can forget it")
	}
	if err := s.Store.DeleteCrewSecret(ctx, cs.ID); err != nil {
		return nil, toStatus(err)
	}
	s.Audit.Record(ctx, store.AuditEvent{Type: audit.CrewSecretForgotten, ActorID: c.ID, Surface: c.Surface, Summary: "Forgot the secret " + cs.Name,
		Detail: map[string]any{"crew": cs.CrewID, "secret": cs.ID, "name": cs.Name}})
	return &wb.ForgetCrewSecretResponse{}, nil
}

// CrewSecretValue opens a crew's secret for the server's own use: putting
// it where the crew's connector reads it at deploy (P4.6). It is not an RPC
// and nothing that answers a person or an agent may call it.
func (s *Server) CrewSecretValue(ctx context.Context, crewID, name string) ([]byte, error) {
	if s.Secrets == nil {
		return nil, errors.New("no credential key is configured")
	}
	cs, err := s.Store.CrewSecret(ctx, crewID, name)
	if err != nil {
		return nil, err
	}
	return s.Secrets.Open(secretSealID(cs.ID), cs.Sealed)
}

// StoreSetupSecret stores the token a setup run made as a crew secret
// (integration.CrewSecretWriter, ADR 0022). It never replaces a secret: if
// name is taken it uses the first free name-2 … name-9. The value is
// sealed, and the audit entry names the secret only. It is not an RPC; the
// setup run has already checked that by maintains the crew.
func (s *Server) StoreSetupSecret(ctx context.Context, crewID, name, purpose, value, by, surface string) (string, error) {
	if s.Secrets == nil {
		return "", errors.New("no credential key is configured")
	}
	if _, err := checkSecretValue(value); err != nil {
		return "", errors.New("the token GitLab made isn't one Workbench can store")
	}
	if r := []rune(purpose); len(r) > maxSecretPurpose {
		purpose = string(r[:maxSecretPurpose])
	}
	for n := 1; n <= 9; n++ {
		try := name
		if n > 1 {
			try = fmt.Sprintf("%s-%d", name, n)
		}
		if !secretNameRE.MatchString(try) {
			return "", fmt.Errorf("%q is not a secret name", try)
		}
		if _, err := s.Store.CrewSecret(ctx, crewID, try); err == nil {
			continue
		} else if !errors.Is(err, store.ErrNotFound) {
			return "", err
		}
		id := store.NewID("sec")
		sealed, err := s.Secrets.Seal(secretSealID(id), []byte(value))
		if err != nil {
			return "", errors.New("the secret could not be sealed")
		}
		saved, err := s.Store.CreateCrewSecret(ctx, store.CrewSecret{ID: id, CrewID: crewID, Name: try, Purpose: purpose,
			Sealed: sealed, Hint: secretHint(value), CreatedBy: by})
		if errors.Is(err, store.ErrConflict) {
			continue
		}
		if err != nil {
			return "", err
		}
		s.Audit.Record(ctx, store.AuditEvent{Type: audit.CrewSecretSet, ActorID: by, Surface: surface, Summary: "Stored the secret " + try + " from a setup",
			Detail: map[string]any{"crew": saved.CrewID, "secret": saved.ID, "name": saved.Name}})
		return saved.Name, nil
	}
	return "", fmt.Errorf("the crew already has secrets %s to %s-9", name, name)
}
