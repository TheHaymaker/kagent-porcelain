package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"testing"

	"github.com/kagent-dev/kagent/go/core/pkg/auth"
	"google.golang.org/grpc/codes"

	wb "github.com/thehaymaker/kagent-porcelain/server/gen/workbench/v1"
	"github.com/thehaymaker/kagent-porcelain/server/internal/evidence"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// memEvidence is the evidence bucket in memory, keyed by ref.
type memEvidence map[string][]byte

func (m memEvidence) Get(_ context.Context, ref string) ([]byte, string, error) {
	b, ok := m[ref]
	if !ok {
		return nil, "", evidence.ErrNotFound
	}
	return b, "image/png", evidence.Verify(ref, b)
}

func shotRef(b []byte) string {
	s := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(s[:])
}

func TestEvidenceForTheGoalsPeopleOnly(t *testing.T) {
	srv, s, as := newServer(t)
	ctx := context.Background()
	if MethodPolicies()["/workbench.v1.EvidenceService/GetEvidence"] != auth.AccessRead {
		t.Fatal("GetEvidence is a read")
	}

	shot, unstored, other := []byte("\x89PNG list after adding"), []byte("\x89PNG never uploaded"), []byte("\x89PNG another goal")
	ref, unstoredRef, otherRef := shotRef(shot), shotRef(unstored), shotRef(other)
	*as = identity.Caller{ID: "alice"}
	if _, err := srv.GetEvidence(ctx, &wb.GetEvidenceRequest{GoalId: "goal-x", Ref: ref}); code(err) != codes.Unavailable {
		t.Fatalf("without a bucket configured: %v", err)
	}
	srv.Evidence = memEvidence{ref: shot, otherRef: other}

	// Alice's goal: a build task whose Verifier check cites two screenshots,
	// one of them never stored.
	g, err := s.CreateGoal(ctx, store.WorkGoal{Title: "Tracker", RequesterID: "alice", CreatedBy: "alice"}, []store.WorkTask{
		{ID: store.NewID("task"), Title: "Build it", AssigneeKind: store.AssigneeAgent, Assignee: "kagent/workbench-builder",
			Status: store.TaskReady, VerificationKind: store.VerifyVerifier, MaxAttempts: 2},
	})
	if err != nil {
		t.Fatal(err)
	}
	tasks, _ := s.ListTasks(ctx, g.ID)
	if _, err := s.UpdateTask(ctx, tasks[0].ID, nil, func(t *store.WorkTask) error {
		t.Verification.Checks = []store.Check{{Kind: store.VerifyVerifier, Passed: true, RecordedBy: "agent:kagent/workbench-verifier",
			Evidence: map[string]any{"url": "https://wb-preview-tracker.run.app",
				"evidence": []any{map[string]any{"ref": ref, "kind": "screenshot"}, map[string]any{"ref": unstoredRef}}}}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// Bob's goal cites the other screenshot.
	og, _ := s.CreateGoal(ctx, store.WorkGoal{Title: "Other", RequesterID: "bob", CreatedBy: "bob"}, []store.WorkTask{
		{ID: store.NewID("task"), Title: "Build", AssigneeKind: store.AssigneeAgent, Assignee: "kagent/workbench-builder",
			Status: store.TaskReady, VerificationKind: store.VerifyNone, MaxAttempts: 2, Report: map[string]any{"shots": []any{otherRef}}},
	})

	got, err := srv.GetEvidence(ctx, &wb.GetEvidenceRequest{GoalId: g.ID, Ref: ref})
	if err != nil || string(got.Data) != string(shot) || got.ContentType != "image/png" || got.Ref != ref {
		t.Fatalf("the requester gets the cited screenshot: %v %v", got, err)
	}
	if _, err := srv.GetEvidence(ctx, &wb.GetEvidenceRequest{GoalId: g.ID, Ref: unstoredRef}); code(err) != codes.NotFound {
		t.Fatalf("cited but not stored: %v", err)
	}
	if _, err := srv.GetEvidence(ctx, &wb.GetEvidenceRequest{GoalId: g.ID, Ref: otherRef}); code(err) != codes.NotFound {
		t.Fatalf("a ref another goal cites is not this goal's evidence: %v", err)
	}
	if _, err := srv.GetEvidence(ctx, &wb.GetEvidenceRequest{GoalId: g.ID, Ref: "sha256:ABC"}); code(err) != codes.InvalidArgument {
		t.Fatalf("malformed ref: %v", err)
	}

	*as = identity.Caller{ID: "mallory"}
	if _, err := srv.GetEvidence(ctx, &wb.GetEvidenceRequest{GoalId: g.ID, Ref: ref}); code(err) != codes.NotFound {
		t.Fatalf("someone who may not see the goal gets nothing: %v", err)
	}
	*as = identity.Caller{ID: "bob"}
	if _, err := srv.GetEvidence(ctx, &wb.GetEvidenceRequest{GoalId: g.ID, Ref: ref}); code(err) != codes.NotFound {
		t.Fatalf("bob is not one of alice's goal's people: %v", err)
	}
	if got, err := srv.GetEvidence(ctx, &wb.GetEvidenceRequest{GoalId: og.ID, Ref: otherRef}); err != nil || string(got.Data) != string(other) {
		t.Fatalf("a ref in a task's report counts as cited: %v", err)
	}
}
