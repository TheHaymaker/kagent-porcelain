package api

import (
	"context"
	"slices"
	"time"

	wb "github.com/thehaymaker/kagent-porcelain/server/gen/workbench/v1"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

const (
	// estimateWindow is how far back past runs count: older ones were made
	// with other models and prices.
	estimateWindow = 180 * 24 * time.Hour
	// estimateRuns is how many of the most recent runs a range is drawn from.
	estimateRuns = 20
)

// costRange turns what past runs cost (in micro-dollars) into a range in
// cents: the middle half of them once there are enough to have one, else
// the cheapest and the dearest. Both ends round up to a whole cent, so a
// run that cost anything never reads as free.
func costRange(micros []int64) (low, high int64) {
	if len(micros) == 0 {
		return 0, 0
	}
	sorted := slices.Clone(micros)
	slices.Sort(sorted)
	lo, hi := sorted[0], sorted[len(sorted)-1]
	if n := len(sorted); n >= 4 {
		lo, hi = sorted[(n-1)/4], sorted[(3*(n-1)+3)/4]
	}
	cents := func(m int64) int64 { return (m + 9999) / 10000 }
	return cents(lo), cents(hi)
}

// GetGoalEstimate implements EstimateService (P2.14): a cost range for each of
// the goal's deliverables, from what finished deliverables of the same kind
// cost, preferring those the task's own assignee made (so the same agent
// and its models). A kind nothing has finished yet gets no estimate.
func (s *Server) GetGoalEstimate(ctx context.Context, req *wb.GetGoalEstimateRequest) (*wb.GetGoalEstimateResponse, error) {
	c, err := s.caller(ctx)
	if err != nil {
		return nil, err
	}
	g, err := s.visibleGoal(ctx, c, req.GetGoalId())
	if err != nil {
		return nil, err
	}
	tasks, err := s.Store.ListTasks(ctx, g.ID)
	if err != nil {
		return nil, workStatus(err)
	}
	since := time.Now().Add(-estimateWindow)
	out := &wb.GetGoalEstimateResponse{Complete: true}
	for _, t := range tasks {
		if t.Deliverable == "" {
			continue
		}
		e := &wb.DeliverableEstimate{TaskId: t.ID, Title: t.Title, Deliverable: t.Deliverable, SameAssignee: true}
		runs, err := s.Store.PastDeliverableRuns(ctx, t.Deliverable, t.Assignee, g.ID, since, estimateRuns)
		if err == nil && len(runs) == 0 {
			e.SameAssignee = false
			runs, err = s.Store.PastDeliverableRuns(ctx, t.Deliverable, "", g.ID, since, estimateRuns)
		}
		if err != nil {
			return nil, workStatus(err)
		}
		e.PastRuns = int32(len(runs))
		e.LowCents, e.HighCents = costRange(runCosts(runs))
		for _, r := range runs {
			for _, m := range r.Models {
				if !slices.Contains(e.Models, m) {
					e.Models = append(e.Models, m)
				}
			}
		}
		slices.Sort(e.Models)
		if e.PastRuns == 0 {
			e.SameAssignee = false
			out.Complete = false
		}
		out.LowCents += e.LowCents
		out.HighCents += e.HighCents
		out.Deliverables = append(out.Deliverables, e)
	}
	if len(out.Deliverables) == 0 {
		out.Complete = false
	}
	return out, nil
}

func runCosts(runs []store.PastRun) []int64 {
	out := make([]int64, 0, len(runs))
	for _, r := range runs {
		out = append(out, r.CostMicros)
	}
	return out
}
