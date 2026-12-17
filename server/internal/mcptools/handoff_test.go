package mcptools

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/bot"
	"github.com/thehaymaker/kagent-porcelain/server/internal/crew"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/ingest"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
	"github.com/thehaymaker/kagent-porcelain/server/internal/writeback"
)

// Triage takes an issue as the integration's default bot and hands it to
// the Implementer through work_item_handoff; the Implementer starts afresh
// and cannot hand it on. work_item_ignore sets an item aside without
// touching the issue.
func TestTriageHandsOffThroughTheTool(t *testing.T) {
	tools, s, svc := setup(t)
	ctx := context.Background()
	crews := &crew.Service{Store: s, Audit: &audit.Memory{}, Org: svc.Policy}
	cr, err := s.CreateCrew(ctx, store.Crew{Slug: "apps", Name: "Apps", Namespace: crew.Namespace("apps"), CreatedBy: "pat"},
		[]store.CrewMember{{Kind: store.CrewMemberPerson, Subject: "alice", Role: store.CrewRoleMaint}})
	if err != nil {
		t.Fatal(err)
	}
	bots := &bot.Service{Store: s, Audit: &audit.Memory{}, Approvals: svc, Sessions: &countingSessions{}}
	owner := bot.Person{ID: "alice"}
	for _, d := range []bot.Definition{
		{APIVersion: bot.APIVersion, Kind: bot.KindBot, Metadata: bot.Metadata{Name: "triage", DisplayName: "Triage"},
			Spec: bot.Spec{Goal: "Hand each item to the right bot", Agent: "crew-apps/triage", Handoff: true}},
		{APIVersion: bot.APIVersion, Kind: bot.KindBot, Metadata: bot.Metadata{Name: "implementer", DisplayName: "Implementer"},
			Spec: bot.Spec{Goal: "Fix issues", Agent: "crew-apps/implementer"}},
	} {
		b, err := bots.Create(ctx, owner, cr.ID, d)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := bots.SetStatus(ctx, owner, b.ID, store.BotActive, ""); err != nil {
			t.Fatal(err)
		}
	}
	ig, err := s.CreateIntegration(ctx, store.Integration{Kind: store.IntegrationGitLab, Name: "sample", BaseURL: "https://gitlab.example",
		Target: "g/sample", CrewID: cr.ID, DefaultBot: "triage", Enabled: true, CreatedBy: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	posts := &writeback.Recorder{}
	wbw := &writeback.Writer{Adapters: map[string]writeback.Adapter{"gitlab": posts}, Audit: &audit.Memory{}}
	consumer := &ingest.Consumer{Store: s, Starter: bots, Crews: crews, Audit: &audit.Memory{}, WriteBack: wbw}
	consumer.SetRules(&ingest.Rules{})
	tools.Bots, tools.WriteBack, tools.Ingest = bots, wbw, consumer

	issue := func(n int) store.WorkItem {
		t.Helper()
		w := ingest.WorkItem{Source: ingest.SourceGitLab, Kind: ingest.KindIssue, State: "open", Project: "g/sample", ExternalID: fmt.Sprintf("g/sample#%d", n),
			DedupeKey: fmt.Sprintf("gitlab:issue:1:%d:open", n), ThreadKey: fmt.Sprintf("gitlab:issue:1:%d", n), Title: fmt.Sprintf("Issue %d", n),
			ReplyTo: map[string]string{"project": "g/sample", "issue": fmt.Sprint(n)}, ReceivedAt: time.Now(), IntegrationID: ig.ID,
			IntegrationGeneration: 1}
		if err := consumer.Handle(ctx, w); err != nil {
			t.Fatal(err)
		}
		items, err := s.ListWorkItems(ctx, store.WorkItemFilter{IntegrationID: ig.ID}, store.Page{Size: 1})
		if err != nil || len(items) != 1 || items[0].Bot != "triage" || items[0].SessionID == "" {
			t.Fatalf("Triage takes it: %+v %v", items, err)
		}
		return items[0]
	}
	session := func(id string) identity.Caller {
		return identity.Caller{ID: "runtime:" + id, RuntimeSessionID: id, CreatorID: "alice"}
	}

	one := issue(1)
	triage := connect(t, tools, session(one.SessionID))
	if out, isErr := call(t, triage, ToolHandoff, map[string]any{"to": "implementer", "reason": ""}); !isErr ||
		!strings.Contains(fmt.Sprint(out["error"]), "one line") {
		t.Fatalf("a reason is required: %v", out)
	}
	out, isErr := call(t, triage, ToolHandoff, map[string]any{"to": "implementer", "reason": "A regression in the export job"})
	if isErr || out["bot"] != "implementer" || out["status"] != store.WorkStarted {
		t.Fatalf("%v", out)
	}
	got, _ := s.GetWorkItem(ctx, one.ID)
	if got.SessionID == one.SessionID {
		t.Fatal("the implementer has a session of its own")
	}
	if len(posts.Posts) != 1 || !strings.HasPrefix(posts.Posts[0].Text, "Triage (Workbench): handed to Implementer, because a regression in the export job.") {
		t.Fatalf("%+v", posts.Posts)
	}
	if out, isErr := call(t, triage, ToolHandoff, map[string]any{"to": "implementer", "reason": "again"}); !isErr {
		t.Fatalf("Triage holds it no more: %v", out)
	}
	impl := connect(t, tools, session(got.SessionID))
	if out, isErr := call(t, impl, ToolHandoff, map[string]any{"to": "triage", "reason": "not mine"}); !isErr ||
		!strings.Contains(fmt.Sprint(out["error"]), "cannot hand work on") {
		t.Fatalf("the target cannot hand on: %v", out)
	}
	if out, isErr := call(t, impl, ToolIgnore, map[string]any{"reason": "meh"}); !isErr {
		t.Fatalf("nor set it aside: %v", out)
	}

	two := issue(2)
	triage = connect(t, tools, session(two.SessionID))
	out, isErr = call(t, triage, ToolIgnore, map[string]any{"reason": "a duplicate of #1"})
	if isErr || out["status"] != store.WorkIgnored {
		t.Fatalf("%v", out)
	}
	if len(posts.Posts) != 1 {
		t.Fatal("ignoring posts nothing and closes nothing at the source")
	}

	three := issue(3)
	triage = connect(t, tools, session(three.SessionID))
	out, isErr = call(t, triage, ToolHandoff, map[string]any{"reason": "can't tell docs from code"})
	if isErr || out["status"] != store.WorkUnrouted || out["bot"] != nil {
		t.Fatalf("left for a person: %v", out)
	}
}
