package hooks

import (
	"context"
	"testing"

	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

type botSessions map[string]store.Bot

func (b botSessions) ForSession(_ context.Context, id string) (store.Bot, error) {
	if bot, ok := b[id]; ok {
		return bot, nil
	}
	return store.Bot{}, store.ErrNotFound
}

// TestUsageNamesTheBot: a crew key names the crew but not the bot, so the
// session names the bot, and only within the key's crew.
func TestUsageNamesTheBot(t *testing.T) {
	h := &Handler{Bots: botSessions{"s1": {ID: "bot_1", CrewID: "crew_a"}}}
	ctx := context.Background()
	for _, c := range []struct {
		in   UsageReport
		want string
	}{
		{UsageReport{SessionID: "s1", CrewID: "crew_a"}, "bot_1"},
		{UsageReport{SessionID: "s1"}, "bot_1"},
		{UsageReport{SessionID: "s1", CrewID: "crew_b"}, ""},
		{UsageReport{SessionID: "s1", CrewID: "crew_a", BotID: "bot_9"}, "bot_9"},
		{UsageReport{SessionID: "s2", CrewID: "crew_a"}, ""},
		{UsageReport{CrewID: "crew_a"}, ""},
	} {
		if got := h.botFor(ctx, c.in); got != c.want {
			t.Errorf("%+v: %q, want %q", c.in, got, c.want)
		}
	}
	if got := (&Handler{}).botFor(ctx, UsageReport{SessionID: "s1"}); got != "" {
		t.Fatal("without bots nothing is attributed")
	}
}
