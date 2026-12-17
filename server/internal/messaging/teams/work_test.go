package teams

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/ingest"
	"github.com/thehaymaker/kagent-porcelain/server/internal/messaging"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
	"github.com/thehaymaker/kagent-porcelain/server/internal/writeback"
)

type published struct{ items []ingest.WorkItem }

func (p *published) Publish(_ context.Context, w ingest.WorkItem) error {
	p.items = append(p.items, w)
	return nil
}

type fakeCrews map[string]store.Crew

func (c fakeCrews) Lookup(_ context.Context, ref string) (store.Crew, error) {
	if cr, ok := c[ref]; ok {
		return cr, nil
	}
	return store.Crew{}, store.ErrNotFound
}

// TestCrewMentionBecomesWorkAndReplyComesBack follows a Teams message that
// mentions a crew into ingestion, and a bot's reply to the resulting work
// item back into the same thread, with its attribution line.
func TestCrewMentionBecomesWorkAndReplyComesBack(t *testing.T) {
	ctx := context.Background()
	q := &published{}
	sink := WorkSink{Ingest: &ingest.Receivers{Publisher: q},
		Crews: fakeCrews{"payments": {ID: "crew_1", Slug: "payments"}, "old": {ID: "crew_2", Slug: "old", Archived: true}}}
	ref, _ := json.Marshal(ReplyRef{ServiceURL: "https://smba.trafficmanager.net/emea/", ConversationID: "19:abc@thread.tacv2;messageid=100"})
	item := messaging.WorkItem{Channel: ChannelName, ConversationKey: "t/19:abc", MessageID: "105", PersonID: "alice",
		Text: "@Payments Crew the refund job is failing", ReplyRef: ref}

	for _, ms := range [][]messaging.Mention{nil, {{ID: "u1", Name: "Bob"}}, {{ID: "b", Name: "payments", Bot: true}}, {{ID: "t2", Name: "old"}}} {
		item.Mentions = ms
		if err := sink.Offer(ctx, item); err != nil || len(q.items) != 0 {
			t.Fatalf("not work for a live crew (%v): %v %d", ms, err, len(q.items))
		}
	}
	item.Mentions = []messaging.Mention{{ID: "u1", Name: "Bob"}, {ID: "tag", Name: "Payments Crew"}}
	if err := sink.Offer(ctx, item); err != nil {
		t.Fatal(err)
	}
	if len(q.items) != 1 {
		t.Fatalf("one work item: %+v", q.items)
	}
	w := q.items[0]
	if w.Source != ingest.SourceTeams || w.DirectedBy != "alice" || len(w.Labels) != 1 || w.Labels[0] != "@payments" ||
		w.ThreadKey != "teams:19:abc@thread.tacv2:100" || w.ReplyTo["conversation"] != "19:abc@thread.tacv2" || w.ReplyTo["replyTo"] != "100" {
		t.Fatalf("work item: %+v", w)
	}

	// The bot replies through write-back; Teams posts into the thread.
	conn := &FakeConnector{}
	tr := &Transport{Connector: conn}
	rec := &audit.Memory{}
	wr := writeback.New(writeback.Config{}, nil, tr, rec)
	msg := writeback.ForWorkItem(store.WorkItem{ID: "wi_1", Source: w.Source, Kind: w.Kind, ExternalID: w.ExternalID, ReplyTo: w.ReplyTo,
		Bot: "fixer", CrewID: "crew_1", DirectedBy: "alice"}, "Restarted the job; it is green now.", "Alice")
	if _, err := wr.Write(ctx, msg); err != nil {
		t.Fatal(err)
	}
	sent := conn.Activities()
	if len(sent) != 1 || sent[0].ConversationID != "19:abc@thread.tacv2;messageid=100" || sent[0].ServiceURL != w.ReplyTo["serviceUrl"] {
		t.Fatalf("reply goes into the thread: %+v", sent)
	}
	if body := string(sent[0].Activity); !strings.Contains(body, "Restarted the job") || !strings.Contains(body, "directed by Alice") {
		t.Fatalf("reply carries its attribution: %s", body)
	}
	if len(rec.Events) != 1 || rec.Events[0].Type != writeback.Posted || rec.Events[0].OnBehalfOfID != "alice" {
		t.Fatalf("audited: %+v", rec.Events)
	}

	// A chat has no threads: the reply goes to the chat itself.
	if _, err := tr.Reply(ctx, map[string]string{"conversation": "a:personal", "replyTo": "7", "serviceUrl": "https://smba.trafficmanager.net/emea/"}, "hi"); err != nil {
		t.Fatal(err)
	}
	if got := conn.Activities()[1].ConversationID; got != "a:personal" {
		t.Fatalf("chat reply: %s", got)
	}
}
