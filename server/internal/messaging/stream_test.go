package messaging

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/thehaymaker/kagent-porcelain/server/internal/hitl"
	"github.com/thehaymaker/kagent-porcelain/server/internal/kagent"
	"github.com/thehaymaker/kagent-porcelain/server/internal/notify"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// A reply redrawn while it streams never shows a credential half-written:
// each redraw stops at the last whitespace, and every redraw is redacted.
func TestStreamingRedrawsNeverShowPartialSecrets(t *testing.T) {
	e := setup(t)
	clock := time.Unix(0, 0)
	e.d.now = func() time.Time { clock = clock.Add(time.Second); return clock }
	e.d.StreamInterval = time.Millisecond
	key := "ghp_" + strings.Repeat("Z", 36)
	e.w.script = []kagent.Event{artifact("t", "a", "Your token is ", false)}
	for i := 0; i < len(key); i += 8 {
		e.w.script = append(e.w.script, artifact("t", "a", key[i:min(i+8, len(key))], true))
	}
	e.w.script = append(e.w.script, artifact("t", "a", " — rotate it.", true), status("t", hitl.StateCompleted, nil))
	if err := e.d.Handle(context.Background(), dm("oid-alice", "token?")); err != nil {
		t.Fatal(err)
	}
	got := e.tr.take()
	if len(got) < 2 || !got[len(got)-1].replace {
		t.Fatalf("want a posted reply redrawn in place, got %+v", got)
	}
	for _, p := range got {
		if strings.Contains(p.update.Text, "ghp_") || strings.Contains(p.update.Text, "ZZZZ") {
			t.Fatalf("partial secret shown: %q", p.update.Text)
		}
	}
	if final := got[len(got)-1].update.Text; final != "Your token is [redacted github-token] — rotate it." {
		t.Fatalf("final %q", final)
	}
}

type sink struct{ items []WorkItem }

func (s *sink) Offer(_ context.Context, w WorkItem) error { s.items = append(s.items, w); return nil }

func TestCrewMentionsAreOfferedToIngestion(t *testing.T) {
	e := setup(t)
	s := &sink{}
	e.d.Work = s
	m := dm("oid-alice", "@Payments Crew INC-42 is back")
	m.Conversation.Personal, m.AddressedToBot = false, false
	m.Mentions = []Mention{{ID: "28:crew", Name: "Payments Crew"}}
	if err := e.d.Handle(context.Background(), m); err != nil {
		t.Fatal(err)
	}
	if len(s.items) != 1 || s.items[0].PersonID != "alice" || s.items[0].Text != m.Text {
		t.Fatalf("%+v", s.items)
	}
	if len(e.w.streamed) != 0 || len(e.tr.take()) != 0 {
		t.Fatal("a channel message not addressed to the bot starts no turn")
	}
}

func TestWebhookReceiverChecksSignature(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	// Alice has talked to the bot, so she can be reached.
	e.w.script = []kagent.Event{status("t", hitl.StateCompleted, nil)}
	_ = e.d.Handle(ctx, dm("oid-alice", "hi"))
	e.tr.take()
	recv := WebhookReceiver{Notifier: Notifier{Driver: e.d, Name: notify.Teams, Transport: "teams"}, Store: e.s, Secret: []byte("s3cret")}
	body, _ := json.Marshal(map[string]any{"personId": "alice", "kind": notify.TaskFinished, "title": "Your agent finished",
		"body": "see AKIAIOSFODNN7EXAMPLE", "link": "https://wb.example.com/c/sess-1"})
	send := func(sig string) int {
		req := httptest.NewRequest(http.MethodPost, "/hooks/teams/notify", bytes.NewReader(body))
		req.Header.Set("X-Workbench-Signature", sig)
		rec := httptest.NewRecorder()
		recv.ServeHTTP(rec, req)
		return rec.Code
	}
	if code := send("sha256=forged"); code != http.StatusUnauthorized {
		t.Fatalf("forged: %d", code)
	}
	if code := send(notify.Sign([]byte("s3cret"), body)); code != http.StatusNoContent {
		t.Fatalf("signed: %d", code)
	}
	got := e.tr.take()
	if len(got) != 1 || got[0].update.Kind != UpdateNotice || strings.Contains(got[0].update.Text, "AKIA") {
		t.Fatalf("%+v", got)
	}
	// Bob never talked to the bot: nothing to deliver, not an error.
	bob, _ := e.s.GetPerson(ctx, "bob")
	if err := recv.Notifier.Deliver(ctx, bob, store.Notification{Kind: notify.TaskFinished, Title: "x"}); err != nil || len(e.tr.take()) != 0 {
		t.Fatal(err)
	}
}
