package ingest

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// Replaying an integration covers its newest items that no bot has, the
// count first; an item a person ignored stays ignored, and routed items
// wait for a start slot (P5.5).
func TestReplayIntegration(t *testing.T) {
	f := newDirectFixture(t, "")
	ctx := context.Background()
	items := f.issues(t, 3, false)
	for _, it := range items {
		if it.Status != store.WorkUnrouted {
			t.Fatalf("no default bot yet: %+v", it)
		}
	}
	if _, err := f.c.Direct(ctx, f.maint, items[0].ID, Action{Kind: DirectIgnore, Reason: "not ours"}); err != nil {
		t.Fatal(err)
	}
	// The integration gets its default bot: a replay now routes the rest.
	ig := f.ig
	ig.DefaultBot = "triage"
	if _, err := f.s.UpdateIntegration(ctx, ig); err != nil {
		t.Fatal(err)
	}
	by := identity.Caller{ID: "pat"}
	r, err := f.c.ReplayIntegration(ctx, by, ig.ID, 0, 0)
	if err != nil || r.Count != 2 || r.Applied {
		t.Fatalf("preview %+v %v", r, err)
	}
	if got, _ := f.s.GetWorkItem(ctx, items[1].ID); got.Status != store.WorkUnrouted {
		t.Fatalf("a preview changed an item: %+v", got)
	}
	if _, err := f.c.ReplayIntegration(ctx, by, ig.ID, 0, 3); !errors.Is(err, ErrCountChanged) {
		t.Fatalf("wrong count: %v", err)
	}
	if _, err := f.c.ReplayIntegration(ctx, by, ig.ID, MaxReplay+1, 0); !errors.Is(err, ErrInvalid) {
		t.Fatalf("too many: %v", err)
	}
	if r, err := f.c.ReplayIntegration(ctx, by, ig.ID, 1, 0); err != nil || r.Count != 1 {
		t.Fatalf("limit 1: %+v %v", r, err)
	}
	r, err = f.c.ReplayIntegration(ctx, by, ig.ID, 0, 2)
	if err != nil || !r.Applied || r.Queued != 2 || r.Done != 0 || len(r.Problems) != 0 {
		t.Fatalf("replay %+v %v", r, err)
	}
	for _, it := range items[1:] {
		got, _ := f.s.GetWorkItem(ctx, it.ID)
		if got.Status != store.WorkRouted || got.Bot != "triage" || got.StartQueuedAt == nil {
			t.Fatalf("replayed %s: %+v", it.ID, got)
		}
	}
	if got, _ := f.s.GetWorkItem(ctx, items[0].ID); got.Status != store.WorkIgnored {
		t.Fatalf("a person's ignore was replayed: %+v", got)
	}
	if types := f.rec.Types(); types[len(types)-1] != ItemBulk {
		t.Fatalf("replay not audited: %v", types)
	}
	// Queued items are not replayed again.
	if r, err := f.c.ReplayIntegration(ctx, by, ig.ID, 0, 0); err != nil || r.Count != 0 {
		t.Fatalf("after: %+v %v", r, err)
	}
}

// A rule can apply to an integration unless its source, or for GitLab its
// project, rules it out.
func TestMatchMayApplyTo(t *testing.T) {
	for _, c := range []struct {
		m       Match
		source  string
		project string
		want    bool
	}{
		{Match{}, SourceGitLab, "g/s", true},
		{Match{Source: Values{SourceGitLab}, Kind: Values{KindPipeline}}, SourceGitLab, "g/s", true},
		{Match{Source: Values{SourceJira}}, SourceGitLab, "g/s", false},
		{Match{Project: Values{"g/*"}}, SourceGitLab, "g/s", true},
		{Match{Project: Values{"thehaymaker-workbench/apps/*"}}, SourceGitLab, "g/s", false},
		// A Jira integration's target is a query, not a project.
		{Match{Source: Values{SourceJira}, Project: Values{"OPS"}}, SourceJira, "", true},
	} {
		if got := c.m.MayApplyTo(c.source, c.project); got != c.want {
			t.Errorf("%+v on %s %s: %v", c.m, c.source, c.project, got)
		}
	}
}

// The built-in rules shown on the Routing page name the rules their
// decisions record.
func TestBuiltInRulesNameDecisions(t *testing.T) {
	names := map[string]bool{}
	for _, b := range BuiltInRules {
		if b.Summary == "" || !strings.HasSuffix(b.Summary, ".") {
			t.Errorf("%s: summary %q", b.Name, b.Summary)
		}
		names[b.Name] = true
	}
	for _, rule := range []string{RulePanel, RuleClosedMergeRequest, RuleBadBotBranch, RuleThread, RuleBotBranch, RuleNoNewCommits} {
		if !names[rule] {
			t.Errorf("built-in rule %s is not shown", rule)
		}
	}
}
