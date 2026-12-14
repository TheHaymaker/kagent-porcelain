package api

import (
	"context"
	"strings"
	"testing"

	"github.com/kagent-dev/kagent/go/core/pkg/auth"
	"google.golang.org/grpc/codes"
	"google.golang.org/protobuf/types/known/structpb"

	wb "github.com/thehaymaker/kagent-porcelain/server/gen/workbench/v1"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/library"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

func TestLibraryMethodsHavePolicies(t *testing.T) {
	p := MethodPolicies()
	for m, want := range map[string]auth.AccessMode{
		"CreateLibraryEntry": auth.AccessCreate, "ListLibraryEntries": auth.AccessRead, "GetLibraryEntry": auth.AccessRead,
		"SubmitLibraryVersion": auth.AccessUpdate, "InstallLibraryVersion": auth.AccessUpdate, "RetireLibraryVersion": auth.AccessUpdate,
	} {
		if got := p["/workbench.v1.LibraryService/"+m]; got != want {
			t.Errorf("%s: %v", m, got)
		}
	}
}

func TestLibraryOverAPI(t *testing.T) {
	srv, s, as := newServer(t)
	ctx := context.Background()
	*as = identity.Caller{ID: "alice", Groups: []string{"requesters"}}
	if _, err := srv.ListLibraryEntries(ctx, &wb.ListLibraryEntriesRequest{}); code(err) != codes.Unimplemented {
		t.Fatalf("unconfigured library: %v", err)
	}
	gitops := &library.MemoryGitOps{}
	srv.Library = &library.Service{Store: s, Approvals: srv.Approvals, Pusher: &library.MemoryPusher{}, GitOps: gitops, Audit: srv.Audit,
		Repository: "registry.example.com/library", Crews: library.StaticCrews{}, PlatformGroups: []string{"platform"},
		ReviewerGroups: []string{"approvers"}, IsPlatform: func(g []string) bool { return srv.Authz.Has(g, "platform") }}
	srv.Approvals.Decided = append(srv.Approvals.Decided, srv.Library.ApprovalDecided)

	e, err := srv.CreateLibraryEntry(ctx, &wb.CreateLibraryEntryRequest{Kind: wb.LibraryEntryKind_LIBRARY_ENTRY_KIND_WORKFLOW, Name: "ci-watcher",
		Description: "Watches CI", Scope: wb.LibraryScope_LIBRARY_SCOPE_CREW, ScopeId: "payments"})
	if err != nil {
		t.Fatal(err)
	}
	if e.Entry.Owner.GetId() != "alice" || e.Entry.Scope != wb.LibraryScope_LIBRARY_SCOPE_CREW {
		t.Fatalf("entry: %v", e.Entry)
	}
	if _, err := srv.CreateLibraryEntry(ctx, &wb.CreateLibraryEntryRequest{Kind: wb.LibraryEntryKind_LIBRARY_ENTRY_KIND_UNSPECIFIED, Name: "x",
		Scope: wb.LibraryScope_LIBRARY_SCOPE_PERSONAL}); code(err) != codes.InvalidArgument {
		t.Fatalf("no kind: %v", err)
	}
	manifest, _ := structpb.NewStruct(map[string]any{"description": "Classify failed pipelines", "bot": "ci-watcher", "agent": "ci-watcher",
		"trigger": map[string]any{"source": "gitlab", "events": []any{"pipeline_failed"}}, "steps": []any{map[string]any{"name": "read", "instruction": "Read the log"}},
		"verification": map[string]any{"kind": "reviewer"}, "writeBack": map[string]any{"target": "merge_request_note"}})
	v, err := srv.CreateLibraryVersion(ctx, &wb.CreateLibraryVersionRequest{EntryId: e.Entry.Id, Semver: "1.0.0", Manifest: manifest})
	if err != nil {
		t.Fatal(err)
	}
	sub, err := srv.SubmitLibraryVersion(ctx, &wb.SubmitLibraryVersionRequest{VersionId: v.Version.Id})
	if err != nil {
		t.Fatal(err)
	}
	if sub.Version.Status != wb.LibraryVersionStatus_LIBRARY_VERSION_STATUS_IN_REVIEW || sub.Approval.CallerMayDecide || sub.Approval.Id == "" {
		t.Fatalf("submit: %v", sub)
	}
	if _, err := srv.Decide(ctx, &wb.DecideRequest{ApprovalId: sub.Approval.Id, Approved: true}); code(err) != codes.PermissionDenied {
		t.Fatalf("author approved own publish: %v", err)
	}
	*as = identity.Caller{ID: "bob", Groups: []string{"requesters", "approvers"}}
	if _, err := srv.Decide(ctx, &wb.DecideRequest{ApprovalId: sub.Approval.Id, Approved: true}); err != nil {
		t.Fatal(err)
	}
	got, err := srv.GetLibraryEntry(ctx, &wb.GetLibraryEntryRequest{Id: e.Entry.Id})
	if err != nil {
		t.Fatal(err)
	}
	if got.Entry.LatestPublished.GetPublishedBy().GetId() != "bob" || got.Entry.LatestPublished.Manifest.AsMap()["bot"] != "ci-watcher" {
		t.Fatalf("published: %v", got.Entry.LatestPublished)
	}
	inst, err := srv.InstallLibraryVersion(ctx, &wb.InstallLibraryVersionRequest{VersionId: v.Version.Id, CrewId: "payments"})
	if err != nil {
		t.Fatal(err)
	}
	if inst.Install.MergeRequestUrl == "" || inst.Install.Status != wb.LibraryInstallStatus_LIBRARY_INSTALL_STATUS_OPENED {
		t.Fatalf("install: %v", inst)
	}
	if _, err := srv.InstallLibraryVersion(ctx, &wb.InstallLibraryVersionRequest{VersionId: v.Version.Id, CrewId: "other"}); code(err) != codes.PermissionDenied {
		t.Fatalf("crew entry installed into another crew: %v", err)
	}
	list, err := srv.ListLibraryInstalls(ctx, &wb.ListLibraryInstallsRequest{CrewId: "payments"})
	if err != nil || len(list.Installs) != 1 {
		t.Fatalf("installs: %v %v", err, list)
	}
	if _, err := srv.RetireLibraryVersion(ctx, &wb.RetireLibraryVersionRequest{VersionId: v.Version.Id}); code(err) != codes.PermissionDenied {
		t.Fatalf("bob retired alice's version: %v", err)
	}
}

func TestConnectorListingOverAPI(t *testing.T) {
	p := MethodPolicies()
	for _, m := range []string{"ChangeLibraryEntryScope", "RecordLibraryToolChecks"} {
		if got := p["/workbench.v1.LibraryService/"+m]; got != auth.AccessUpdate {
			t.Errorf("%s: %v", m, got)
		}
	}
	srv, s, as := newServer(t)
	ctx := context.Background()
	*as = identity.Caller{ID: "alice", Groups: []string{"requesters"}}
	srv.Library = &library.Service{Store: s, Approvals: srv.Approvals, Pusher: &library.MemoryPusher{}, GitOps: &library.MemoryGitOps{}, Audit: srv.Audit,
		Repository: "registry.example.com/library", Crews: library.StaticCrews{}, PlatformGroups: []string{"platform"},
		ReviewerGroups: []string{"approvers"}, IsPlatform: func(g []string) bool { return srv.Authz.Has(g, "platform") }}

	e, err := srv.CreateLibraryEntry(ctx, &wb.CreateLibraryEntryRequest{Kind: wb.LibraryEntryKind_LIBRARY_ENTRY_KIND_MCP_SERVER, Name: "crm-lookup",
		Description: "CRM lookup", Scope: wb.LibraryScope_LIBRARY_SCOPE_PERSONAL})
	if err != nil || !e.Entry.CallerMayEdit || !e.Entry.ScopeMayChange {
		t.Fatalf("create: %v %v", err, e)
	}
	manifest, _ := structpb.NewStruct(map[string]any{"description": "Looks up CRM records", "url": "https://crm-lookup.example.com/mcp",
		"egress": []any{map[string]any{"origin": "https://crm.example.com",
			"secretRef": map[string]any{"name": "crm-lookup-upstream", "key": "token", "header": "Authorization"}}},
		"tools": []any{map[string]any{"name": "records_search"}, map[string]any{"name": "records_get"}}})
	v, err := srv.CreateLibraryVersion(ctx, &wb.CreateLibraryVersionRequest{EntryId: e.Entry.Id, Semver: "0.1.0", Manifest: manifest})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := srv.RecordLibraryToolChecks(ctx, &wb.RecordLibraryToolChecksRequest{VersionId: v.Version.Id,
		Checks: []*wb.LibraryToolCheckInput{{Tool: "records_search"}}}); code(err) != codes.InvalidArgument {
		t.Fatalf("a check with no outcome: %v", err)
	}
	rec, err := srv.RecordLibraryToolChecks(ctx, &wb.RecordLibraryToolChecksRequest{VersionId: v.Version.Id, Checks: []*wb.LibraryToolCheckInput{
		{Tool: "records_search", Outcome: wb.LibraryToolCheckOutcome_LIBRARY_TOOL_CHECK_OUTCOME_PASSED, Summary: "3 records", LatencyMs: 80},
		{Tool: "records_get", Outcome: wb.LibraryToolCheckOutcome_LIBRARY_TOOL_CHECK_OUTCOME_SECRET_REJECTED, Summary: "The CRM answered 401"}}})
	if err != nil || len(rec.Checks) != 2 || rec.Checks[0].CheckedBy.GetId() != "alice" {
		t.Fatalf("record: %v %v", err, rec)
	}

	// Who may use it: from the maker's chats to the crew's bots.
	changed, err := srv.ChangeLibraryEntryScope(ctx, &wb.ChangeLibraryEntryScopeRequest{Id: e.Entry.Id, Scope: wb.LibraryScope_LIBRARY_SCOPE_CREW, ScopeId: "payments"})
	if err != nil || changed.Entry.Scope != wb.LibraryScope_LIBRARY_SCOPE_CREW || changed.Entry.ScopeId != "payments" {
		t.Fatalf("change scope: %v %v", err, changed)
	}

	got, err := srv.GetLibraryEntry(ctx, &wb.GetLibraryEntryRequest{Id: e.Entry.Id})
	if err != nil || len(got.Entry.Versions) != 1 {
		t.Fatalf("get: %v %v", err, got)
	}
	gv := got.Entry.Versions[0]
	if len(gv.ToolChecks) != 2 || gv.ToolChecks[1].Tool != "records_search" || gv.ToolChecks[1].Summary != "3 records" || gv.ToolChecks[1].LatencyMs != 80 ||
		gv.ToolChecks[0].Outcome != wb.LibraryToolCheckOutcome_LIBRARY_TOOL_CHECK_OUTCOME_SECRET_REJECTED {
		t.Fatalf("tool checks: %v", gv.ToolChecks)
	}
	if len(gv.Secrets) != 1 || gv.Secrets[0].Name != "crm-lookup-upstream" || gv.Secrets[0].CrewId != "payments" || gv.Secrets[0].Stored || gv.Secrets[0].SetBy != nil {
		t.Fatalf("secrets: %v", gv.Secrets)
	}

	// Another member of the crew sees it and can't edit it; the list carries no checks.
	*as = identity.Caller{ID: "bob", Groups: []string{"requesters"}}
	list, err := srv.ListLibraryEntries(ctx, &wb.ListLibraryEntriesRequest{Kind: wb.LibraryEntryKind_LIBRARY_ENTRY_KIND_MCP_SERVER})
	if err != nil || len(list.Entries) != 1 || list.Entries[0].CallerMayEdit || len(list.Entries[0].Versions) != 0 {
		t.Fatalf("bob's list: %v %v", err, list)
	}
	if _, err := srv.ChangeLibraryEntryScope(ctx, &wb.ChangeLibraryEntryScopeRequest{Id: e.Entry.Id, Scope: wb.LibraryScope_LIBRARY_SCOPE_ORGANISATION}); code(err) != codes.PermissionDenied {
		t.Fatalf("bob changed who may use it: %v", err)
	}

	// Once it is sent for review the audience is fixed.
	*as = identity.Caller{ID: "alice", Groups: []string{"requesters"}}
	if _, err := srv.SubmitLibraryVersion(ctx, &wb.SubmitLibraryVersionRequest{VersionId: v.Version.Id}); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.ChangeLibraryEntryScope(ctx, &wb.ChangeLibraryEntryScopeRequest{Id: e.Entry.Id, Scope: wb.LibraryScope_LIBRARY_SCOPE_ORGANISATION}); code(err) != codes.FailedPrecondition {
		t.Fatalf("changed after review began: %v", err)
	}
	if got, _ := srv.GetLibraryEntry(ctx, &wb.GetLibraryEntryRequest{Id: e.Entry.Id}); got.Entry.ScopeMayChange {
		t.Fatal("scope_may_change after review began")
	}
}

// TestCheckLibraryWorkflowOverAPI: a workflow graph is checked for a crew
// without storing anything, and each problem names its node.
func TestCheckLibraryWorkflowOverAPI(t *testing.T) {
	srv, s, as := newServer(t)
	ctx := context.Background()
	srv.Library = &library.Service{Store: s, Approvals: srv.Approvals, Pusher: &library.MemoryPusher{}, GitOps: &library.MemoryGitOps{}, Audit: srv.Audit,
		Repository: "registry.example.com/library", Crews: library.StaticCrews{}, IsPlatform: func(g []string) bool { return srv.Authz.Has(g, "platform") }}
	if _, err := s.CreateCrew(ctx, store.Crew{ID: "payments", Slug: "payments", Name: "Payments", Namespace: "crew-payments", CreatedBy: "pat"}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateBot(ctx, store.Bot{Name: "triage", CrewID: "payments", DisplayName: "Triage", Status: store.BotActive, OwnerID: "pat", AgentRef: "crew-payments/triage"}); err != nil {
		t.Fatal(err)
	}
	graph := func(bot string) *structpb.Struct {
		m, err := structpb.NewStruct(map[string]any{"description": "Sort new bugs", "nodes": []any{
			map[string]any{"id": "issues", "kind": "source", "label": "GitLab issues", "trigger": map[string]any{"source": "gitlab"}, "match": map[string]any{"label": "bug"}},
			map[string]any{"id": "sort", "kind": "bot", "label": "Sort", "bot": bot, "position": map[string]any{"x": 240, "y": 80}},
		}, "edges": []any{map[string]any{"from": "issues", "to": "sort"}}})
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	*as = identity.Caller{ID: "alice", Groups: []string{"requesters"}}
	ok, err := srv.CheckLibraryWorkflow(ctx, &wb.CheckLibraryWorkflowRequest{CrewId: "payments", Manifest: graph("triage")})
	if err != nil {
		t.Fatal(err)
	}
	if !ok.Valid || ok.Linear || len(ok.Graph.AsMap()["nodes"].([]any)) != 2 || ok.Estimate.Complete || len(ok.Estimate.Steps) != 1 {
		t.Fatalf("valid workflow: %v", ok)
	}
	bad, err := srv.CheckLibraryWorkflow(ctx, &wb.CheckLibraryWorkflowRequest{CrewId: "payments", Manifest: graph("nobody")})
	if err != nil {
		t.Fatal(err)
	}
	if bad.Valid || len(bad.Issues) != 1 || bad.Issues[0].NodeId != "sort" || bad.Issues[0].Code != "bot_missing" ||
		bad.Issues[0].Severity != wb.WorkflowIssueSeverity_WORKFLOW_ISSUE_SEVERITY_ERROR || !strings.Contains(bad.Issues[0].Message, `no bot called "nobody"`) {
		t.Fatalf("missing bot: %v", bad)
	}
	// The linear form comes back as a chain.
	linear, _ := structpb.NewStruct(map[string]any{"description": "Classify failed pipelines", "bot": "ci-watcher", "agent": "ci-watcher",
		"trigger": map[string]any{"source": "gitlab"}, "steps": []any{map[string]any{"name": "read", "instruction": "Read the log"}},
		"verification": map[string]any{"kind": "none"}, "writeBack": map[string]any{"target": "merge_request_note"}})
	chain, err := srv.CheckLibraryWorkflow(ctx, &wb.CheckLibraryWorkflowRequest{CrewId: "payments", Manifest: linear})
	if err != nil || !chain.Valid || !chain.Linear || len(chain.Graph.AsMap()["edges"].([]any)) != 2 {
		t.Fatalf("linear: %v %v", chain, err)
	}
	if _, err := srv.CheckLibraryWorkflow(ctx, &wb.CheckLibraryWorkflowRequest{Manifest: graph("triage")}); code(err) != codes.InvalidArgument {
		t.Fatalf("no crew: %v", err)
	}
	if MethodPolicies()["/workbench.v1.LibraryService/CheckLibraryWorkflow"] != auth.AccessRead {
		t.Fatal("checking a workflow changes nothing, so it is a read")
	}
}
