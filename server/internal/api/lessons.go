package api

import (
	"context"
	"errors"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	wb "github.com/thehaymaker/kagent-porcelain/server/gen/workbench/v1"
	"github.com/thehaymaker/kagent-porcelain/server/internal/authz"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/lesson"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

func lessonScopeName(s wb.LessonScope) string { return enumSuffix(s.String(), "LESSON_SCOPE_") }

func lessonScopeValue(name string) wb.LessonScope {
	return wb.LessonScope(wb.LessonScope_value["LESSON_SCOPE_"+strings.ToUpper(name)])
}

func lessonStatusName(s wb.LessonStatus) string { return enumSuffix(s.String(), "LESSON_STATUS_") }

func lessonStatusValue(name string) wb.LessonStatus {
	return wb.LessonStatus(wb.LessonStatus_value["LESSON_STATUS_"+strings.ToUpper(name)])
}

func lessonOut(l store.Lesson) *wb.Lesson {
	out := &wb.Lesson{Id: l.ID, Text: l.Text, Scope: lessonScopeValue(l.Scope), ScopeId: l.ScopeID, Status: lessonStatusValue(l.Status),
		SourceSessionId: l.SourceSessionID, SourceEventId: l.SourceEventID, CorrectedBy: l.CorrectedBy, AuthorId: l.AuthorID,
		ActivatedBy: l.ActivatedBy, RetiredReason: l.RetiredReason, MergedIntoId: l.MergedInto, ExportedFromId: l.ExportedFrom,
		RecurrenceCount: int32(l.RecurrenceCount), PromotionRef: l.PromotionRef, CreatedAt: tsp(l.CreatedAt), UpdatedAt: tsp(l.UpdatedAt)}
	if l.Convention() && l.Status == store.LessonActive {
		out.ConventionAt, out.ConventionBy = tsp(l.ConventionAt), l.ConventionBy
	}
	for _, c := range l.Conflicts {
		out.Conflicts = append(out.Conflicts, &wb.LessonConflict{LessonId: c.LessonID, Reason: c.Reason})
	}
	return out
}

func lessonsOut(list []store.Lesson) []*wb.Lesson {
	out := make([]*wb.Lesson, len(list))
	for i, l := range list {
		out[i] = lessonOut(l)
	}
	return out
}

// lessonActor is the signed-in person acting on lessons.
func (s *Server) lessonActor(ctx context.Context) (lesson.Actor, error) {
	if s.Lessons == nil {
		return lesson.Actor{}, status.Error(codes.Unavailable, "lessons are not configured")
	}
	c, err := s.caller(ctx)
	if err != nil {
		return lesson.Actor{}, err
	}
	return personActor(c, s.has(c, authz.PlatformEngineer), s.has(c, authz.Auditor)), nil
}

func personActor(c identity.Caller, platform, auditor bool) lesson.Actor {
	surface := c.Surface
	if surface == "" {
		surface = "web"
	}
	return lesson.Actor{ID: c.ID, PersonID: c.ID, Surface: surface, Platform: platform, Auditor: auditor}
}

func lessonStatus(err error) error {
	switch {
	case errors.Is(err, lesson.ErrPermission):
		return status.Error(codes.PermissionDenied, err.Error())
	case errors.Is(err, lesson.ErrInvalid):
		return status.Error(codes.InvalidArgument, err.Error())
	}
	return toStatus(err)
}

// ListLessons implements LessonService.
func (s *Server) ListLessons(ctx context.Context, req *wb.ListLessonsRequest) (*wb.ListLessonsResponse, error) {
	a, err := s.lessonActor(ctx)
	if err != nil {
		return nil, err
	}
	f := lesson.ListFilter{ScopeID: req.GetScopeId()}
	if req.GetScope() != wb.LessonScope_LESSON_SCOPE_UNSPECIFIED {
		f.Scope = lessonScopeName(req.GetScope())
	}
	for _, st := range req.GetStatuses() {
		if st != wb.LessonStatus_LESSON_STATUS_UNSPECIFIED {
			f.Statuses = append(f.Statuses, lessonStatusName(st))
		}
	}
	pg := page(req.GetPage())
	list, err := s.Lessons.List(ctx, a, f, pg)
	if err != nil {
		return nil, lessonStatus(err)
	}
	return &wb.ListLessonsResponse{Lessons: lessonsOut(list), Page: nextPage(pg, len(list))}, nil
}

// GetLesson implements LessonService.
func (s *Server) GetLesson(ctx context.Context, req *wb.GetLessonRequest) (*wb.GetLessonResponse, error) {
	a, err := s.lessonActor(ctx)
	if err != nil {
		return nil, err
	}
	l, err := s.Lessons.Get(ctx, a, req.GetId())
	if err != nil {
		return nil, lessonStatus(err)
	}
	return &wb.GetLessonResponse{Lesson: lessonOut(l)}, nil
}

// ProposeLesson implements LessonService.
func (s *Server) ProposeLesson(ctx context.Context, req *wb.ProposeLessonRequest) (*wb.ProposeLessonResponse, error) {
	a, err := s.lessonActor(ctx)
	if err != nil {
		return nil, err
	}
	if req.GetScope() == wb.LessonScope_LESSON_SCOPE_UNSPECIFIED {
		return nil, status.Error(codes.InvalidArgument, "a lesson needs a scope")
	}
	l, created, err := s.Lessons.Propose(ctx, a, lesson.Proposal{Text: req.GetText(), Scope: lessonScopeName(req.GetScope()),
		ScopeID: req.GetScopeId(), SessionID: req.GetSessionId()})
	if err != nil {
		return nil, lessonStatus(err)
	}
	return &wb.ProposeLessonResponse{Lesson: lessonOut(l), Created: created}, nil
}

// UpdateLesson implements LessonService.
func (s *Server) UpdateLesson(ctx context.Context, req *wb.UpdateLessonRequest) (*wb.UpdateLessonResponse, error) {
	a, err := s.lessonActor(ctx)
	if err != nil {
		return nil, err
	}
	l, err := s.Lessons.Edit(ctx, a, req.GetId(), req.GetText())
	if err != nil {
		return nil, lessonStatus(err)
	}
	return &wb.UpdateLessonResponse{Lesson: lessonOut(l)}, nil
}

// ActivateLesson implements LessonService.
func (s *Server) ActivateLesson(ctx context.Context, req *wb.ActivateLessonRequest) (*wb.ActivateLessonResponse, error) {
	a, err := s.lessonActor(ctx)
	if err != nil {
		return nil, err
	}
	l, err := s.Lessons.Activate(ctx, a, req.GetId())
	if err != nil {
		return nil, lessonStatus(err)
	}
	return &wb.ActivateLessonResponse{Lesson: lessonOut(l)}, nil
}

// RetireLesson implements LessonService.
func (s *Server) RetireLesson(ctx context.Context, req *wb.RetireLessonRequest) (*wb.RetireLessonResponse, error) {
	a, err := s.lessonActor(ctx)
	if err != nil {
		return nil, err
	}
	l, err := s.Lessons.Retire(ctx, a, req.GetId(), req.GetReason())
	if err != nil {
		return nil, lessonStatus(err)
	}
	return &wb.RetireLessonResponse{Lesson: lessonOut(l)}, nil
}

// ExportLessonToCrew implements LessonService.
func (s *Server) ExportLessonToCrew(ctx context.Context, req *wb.ExportLessonToCrewRequest) (*wb.ExportLessonToCrewResponse, error) {
	a, err := s.lessonActor(ctx)
	if err != nil {
		return nil, err
	}
	if req.GetCrewId() == "" {
		return nil, status.Error(codes.InvalidArgument, "name the crew to share the lesson with")
	}
	l, err := s.Lessons.ExportToCrew(ctx, a, req.GetId(), req.GetCrewId())
	if err != nil {
		return nil, lessonStatus(err)
	}
	return &wb.ExportLessonToCrewResponse{Lesson: lessonOut(l)}, nil
}

// ListPromotionCandidates implements LessonService.
func (s *Server) ListPromotionCandidates(ctx context.Context, req *wb.ListPromotionCandidatesRequest) (*wb.ListPromotionCandidatesResponse, error) {
	a, err := s.lessonActor(ctx)
	if err != nil {
		return nil, err
	}
	pg := page(req.GetPage())
	list, err := s.Lessons.PromotionCandidates(ctx, a, pg)
	if err != nil {
		return nil, lessonStatus(err)
	}
	return &wb.ListPromotionCandidatesResponse{Lessons: lessonsOut(list), Threshold: int32(s.Lessons.PromoteThreshold()), Page: nextPage(pg, len(list))}, nil
}

func conventionOut(c lesson.Convention) *wb.Convention {
	out := &wb.Convention{Lesson: lessonOut(c.Lesson), AppliedMergeRequestCount: int32(c.AppliedMergeRequests)}
	if c.Source != nil {
		out.SourceWorkItemId, out.SourceTitle = c.Source.ID, c.Source.Title
	}
	if mr := c.SourceMergeRequest; mr != nil {
		out.SourceMergeRequest, out.SourceMergeRequestUrl = mr.Reference, mr.URL
	}
	return out
}

// ListCrewConventions implements LessonService.
func (s *Server) ListCrewConventions(ctx context.Context, req *wb.ListCrewConventionsRequest) (*wb.ListCrewConventionsResponse, error) {
	a, err := s.lessonActor(ctx)
	if err != nil {
		return nil, err
	}
	cc, err := s.Lessons.CrewConventions(ctx, a, req.GetCrewId())
	if err != nil {
		return nil, lessonStatus(err)
	}
	out := &wb.ListCrewConventionsResponse{SkillName: cc.Skill.Name, LibraryEntryId: cc.Skill.EntryID}
	for _, c := range cc.Active {
		out.Active = append(out.Active, conventionOut(c))
	}
	for _, c := range cc.Suggested {
		out.Suggested = append(out.Suggested, conventionOut(c))
	}
	return out, nil
}

// PromoteLessonToConventions implements LessonService.
func (s *Server) PromoteLessonToConventions(ctx context.Context, req *wb.PromoteLessonToConventionsRequest) (*wb.PromoteLessonToConventionsResponse, error) {
	a, err := s.lessonActor(ctx)
	if err != nil {
		return nil, err
	}
	l, promoted, err := s.Lessons.PromoteToConventions(ctx, a, req.GetId())
	if err != nil {
		return nil, lessonStatus(err)
	}
	return &wb.PromoteLessonToConventionsResponse{Lesson: lessonOut(l), Promoted: promoted}, nil
}
