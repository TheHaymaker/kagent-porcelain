package ledger

import (
	"fmt"

	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// PhaseAgents names the agents (namespace/name) of the builder phase
// template (requirement 33). Planner and Builder are required; a missing
// Tester, Reviewer or Verifier leaves that check out of each phase.
type PhaseAgents struct {
	Planner  string `json:"planner,omitempty"`
	Builder  string `json:"builder,omitempty"`
	Tester   string `json:"tester,omitempty"`
	Reviewer string `json:"reviewer,omitempty"`
	Verifier string `json:"verifier,omitempty"`
}

// Configured reports whether the template can be used.
func (p PhaseAgents) Configured() bool { return p.Planner != "" && p.Builder != "" }

// BuilderPlan expands a goal into the standard builder plan: a planner task,
// then one build phase (builder, tester, reviewer, Verifier), each its own
// task session. The planner adds further phases with work_plan.
func BuilderPlan(agents PhaseAgents, goalTitle string) ([]TaskSpec, error) {
	if !agents.Configured() {
		return nil, fmt.Errorf("%w: the builder phase template needs work.phaseAgents.planner and builder in the server configuration", ErrInvalid)
	}
	plan := TaskSpec{Key: "plan", Phase: "planner", Title: "Agree the plan", AssigneeKind: store.AssigneeAgent, Assignee: agents.Planner,
		// The requester agreeing the plan is the independent check.
		VerificationKind: store.VerifyNone,
		Instructions: "Turn the goal into a short plan the requester agrees to: who it is for, what they see and enter, what is private, " +
			"the template, and two to four phases. Each phase lists what it builds, what the requester can try, and testable checks. " +
			"Commit the plan as PLAN.md. The first phase is already on the board; propose each later phase with work_plan (phases), " +
			"then report the plan with work_report. The requester signs the plan off on the board."}
	phase, err := PhaseTasks(agents, "1", "Phase 1: "+goalTitle, "Build the first phase of the agreed plan in PLAN.md.", []string{"plan"})
	if err != nil {
		return nil, err
	}
	return append([]TaskSpec{plan}, phase...), nil
}

// PhaseTasks is one build phase as task specs: the builder's task, then the
// checks on it in order (tester, reviewer, Verifier), each a separate
// session. The build task is done only when the last check passes, and any
// failed check sends it back for another attempt. key prefixes the specs'
// keys; after lists what the build waits for.
func PhaseTasks(agents PhaseAgents, key, title, instructions string, after []string) ([]TaskSpec, error) {
	if agents.Builder == "" {
		return nil, fmt.Errorf("%w: the builder phase template needs work.phaseAgents.builder", ErrInvalid)
	}
	build := TaskSpec{Key: key + "-build", Phase: "builder", Title: title, AssigneeKind: store.AssigneeAgent, Assignee: agents.Builder,
		DependsOn: after,
		Instructions: instructions + " Write the code, commit it, build the image and deploy the test version (with approval, as usual). " +
			"Report the commit, the image and the test version's URL."}
	checks := []struct {
		agent, phase, kind, title, instructions string
	}{
		{agents.Tester, "tester", store.VerifyChecks, "Test: " + title,
			"Add tests for this phase's checks from PLAN.md, run the app's checks with build_run_checks at the reported commit, and report the build ID and whether every check passed. Change test files only."},
		{agents.Reviewer, "reviewer", store.VerifyReviewer, "Review: " + title,
			"Read this phase's code at the reported commit. Pass it unless there is a must-fix problem: security or privacy, an unmet check, or breakage. List must-fix problems and suggestions."},
		{agents.Verifier, "verifier", store.VerifyVerifier, "Try it: " + title,
			"Open the reported test version and walk this phase's \"You can try\" steps from PLAN.md the way the requester would. Pass it only if every step works; attach screenshots as evidence."},
	}
	out := []TaskSpec{build}
	prev := ""
	for _, ch := range checks {
		if ch.agent == "" {
			continue
		}
		t := TaskSpec{Key: key + "-" + ch.phase, Phase: ch.phase, Title: ch.title, Instructions: ch.instructions,
			AssigneeKind: store.AssigneeAgent, Assignee: ch.agent, VerificationKind: ch.kind, Verifies: build.Key}
		if prev != "" {
			t.DependsOn = []string{prev}
		}
		out = append(out, t)
		prev = t.Key
		build.VerificationKind = ch.kind
	}
	if build.VerificationKind == "" {
		// No independent agent check is configured: the requester signs
		// the phase off.
		build.VerificationKind = store.VerifyNone
	}
	out[0] = build
	return out, nil
}
