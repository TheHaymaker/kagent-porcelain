package api

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/protobuf/encoding/protojson"

	wb "github.com/thehaymaker/kagent-porcelain/server/gen/workbench/v1"
	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/integration"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// A made-up value, long enough to have a hint.
const testSecret = "wbtest-0123456789-abcdefghij-TAIL"

func secretServer(t *testing.T) (*Server, *store.Store, *identity.Caller, store.Crew) {
	t.Helper()
	srv, s, as := newServer(t)
	sealer, err := integration.NewSealer(bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatal(err)
	}
	srv.Secrets = sealer
	crew, err := s.CreateCrew(context.Background(), store.Crew{Slug: "ops", Name: "Ops", Namespace: "crew-ops", CreatedBy: "pat"}, []store.CrewMember{
		{Kind: store.CrewMemberPerson, Subject: "alice", Role: store.CrewRoleMember},
		{Kind: store.CrewMemberPerson, Subject: "carol", Role: store.CrewRoleMember},
		{Kind: store.CrewMemberPerson, Subject: "bob", Role: store.CrewRoleMaint}})
	if err != nil {
		t.Fatal(err)
	}
	return srv, s, as, crew
}

func TestCrewSecretIsWriteOnly(t *testing.T) {
	srv, s, as, crew := secretServer(t)
	ctx := context.Background()
	*as = identity.Caller{ID: "alice", Groups: []string{"requesters"}, Surface: "web"}

	put, err := srv.PutCrewSecret(ctx, &wb.PutCrewSecretRequest{CrewId: crew.ID, Name: "crm-lookup-upstream", Value: testSecret + "\n", Purpose: "Read-only key for the CRM"})
	if err != nil {
		t.Fatal(err)
	}
	if put.Replaced || put.Secret.Name != "crm-lookup-upstream" || put.Secret.Hint != "…TAIL" || put.Secret.SetBy.Id != "alice" || !put.Secret.CallerMayChange {
		t.Fatalf("%+v", put)
	}
	list, err := srv.ListCrewSecrets(ctx, &wb.ListCrewSecretsRequest{CrewId: crew.ID})
	if err != nil || len(list.Secrets) != 1 || !list.CallerMayAdd {
		t.Fatalf("%v %+v", err, list)
	}

	// Nothing a person, a log or the audit trail can read holds the value.
	for name, text := range map[string]string{
		"put response":  protojson.Format(put),
		"list response": protojson.Format(list),
	} {
		if strings.Contains(text, testSecret) || strings.Contains(text, testSecret[:20]) {
			t.Errorf("the %s holds the secret", name)
		}
	}
	events := srv.Audit.(*audit.Memory).Events
	if len(events) != 1 || events[0].Type != audit.CrewSecretSet || events[0].ActorID != "alice" || events[0].Detail["name"] != "crm-lookup-upstream" {
		t.Fatalf("audit: %+v", events)
	}
	b, _ := json.Marshal(events)
	if bytes.Contains(b, []byte(testSecret)) || bytes.Contains(b, []byte("TAIL")) {
		t.Errorf("the audit entry holds the secret or its hint: %s", b)
	}
	// The database row holds ciphertext only.
	row, err := s.CrewSecret(ctx, crew.ID, "crm-lookup-upstream")
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(row.Sealed, []byte(testSecret)) || bytes.Contains(row.Sealed, []byte("TAIL")) {
		t.Error("the stored secret is not encrypted")
	}
	// The server itself can open it, for the deploy; the line break a paste
	// ends with is gone.
	got, err := srv.CrewSecretValue(ctx, crew.ID, "crm-lookup-upstream")
	if err != nil || string(got) != testSecret {
		t.Fatalf("open: %q %v", got, err)
	}
	// A ciphertext moved to another row does not open.
	other, err := srv.PutCrewSecret(ctx, &wb.PutCrewSecretRequest{CrewId: crew.ID, Name: "other", Value: "another-made-up-value"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReplaceCrewSecret(ctx, other.Secret.Id, row.Sealed, "", "", "alice"); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.CrewSecretValue(ctx, crew.ID, "other"); err == nil {
		t.Error("a ciphertext copied to another secret opened")
	}
}

func TestCrewSecretWhoMayDoWhat(t *testing.T) {
	srv, s, as, crew := secretServer(t)
	ctx := context.Background()
	put := func(name, value string) (*wb.PutCrewSecretResponse, error) {
		return srv.PutCrewSecret(ctx, &wb.PutCrewSecretRequest{CrewId: crew.ID, Name: name, Value: value})
	}

	*as = identity.Caller{ID: "alice", Groups: []string{"requesters"}}
	if _, err := put("crm", testSecret); err != nil {
		t.Fatal(err)
	}
	// Another member sees it but may not replace or forget it.
	*as = identity.Caller{ID: "carol", Groups: []string{"requesters"}}
	list, err := srv.ListCrewSecrets(ctx, &wb.ListCrewSecretsRequest{CrewId: crew.ID})
	if err != nil || len(list.Secrets) != 1 || list.Secrets[0].CallerMayChange {
		t.Fatalf("%v %+v", err, list)
	}
	if _, err := put("crm", "a-different-made-up-value"); code(err) != codes.PermissionDenied {
		t.Fatalf("another member replaced it: %v", err)
	}
	if _, err := srv.ForgetCrewSecret(ctx, &wb.ForgetCrewSecretRequest{CrewId: crew.ID, Name: "crm"}); code(err) != codes.PermissionDenied {
		t.Fatalf("another member forgot it: %v", err)
	}
	if got, _ := srv.CrewSecretValue(ctx, crew.ID, "crm"); string(got) != testSecret {
		t.Fatal("a refused replace changed the value")
	}
	// A maintainer may replace it; the purpose is kept when none is given.
	*as = identity.Caller{ID: "bob", Groups: []string{"requesters"}}
	r, err := put("crm", "rotated-made-up-value-9876")
	if err != nil || !r.Replaced || r.Secret.Hint != "…9876" || r.Secret.SetBy.Id != "bob" {
		t.Fatalf("%v %+v", err, r)
	}
	// Someone outside the crew learns nothing, not even that the crew exists.
	*as = identity.Caller{ID: "mallory", Groups: []string{"requesters"}}
	if _, err := srv.ListCrewSecrets(ctx, &wb.ListCrewSecretsRequest{CrewId: crew.ID}); code(err) != codes.NotFound {
		t.Fatalf("an outsider listed: %v", err)
	}
	if _, err := put("mine", testSecret); code(err) != codes.NotFound {
		t.Fatalf("an outsider stored: %v", err)
	}
	if _, err := srv.ForgetCrewSecret(ctx, &wb.ForgetCrewSecretRequest{CrewId: crew.ID, Name: "crm"}); code(err) != codes.NotFound {
		t.Fatalf("an outsider forgot: %v", err)
	}
	// An agent's own identity is refused outright.
	*as = identity.Caller{ID: "system:serviceaccount:workbench:builder", Groups: []string{"requesters"}, RuntimeSessionID: "sess-1", CreatorID: "alice"}
	if _, err := put("agent", testSecret); code(err) != codes.PermissionDenied {
		t.Fatalf("an agent stored a secret: %v", err)
	}
	// A platform engineer may forget any; the creator may forget their own.
	*as = identity.Caller{ID: "pat", Groups: []string{"platform"}}
	if _, err := srv.ForgetCrewSecret(ctx, &wb.ForgetCrewSecretRequest{CrewId: crew.ID, Name: "crm"}); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.ForgetCrewSecret(ctx, &wb.ForgetCrewSecretRequest{CrewId: crew.ID, Name: "crm"}); code(err) != codes.NotFound {
		t.Fatalf("forgetting twice: %v", err)
	}
	if _, err := srv.CrewSecretValue(ctx, crew.ID, "crm"); err == nil {
		t.Fatal("a forgotten secret still opens")
	}
	// Nothing in an archived crew.
	if _, err := s.ArchiveCrew(ctx, crew.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := put("late", testSecret); code(err) != codes.NotFound {
		t.Fatalf("an archived crew took a secret: %v", err)
	}
}

func TestCrewSecretValidation(t *testing.T) {
	srv, _, as, crew := secretServer(t)
	ctx := context.Background()
	*as = identity.Caller{ID: "alice", Groups: []string{"requesters"}}
	for _, c := range []struct{ name, value, purpose, why string }{
		{"Bad_Name", testSecret, "", "a name that is not a DNS label"},
		{"", testSecret, "", "no name"},
		{strings.Repeat("a", 64), testSecret, "", "a name over 63 characters"},
		{"ok", "", "", "no value"},
		{"ok", "  \n", "", "a blank value"},
		{"ok", "two\nlines", "", "two lines"},
		{"ok", " padded-made-up-value", "", "a leading space"},
		{"ok", "tab\tinside-made-up", "", "a control character"},
		{"ok", strings.Repeat("x", 8193), "", "too long"},
		{"ok", testSecret, strings.Repeat("p", 201), "a long purpose"},
		{"ok", testSecret, "the key is " + testSecret, "the value pasted into the purpose"},
	} {
		_, err := srv.PutCrewSecret(ctx, &wb.PutCrewSecretRequest{CrewId: crew.ID, Name: c.name, Value: c.value, Purpose: c.purpose})
		if code(err) != codes.InvalidArgument {
			t.Errorf("%s: %v", c.why, err)
		}
		if err != nil && c.value != "" && len(c.value) > 12 && strings.Contains(err.Error(), c.value) {
			t.Errorf("%s: the error repeats the secret", c.why)
		}
	}
	if events := srv.Audit.(*audit.Memory).Events; len(events) != 0 {
		t.Errorf("refused secrets were audited: %+v", events)
	}
	// A short value has no hint at all.
	r, err := srv.PutCrewSecret(ctx, &wb.PutCrewSecretRequest{CrewId: crew.ID, Name: "short", Value: "shortvalue"})
	if err != nil || r.Secret.Hint != "…" {
		t.Fatalf("%v %+v", err, r)
	}
}

func TestCrewSecretNeedsAKey(t *testing.T) {
	srv, _, as, crew := secretServer(t)
	srv.Secrets = nil
	ctx := context.Background()
	*as = identity.Caller{ID: "alice", Groups: []string{"requesters"}}
	if _, err := srv.PutCrewSecret(ctx, &wb.PutCrewSecretRequest{CrewId: crew.ID, Name: "crm", Value: testSecret}); code(err) != codes.FailedPrecondition {
		t.Fatalf("stored without a key: %v", err)
	}
	list, err := srv.ListCrewSecrets(ctx, &wb.ListCrewSecretsRequest{CrewId: crew.ID})
	if err != nil || list.CallerMayAdd {
		t.Fatalf("%v %+v", err, list)
	}
}

func TestStoreSetupSecretNeverReplaces(t *testing.T) {
	srv, _, as, crew := secretServer(t)
	ctx := context.Background()
	*as = identity.Caller{ID: "bob", Surface: "web"}
	if _, err := srv.PutCrewSecret(ctx, &wb.PutCrewSecretRequest{CrewId: crew.ID, Name: "gitlab-token", Value: "glpat-someone-elses-0000"}); err != nil {
		t.Fatal(err)
	}
	name, err := srv.StoreSetupSecret(ctx, crew.ID, "gitlab-token", "GitLab project token", testSecret, "bob", "web")
	if err != nil || name != "gitlab-token-2" {
		t.Fatalf("%q %v", name, err)
	}
	if v, err := srv.CrewSecretValue(ctx, crew.ID, "gitlab-token-2"); err != nil || string(v) != testSecret {
		t.Fatalf("stored %v", err)
	}
	if v, _ := srv.CrewSecretValue(ctx, crew.ID, "gitlab-token"); string(v) != "glpat-someone-elses-0000" {
		t.Fatal("the existing secret changed")
	}
	events, _ := json.Marshal(srv.Audit.(*audit.Memory).Events)
	if strings.Contains(string(events), testSecret) {
		t.Fatalf("the value reached the audit trail: %s", events)
	}
}
