package ledger

import (
	"context"
	"fmt"
	"time"

	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// BoardScope picks one board: a goal, an app (all its goals; requirement
// 33's board per app) or a crew.
type BoardScope struct {
	GoalID string
	AppID  string
	CrewID string
	// VisibleTo, when set, keeps only the goals that person may see on an
	// app's or crew's board.
	VisibleTo string
}

// Column is one status on the board.
type Column struct {
	Status string
	Tasks  []store.WorkTask
}

// Board is the work ledger as a board: the goals in scope and their tasks
// by status. It replaces progress cards in the conversation.
type Board struct {
	Goals   []store.WorkGoal
	Columns []Column
	// Version changes whenever anything on the board does.
	Version time.Time
}

// maxBoardGoals bounds an app's or crew's board.
const maxBoardGoals = 50

// Board reads a board. Callers check that the viewer may see it.
func (c *Conductor) Board(ctx context.Context, scope BoardScope) (Board, error) {
	var goals []store.WorkGoal
	switch {
	case scope.GoalID != "":
		g, err := c.Store.GetGoal(ctx, scope.GoalID)
		if err != nil {
			return Board{}, err
		}
		goals = []store.WorkGoal{g}
	case scope.AppID != "" || scope.CrewID != "":
		var err error
		goals, err = c.Store.ListGoals(ctx, store.GoalFilter{AppID: scope.AppID, CrewID: scope.CrewID, VisibleTo: scope.VisibleTo}, store.Page{Size: maxBoardGoals})
		if err != nil {
			return Board{}, err
		}
	default:
		return Board{}, fmt.Errorf("%w: a board is for a goal, an app or a crew", ErrInvalid)
	}
	ids := make([]string, len(goals))
	var version time.Time
	for i, g := range goals {
		ids[i] = g.ID
		if g.UpdatedAt.After(version) {
			version = g.UpdatedAt
		}
	}
	tasks, err := c.Store.ListTasks(ctx, ids...)
	if err != nil {
		return Board{}, err
	}
	b := Board{Goals: goals, Version: version}
	for _, st := range store.TaskStatuses {
		col := Column{Status: st}
		for _, t := range tasks {
			if t.Status == st {
				col.Tasks = append(col.Tasks, t)
			}
		}
		b.Columns = append(b.Columns, col)
	}
	return b, nil
}

// BoardVersion is a cheap check for WatchBoard: it changes when the board does.
func (c *Conductor) BoardVersion(ctx context.Context, scope BoardScope) (time.Time, error) {
	return c.Store.BoardVersion(ctx, store.GoalFilter{AppID: scope.AppID, CrewID: scope.CrewID}, scope.GoalID)
}

// Sweeper reads the sessions of running tasks from kagent on an interval, so
// a task moves on even when a push notification was lost or never
// registered. It runs on the leader.
type Sweeper struct {
	Conductor *Conductor
	Interval  time.Duration
}

// Start implements controller-runtime's Runnable.
func (s Sweeper) Start(ctx context.Context) error {
	interval := s.Interval
	if interval <= 0 {
		interval = 30 * time.Second
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
		s.Sweep(ctx)
	}
}

// Sweep observes every running task once.
func (s Sweeper) Sweep(ctx context.Context) {
	running, err := s.Conductor.Store.ListTasksByStatus(ctx, store.TaskRunning, 200)
	if err != nil {
		s.Conductor.log().ErrorContext(ctx, "list running tasks", "error", err)
		return
	}
	for _, t := range running {
		if err := s.Conductor.ObserveSession(ctx, t.SessionID, t.A2ATaskID); err != nil {
			s.Conductor.log().WarnContext(ctx, "observe task session", "task", t.ID, "error", err)
		}
	}
}

// NeedLeaderElection keeps one sweeper across replicas.
func (Sweeper) NeedLeaderElection() bool { return true }
