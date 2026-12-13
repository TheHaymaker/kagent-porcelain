package api

import (
	"context"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	wb "github.com/thehaymaker/kagent-porcelain/server/gen/workbench/v1"
)

const searchScan = 200

// Search implements SearchService. Each source goes through the same
// handler its own screen uses, so a result is never something the caller
// could not open there. A source that is not wired here is skipped.
func (s *Server) Search(ctx context.Context, req *wb.SearchRequest) (*wb.SearchResponse, error) {
	if _, err := s.caller(ctx); err != nil {
		return nil, err
	}
	q := strings.ToLower(strings.TrimSpace(req.GetQuery()))
	out := &wb.SearchResponse{CrewId: req.GetCrewId()}
	if q == "" {
		return out, nil
	}
	limit := int(req.GetLimitPerKind())
	if limit <= 0 || limit > 50 {
		limit = 8
	}
	scan := &wb.PageRequest{PageSize: searchScan}
	match := func(fields ...string) bool {
		for _, f := range fields {
			if strings.Contains(strings.ToLower(f), q) {
				return true
			}
		}
		return false
	}

	goals, err := s.ListGoals(ctx, &wb.ListGoalsRequest{CrewId: req.GetCrewId(), Page: scan})
	if searchFails(err) {
		return nil, err
	}
	{
		n := 0
		for _, g := range goals.GetGoals() {
			if n < limit && match(g.GetTitle(), g.GetDescription()) {
				out.Results = append(out.Results, &wb.SearchResult{Kind: wb.SearchResultKind_SEARCH_RESULT_KIND_GOAL, Id: g.GetId(), Title: g.GetTitle(), Detail: g.GetDescription()})
				n++
			}
		}
	}

	if s.Bots != nil {
		bots, err := s.ListBots(ctx, &wb.ListBotsRequest{CrewId: req.GetCrewId(), Page: scan})
		if searchFails(err) {
			return nil, err
		}
		n := 0
		for _, b := range bots.GetBots() {
			title := b.GetSpec().GetDisplayName()
			if title == "" {
				title = b.GetName()
			}
			if n < limit && match(title, b.GetName(), b.GetSpec().GetGoal()) {
				out.Results = append(out.Results, &wb.SearchResult{Kind: wb.SearchResultKind_SEARCH_RESULT_KIND_BOT, Id: b.GetId(), Title: title, Detail: b.GetSpec().GetGoal()})
				n++
			}
		}
	}

	if s.Library != nil {
		lib, err := s.ListLibraryEntries(ctx, &wb.ListLibraryEntriesRequest{Query: req.GetQuery(), Page: &wb.PageRequest{PageSize: int32(limit)}})
		if searchFails(err) {
			return nil, err
		}
		for _, e := range lib.GetEntries() {
			out.Results = append(out.Results, &wb.SearchResult{Kind: wb.SearchResultKind_SEARCH_RESULT_KIND_LIBRARY_ENTRY, Id: e.GetId(), Title: e.GetName(),
				Detail: e.GetDescription(), LibraryKind: e.GetKind()})
		}
	}
	return out, nil
}

// searchFails reports an error that should fail the whole search. A source
// that is not wired (Unimplemented) or not the caller's to see
// (PermissionDenied) only adds no results.
func searchFails(err error) bool {
	if err == nil {
		return false
	}
	switch status.Code(err) {
	case codes.Unimplemented, codes.PermissionDenied:
		return false
	}
	return true
}
