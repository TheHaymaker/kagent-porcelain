package policy

import "testing"

// Review R1-1: who may never decide, whatever their groups or names.
func TestMayDecideExclusions(t *testing.T) {
	r := Default("approvers").Route(ProductionDeploy, "alice")
	pat := Decider{ID: "pat", Groups: []string{"approvers"}}
	if !r.MayDecide(pat) {
		t.Fatal("an approver decides")
	}
	r.Excluded = []string{"pat"}
	if r.MayDecide(pat) {
		t.Fatal("someone who asked for or steered the request must never decide it, even as an approver")
	}
	r.ApproverIDs, r.NamedByReview = []string{"pat"}, true
	if r.MayDecide(pat) {
		t.Fatal("an exclusion beats a name")
	}

	rv := Default("approvers").Route(WorkflowPublish, "carol")
	rv.Reviewing, rv.ApproverIDs, rv.NamedByReview = true, []string{"dave"}, true
	if rv.MayDecide(Decider{ID: "dave"}) || rv.MayDecide(Decider{ID: "bob", Groups: []string{"approvers"}}) {
		t.Fatal("nobody decides while the reviewer bot looks first")
	}
	rv.Reviewing = false
	if !rv.MayDecide(Decider{ID: "dave"}) {
		t.Fatal("a maintainer the review named decides once it escalates")
	}

	o := Default("approvers").Route(Ordinary, "alice")
	o.ApproverIDs = []string{"carol"}
	if !o.MayDecide(Decider{ID: "carol"}) {
		t.Fatal("an ordinary call can be handed to a colleague")
	}
	o.Excluded = []string{"carol"}
	if o.MayDecide(Decider{ID: "carol"}) {
		t.Fatal("not to one who steered the session")
	}
	d := Default("approvers").Route(DataDeletion, "alice")
	d.ApproverIDs = []string{"carol"}
	if d.MayDecide(Decider{ID: "carol"}) || !d.MayDecide(Decider{ID: "alice"}) {
		t.Fatal("a data deletion is the requester's or an approver's, never a named colleague's")
	}
}
