package mcptools

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/bot"
	"github.com/thehaymaker/kagent-porcelain/server/internal/bot/heartbeat"
	"github.com/thehaymaker/kagent-porcelain/server/internal/crew"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/ingest"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
	"github.com/thehaymaker/kagent-porcelain/server/internal/writeback"
)

// countingSessions starts sess-1, sess-2, … and continues a session it is
// asked to.
type countingSessions struct{ n int }

func (c *countingSessions) Start(_ context.Context, s bot.StartSpec) (bot.Started, error) {
	if s.SessionID != "" {
		return bot.Started{SessionID: s.SessionID, TaskID: "t-resumed"}, nil
	}
	c.n++
	return bot.Started{SessionID: fmt.Sprintf("sess-%d", c.n), TaskID: fmt.Sprintf("t-%d", c.n)}, nil
}

// TestRoutedWorkStartsABotThatReplies runs a GitLab event through
// ingestion's consumer into a crew's bot (routing rule names the crew by
// slug), resumes the bot's conversation for the next event in the thread,
// and has the bot reply on the merge request through write-back.
func TestRoutedWorkStartsABotThatReplies(t *testing.T) {
	tools, s, svc := setup(t)
	ctx := context.Background()
	_ = s.UpsertPerson(ctx, store.Person{ID: "alice", DisplayName: "Alice Smith"})
	crews := &crew.Service{Store: s, Audit: &audit.Memory{}, Org: svc.Policy}
	cr, err := s.CreateCrew(ctx, store.Crew{Slug: "payments", Name: "Payments", Namespace: crew.Namespace("payments"), CreatedBy: "pat"},
		[]store.CrewMember{{Kind: store.CrewMemberPerson, Subject: "alice", Role: store.CrewRoleMaint}})
	if err != nil {
		t.Fatal(err)
	}
	bots := &bot.Service{Store: s, Audit: &audit.Memory{}, Approvals: svc, Sessions: &countingSessions{}}
	owner := bot.Person{ID: "alice"}
	b, err := bots.Create(ctx, owner, cr.ID, bot.Definition{APIVersion: bot.APIVersion, Kind: bot.KindBot,
		Metadata: bot.Metadata{Name: "fixer"}, Spec: bot.Spec{Goal: "Keep main green", Agent: "crew-payments/fixer"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bots.SetStatus(ctx, owner, b.ID, store.BotActive, ""); err != nil {
		t.Fatal(err)
	}

	consumer := &ingest.Consumer{Store: s, Starter: bots, Crews: crews, Audit: &audit.Memory{}}
	consumer.SetRules(&ingest.Rules{Rules: []ingest.Rule{{Name: "mr-pipelines", Match: ingest.Match{Source: ingest.Values{"gitlab"}},
		Bot: "fixer", Crew: "payments"}}})
	event := func(id string) ingest.WorkItem {
		return ingest.WorkItem{Source: ingest.SourceGitLab, Kind: ingest.KindPipeline, State: "failed", ExternalID: id, DedupeKey: "gitlab:" + id,
			ThreadKey: "gitlab:apps/pay:mr:7", Title: "Pipeline " + id + " failed", Body: "unit tests failed",
			Links: []string{"https://gitlab.example/apps/pay/-/pipelines/" + id}, ReplyTo: map[string]string{"project": "apps/pay", "mergeRequest": "7"},
			DirectedBy: "alice", ReceivedAt: time.Now()}
	}
	for _, id := range []string{"101", "102"} {
		if err := consumer.Handle(ctx, event(id)); err != nil {
			t.Fatal(err)
		}
	}
	items, err := s.ListWorkItems(ctx, store.WorkItemFilter{}, store.Page{Size: 10})
	if err != nil || len(items) != 2 {
		t.Fatalf("%v %d", err, len(items))
	}
	for _, it := range items {
		if it.Status != store.WorkStarted || it.CrewID != cr.ID || it.Bot != "fixer" || it.SessionID != "sess-1" {
			t.Fatalf("both events go to the crew's bot, in one conversation: %+v", it)
		}
	}

	posts := &writeback.Recorder{}
	tools.Bots, tools.WriteBack = bots, &writeback.Writer{Adapters: map[string]writeback.Adapter{"gitlab": posts}, Audit: &audit.Memory{}}

	plain := connect(t, tools, runtime)
	if _, isErr := call(t, plain, ToolReplyToWorkItem, map[string]any{"text": "hi"}); !isErr {
		t.Fatal("a conversation that is not a bot's cannot reply")
	}
	cs := connect(t, tools, identity.Caller{ID: "runtime:sess-1", RuntimeSessionID: "sess-1", CreatorID: "alice"})
	out, isErr := call(t, cs, ToolReplyToWorkItem, map[string]any{"text": "A flaky test; I re-ran it and it passed."})
	if isErr || out["source"] != "gitlab" {
		t.Fatalf("%v", out)
	}
	if len(posts.Posts) != 1 || posts.Posts[0].Ref["mergeRequest"] != "7" ||
		!strings.Contains(posts.Posts[0].Text, "Posted via Workbench by fixer for crew payments, directed by Alice Smith.") {
		t.Fatalf("the reply goes to the merge request, attributed: %+v", posts.Posts)
	}

	// A heartbeat session of the same bot was started for no work item.
	if _, err := bots.StartHeartbeatSession(ctx, heartbeat.Target{ID: b.ID}, "main is red"); err != nil {
		t.Fatal(err)
	}
	hb := connect(t, tools, identity.Caller{ID: "runtime:sess-2", RuntimeSessionID: "sess-2", CreatorID: "alice"})
	if out, isErr := call(t, hb, ToolReplyToWorkItem, map[string]any{"text": "hi"}); !isErr || !strings.Contains(fmt.Sprint(out["error"]), "not started for a work item") {
		t.Fatalf("only the session's own work item can be answered: %v", out)
	}
	if len(posts.Posts) != 1 {
		t.Fatal("nothing else was posted")
	}
}
