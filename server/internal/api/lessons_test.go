package api

import (
	"context"
	"testing"

	"github.com/kagent-dev/kagent/go/core/pkg/auth"
	"google.golang.org/grpc/codes"

	wb "github.com/thehaymaker/kagent-porcelain/server/gen/workbench/v1"
	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/lesson"
)

func TestLessonsOverAPI(t *testing.T) {
	srv, s, as := newServer(t)
	ctx := context.Background()
	rec := &audit.Memory{}
	srv.Lessons = &lesson.Service{Store: s, Audit: rec, PromoteAfter: 2}

	if p := MethodPolicies(); p["/workbench.v1.LessonService/ListLessons"] != auth.AccessRead || p["/workbench.v1.LessonService/ActivateLesson"] != auth.AccessUpdate {
		t.Fatal("lesson methods need policies")
	}

	*as = identity.Caller{ID: "alice", Groups: []string{"requesters"}}
	resp, err := srv.ProposeLesson(ctx, &wb.ProposeLessonRequest{Text: "Never email customers from a preview", Scope: wb.LessonScope_LESSON_SCOPE_ORGANISATION})
	if err != nil || resp.Lesson.Status != wb.LessonStatus_LESSON_STATUS_PROPOSED || !resp.Created {
		t.Fatalf("propose: %v %+v", err, resp)
	}
	id := resp.Lesson.Id
	if _, err := srv.ActivateLesson(ctx, &wb.ActivateLessonRequest{Id: id}); code(err) != codes.PermissionDenied {
		t.Fatalf("requester activating an organisation lesson: %v", err)
	}
	if _, err := srv.ProposeLesson(ctx, &wb.ProposeLessonRequest{Text: "x"}); code(err) != codes.InvalidArgument {
		t.Fatalf("missing scope: %v", err)
	}
	if _, err := srv.ProposeLesson(ctx, &wb.ProposeLessonRequest{Text: "x", Scope: wb.LessonScope_LESSON_SCOPE_CREW, ScopeId: "crew_1"}); code(err) != codes.PermissionDenied {
		t.Fatalf("crew without membership: %v", err)
	}
	mine, err := srv.ProposeLesson(ctx, &wb.ProposeLessonRequest{Text: "I like short answers", Scope: wb.LessonScope_LESSON_SCOPE_PERSON})
	if err != nil || mine.Lesson.ScopeId != "alice" || mine.Lesson.Status != wb.LessonStatus_LESSON_STATUS_ACTIVE {
		t.Fatalf("personal: %v %+v", err, mine)
	}

	*as = identity.Caller{ID: "pat", Groups: []string{"platform"}}
	act, err := srv.ActivateLesson(ctx, &wb.ActivateLessonRequest{Id: id})
	if err != nil || act.Lesson.Status != wb.LessonStatus_LESSON_STATUS_ACTIVE || act.Lesson.ActivatedBy != "pat" {
		t.Fatalf("platform activates: %v", err)
	}

	*as = identity.Caller{ID: "bob", Groups: []string{"requesters"}}
	list, err := srv.ListLessons(ctx, &wb.ListLessonsRequest{})
	if err != nil || len(list.Lessons) != 1 || list.Lessons[0].Id != id {
		t.Fatalf("bob sees the organisation's lesson only: %v %+v", err, list)
	}
	if _, err := srv.GetLesson(ctx, &wb.GetLessonRequest{Id: mine.Lesson.Id}); code(err) != codes.NotFound {
		t.Fatalf("bob reading alice's lesson: %v", err)
	}
	if _, err := srv.RetireLesson(ctx, &wb.RetireLessonRequest{Id: id}); code(err) != codes.PermissionDenied {
		t.Fatalf("bob retiring: %v", err)
	}
	if _, err := srv.ExportLessonToCrew(ctx, &wb.ExportLessonToCrewRequest{Id: mine.Lesson.Id, CrewId: "crew_1"}); code(err) != codes.NotFound {
		t.Fatalf("bob exporting alice's lesson: %v", err)
	}
	cands, err := srv.ListPromotionCandidates(ctx, &wb.ListPromotionCandidatesRequest{})
	if err != nil || cands.Threshold != 2 {
		t.Fatalf("candidates: %v %+v", err, cands)
	}
	if got := rec.Types(); len(got) != 3 || got[2] != lesson.EventActivated {
		t.Fatalf("audit: %v", got)
	}
}
