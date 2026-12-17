// Package policy classifies pending tool calls into action kinds and says who
// may decide them. It holds the rules; it does not store or send anything.
package policy

import (
	"fmt"
	"path"
	"slices"
	"strings"
)

// Kind is an action kind. Every kind except Ordinary always asks: its answers
// are never remembered and never applied automatically.
type Kind string

const (
	Ordinary         Kind = "ordinary"
	ProductionDeploy Kind = "production_deploy"
	IAMChange        Kind = "iam_change"
	DataDeletion     Kind = "data_deletion"
	NewSpend         Kind = "new_spend"
	// LibraryPublish is publishing a Library entry version (ADR 0012). It is
	// never matched against tool calls: the Library opens it directly, so a
	// policy may name its approver groups but gives it no rules.
	LibraryPublish Kind = "library_publish"
	// BotChange is a bot asking to change its own goal, tools, model or
	// schedule (ADR 0010). A bot never widens what it may do on its own say.
	BotChange Kind = "bot_change"
	// WorkflowChange is moving or reassigning work people track outside
	// Workbench (a Jira transition, an assignee change): other people see
	// and act on it at once. It mirrors tools/policy's workflow_change class.
	WorkflowChange Kind = "workflow_change"
	// DataSharing is sharing a report or its data beyond the person who
	// made it (P3.4, P3.8). Opened by Workbench, reviewed by the crew's
	// approval reviewer first (P3.10).
	DataSharing Kind = "data_sharing"
	// ConnectorDeploy is registering and deploying an MCP server into a
	// crew's namespace (P4.6). Opened by Workbench, reviewed first.
	ConnectorDeploy Kind = "connector_deploy"
	// WorkflowPublish is publishing a maker's workflow so that it runs
	// (P6.2). Opened by Workbench, reviewed first.
	WorkflowPublish Kind = "workflow_publish"
)

// severity orders kinds from least to most restrictive. An approval covering
// several calls takes its most restrictive call's kind.
var severity = map[Kind]int{Ordinary: 0, LibraryPublish: 1, NewSpend: 1, WorkflowChange: 1, DataSharing: 1, ConnectorDeploy: 1,
	WorkflowPublish: 1, DataDeletion: 2, BotChange: 3, IAMChange: 4, ProductionDeploy: 5}

// Direct reports whether the kind is opened by Workbench itself rather than
// classified from a paused tool call.
func (k Kind) Direct() bool { return k == LibraryPublish || k.Reviewable() }

// reviewable are the kinds the crew's approval reviewer bot may decide
// (P3.10). It is a closed list: every other kind, production deploys, IAM
// changes, data deletion, bot changes and merges among them, stays with
// people, whatever a policy file or a bot says.
var reviewable = []Kind{DataSharing, ConnectorDeploy, WorkflowPublish}

// Reviewable reports whether the approval reviewer bot may decide the kind.
func (k Kind) Reviewable() bool { return slices.Contains(reviewable, k) }

// AlwaysAsk reports whether answers for this kind may never be remembered.
func (k Kind) AlwaysAsk() bool { return k != Ordinary }

// Valid reports whether k is a known kind.
func (k Kind) Valid() bool { _, ok := severity[k]; return ok }

// Condition narrows a rule to calls whose argument has a given value, or,
// with NotEmpty, any value at all.
type Condition struct {
	Arg    string   `json:"arg" yaml:"arg"`
	Equals []string `json:"equals" yaml:"equals"`
	// NotEmpty matches when the argument is given and not empty; Equals,
	// if also set, must hold too. jira_update_fields reassigns only when
	// given an assignee.
	NotEmpty bool `json:"notEmpty,omitempty" yaml:"notEmpty,omitempty"`
}

// Rule maps tool names to a kind.
type Rule struct {
	// Tools are glob patterns (path.Match syntax) on the tool name.
	Tools []string `json:"tools" yaml:"tools"`
	// When, if set, must all hold.
	When []Condition `json:"when,omitempty" yaml:"when,omitempty"`
}

// KindPolicy says how one always-ask kind is recognised and decided.
type KindPolicy struct {
	Kind        Kind   `json:"kind" yaml:"kind"`
	Description string `json:"description" yaml:"description"`
	Rules       []Rule `json:"rules" yaml:"rules"`
	// ApproverGroups may decide. Empty means only the requester decides.
	ApproverGroups []string `json:"approverGroups" yaml:"approverGroups"`
	// RequesterMayDecide lets the requester decide their own call.
	RequesterMayDecide bool `json:"requesterMayDecide" yaml:"requesterMayDecide"`
}

// Policy is the whole approval policy. It is authored in Git and reviewed.
type Policy struct {
	Kinds []KindPolicy `json:"kinds" yaml:"kinds"`
}

// Default is the strict, narrow starting policy: nine always-ask kinds and
// one approver group. Production deploys, IAM changes and bot changes need
// someone other than the requester. Every tool the tool servers register is
// classified by the tool-server table (toolservers.json) first; the name
// patterns after it catch tools from anywhere else.
func Default(approverGroup string) Policy {
	return Policy{Kinds: []KindPolicy{
		{
			Kind:        ProductionDeploy,
			Description: "Putting an app into production",
			Rules: []Rule{
				{Tools: []string{"workbench_request_promotion", "*promote*"}},
				{Tools: []string{"*deploy*"}, When: []Condition{{Arg: "environment", Equals: []string{"production", "prod"}}}},
			},
			ApproverGroups:     []string{approverGroup},
			RequesterMayDecide: false,
		},
		{
			Kind:               IAMChange,
			Description:        "Changing who or what can access a cloud resource",
			Rules:              withToolServers(IAMChange, Rule{Tools: []string{"*iam*", "*_grant_*", "*_revoke_*", "*set_policy*", "*_share_*"}}),
			ApproverGroups:     []string{approverGroup},
			RequesterMayDecide: false,
		},
		{
			Kind:               DataDeletion,
			Description:        "Deleting data or a resource that holds it",
			Rules:              withToolServers(DataDeletion, Rule{Tools: []string{"*_delete_*", "*_drop_*", "*_truncate_*", "delete_*", "drop_*"}}),
			ApproverGroups:     []string{approverGroup},
			RequesterMayDecide: true,
		},
		{
			Kind:        NewSpend,
			Description: "Creating something that costs money every month",
			Rules: withToolServers(NewSpend,
				Rule{Tools: []string{"*_create_dataset", "*_create_instance", "*_create_cluster", "*_create_bucket"}}),
			ApproverGroups:     []string{approverGroup},
			RequesterMayDecide: true,
		},
		{
			// A bot runs as the person it works for, so that person is the
			// requester here; someone else decides, as for an IAM change.
			Kind:               BotChange,
			Description:        "A bot changing its own goal, tools, model or schedule",
			Rules:              []Rule{{Tools: []string{"bot_request_change"}}},
			ApproverGroups:     []string{approverGroup},
			RequesterMayDecide: false,
		},
		{
			// jira_transition_issue, and jira_update_fields with an
			// assignee, come from the tool-server table.
			Kind:               WorkflowChange,
			Description:        "Moving or reassigning work other people track (a Jira transition or assignee)",
			Rules:              withToolServers(WorkflowChange, Rule{Tools: []string{"*_transition_*"}}),
			ApproverGroups:     []string{approverGroup},
			RequesterMayDecide: true,
		},
		// The three kinds the approval reviewer reviews first (P3.10). The
		// approver group is the fallback when a crew has no maintainer
		// besides the requester; the requester never decides.
		{Kind: DataSharing, Description: "Sharing a report or its data beyond the person who made it",
			ApproverGroups: []string{approverGroup}},
		{Kind: ConnectorDeploy, Description: "Deploying a connector (an MCP server) into a crew",
			ApproverGroups: []string{approverGroup}},
		{Kind: WorkflowPublish, Description: "Publishing a maker's workflow so that it runs",
			ApproverGroups: []string{approverGroup}},
	}}
}

// Validate checks that the policy is well formed.
func (p Policy) Validate() error {
	seen := map[Kind]bool{}
	for _, k := range p.Kinds {
		if !k.Kind.Valid() || k.Kind == Ordinary {
			return fmt.Errorf("policy: %q is not an always-ask kind", k.Kind)
		}
		if seen[k.Kind] {
			return fmt.Errorf("policy: kind %s listed twice", k.Kind)
		}
		seen[k.Kind] = true
		if k.Kind.Direct() {
			if len(k.Rules) > 0 {
				return fmt.Errorf("policy: kind %s is opened by Workbench, not matched against tool calls; give it no rules", k.Kind)
			}
			if k.RequesterMayDecide {
				return fmt.Errorf("policy: kind %s may never be decided by its requester", k.Kind)
			}
			if k.Kind.Reviewable() && len(k.ApproverGroups) == 0 {
				return fmt.Errorf("policy: kind %s names no approver group for a crew with no other maintainer", k.Kind)
			}
			continue
		}
		if len(k.Rules) == 0 {
			return fmt.Errorf("policy: kind %s has no rules", k.Kind)
		}
		if !k.RequesterMayDecide && len(k.ApproverGroups) == 0 {
			return fmt.Errorf("policy: kind %s bars the requester but names no approver group, so nobody could decide it", k.Kind)
		}
		for _, r := range k.Rules {
			if len(r.Tools) == 0 {
				return fmt.Errorf("policy: kind %s has a rule with no tools", k.Kind)
			}
			for _, pat := range r.Tools {
				if _, err := path.Match(pat, ""); err != nil {
					return fmt.Errorf("policy: kind %s: bad pattern %q: %w", k.Kind, pat, err)
				}
			}
		}
	}
	return nil
}

// Classify returns the most restrictive kind any rule assigns to the call.
func (p Policy) Classify(tool string, args map[string]any) Kind {
	name := normalise(tool)
	best := Ordinary
	for _, k := range p.Kinds {
		if severity[k.Kind] <= severity[best] {
			continue
		}
		if slices.ContainsFunc(k.Rules, func(r Rule) bool { return r.matches(name, args) }) {
			best = k.Kind
		}
	}
	return best
}

// Most returns the most restrictive of the kinds.
func Most(kinds ...Kind) Kind {
	best := Ordinary
	for _, k := range kinds {
		if severity[k] > severity[best] {
			best = k
		}
	}
	return best
}

// For returns the policy for a kind. Ordinary calls are decided by the
// requester alone.
func (p Policy) For(kind Kind) KindPolicy {
	for _, k := range p.Kinds {
		if k.Kind == kind {
			return k
		}
	}
	return KindPolicy{Kind: Ordinary, Description: "An ordinary tool call", RequesterMayDecide: true}
}

func (r Rule) matches(name string, args map[string]any) bool {
	if !slices.ContainsFunc(r.Tools, func(pat string) bool { ok, _ := path.Match(strings.ToLower(pat), name); return ok }) {
		return false
	}
	for _, c := range r.When {
		v, ok := args[c.Arg]
		if !ok {
			return false
		}
		s := strings.ToLower(fmt.Sprint(v))
		if c.NotEmpty && (v == nil || s == "") {
			return false
		}
		if (!c.NotEmpty || len(c.Equals) > 0) && !slices.ContainsFunc(c.Equals, func(e string) bool { return strings.ToLower(e) == s }) {
			return false
		}
	}
	return true
}

// normalise strips an MCP server prefix some runtimes add ("server__tool" or
// "server/tool") so that rules match the tool's own name, and lowercases it.
func normalise(tool string) string {
	tool = strings.ToLower(tool)
	if i := strings.LastIndex(tool, "__"); i >= 0 {
		tool = tool[i+2:]
	}
	if i := strings.LastIndex(tool, "/"); i >= 0 {
		tool = tool[i+1:]
	}
	return tool
}

// Decider is someone who might decide an approval.
type Decider struct {
	ID     string
	Groups []string
}

// Routing is who may decide one approval.
type Routing struct {
	Kind               Kind
	RequesterID        string
	ApproverGroups     []string
	ApproverIDs        []string
	RequesterMayDecide bool
	// Excluded may never decide, whatever their groups or names: the person
	// who asked for it on the requester's behalf and the crew members who
	// steered its session. They caused the request, so someone else decides.
	Excluded []string
	// Reviewing: the crew's approval reviewer bot looks first, and nobody
	// decides until it approves or escalates (P3.10).
	Reviewing bool
	// NamedByReview: ApproverIDs were named by a crew review (its
	// maintainers), not by a reassignment.
	NamedByReview bool
}

// Route builds the routing for an approval of the given kind.
func (p Policy) Route(kind Kind, requesterID string) Routing {
	kp := p.For(kind)
	return Routing{
		Kind:               kind,
		RequesterID:        requesterID,
		ApproverGroups:     slices.Clone(kp.ApproverGroups),
		RequesterMayDecide: kp.RequesterMayDecide,
	}
}

// MayDecide is the one place the "who may decide" rule lives. Nobody decides
// while the reviewer bot looks first, and nobody excluded ever does. A
// requester may decide only when the kind allows it. Anyone else must be in
// an approver group or have been named on the approval. For an always-ask
// kind a name counts only when a crew review named it: a reassignment can
// point to someone who may already decide, never add a decider (review C1).
func (r Routing) MayDecide(d Decider) bool {
	if d.ID == "" || r.Reviewing || slices.Contains(r.Excluded, d.ID) {
		return false
	}
	if d.ID == r.RequesterID {
		return r.RequesterMayDecide
	}
	if slices.Contains(r.ApproverIDs, d.ID) && (!r.Kind.AlwaysAsk() || r.NamedByReview) {
		return true
	}
	return slices.ContainsFunc(d.Groups, func(g string) bool { return slices.Contains(r.ApproverGroups, g) })
}
