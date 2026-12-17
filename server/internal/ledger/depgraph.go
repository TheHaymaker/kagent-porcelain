package ledger

import (
	"slices"

	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// DeliverableGraph is how a goal's deliverables depend on each other
// (P6.6), read from the tasks' DependsOn, verifies and parent links.
// Nothing is stored for it.
type DeliverableGraph struct {
	// Deliverables are the tasks that hand the requester something, in
	// plan order.
	Deliverables []store.WorkTask
	// Needs lists, by deliverable task ID, the deliverables it waits for:
	// those one of its tasks depends on, directly or through tasks that
	// belong to no deliverable.
	Needs map[string][]string
	// Members lists, by deliverable task ID, the tasks that work towards
	// it, in plan order: the deliverable's own task, the checks and steps
	// of it, and the tasks before it that belong to no deliverable. A
	// planning task two deliverables wait for is a member of both.
	Members map[string][]store.WorkTask
	// Blocked marks a deliverable that cannot move on by itself: failed or
	// cancelled, or still waiting on a task or deliverable that is.
	Blocked map[string]bool
}

// Deliverables builds a goal's DeliverableGraph from its tasks.
func Deliverables(tasks []store.WorkTask) DeliverableGraph {
	ordered := slices.Clone(tasks)
	slices.SortStableFunc(ordered, func(a, b store.WorkTask) int { return a.Position - b.Position })
	byID := make(map[string]store.WorkTask, len(ordered))
	// followers are the checks on a task and its steps.
	followers := map[string][]string{}
	for _, t := range ordered {
		byID[t.ID] = t
		for _, of := range []string{t.VerifiesTaskID, t.ParentID} {
			if of != "" {
				followers[of] = append(followers[of], t.ID)
			}
		}
	}
	// lane is the deliverable a task belongs to, as on the board: itself,
	// or the one it checks or is a step of.
	lane := func(t store.WorkTask) string {
		seen := map[string]bool{}
		for !seen[t.ID] {
			if t.Deliverable != "" {
				return t.ID
			}
			seen[t.ID] = true
			next, ok := byID[cmpOr(t.VerifiesTaskID, t.ParentID)]
			if !ok {
				break
			}
			t = next
		}
		return ""
	}

	g := DeliverableGraph{Needs: map[string][]string{}, Members: map[string][]store.WorkTask{}, Blocked: map[string]bool{}}
	for _, d := range ordered {
		if d.Deliverable == "" {
			continue
		}
		g.Deliverables = append(g.Deliverables, d)
		in := map[string]bool{d.ID: true}
		queue := []string{d.ID}
		add := func(id string) {
			t, ok := byID[id]
			if !ok || in[id] {
				return
			}
			if l := lane(t); l != "" && l != d.ID {
				// Another deliverable's task: an edge, and its own
				// tasks stay its own.
				if !slices.Contains(g.Needs[d.ID], l) {
					g.Needs[d.ID] = append(g.Needs[d.ID], l)
				}
				return
			}
			in[id] = true
			queue = append(queue, id)
		}
		for len(queue) > 0 {
			t := byID[queue[0]]
			queue = queue[1:]
			for _, dep := range t.DependsOn {
				add(dep)
			}
			for _, f := range followers[t.ID] {
				add(f)
			}
		}
		for _, t := range ordered {
			if in[t.ID] {
				g.Members[d.ID] = append(g.Members[d.ID], t)
			}
		}
	}

	stopped := func(t store.WorkTask) bool { return t.Status == store.TaskFailed || t.Status == store.TaskCancelled }
	state := map[string]int{} // 1 while being worked out, 2 once known
	var blocked func(id string) bool
	blocked = func(id string) bool {
		if state[id] != 0 {
			return g.Blocked[id]
		}
		state[id] = 1
		d := byID[id]
		b := stopped(d)
		if !b && d.Status == store.TaskPending {
			b = slices.ContainsFunc(g.Members[id], stopped) || slices.ContainsFunc(g.Needs[id], blocked)
		}
		g.Blocked[id], state[id] = b, 2
		return b
	}
	for _, d := range g.Deliverables {
		blocked(d.ID)
	}
	return g
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
